# dac-plane architecture

Status: **reviewed initial implementation baseline**

This directory defines the architecture implemented from the completed exploration in
[`architecture-explore/`](../../architecture-explore/README.md). The diagrams describe product
responsibility and initial software containers. The deterministic development deployment is now
implemented; it does not claim production-provider qualification or an operated production service.
The findings and remaining gates are recorded in the
[pre-implementation architecture review](review-2026-10-15.md).

## Source precedence

This directory and accepted ADRs under [`docs/adr/`](../adr/) are the active implementation source of
truth. `architecture-explore/` contains historical research, rejected hypotheses and prototypes. An
exploration document is normative only where an active document explicitly adopts a decision from it.
In particular, the historical specification's OCC/OpenClaw assumptions and Plane-Bot's vendor-specific
implementation are not part of this baseline. [ADR-0003](../adr/0003-provider-contract-semantics.md)
adopts only the provider-neutral contract semantics supported by that evidence.

## Views

### Overview

[Editable Excalidraw source](../guides/assets/overview.excalidraw) · [Rendered PNG](../guides/assets/overview.png)

Question answered: **What is dac-plane, and how do the tools around it connect?**

Audience: anyone new to the project.

dac-plane owns delegated work and its state. Surfaces call it through the Surface API. Agent runtimes,
environments, enforcement gateways and artifact stores connect to it through adapters and never write
that state. An OIDC identity provider issues the tokens that people and adapters present. The tools
named in each layer are examples of what fits there.

