# /// script
# requires-python = ">=3.13,<3.14"
# dependencies = ["a2a-sdk==1.4.0", "httpx==0.28.1"]
# ///
"""Qualify task reads through the official A2A client against the Go fixture."""

import asyncio
import json
import ssl
import sys
from datetime import UTC, timedelta

import httpx
from a2a.client import A2ACardResolver, ClientConfig, ClientFactory
from a2a.types import GetTaskRequest, ListTasksRequest, Role, TaskNotFoundError, TaskState
from google.protobuf.json_format import MessageToDict
from google.protobuf.timestamp_pb2 import Timestamp


async def check_wire_projection(response):
    """Check fields before the SDK's lenient decoding can discard extras."""
    if response.request.method != "POST":
        return
    await response.aread()
    result = response.json().get("result")
    if result is None:
        return
    request = json.loads(response.request.content)
    params = request.get("params", {})
    for task in result.get("tasks", [result]):
        assert set(task) <= {"id", "contextId", "status", "history", "artifacts"}, task
        if request["method"] == "ListTasks" and not params.get("includeArtifacts"):
            assert "artifacts" not in task, task
        for message in task.get("history", []):
            assert set(message) == {"messageId", "taskId", "contextId", "role", "parts"}, message


def parts(history):
    assert all(len(message.parts) == 1 for message in history)
    return [MessageToDict(message.parts[0]) for message in history]


async def check_owner(client, agent_url, task_id, child_id, revision, earlier_cursor):
    completed = bool(revision)
    state = TaskState.TASK_STATE_COMPLETED if completed else TaskState.TASK_STATE_INPUT_REQUIRED
    query = {"context_id": task_id, "page_size": 1, "history_length": 1}
    first = await client.list_tasks(ListTasksRequest(**query))
    assert first.page_size == 1 and first.total_size == 2 and first.next_page_token, first
    assert [(task.id, task.context_id) for task in first.tasks] == [(child_id, task_id)], first
    second = await client.list_tasks(ListTasksRequest(page_token=first.next_page_token, **query))
    assert second.page_size == 1 and second.total_size == 2 and not second.next_page_token, second
    assert [(task.id, task.context_id, task.status.state) for task in second.tasks] == [
        (task_id, task_id, state)
    ], second
    replay = await client.list_tasks(ListTasksRequest(**query))
    assert replay == first, (replay, first)
    if earlier_cursor:
        earlier_page = await client.list_tasks(ListTasksRequest(page_token=earlier_cursor, **query))
        assert earlier_page == second, (earlier_page, second)
    assert not second.tasks[0].artifacts, second

    filtered = await client.list_tasks(
        ListTasksRequest(context_id=task_id, status=state, include_artifacts=True)
    )
    assert filtered.total_size == 1 and [task.id for task in filtered.tasks] == [task_id], filtered
    artifacts = filtered.tasks[0].artifacts
    if completed:
        assert len(artifacts) == 1 and len(artifacts[0].parts) == 1, artifacts
        artifact = artifacts[0]
        assert artifact.parts[0].url == f"{agent_url}/tasks/{task_id}/artifacts/{artifact.artifact_id}"
    else:
        assert not artifacts, artifacts

    task = await client.get_task(GetTaskRequest(id=task_id, history_length=10))
    assert task.id == task.context_id == task_id and task.status.state == state, task
    assert all(message.task_id == message.context_id == task_id for message in task.history), task
    assert task.history[0].message_id == "a2a-test-start", task
    question_id = task.history[1].message_id
    expected = [
        {"text": "Review the work"},
        {"data": {"kind": "question", "content": {"question": {
            "prompts": [{"id": "scope", "text": "Which tests should run?"}]
        }}}},
    ]
    roles = [Role.ROLE_USER, Role.ROLE_AGENT]
    if completed:
        expected += [
            {"data": {"kind": "answer", "content": {
                "attentionId": question_id, "answers": {"scope": ["Unit tests"]},
            }}},
            {"data": {"kind": "review", "content": {
                "revisionId": revision, "decision": "accept",
            }}},
        ]
        roles += [Role.ROLE_USER, Role.ROLE_USER]
    assert parts(task.history) == expected, task
    assert [message.role for message in task.history] == roles, task
    assert parts(second.tasks[0].history) == expected[-1:], second
    bounded = await client.get_task(GetTaskRequest(id=task_id, history_length=1))
    assert list(bounded.history) == list(task.history[-1:]), bounded
    omitted = await client.get_task(GetTaskRequest(id=task_id, history_length=0))
    assert not omitted.history, omitted

    if completed:
        future = Timestamp()
        future.FromDatetime(task.status.timestamp.ToDatetime(tzinfo=UTC) + timedelta(hours=1))
        empty = await client.list_tasks(ListTasksRequest(status_timestamp_after=future))
        assert empty.total_size == 0 and not empty.tasks and not empty.next_page_token, empty
    return first.next_page_token


async def run(fixture):
    agent_url = fixture["agent_url"]
    task_id = fixture["task"]
    trust = ssl.create_default_context(cadata=fixture["ca"])
    async with httpx.AsyncClient(
        verify=trust,
        trust_env=False,
        headers={"Authorization": "Bearer " + fixture["owner"]},
        event_hooks={"response": [check_wire_projection]},
    ) as http:
        card = await A2ACardResolver(http, agent_url).get_agent_card()
        assert len(card.supported_interfaces) == 1, card
        interface = card.supported_interfaces[0]
        assert (interface.protocol_binding, interface.protocol_version, interface.url) == (
            "JSONRPC", "1.0", agent_url + "/rpc",
        ), interface
        client = ClientFactory(ClientConfig(httpx_client=http)).create(card)
        revision = fixture["revision"]
        completed = bool(revision)
        cursor = await check_owner(client, agent_url, task_id, fixture["child"], revision, fixture["cursor"])
        if completed:
            request = GetTaskRequest(id=task_id, history_length=10)
            http.headers["Authorization"] = "Bearer " + fixture["reader"]
            task = await client.get_task(request)
            assert task.id == task_id and not task.history, task
            page = await client.list_tasks(ListTasksRequest(history_length=10))
            assert page.total_size == 2 and len(page.tasks) == 2, page
            assert all(not task.history for task in page.tasks), page
            http.headers["Authorization"] = "Bearer " + fixture["other"]
            try:
                await client.get_task(request)
            except TaskNotFoundError:
                pass
            else:
                raise AssertionError("an unrelated principal read another owner's task")
            page = await client.list_tasks(ListTasksRequest(history_length=10))
            assert page.total_size == 0 and not page.tasks, page
        print(cursor)


if __name__ == "__main__":
    asyncio.run(run(json.load(sys.stdin)))
