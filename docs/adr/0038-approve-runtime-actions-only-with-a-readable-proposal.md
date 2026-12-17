# ADR-0038: Approve runtime actions only with a readable proposal

- Status: Accepted
- Date: 2026-12-17
- Issues: [#217](https://github.com/dac-plane/dac-plane/issues/217), [#227](https://github.com/dac-plane/dac-plane/issues/227)
- Refines: [ADR-0032](0032-bind-action-proposals-to-attention.md), [ADR-0033](0033-confirm-runtime-approvals-over-a2a.md),
  [ADR-0037](0037-decline-codex-approvals-a-responder-cannot-read.md)

## Context

[ADR-0033](0033-confirm-runtime-approvals-over-a2a.md) lets an A2A responder only deny a runtime approval that has no
readable proposal, but lets the Surface API make any supported decision on it. So a Surface API responder can approve
an action they cannot read, and the approval issues a grant for it.

[ADR-0037](0037-decline-codex-approvals-a-responder-cannot-read.md) makes the Codex adapter decline what it cannot
describe, so no Codex request lacks a proposal. Governed actions under
[ADR-0003](0003-provider-contract-semantics.md) still raise digest-only approvals: the approval binds the exact input
digest and a scope, and the pre-action hook later checks the input against that digest. A governed action is not a
command or a path, so the proposal shapes of [ADR-0032](0032-bind-action-proposals-to-attention.md) cannot show it.
Refusing every approval without a proposal therefore first needs a proposal that can show a governed action. ADR-0037
left this open under "Not decided here"; this decision closes it.

## Decision

**A proposal can show any action's exact input.** `wire.ActionProposal` gains `input`, the action's exact input bytes as
JSON text, for any action other than `process.exec` and `fs.write`. Those two keep their display fields and cannot carry
`input`. For an input proposal, `evidence_digest` is the SHA-256 of the input bytes, and so is the proposal's digest,
which the attention request's `action_digest` must equal. The approval therefore binds the bytes the responder read,
and the grant's input digest is unchanged for governed actions. Input is at most 32768 bytes and must be valid JSON.

**The Surface API refuses an approval without a matching proposal.** `approve_once` and `approve_standing` on a runtime
action approval are refused with `decision_not_allowed` unless a stored proposal's digest equals the request's
`action_digest`. `deny` is always available. Connector approvals keep their own proposal and are unchanged. This holds
for every runtime, so the Surface API and the A2A gateway now agree.

**A rollout keeps deciding as before.** While the schema predates the proposal table
([ADR-0011](0011-roll-compatible-binaries-before-schema-migrations.md)), no request can have a proposal, and approvals
are decided as before.

## Consequences

- The adapter kit's `ActionProposal` gains `input` in a minor version. An adapter on an earlier kit still sends the
  shapes it sends today.
- An adapter that raises an approval must send a proposal for it, or the responder can only deny it. The adapter guide
  says to decline what cannot be shown instead of raising a digest-only request.
- A request raised before the upgrade without a proposal can only be denied after it.
- The Surface API and A2A show `input` for input proposals. The OpenAPI document references the changed schema.
- JSON Schema cannot recompute a digest or parse JSON text, so the Go validation refuses an input that is not JSON or
  does not match `evidence_digest`; the schema checks the shape and bounds.
