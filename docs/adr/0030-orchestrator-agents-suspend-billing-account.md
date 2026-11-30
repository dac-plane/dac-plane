# ADR-0030: Let an orchestrator suspend its agents, name who pays and answer in text

- Status: Proposed
- Date: 2026-11-30
- Issue: [#191](https://github.com/dac-plane/dac-plane/issues/191)

## Context

An external orchestrator provisions one agent per person and kind, then delegates work to it over A2A
([ADR-0029](0029-a2a-surface.md)). The reference orchestrator's provisioning interface requires four
things of a platform: each call touches only the owner's agent, the account its spending is charged to
is recorded when the agent is written, an agent can be suspended and later resumed, and the agent is
routable over A2A. Its A2A client continues a task that waits for input by sending text with the task
identifier. It signs in to a platform as itself, with one credential, and separates people by the key
it derives from their user identifier.

dac-plane records an agent's creator, has `active` and `retired` agent states, records no account and
accepts a reply to a question only as a structured action.

## Decision

**One orchestrator principal owns the agents it provisions.** The orchestrator uses one scoped service
principal in a tenant dedicated to it (`DAC_SURFACE_PROVISIONER_PRINCIPALS`). It keeps people apart:
it chooses the agent for each person and reads only that agent's tasks. dac-plane authorises the
principal and does not know which person a command came from.

**An agent can be suspended and resumed.** Its states are `active`, `suspended` and `retired`. The
principal that created the agent suspends and resumes it, with `If-Match` and `Idempotency-Key`. A
suspended agent:

- accepts no new task and no new connection grant;
- keeps its name, so no other agent can take it before it resumes;
- can be revised, resumed or retired;
- keeps serving its A2A card, and its tasks stay readable.

Suspension is not a stop. Work already submitted continues: its turns are sent, its questions are
answered, its results are reviewed and rework runs. Cancel a task to stop it. Retirement stays final.

**An agent can name a billing account.** Creation accepts an optional `billing_account` of 1 to 128
characters from `A-Z`, `a-z`, `0-9` and `._:/-`. It is fixed at creation and dac-plane stores it
unchanged without interpreting it. It is meaningful only to the deployment that supplied it, together
with whatever issuer or billing system that deployment uses. Because it can identify a person, only the
agent's creator reads it. It is not part of a revision, an audit entry, an event or a log line, and no
adapter receives it. Recording it enforces no limit and meters nothing; budgets stay as they are.

**A single open question can be answered in text.** The A2A surface accepts one text part with a
`taskId` as the answer when the task has exactly one open question and that question has exactly one
prompt. The Surface API validates the answer against the prompt as it does a structured one. Approvals
and result reviews keep their structured actions, so ordinary text never grants permission or accepts a
result. The idempotency key comes from the task and message identifiers, so a retried message cannot
answer a later question. A retry after the answer was recorded returns the task unchanged.

**Result review by an orchestrator is not decided here.** With one principal, the orchestrator is the
task owner. Who accepts a result on a person's behalf needs its own decision.

## Alternatives considered

- **A dac-plane principal for each person:** rejected for now. The orchestrator has no per-person
  credential to present, and dac-plane would need a mapping and a provisioning path for each.
- **OAuth 2.0 Token Exchange (RFC 8693), with the person as subject and the orchestrator as actor:**
  the better end state, because it attributes each command to a person and narrows what a stolen
  credential reaches. It needs an issuer that exchanges tokens and an orchestrator that asks for them,
  and neither exists. Revisit it together with agent identity.
- **Suspension kept only in the orchestrator's routing:** rejected. Another client of the tenant could
  still delegate to the agent, and the state would be invisible in dac-plane.
- **Suspension that cancels running work:** rejected. The orchestrator suspends an idle agent to save
  resources; losing accepted work would be a surprise. Cancellation already exists.
- **The account in the agent's profile:** rejected. Revisions are readable by every principal of the
  tenant, and a profile change must not silently change who pays.
- **Accept any text as a reply:** rejected. With several prompts or questions the target would be a
  guess, and an approval or review must not follow from free text.

## Consequences

- Compromise of the orchestrator's credential reaches every agent and task of its tenant, and dac-plane's
  audit names the orchestrator, not the person. A deployment accepts that, or waits for delegation.
- A new schema version adds the suspended state and the account column. Under
  [ADR-0011](0011-roll-compatible-binaries-before-schema-migrations.md) a new binary serving the earlier
  schema refuses suspension, resumption and a billing account as unavailable. The downgrade is refused
  while a suspended agent or a recorded account exists.
- A client that assumes two agent states must handle `suspended`.
- A billing account stays as long as its agent record. Erasing it is not provided.
- A text answer cannot say which question it was written for. If the question changed before the first
  delivery, the text answers the one that is open.