Open the source at [excalidraw.com](https://excalidraw.com) to edit it, then export the PNG at about
1900 pixels wide. Product logos are trademarks of their owners, shown only to name the tools. The
generic icons are from [Tabler Icons](https://tabler.io/icons) (MIT).

### Responsibility and ownership

[Editable Draw.io source](responsibility-map.drawio) · [Rendered SVG](responsibility-map.svg) ·
[Rendered PNG](responsibility-map.png)

Question answered: **Which layer owns each kind of state and authority?**

Audience: product, architecture, runtime-integration and security engineers.

The product owns the durable delegated-work lifecycle. Agent runtimes own reasoning and native
session/turn behavior. Environment providers own compute lifecycle. Policy, tool and secret gateways
enforce external actions. PostgreSQL and artifact storage are implementation substrates, not alternate
lifecycle authorities.

The view intentionally omits deployment hosts, network protocols, vendor selections and trust zones.
Protocols and deployment are shown in the views below; vendor selections and trust zones remain open.

### Containers

[Editable Draw.io source](container-view.drawio) · [Rendered SVG](container-view.svg) ·
[Rendered PNG](container-view.png)

Question answered: **What independently running software and stores form the product, and how do they
connect?**

Audience: engineers implementing dac-plane, its Surface API and provider adapters.

One modular dac-plane application owns the lifecycle and PostgreSQL. API handling, lifecycle
transitions, outbox dispatch, reconciliation and the adapter endpoint are modules of that application,
not separate services ([ADR-0002](../adr/0002-initial-application-boundary.md)). Surfaces use the
Surface API over HTTPS with replayable events; dac-plane ships no surface of its own, and every surface a
company builds uses the same API ([ADR-0007](../adr/0007-surface-api-transport-and-authentication.md)). Every provider role, including
artifact byte storage, is reached through a separate adapter process that opens a TLS WebSocket to the
application and never writes PostgreSQL; in-process simulators serve tests only
([ADR-0008](../adr/0008-adapter-process-boundary-and-wire-transport.md)). Artifact identity, digest
and lineage stay in PostgreSQL. The M1 lifecycle core behind this boundary is proven with
deterministic simulators.

The diagram does not prescribe Kubernetes, a cloud, an event broker, Temporal, a particular agent
runtime or an environment provider.

### First deployment

[Editable Draw.io source](deployment-view.drawio) · [Rendered SVG](deployment-view.svg) ·
[Rendered PNG](deployment-view.png)

Question answered: **What runs where in the first supported deployment, and who opens each
connection?**

Audience: operators and engineers packaging dac-plane.

One image runs identical `serve` replicas, each with the Surface API, the adapter endpoint and the
worker, against one PostgreSQL primary. Schema changes happen only in a separate `migrate` step before
a rollout. Surface clients and provider adapters both connect in over TLS with tokens from the
operator's OpenID Connect provider; dac-plane never dials an adapter. Simulator adapters and a
test issuer exist only in a development profile. See
[ADR-0009](../adr/0009-deployment-unit-and-first-substrate.md) and the
[deployment guide](../guides/deploy/index.md). The checked-in Compose development
profile proves this topology through the full HTTPS lifecycle smoke; it remains simulator evidence.

The view shows the reference Compose stack. It does not choose PostgreSQL high availability, a cloud,
Kubernetes or a production provider.

## Ownership rules

1. `dac-plane` is authoritative for Task, Attempt, AttentionRequest, Decision, Budget, Artifact,
   AuditEvent, ResultRevision and ResultReview records.
2. A runtime-native session or turn is correlated to an Attempt; it is not the product Task.
3. An environment provider controls workspace and process lifecycle. The product stores correlation and
   observed state without becoming a second compute controller.
4. Policy decisions and approvals are durable product records. Enforcement is mandatory for governed
   actions and occurs on the execution path through a qualified runtime hook or policy/tool gateway.
5. PostgreSQL and the transactional outbox are the initial durability substrate. A workflow engine is
   added only if failure-injection evidence shows that this design is insufficient.
6. Artifact bytes may live outside PostgreSQL, but artifact identity, provenance, integrity metadata and
   result association remain product records.
7. Runtime and environment events are observations until authenticated, deduplicated and accepted by the
   product lifecycle. Providers never write the product database.

## Provider contract semantics

[ADR-0003](../adr/0003-provider-contract-semantics.md) defines the behavior required at replaceable
provider boundaries:

- versioned `ControlFrame` lifecycle, request, cancel, reply and event frames with fail-fast compatible
  version and capability selection, typed failures and person/background demand hints;
- replayable `EventCursor` streams with generations, sequences, revisions, tombstones, heartbeats,
  cursor recovery, payload hashes and explicit unknown durability;
- runtime-session, runtime-turn, environment-resource and provider-operation bindings to an Attempt;
- environment observations, fenced maintenance claims and `off`/`shadow`/`live` harness qualification
  with durable migration passes, holds and preview/execute administration;
- scoped `AuthorityGrant` and auditable `AuthorityUse` semantics, including one-time retirement,
  standing-grant revocation, policy generations and permission ceilings;
- `HookRequest` and `HookResponse` interception for permission, input rewriting, messages, context,
  usage accounting and post-action evidence, with fail-closed pre-action enforcement and redacted or
  digest-only audit data;
- provider-neutral two-phase `SpendChallenge` authorization kept separate from authoritative Budget
  accounting;
- fenced `ArtifactCommitOutcome` admission with committed, retry and fenced results; and
- `ActionPrecondition` tokens plus serialized stateful actions.

These contracts refine adapter behavior; they do not change ownership, deployment or container
boundaries. A provider reports native state and effects. Only the dac-plane application decides
whether those observations change authoritative product records.

## Initial implementation boundary

The first vertical slice is:

```text
submit task
  -> create and dispatch attempt
  -> start one runtime through one environment adapter
  -> persist progress and an attention request
  -> authorize and record a decision
  -> resume or cancel
  -> record artifacts and a result revision
  -> accept, reject or request rework
```

Use a deterministic runtime simulator before integrating a real coding agent. The simulator must expose
the same adapter contract, attention behavior, cancellation acknowledgement and event replay expected
from a production runtime. The simulator suite must also exercise protocol negotiation and failure,
cursor replay and rehydration, authority retirement and revocation, hook rewriting and denial, spend
challenge replay, environment and shadow behavior, artifact fencing and stale action preconditions.
Passing that suite proves contract behavior, not production-provider qualification.

M1 delivered this slice against the deterministic simulators: all nine authoritative records have
active contracts and PostgreSQL storage, and the
[contract-freeze gate](review-2026-10-15.md#contract-freeze-gate) is closed by the
[M1 contract freeze](contract-freeze-30.md). M2 makes the core reachable by surfaces and real
providers and deployable, without changing lifecycle ownership.

## Source decisions

Records written before 2026-11-17 call dac-plane "the control plane" and mention a later web workspace. Neither holds
today: see the [note on decision records](../adr/README.md).

- [ADR-0001: Go for the control-plane backend](../adr/0001-control-plane-language.md)
- [ADR-0002: start with a modular-monolith control plane](../adr/0002-initial-application-boundary.md)
- [ADR-0003: adopt provider-neutral execution contract semantics](../adr/0003-provider-contract-semantics.md)
- [ADR-0004: restricted migration administration and transfer evidence](../adr/0004-restricted-migration-administration.md)
- [ADR-0005: fenced harness migration restarts work with explicit evidence](../adr/0005-fenced-harness-migration.md)
- [ADR-0006: PostgreSQL and transactional outbox for the bounded M1 lifecycle](../adr/0006-sql-outbox-durability-decision.md)
- [ADR-0007: versioned HTTP Surface API authenticated by external OpenID Connect](../adr/0007-surface-api-transport-and-authentication.md)
- [ADR-0008: out-of-process provider adapters over an adapter-initiated ControlFrame connection](../adr/0008-adapter-process-boundary-and-wire-transport.md)
- [ADR-0009: one container image, migrated by an explicit step, on a reference Compose stack](../adr/0009-deployment-unit-and-first-substrate.md)
- [ADR-0010: open provider event streams with subscribe and unsubscribe frames](../adr/0010-controlframe-stream-subscription.md)
- [ADR-0011: roll compatible binaries before schema migrations](../adr/0011-roll-compatible-binaries-before-schema-migrations.md)
- [ADR-0012: negotiate stable-operation replay before crash takeover redelivery](../adr/0012-negotiate-stable-operation-replay.md)
- [ADR-0014: stop an Attempt's environment when the Attempt ends](../adr/0014-stop-environments-when-attempts-end.md)
- [ADR-0018: version a release as one compatibility set, behind one gate](../adr/0018-release-versioning-and-gate.md)
- [ADR-0019: publish a final release from its tag](../adr/0019-publish-a-final-release-from-its-tag.md)
- [ADR-0020: agents are product records that tasks are delegated to](../adr/0020-agents-are-product-records.md)
- [ADR-0021: refuse a delegated turn at dispatch, per adapter connection](../adr/0021-refuse-delegated-turns-at-dispatch.md)
- [ADR-0022: govern connectors at a control-plane gateway, with credentials held by connector adapters](../adr/0022-govern-connectors-at-a-control-plane-gateway.md)
- [ADR-0023: recover connector calls and credential removal](../adr/0023-recover-connector-calls-and-credential-removal.md)
- [ADR-0024: relay connector tools to Codex as dynamic tools, and let a starting attempt list them](../adr/0024-relay-connector-tools-to-codex-as-dynamic-tools.md)
- [ADR-0032: bind action proposals to attention requests](../adr/0032-bind-action-proposals-to-attention.md)
- [ADR-0033: confirm runtime approvals over A2A](../adr/0033-confirm-runtime-approvals-over-a2a.md)
- [ADR-0034: negotiate adapter question text per connection](../adr/0034-negotiate-adapter-question-text.md)
- [ADR-0035: seal connector approvals with RFC 3161 timestamps](../adr/0035-seal-connector-approvals-with-rfc3161-timestamps.md)
- [ADR-0036: decide connector calls on what the attempt has been exposed to](../adr/0036-decide-connector-calls-on-attempt-exposure.md)
- [ADR-0037: decline Codex approvals a responder cannot read](../adr/0037-decline-codex-approvals-a-responder-cannot-read.md)
- [ADR-0038: approve runtime actions only with a readable proposal](../adr/0038-approve-runtime-actions-only-with-a-readable-proposal.md)
- [ADR-0039: authorize connector result disclosure separately](../adr/0039-authorize-connector-result-disclosure-separately.md)
- [Exploration ADR-0007: SQL/outbox provisionally](../../architecture-explore/docs/adr/0007-product-durability-sql-outbox.md)
- [Exploration ADR-0010: one lifecycle owner per resource](../../architecture-explore/docs/adr/0010-one-lifecycle-owner-per-resource.md)
- [Exploration ADR-0013: no adopted control-plane foundation](../../architecture-explore/docs/adr/0013-control-plane-candidate-qualification.md)
- [Historical build specification](../../architecture-explore/docs/spec/SPEC.md), used as design input
  only where the active baseline adopts it

## Implementation notes

- [Artifact admission, immutable results and review/rework (#26)](artifact-results-26.md)
- [Recovery, replay, fencing and restart evidence (#27)](recovery-27.md)
- [Security and lifecycle acceptance (#28)](security-28.md)
- [Fenced harness migration execution (#60)](harness-migration-60.md)
- [Operational recovery and rolling-upgrade evidence (#74)](operations-74.md)
- [M1 lifecycle contract freeze and evidence (#30)](contract-freeze-30.md)
- [Artifact byte store qualification (#93)](artifact-store-93.md)
- [Reference Compose deployment](../../deploy/compose/README.md), and the [deployment](../guides/deploy/index.md) and
  [operations](../guides/operate/index.md) guides

## Change triggers

Revise these views when an accepted ADR changes lifecycle ownership, splits or combines a container,
selects the first runtime/environment integration, or introduces a deployment or trust boundary. Add a
separate deployment or security/data-flow view instead of overloading these diagrams.
