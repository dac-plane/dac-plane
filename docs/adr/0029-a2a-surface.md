# ADR-0029: Serve A2A through a separate Surface API client

- Status: Proposed
- Date: 2026-11-29
- Issue: [#187](https://github.com/dac-plane/dac-plane/issues/187)

## Context

An external orchestrator can already provision an agent record through
[the Surface API](0007-surface-api-transport-and-authentication.md). It also needs a discoverable,
routable A2A agent to delegate work. A record in the `active` state describes an agent eligible
for delegation. Readiness to receive A2A messages additionally requires a reachable card and
endpoint.

## Proposed decision

Run the gateway as a separate process. It is a client of Surface API v1 and uses the same tenant,
authorization, idempotency and revision checks as other clients. PostgreSQL and the provider
adapter endpoint remain behind dac-plane. Use [A2A 1.0](https://a2a-protocol.org/latest/specification/)
JSON-RPC over HTTPS and SSE for streaming. Honor 1.0 version negotiation and JSON-RPC errors.
Verify which bindings the target orchestrator's A2A client supports before enabling routing.

Configure the public origin and give each agent a stable path
`/a2a/v1/tenants/{tenant}/agents/{agent}`, an authenticated card at
`{path}/.well-known/agent-card.json`, and a JSON-RPC endpoint at `{path}/rpc`. Provisioners pass the
explicit card URL to the orchestrator's registry. Both identifiers are dac-plane UUIDs. Build the
card from the current revision and advertise only implemented capabilities. The role can supply the
card description. Define skills from explicit operator metadata or a public agent profile when
available. The card excludes standing instructions and credentials. Missing and retired agents
return 404 after tenant authorization.

A deployment can advertise the A2A origin on dac-plane. Active agent record responses then include
an HTTP `Link` with the `https://dac-plane.dev/relations/a2a-agent-card` relation. The record's JSON
and revision semantics stay the same.

The card advertises delegated task work and streams status updates. Task RPCs return the same
not-found error for an absent task and a task outside that agent's scope. The JSON-RPC surface
provides the A2A binding for its implemented operations. The readiness change in the external
orchestrator needs an end-to-end check against that orchestrator.

The Surface API validates the caller's OIDC bearer and resolves it to the tenant principal. The
gateway delegates those checks to the configured Surface API, using a bearer intended for that API.
It forwards the bearer only to its configured upstream HTTPS origin and rejects upstream redirects.
The token never goes to providers, generated artifact URLs or logs. An operator lists the
orchestrator's dedicated service principal IDs in `DAC_SURFACE_PROVISIONER_PRINCIPALS` on every
Surface API replica. The API refuses operations outside the provisioning and delegated-task routes
for those IDs. The configured scope adds no authority. The caller still needs a tenant binding and
the authority of the task or agent owner. Agents are discoverable within their tenant, so use a
dedicated tenant when agents need separate visibility.

## Task projection

| Surface API task state | A2A 1.0 state |
|---|---|
| `draft`, `queued` | `TASK_STATE_SUBMITTED` |
| `running`, `verifying`, `cancelling` | `TASK_STATE_WORKING` |
| `waiting_input`, `ready_for_review` | `TASK_STATE_INPUT_REQUIRED` |
| `succeeded` | `TASK_STATE_COMPLETED` |
| `failed` | `TASK_STATE_FAILED` |
| `rejected` | `TASK_STATE_REJECTED` |
| `cancelled` | `TASK_STATE_CANCELED` |

Use the dac-plane task UUID as the public task ID and the first task's UUID as the conversation's
context ID. A text message with a context ID creates another task in that conversation. A reply
with a task ID acts on that task and must match its context if supplied. The Surface API saves
the context and original message ID with the task in the submission transaction and validates
that both tasks share the tenant, owner and agent. Tasks created without message metadata use
their own ID as their context. Derive the initial command key from the caller's stable A2A
message ID and agent scope. The deadline is an absolute timestamp supplied in request metadata or
set by the Surface API to one hour from the original submission. Replays require the same request
body and deadline. Read task events with the Surface API cursor and re-read on reset.
Task reads continue serving older schemas during a rolling upgrade. New message submissions
require the message migration. Downgrading the schema refuses to remove recorded message data.

Project message history from durable task records. An opt-in `history_limit` on the Surface API
task read returns the original brief, recorded questions and answers, approval decisions, and
result reviews to the task owner. The brief keeps the original message ID when recorded. Older
briefs and all other entries use the IDs of their source records. The A2A surface returns these
entries in chronological order. Connector proposal inputs, raw model exchanges and client wire
envelopes stay outside this projection.

Translate questions, approvals and reviews to input requests carrying a typed action reference.
Resolve a reply against the current attention or review resource with its ETag and explicit action.
Use the review disposition and stop confirmations for final status. Serve artifacts from the
authenticated Surface API, with a bounded representation through the gateway. Add protocol tests
for unknown tasks, unknown agents, cross-tenant access and unsupported version. Verify message
continuation and artifact behavior with a real 1.0 client before advertising interoperability.

## Consequences

Provisioning and A2A execution can be verified independently. The first adapter can use the
existing agent record routes. A2A routing needs the registered card and a verified caller mapping.
Provider compatibility, including a Kubernetes environment, remains independently qualified.
