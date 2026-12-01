# A2A JSON-RPC qualification

Issue [#194](https://github.com/dac-plane/dac-plane/issues/194) records the first official
[A2A TCK run](https://github.com/a2aproject/a2a-tck/tree/5e6f37c2d38eb3d7684686243c34d365c83df49b)
against the gateway described in [ADR-0029](../adr/0029-a2a-surface.md).
The gateway advertises A2A 1.0. The pinned TCK vendors the A2A 1.0.1 specification.

## Reproduce

Run `just qualify-a2a-tck` from the source checkout. The recipe runs the upstream suite with its
locked dependencies and `--transport jsonrpc`. Each run saves the TCK and dac-plane revisions,
the run log, and the unmodified compatibility JSON, HTML, pytest HTML and JUnit XML. The recipe
exits nonzero when the suite fails and keeps the reports.

The HTTPS fixture uses the production gateway and Surface API handlers, a migrated PostgreSQL
container, a scoped OIDC service principal, and deterministic environment and runtime adapters.
It exposes discovery at the TCK's well-known path and supplies the fixture bearer. Card fields,
RPC bodies, and the gateway's authentication checks stay in the request path. The fixture scopes
the result to one agent and the JSON-RPC binding.

## Baseline

The 2026-12-01 run completed against the gateway from `ef0c136`. The TCK counted 56 passing
pytest cases, 17 failures, 187 skips and 3 expected failures. The requirement report counted
46 MUST passes, 11 failures, 34 skips, 17 not tested and 7 manual. Counts differ because a
requirement can have several cases, including cases parameterized by transport.

Verified behavior includes the discovered card and JSON-RPC interface, task and status payloads,
SSE framing and parallel subscriptions, basic task listing, task not found, and cancellation
returning the targeted task. The automated MUST score was 62.2%. The run exits nonzero and
provides a compatibility baseline for follow-up work.

## Coverage limits

The simulator supplies input requests and does not publish or accept a result. The TCK's
completed-task prerequisites therefore leave several reads, history checks, late sends,
terminal cancellation and subscriptions unverified. The suite also reuses the same waiting
task across cases. An earlier case can answer or cancel it before a later case tries to use it.
The repository's A2A lifecycle test independently exercises question and review replies,
bounded history and artifact download. [#190](https://github.com/dac-plane/dac-plane/issues/190)
tracks separate task list and history qualification.

The server suite leaves production TLS, credential delegation and tenant isolation open.
The fixture verifies an invalid bearer is rejected and runs successful calls with a scoped
principal. The existing gateway and Surface API integration tests cover cross-tenant refusal.
Card signatures, custom bindings, push delivery, extended cards, gRPC and HTTP+JSON are outside
this run's scope. The TCK reports some static HTTP+JSON catalog checks even with only JSON-RPC
selected. Those results do not exercise a served HTTP+JSON binding.

## MUST-level findings

| Requirement | Finding |
| --- | --- |
| `CORE-CAP-001`, `JSONRPC-SSE-002` | Push configuration requests return JSON-RPC Method Not Found (`-32601`). A2A requires Push Notification Not Supported (`-32003`) when the card does not advertise this capability. |
| `CORE-CAP-003` | Get Extended Agent Card returns Method Not Found. A2A requires Unsupported Operation (`-32004`) when the card does not advertise extended cards. |
| `JSONRPC-SSE-002`, `JSONRPC-SVC-002` | The raw HTTP probes for a wrong HTTP content type and an extensions header timed out before the blocking SendMessage returned. The gateway parses the JSON body regardless of the HTTP content type. These probes did not establish media-type or extensions behavior. |
| `CORE-EXECUTION-MODE-001`, `CORE-EXECUTION-MODE-002`, `CORE-MULTI-001a`, `CORE-MULTI-003` | The TCK shares a session-scoped `complete-task` message ID across different briefs. dac-plane rejects the changed payload as an idempotency conflict. These cases need distinct message IDs to assess blocking and immediate responses and task and context ID generation. The 20-second blocking fallback in the gateway also needs separate verification against the specification's requirement to wait for a terminal or interrupted state. |
| `CORE-MULTI-002a` | The TCK reports the gateway's invalid-context error as a failure. The requirement calls for an error when the server cannot accept the supplied context, but the upstream case declares no expected error for its generic validator. |
| `DM-ART-001` | The TCK sends fixture-specific message IDs and expects specific text, file, URL and data artifacts. This simulator waits for input and supplies no such results. The existing lifecycle integration verifies a real artifact URL and authenticated byte download. |
| `DM-MSG-001` | The upstream case requires a standalone Message. dac-plane creates a Task and includes questions in its status message. The run did not qualify standalone Message responses. |

The source of the idempotency and context probes is the pinned
[TCK requirement registry](https://github.com/a2aproject/a2a-tck/blob/5e6f37c2d38eb3d7684686243c34d365c83df49b/tck/requirements/core_operations.py).
The capability error requirements are in the pinned
[A2A specification](https://github.com/a2aproject/a2a-tck/blob/5e6f37c2d38eb3d7684686243c34d365c83df49b/specification/specification.md#334-capability-validation).

The SHOULD failures cover card caching and a history probe. The protected card sends `no-store`
and has no ETag. The history probe retries the shared waiting task with an unsupported reply
shape, so it does not reach the history assertion.
