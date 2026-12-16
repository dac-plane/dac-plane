# ADR-0036: Decide connector calls on what the attempt has been exposed to

- Status: Proposed
- Date: 2026-12-16
- Issue: [#214](https://github.com/dac-plane/dac-plane/issues/214)
- Builds on: [ADR-0022](0022-govern-connectors-at-a-control-plane-gateway.md),
  [ADR-0024](0024-relay-connector-tools-to-codex-as-dynamic-tools.md),
  [ADR-0032](0032-bind-action-proposals-to-attention.md)

## Context

The connector gateway decides each call from the action class, the connection grant and the tenant policy
([ADR-0022](0022-govern-connectors-at-a-control-plane-gateway.md)). It does not consider what the model read before it
proposed the call. A connector result, a fetched page or an issue body can carry text that leads the model to a call
the task owner did not intend. A label the runtime puts on a call would not help, because the runtime is the party
that text influences.

The enforcement boundary review ([#213](https://github.com/dac-plane/dac-plane/issues/213)) found sources the gateway
does not see. The pinned Codex can offer the model a hosted web search
([#215](https://github.com/dac-plane/dac-plane/issues/215)). Local command execution is allowed when no environment is
configured ([#216](https://github.com/dac-plane/dac-plane/issues/216)). Nothing in the reference deployment confines
the runtime host's egress ([#220](https://github.com/dac-plane/dac-plane/issues/220)).

Three limits shape what the gateway can know:

- It sees the results it returns to an attempt. It does not see what the agent reads inside the sandbox: files,
  command output, a cloned repository, or a page fetched from there.
- The brief is input too. An owner can paste an issue or an email into an objective, and a surface can build briefs
  from third-party content without saying so.
- If every source the gateway cannot see makes an attempt untrusted, nearly every attempt is untrusted. Every
  effectful call would then ask for approval, people would approve without reading, and the policy would protect
  nothing.

So the model has to be deterministic, anchored in what dac-plane itself records, honest about what it cannot see, and
narrow enough that an approval it raises is worth reading.

## Decision

**Provenance is exposure, recorded by dac-plane per attempt.** An attempt's exposure is the set of untrusted sources
whose content dac-plane knows reached the attempt. dac-plane records it from its own observations and from
configuration it can verify. Nothing the runtime says during a turn adds to it or removes from it. Exposure says
"could have been influenced"; it never claims "was influenced". It only grows within an attempt.

**Three kinds of source count, each with its own trust anchor.**

| Source | Recorded when | Trust anchor |
|---|---|---|
| A connector result that can carry third-party content | The gateway returns the result, in the transaction that records the call's outcome | The gateway's own call record |
| An unmediated source: a channel into the runtime that dac-plane does not see | The attempt starts, from the runtime's and the environment's declared configuration | Capabilities negotiated by the adapter binary at connection time, and the deployment |
| A brief or workspace that the submitter declares carries third-party content | The task is submitted | The authenticated principal that submitted it |

The gateway commits a result's exposure before it returns the result. A call the model makes after reading the result
is therefore decided against it, whatever the timing.

**A connector declares which tools return third-party content.** The connector catalogue already carries `read_only`
per tool. It gains `external_content`: the tool's results can carry text written by someone other than the
connection's owner. An issue body, a comment, an email and a web page qualify. The owner's own repository list does
not. A tool that omits the flag counts as external. The connection's owner can mark a tool or a connection as
`owner_content`, for example an internal wiki that only their team writes, and that choice is recorded with who made
it. The trust anchor is the connector adapter, which the operator deploys and which holds the connection's
credential. It is not the runtime.

**What "mediated" covers.** An attempt has no unmediated source only when dac-plane can see, from configuration it
checks, that every channel into the runtime passes through the gateway or the owner. All of the following must hold:

- The runtime adapter negotiated `sources.mediated`. The Codex adapter offers it only when hosted model tools such as
  web search are turned off (#215) and commands run in an environment, not on the adapter host (#216).
- The environment provider negotiated `network.none`: the sandbox cannot fetch content. E2B's sandbox without internet
  access ([ADR-0016](0016-run-agent-commands-inside-the-environment.md)) qualifies.
- The deployment declares the runtime host's egress confined to the model provider and dac-plane (#220). Until
  qualification can probe this, it is an operator declaration in configuration, and the audit says so.

Any missing condition records an unmediated source of that kind when the attempt starts. A runtime the gateway cannot
vouch for is treated as exposed from its first call. The policy below decides what that costs. This is the honest
answer to "the gateway does not see the sandbox": it does not try to. A sandbox that cannot fetch content can only
hold what the owner or a mediated tool put there.

**The brief and the workspace are the owner's.** dac-plane treats the content an authenticated principal submits, and
the environment it chooses, as that principal's instructions. The owner answers for them, as they answer for the task.
A surface or orchestrator that builds a brief or a workspace from third-party content sets `external_content` on the
submission. A task created through the A2A surface from another agent's message sets it by default. dac-plane cannot
detect pasted content, and it does not classify text with a model. The declaration is the anchor, and its absence is
recorded as the submitter's attestation.

**Tenant rules can only lower a decision, and only for effectful calls.** A tenant policy rule `on_exposure` applies
per action class, with one of three values:

- `record`: decide as today and record the exposure in the call's audit. This is the default.
- `ask`: an `always` decision becomes `ask`.
- `never`: the call is refused with a new denial reason, `exposed`.

The rule applies after the grant and the tenant ceiling, under the same locks, and only to tools whose `read_only` is
false. A read never escalates. A rule can narrow itself to exposure from a given connection, from connector results
only, or from unmediated sources only. It can never raise a `never` or an `ask`.

`record` as the default means turning this on changes no behaviour. A tenant first sees, in audit, how often its
attempts are exposed and by what, then moves the action classes that matter to `ask` or `never`. That is the main
defence against approval fatigue: the escalation lands only where a tenant chose to put it, on writes, after
measuring.

**An approval says why it was raised.** When exposure turns a call into `ask`, the attention request's connector-call
proposal also lists the exposure: each source's kind, connection and tool, and the operation that returned it, with no
result bytes. The responder sees that the call to `create_issue` follows a `get_issue` on a public repository, rather
than an unexplained prompt. The allow-once grant stays bound to the call's input digest, as before.

**Records and audit.** A new append-only `attempt_exposure` table holds one row per source: tenant, attempt, sequence,
kind, connection and tool or configuration item, the operation, a digest of the result, and the time. Each connector
decision records the exposure sequence it read, the `on_exposure` rule, and the policy generation. Given those, the
decision can be recomputed exactly. Public events carry the kinds and counts, never result content.

**Exposure carries to the next attempt only through what is carried.** A new attempt starts unexposed, except that a
harness migration or rework that hands it the earlier attempt's recovery context or results also hands it that
attempt's exposure. Sub-agents inside one attempt share the attempt's exposure.

## Limits

- Exposure is an upper bound. It cannot tell whether the content influenced the call, and the model transforms text,
  so following bytes from a result into a later call's input is not deterministic and is not attempted.
- Owner content is trusted by attestation. An owner who pastes hostile text into a brief without the flag gets no
  protection from this policy.
- The sandbox is covered only by configuration. An environment that can reach the network makes every attempt
  exposed, and this ADR does not change that.
- The runtime host's egress is an operator declaration until a deployment can enforce and probe it (#220).
- A connector adapter that misreports `external_content` or `read_only` defeats the policy for its tools. Connector
  adapters are trusted components, as they already hold credentials.

## Alternatives considered

- **Every source the gateway cannot see makes the attempt untrusted, and an untrusted attempt asks for every call:**
  rejected. On the reference stack almost every attempt would qualify, and approvals nobody reads protect nothing.
- **Classify content with a model:** rejected by #214. A classifier is not deterministic, it can be attacked with the
  same text it judges, and its decision cannot be recomputed for audit.
- **Let the runtime label its own inputs:** rejected. The runtime is the party being influenced. A capability the
  adapter binary negotiates at connection time is different, because no turn's content can change it.
- **Taint tracking from result bytes to call inputs:** rejected as the decision rule. A paraphrase defeats it, and an
  exact match would mostly flag harmless calls. It could still be recorded as evidence later.
- **Escalate reads as well as writes:** rejected. A read after exposure leaks only to the model, and the next effectful
  call is still decided. Escalating reads would double the prompts for little.
- **Clear exposure when a person approves a call:** rejected. An approval covers one call. The model's context keeps
  the content for the rest of the attempt.

## Consequences

- The connector catalogue gains `external_content`. The schema gains `attempt_exposure` and new fields on the
  connector decision records. The tenant policy gains `on_exposure`. Under
  [ADR-0011](0011-roll-compatible-binaries-before-schema-migrations.md), a binary ahead of its migration decides as today
  and records nothing.
- The adapter kit gains `sources.mediated` for runtimes and `network.none` for environments in a minor version. An
  adapter on an earlier kit is treated as unmediated.
- The Codex adapter's offer of `sources.mediated` depends on #215 and #216, so those land first.
- The Surface API's connector-call proposal gains the exposure list, and task submission gains `external_content`.
  Both are additions, so the API stays v1.

## Follow-up issues, once accepted

1. Record exposure at the gateway, and add the `attempt_exposure` table and the decision fields.
2. Add `external_content` to the connector catalogue and set it for the GitHub connector's tools.
3. Add the `sources.mediated` and `network.none` capabilities, and have Codex and E2B offer them.
4. Add the `on_exposure` tenant rule, with `record` as the default and the `exposed` denial reason.
5. Show exposure on connector approvals, through the Surface API and A2A.
6. Add `external_content` to task submission, defaulting to true for tasks created through A2A.
