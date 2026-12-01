# ADR-0031: Reuse the Surface API for A2A task reads

- Status: Proposed
- Date: 2026-12-01
- Issue: [#190](https://github.com/dac-plane/dac-plane/issues/190)

## Context

An A2A client needs a task's current state, recent history, and its position in a
conversation. The gateway already projects these from the public Surface API
([ADR-0028](0028-list-tasks-by-creation-and-providers-by-role.md),
[ADR-0029](0029-a2a-surface.md)). An independent client run can check whether the
existing API supplies enough data for the projection.

## Decision

Keep the current Surface API contract for A2A task reads.

| A2A read | Surface API data |
| --- | --- |
| `ListTasks` paging | `GET /tasks` takes `limit` and `cursor` and returns `tasks` and `next_cursor`. The creation-time and task-ID keyset keeps a state update from moving the task. |
| `ListTasks` filters and totals | `agent`, `context`, repeated `state`, and `updated_after` narrow the visible set. `include_total=true` returns its `total` before applying the cursor. |
| Conversation IDs | `include_contexts=true` supplies `contexts` for list entries with a different root. The detail read supplies `context_id` for those tasks. Otherwise use the task's own ID. |
| `GetTask` and list projections | `GET /tasks/{task}` supplies the current task, `updated_at`, open attention, and the latest revision's `artifact_ids`. Artifact bytes are served by the authenticated download route. |
| `historyLength` | `GET /tasks/{task}?history_limit=N` returns the owner's recent interaction IDs, kinds, and content in chronological order, up to ten. The gateway translates them into A2A messages and projects only the brief's objective. |

Use the caller's bearer for these reads. A tenant reader can see tasks and totals in
their scope. History belongs to the task owner. The gateway keeps the agent boundary
when it reads a task by ID. Provider requests, private agent instructions, and raw
runtime transcripts stay outside the projection.

## Verification

`just qualify-a2a-task-reads` uses the [official Python SDK v1.4.0](https://github.com/a2aproject/a2a-python/tree/v1.4.0)
with the tenant-scoped HTTPS card, the real gateway and Surface API, and disposable
PostgreSQL. The client walks the same two pages while the older task waits for input
and again after it completes and the gateway restarts. It reuses the earlier page
token and checks exact totals, filters, artifact inclusion,
bounded chronological history, and the raw JSON projection. A tenant reader sees
task records with empty histories. An unrelated principal gets an empty list and
Task Not Found on the detail read.

## Consequences

The existing public reads supply the fields required by the qualified client. Totals
describe visible matches at the time of a read. A page token fixes a position in the
creation order and can be reused across state updates. Later requests can observe
new filter matches as tasks change state.
