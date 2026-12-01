# dac-plane provisioning and A2A surface

Tracker: [#187](https://github.com/dac-plane/dac-plane/issues/187). The dac-plane branch is
`feat/187-a2a-provisioning`. The reference consumer is
[another-agentic-system](https://github.com/vymalo/another-agentic-system/tree/5d941b6205c8b061f8baaa8bc1cf2dc8de1a4315).
Work locally in this order, with a verified checkpoint at each boundary.

## Findings

- The Surface API already creates, lists, reads, revises, and retires agents over HTTPS. The create call
  requires a tenant's registered runtime and environment. Mutations use `Idempotency-Key`; revision and
  retirement also use the ETag from the last read. The creating principal owns mutations. See
  [agent operations](../docs/guides/use/agents.md) and [the contract](../contracts/openapi/surface-v1.json).
- The orchestrator already has an `AgentProvisioner` port and a platform implementation. Its public
  `ensure_ready` means ready to receive a message. It requires owner-and-kind isolation and records a
  spending account on writes. Routing uses the returned name to look up a usable A2A card. The port's
  suspend and delete semantics also differ from dac-plane's final retirement. A provisioned record
  alone cannot satisfy that interface. The orchestrator's current client source supports standard
  A2A 1.0 cards and JSON-RPC. Run interoperability checks for the particular interface this surface
  advertises.
- A dedicated service principal is bound to a tenant. `DAC_SURFACE_PROVISIONER_PRINCIPALS` limits
  configured IDs to the provisioning and delegated-task routes, and the usual owner checks apply.
  A dedicated tenant also separates agent discovery. The native orchestrator still needs to map
  its owners and spending accounts to credentials and task authorization.
- dac-plane records a role and standing instructions today. Agent descriptions and reusable skills
  have their own tickets. A card can use the role as its public description and needs a source for
  advertised skills. Standing instructions are private.

## Order and checks

1. **Provision a record from the orchestrator side.** Add a focused HTTP client at the orchestrator's
   integration boundary. Bind the client to one configured tenant and Surface origin. Use the
   deployment's HTTPS client credentials, keep bearer tokens bounded to that origin, and pass a stable
   operation key from the caller. Create, read, revise, read the pinned revision, and retire using the
   public contract. Run through the simulator deployment with a tenant-bound identity. Exercise
   retries, a stale version and tenant refusal. The dedicated provisioning guide records the contract
   and local setup. The native orchestrator readiness path stays off until the card and ownership
   semantics are verified.
2. **Prove the A2A boundary.** Resolve the card's skills and discovery configuration, owner/account
   policy and the orchestrator's actual 1.0 client support. Implement a separately runnable adapter
   to the Surface API under the proposed [ADR-0029](../docs/adr/0029-a2a-surface.md). First serve an
   authenticated card for an active record and route `GetTask` to the public Surface API. Verify
   card revision changes, wrong-tenant refusal, missing and retired records, wrong-agent task reads,
   version negotiation, and the absence of private fields. Enable message routing when step 3 lands.
3. **Run one work lifecycle over A2A.** Translate submit, read, list, subscribe and cancel. Prove
   idempotent message submission, stable task/context correlation, status transitions, event
   replay/reset and confirmed cancellation. Add one question and then one reviewed artifact.
   Test the interaction against the simulated stack and an external 1.0 client. Resolve the
   remaining command semantics before enabling approval or review over the gateway.
4. **Complete the provisioner and self-hosted deployment.** Wire the native orchestrator port once
   readiness, account and suspend/delete semantics have a verified mapping. Independently qualify a
   Kubernetes environment adapter against the kit contract, including a pod per attempt, actual stop,
   the configured runtime class, absent service account token and enforced egress. Package the
   qualified surface image by digest and document its configuration. Verify the packaged stack from
   agent creation through review.

## Remaining acceptance checks for PR #193

| Gap | When it blocks |
|---|---|
| Routable readiness and 1.0 binding in the native orchestrator | Native orchestrator routing |
| Suspend and billing account (ADR-0030), and result review by an orchestrator | Native orchestrator provisioner |
| A visible immutable proposal for additional approval sources | Approving actions beyond the supported connector flow |

The first checkpoint is observable provisioning against the public API. The A2A surface and the
Kubernetes adapter each have an independent end-to-end gate.

### Task history (#190)

1. Project the original objective, recorded questions and answers, approval decisions, and result
   reviews from existing task records. Verify that the Surface API serves the bounded projection
   only to the task owner and that existing tasks require no backfill.
2. Apply `historyLength` to task reads, lists, and message responses. Verify zero, positive limits,
   chronological order, retry stability, and reads through a fresh gateway. Run the simulator
   lifecycle with a scoped orchestrator principal to verify question and review replies.

The Rust provisioning client probes the authenticated card and a read-only A2A 1.0 RPC at the
origin and paths from the trusted binding. The native driver fetches the card again on each
operation, so its production route needs the same check before forwarding the bound credential.
A test using the upstream Rust A2A driver with a disposable HTTPS Surface API and PostgreSQL
passed card discovery, initial streaming delegation, idempotent replay, recovery by original
message ID, and starting a distinct task in the same context. The Go integration test covers
context pagination, replay, and refusal to join from another principal or agent.

### Orchestrator-owned agents (#191, ADR-0030)

[ADR-0030](../docs/adr/0030-orchestrator-agents-suspend-billing-account.md) settles identity, suspension,
the billing account and text answers. Result review by an orchestrator stays open.

1. Accept a text part as the answer to a task's single open one-prompt question. Verify replay after
   success, refusal to answer a later question with the same message, and that text never decides an
   approval or a review.
2. Add the `suspended` agent state with suspend and resume. Verify creator-only commands, refusal of new
   tasks and grants, a held name, continued access to existing tasks, retirement from either state and
   the earlier schema. **Done:** suspend and resume land as Surface API routes and application commands
   behind schema 22, with the agent lifecycle machine and `RefuseAgent` delegation refusal. The
   suspension integration test covers creator-only suspension, held name, refusal of delegation while
   suspended, continued task reads, resume, retirement from a suspended state, and the refusal of
   suspension and billing on an earlier schema. The A2A surface keeps a suspended agent's card and
   tasks served.
3. Add the optional billing account at creation. Verify its alphabet, that only the creator reads it and
   that revisions, audit and events omit it. **Done:** a bounded `billing_account` is set at creation and
   read by the creator only; the integration test confirms other principals, revisions and events omit
   it, and that a downgrade refuses while accounts exist.
4. Add suspend, resume and the account to the Rust provisioning client. **Done locally.** The HTTPS
   acceptance tests verified an immutable, creator-visible account, refusals for another principal and a
   stale ETag, idempotent state transitions, and the same card after resume.
5. Implement the orchestrator's `AgentProvisioner` and private A2A route. **Done locally.** The
   deployment assigns owners to dac-plane explicitly when it runs both provisioners. Existing threads
   retain their backend and dac-plane tenant if the assignments change. The orchestrator configuration
   reference documents the readiness probe, scoped service credential and billing-account mapping.

Local acceptance exercised both provisioners in one running orchestrator. One authenticated user
received a private dac-plane agent and an A2A task through the HTTPS gateway. Another received a
platform agent and sent work to a platform test endpoint. The fixture checked that only the
dac-plane user had a record there and that the record carried that user's billing account.
Publishing the native implementation upstream is pending.

## First checkpoint evidence

The [Rust provisioning crate](../examples/another-agentic-system/README.md) ships in PR #193.
It implements create, read, revise, read revision and retire, and reads the card discovery link.

The focused acceptance test passed against dac-plane's actual HTTPS handlers with OIDC verification,
two service principals, two tenants, and disposable PostgreSQL. It proved stable creation on retry,
rejection of a changed replay payload, immutable revisions, stale ETag rejection, same-tenant
non-owner write refusal, cross-tenant refusal and idempotent retirement. This fixture uses provider
registrations. Running the acceptance test on the complete simulator deployment is a separate check.

`GOTOOLCHAIN=local just test-contracts` and `GOTOOLCHAIN=local just docs-check` passed. The Rust
test and Clippy passed in an isolated crate using the workspace's pinned direct dependency
versions. The complete orchestrator workspace build still needs to fetch its pinned Adam source.

## A2A discovery checkpoint

`cmd/dac-a2a-surface` serves an authenticated agent card and the JSON-RPC `GetTask` status read.
The process depends on the public HTTPS Surface API and publishes its configured HTTPS origin in
the card. The card advertises task status reads and sets streaming to false. See the
[A2A guide](../docs/guides/use/a2a-surface.md).

The compiled process passed a live check with dac-plane's HTTPS handlers, OIDC and disposable
PostgreSQL. The check exercised real agent creation, card reads and revision changes, `GetTask`
against a real submitted task, cross-tenant and same-tenant non-owner refusals, and retirement.
The focused Go race tests also checked a wrong-agent task ID and refusal to forward a bearer
through an upstream redirect.

An isolated client using the orchestrator's `a2a-lf` 0.3.1 and `a2a-client-lf` 0.2.5 decoded the
live card, selected its JSON-RPC interface, and read the task through the compiled process. The
probe used local `protoc` for code generation after the vendored compiler downloads timed out.
`GOTOOLCHAIN=local go test -count=1 ./...` and `GOTOOLCHAIN=local just docs-check` passed.

## A2A work checkpoint

The surface now delegates messages, streams task state, submits question answers and result reviews,
and relays authenticated artifact bytes. It advertises streaming in the card. The release workflow
builds and publishes an A2A surface image and includes its digest in the release manifest.

An A2A client exercised the compiled surface against the HTTPS API and PostgreSQL, covering
submission retry, task reads and cancellation. The simulator integration test runs one task through
HTTPS submission and replay, a live SSE question, answer delivery and consumption, artifact admission
and download, and review completion. It runs under the race detector with the pinned PostgreSQL
fixture. The card discovery link is tested across creation, revision, and retirement.

The standalone provisioning client does not implement the native `AgentProvisioner` interface.
Native wiring depends on a shared mapping for agent readiness, per-owner credentials and spending,
and suspend. A2A clients use dac-plane's structured
interaction data for replies. An owner can approve a visible connector proposal once by echoing its
digest. The HTTPS integration suite verifies approval and denial, including an incorrect digest and
an attempt by a tenant reader to read the proposal. Filtered task totals, paging, status, update
time, and artifact inclusion have integration coverage. General action approval remains open.
The release pipeline still needs to produce the signed image digest.

## Kubernetes environment checkpoint

`dac-kubernetes-adapter` uses adapterkit and a durable environment journal. The fake API race
test proved deterministic pod creation, replay across a restart, recovery when a create response
is lost, and separate readiness and deletion evidence. It also verified the workload and proxy
policy manifests. The arm64 build, Dockerfile check, E2B regression tests and existing adapter
protocol conformance suites passed. The [live kind run](https://github.com/dac-plane/dac-plane/actions/runs/46310541107/job/141495791612)
verified one pod per attempt, RuntimeClass selection, command execution through authenticated WSS,
egress through the named proxy port, absent service-account token and TLS-key mounts in the
workload, and observed deletion of the pod and Service on stop. Production deployments qualify
their own RuntimeClass and network policy implementation. See the
[deployment guide](../docs/guides/deploy/kubernetes-environments.md).

## Official A2A TCK (#194)

1. Pin the unmodified upstream TCK and its dependency lock. Verify that its runner discovers the
   root well-known card and follows the advertised JSON-RPC endpoint.
2. Reuse the PostgreSQL, OIDC, Surface API and provider simulators from the integration tests.
   Serve a loopback HTTPS discovery alias and inject a fixture principal's bearer for the single
   agent. Keep the gateway's RPC responses and card fields intact. Verify the card, the auth
   boundary and the routes, then run the upstream suite.
3. Expose the run through `just qualify-a2a-tck`, retain the upstream reports even on failure,
   and record failed and unverified MUST requirements. Verify the recipe and guide from this branch.

The pinned suite ran twice against the HTTPS fixture and disposable PostgreSQL with the same
requirement outcomes. See the [qualification record](../docs/architecture/a2a-tck-194.md).

## Independent A2A task reads (#190)

1. Use the official Python SDK from a locked, opt-in qualification recipe. Discover the agent's
   scoped HTTPS card with the fixture's bearer and use the SDK's typed A2A requests and responses.
2. Reuse the PostgreSQL-backed lifecycle integration and give the conversation two tasks before
   the question is answered. Verify the same page order, exact totals, and state filters before
   and after the first task reaches completion. Check the artifact and history options, including
   the raw history shape and the permissions of a tenant reader and a different owner.
3. Record which Surface API fields supply those reads. Run the recipe and the ordinary integration
   test, then prepare the PR.

The official Python SDK passed both checkpoints over HTTPS with disposable PostgreSQL. It reused
the original page token after completion and gateway restart. The owner received bounded history
and the artifact link, a tenant reader received task records without history, and an unrelated
principal received no tasks. [ADR-0031](../docs/adr/0031-reuse-the-surface-api-for-a2a-task-reads.md)
records the existing Surface API contract.

## Attention creation and approval proposals (#161)

1. Record a creation at attention version 1 in the same transaction, before the attempt
   moves to waiting_input. Verify tenant and task stream order and replay behavior.
2. Codex currently keeps callback correlation and a hash of the native request. Its pinned
   command callback can identify the command and working directory. Its file approval
   callback's optional grant root is not the exact file path. Add a bounded typed effect
   and a commitment to its source input, with no raw request persisted. Its own digest
   is the attention action digest. Put it in an additive companion observation so older
   control planes still accept the legacy attention envelope.
3. Store the verified proposal once beside the attention record. Serve it to a pending
   request's responders, with its scope, version, ETag and digest. Verify the matching,
   authorized and unauthorized reads, and schema compatibility.

The PostgreSQL-backed HTTPS tests confirmed creation order on both feeds, stream replay,
responder-only reads, digest validation, and decisions before migration 00024. Codex tests
covered command projection and refusal of a changed callback. ADR-0032 records the
proposal format, storage, and compatibility behavior.

## A2A runtime approval replies (#192)

1. Reuse the responder-only action proposal read from ADR-0032. Project the
   typed command or path, scope and digest into the A2A status data. Confirm
   the digest, scope and version on both decisions before passing the version
   to the public decision endpoint. Verify that connector approvals and
   denials without an available proposal still work.
2. Run both decisions through A2A JSON-RPC over HTTPS, the public Surface API,
   PostgreSQL and the deterministic runtime. Check that stale or mismatched
   replies leave the request pending, readers cannot obtain the proposal or
   decide it, and the runtime consumes each valid decision and finishes.
3. Record the reply contract in an ADR and the A2A guide. Run the focused race
   suite and documentation checks before opening one PR.

The HTTPS integration test passed both decisions through runtime consumption
and task completion. Mismatched confirmations and a tenant reader's reply left
the request pending. Connector approval and denial, question replies, the
Surface API proposal read, and the user guide checks passed as well.
