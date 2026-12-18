# ADR-0036: Decide connector calls on what the attempt has been exposed to

- Status: Accepted
- Date: 2026-12-16
- Issue: [#214](https://github.com/dac-plane/dac-plane/issues/214)
- Builds on: [ADR-0022](0022-govern-connectors-at-a-control-plane-gateway.md),
  [ADR-0024](0024-relay-connector-tools-to-codex-as-dynamic-tools.md),
  [ADR-0032](0032-bind-action-proposals-to-attention.md)

## Context

The connector gateway decides each call from the action class, the connection grant and the tenant policy
([ADR-0022](0022-govern-connectors-at-a-control-plane-gateway.md)). It does not consider what the model read before it
proposed the call. A connector result, a fetched page or an issue body can carry text that leads the model to a call
the task owner did not intend.

The enforcement boundary review ([#213](https://github.com/dac-plane/dac-plane/issues/213)) found sources the gateway
does not see. The pinned Codex can offer the model a hosted web search
([#215](https://github.com/dac-plane/dac-plane/issues/215)). Local command execution is allowed when no environment is
configured ([#216](https://github.com/dac-plane/dac-plane/issues/216)). Nothing in the reference deployment confines
the runtime host's egress ([#220](https://github.com/dac-plane/dac-plane/issues/220)).

Four limits shape what dac-plane can know:

- **The gateway does not see the sandbox.** It sees the results it returns to an attempt. It does not see what the
  agent reads inside the sandbox: files, command output, a cloned repository, or a page fetched from there.
- **The brief is input too.** dac-plane stores the brief, but it cannot establish who wrote its content. An owner can
  paste an issue or an email into an objective, and a surface can build briefs from third-party content.
- **Only dac-plane can vouch.** The runtime is the party the content influences. A connector, a surface or a submitter
  is not accountable for the tenant's policy. A label from any of them cannot make content trusted.
- **Approval fatigue.** If every source dac-plane cannot see forced an approval, nearly every effectful call would ask
  for one. People would approve without reading, and the policy would protect nothing.

So the model must meet five conditions:

- It is deterministic and established by dac-plane.
- It is explicit about what dac-plane cannot see.
- It can only keep or tighten a decision.
- It enforces only where a tenant chose to.
- It is narrow enough that an approval it raises is worth reading.

## Decision

**Provenance is what dac-plane records about the sources that reached an attempt.** dac-plane writes an attempt's
exposure itself, from content it delivered and from configuration it holds. No other party can remove an entry or mark
a source trusted. That covers the runtime, a connector adapter, and the principal or surface that submitted the task.
Another party can only add an entry, and an entry can only tighten a decision.

**Exposure has two levels, kept apart.**

- **Observed**: dac-plane delivered content to the attempt whose author it cannot establish as trusted. It is
  evidence dac-plane holds.
  - A connector result is recorded by the gateway, in the transaction that records the call's outcome, before the
    result is returned. Every connector result is observed exposure unless tenant policy names its connection and tool
    as a trusted source.
  - Web search is one of these. The Codex adapter turns off the model's hosted search
    ([#230](https://github.com/dac-plane/dac-plane/pull/230)), and search comes back as a gateway connector
    ([#234](https://github.com/dac-plane/dac-plane/issues/234)), so its results are observed exposure, never an
    unseen channel.
  - A brief whose submitter declares that it carries third-party content is observed exposure. The declaration can
    only add exposure; leaving it out establishes nothing.
  - So is recovery context carried from an earlier attempt that had observed exposure.
- **Unknown**: a channel into the attempt that dac-plane cannot see, so it cannot say what came through. It is the
  absence of evidence, recorded per channel, so that audit states what dac-plane could not see instead of implying it
  saw nothing.
  - The brief's authorship. A brief without the declaration is unknown, never trusted.
  - Sandbox reads. The gateway never sees them, in any configuration.
  - Each of these, unless dac-plane can show it closed: hosted model tools such as web search (#215), local command
    execution on the runtime host (#216), the runtime host's egress (#220), and the environment's network access.

No attempt is reported as trusted. Because the brief's authorship and sandbox reads are always unknown, every attempt
carries unknown exposure today, and the records say so. Exposure only grows within an attempt. A new attempt starts
with its own channels only, except that recovery context or results carried into it bring their exposure with them.
Sub-agents inside one attempt share its exposure.

**A channel is recorded as closed only by dac-plane's configuration together with the adapter.** The operator's
dac-plane configuration must state the channel closed, and the adapter serving the attempt must have negotiated the
matching capability:

- `sources.mediated` for a runtime whose hosted model tools are off and whose commands run in an environment;
- `network.none` for an environment without network access.

Neither alone is enough. When a qualification probes the channel, its result is recorded with it. A capability is
offered only when the evidence covers the environment's whole network surface. The E2B adapter creates sandboxes with
internet access off and outbound IPv4 (`0.0.0.0/0`) denied, and its live qualification
(`adapters/e2b/qualification_test.go`) fails unless an IPv4 HTTPS request from the sandbox is blocked. E2B rejects an
IPv6 deny rule, so IPv6 and other protocols are not shown closed, and E2B does not offer `network.none` until they are.
Closing a channel only removes that channel from the unknown list; it never removes the brief or sandbox reads.

The runtime host's egress has no capability yet. #220 confines it in the pilot stack, and `just check-pilot-egress`
probes that confinement, but until follow-up 3 gives it a capability it stays unknown. An operator who states it closed
is recorded as declared, not probed, and the declaration does not remove the channel from the unknown list.

**Exposure rules can only keep or tighten a decision.** The existing checks run first and unchanged: tenant isolation,
the connection owner, the grant, its tools and ceiling, the tenant policy and revocation. They produce `always`, `ask`
or `never`. Then an exposure rule may lower that result and can never raise it. A tenant sets two rules per action
class:

- `on_observed`: `monitor`, `ask` or `deny`.
- `on_unknown`: `monitor`, `ask` or `deny`, optionally limited to listed channels.

**Monitoring is separate from enforcement.** `monitor` changes no decision. It records in the call's audit the exposure
the decision read, and what `ask` or `deny` would have decided. `ask` turns an `always` into an approval. `deny`
refuses the call with a new denial reason, `exposed`. Only `ask` and `deny` enforce. Both rules default to `monitor`,
so adopting this decision changes no call until a tenant opts in, one action class at a time. The tenant policy guide
recommends `ask` on observed exposure for action classes that send data out of the tenant, such as sending mail or
posting to an external service.

**`on_observed` applies to every call; a read is exempt only from `on_unknown`, and needs two parties to agree.**
A read's input still leaves the tenant: a search query, a URL or a lookup key can carry what the attempt has seen. After
observed exposure that is the usual way data is taken out, so `on_observed` applies to every connector call of its
action class, reads included. `on_unknown` applies to every call except a read. A call counts as a read only when its
connector declares the tool `read_only` (the existing `read_only` field of a connector tool, which the GitHub adapter
already sets) and the tenant policy also lists the action class as a read. Either one alone
is not enough, and a tool that is not listed counts as effectful. The connector's flag is a hint shown to whoever edits
the policy; on its own it never exempts a call.

**Approval fatigue is limited by narrow, deterministic rules, not by trusting content.**

- Rules are per action class. A tenant can enforce on the few effectful actions that matter, such as sending mail,
  merging or creating issues, and monitor the rest.
- Observed exposure is a narrow signal backed by evidence. Enforcing on it asks for approval only after the attempt has
  read untrusted content through the gateway.
- Unknown exposure is nearly universal. For an action class, enforcing on it without a channel filter means asking on
  every call of that class, and the decision says so rather than hiding it. A channel filter limits enforcement to the
  channels a tenant considers dangerous, such as host egress.
- Monitoring first shows a tenant, from its own audit, how many approvals each rule would add before it enforces.
- An approval raised by an exposure rule lists its reasons: each observed source's connection, tool and operation,
  and each unknown channel, with no result content. The allow-once grant stays bound to the call's input digest.

**Trusted sources are tenant policy, and nothing else, and they come later.** The first version has none: every
connector result counts as observed until monitor data shows which sources cause the approvals. When they are added,
only the tenant policy can name a connection and tool whose
results do not count as observed exposure, for example an internal wiki written only by the tenant's staff. It is
edited by the principals allowed to edit tenant policy today. The policy records who named the source and when, under
its policy generation. A submitter, a connection owner acting as one, a connector and a runtime cannot. A trusted
source only stops that source from tightening a decision. It never loosens the decision below what the existing checks
produced.

**Tenant isolation and the existing rules are unchanged.** Exposure rows, rules and trusted sources belong to one
tenant, and a source in one tenant never reaches a decision in another. Exposure rules run after every existing check,
under the same locks and in the same transaction, and they add no path that issues a grant.

**Records and audit.** A new append-only `attempt_exposure` table holds one row per source. A row records:

- the tenant, the attempt and a sequence number;
- the level and its kind: a connector result, the brief, recovery context, or the channel;
- the connection and tool, or the configuration item;
- the operation, a digest of the result, and the time.

Each connector decision records the exposure sequence it read, the rule and its mode, the policy generation, and the
outcome both with and without the rule. Given those, the decision can be recomputed. Public events carry levels, kinds
and counts, never result content.

## Limits

- Exposure is an upper bound. It cannot tell whether content influenced a call. The model transforms text, so following
  bytes from a result into a later call's input is not deterministic and is not attempted.
- Unknown exposure is nearly universal, because dac-plane cannot see sandbox reads or who wrote a brief. This decision
  records that limit; it does not remove it.
- A submitter's declaration only adds exposure. A brief carrying hostile text without the declaration still counts as
  unknown exposure, never as trusted.
- The runtime host's egress stays unknown until follow-up 3 gives it a capability, even where #220's confinement is
  deployed. An operator's statement is recorded as declared, not probed.
- A read is exempt from `on_unknown`. A read made before any observed exposure can still carry data from the brief or
  a sandbox read out of the tenant, and only `on_observed` and the existing checks govern it.
- A tenant-named trusted source is trusted by the tenant's choice. dac-plane records the choice; it cannot check the
  content.
- A connector that misreports `read_only` matters only where the tenant has also listed the action class as a read.

## Alternatives considered

- **Treat every channel dac-plane cannot see as untrusted, and ask for every effectful call:** rejected as the default,
  kept as a choice. A tenant gets it by setting `on_unknown` to `ask` for the action classes it wants.
- **Let the submitter, a connector or the runtime vouch for content:** rejected. None of them is dac-plane. The runtime
  is the party being influenced, and the others are not accountable for the tenant's policy. A submitter's declaration
  can only add exposure.
- **Trust content the owner provides:** rejected. An owner can paste third-party text without knowing it carries
  instructions.
- **Exempt reads from every exposure rule:** rejected. A read's input leaves the tenant, so after observed exposure it
  can carry data out like any other call.
- **Exempt reads on the connector's `read_only` flag alone:** rejected. The connector does not decide the tenant's
  policy, and one misreported flag would open a write path.
- **Classify content with a model:** rejected by #214. A classifier is not deterministic, can be attacked with the text
  it judges, and its decision cannot be recomputed for audit.
- **Taint tracking from result bytes to call inputs:** rejected as the decision rule. A paraphrase defeats it, and an
  exact match would mostly flag harmless calls.
- **Clear exposure when a person approves a call:** rejected. An approval covers one call; the model keeps the content
  in its context for the rest of the attempt.

## Consequences

- The schema gains `attempt_exposure` and new fields on the connector decision records. Tenant policy gains the
  exposure rules, the read list and, later, trusted sources. Under
  [ADR-0011](0011-roll-compatible-binaries-before-schema-migrations.md), a binary ahead of its migration decides as today
  and records nothing. An attempt that started before recording began is recorded with unknown exposure on a
  `before_recording` channel, so results it received in that window never count as absent. A rule that matches unknown
  exposure matches it; a tenant enforcing `on_observed` only can see these attempts in monitor records.
- The adapter kit gains `sources.mediated` for runtimes and `network.none` for environments in a minor version. For an
  adapter on an earlier kit, those channels stay unknown.
- The Codex adapter can offer `sources.mediated` only after #215 and #216. The E2B adapter can offer `network.none`
  only once its evidence covers IPv6 and other protocols, not only the IPv4 HTTPS probe it has today.
- The Surface API's connector-call proposal gains the exposure reasons. Task submission gains an optional
  `external_content` flag, which can only add exposure. Both are additions, so the API stays v1.
- Both rules default to `monitor`, so adopting this decision changes no call.

## Follow-up issues, once accepted

In this order. The first stands on its own and gives the monitor data the later ones need. No rule can enforce until
exposure is carried with recovery context and approvals show their reasons.

1. Record exposure at the gateway and at attempt start, and carry it with recovery context into a restarted attempt:
   the `attempt_exposure` table, the decision fields, the `before_recording` channel, and monitor mode.
2. Add the exposure rules to tenant policy, with the channel filter on `on_unknown`, the read list and the `exposed`
   denial reason, and show the exposure reasons on the approvals they raise, through the Surface API and A2A. `ask`
   and `deny` ship together with the reasons.
3. Add the `sources.mediated` and `network.none` capabilities and the operator configuration for closed channels, and
   have Codex and E2B offer them once their evidence covers the channel. Decide there how the runtime host's egress,
   confined and probed by #220, is recorded closed.
4. Add the optional `external_content` flag to task submission.
5. Add tenant-named trusted sources, once monitor data shows which sources cause the approvals.
