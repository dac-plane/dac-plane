# ADR-0033: Confirm runtime approvals over A2A

- Status: Accepted
- Date: 2026-12-01
- Issue: [#192](https://github.com/dac-plane/dac-plane/issues/192)

## Context

An A2A client needs to see the exact action and its scope before deciding an
approval from a runtime. [ADR-0032](0032-bind-action-proposals-to-attention.md)
defines a responder-only read with the proposed effect, action digest, scope
and attention version. The A2A gateway already relays connector approvals and
submits all decisions to the Surface API.

## Decision

Read the runtime proposal with the caller's bearer using
`GET /attention/{attention}/action-proposal`. In the A2A status message's
data part, put the exact command and working directory, or exact file path,
in `proposal`. Put the digest in `actionDigest` and the authority scope in
`scope`. The evidence digest and raw provider input stay out of A2A.

For `approve_once` and `deny`, require the client to echo `actionDigest`,
`scope` and `attentionVersion`. Read the current responder-visible proposal
again and compare its digest, scope class and target, and version. The digest
commits to the effect. The scope is a separate field on the attention record.
On a match, send just the decision kind with the confirmed version in
`If-Match`. The Surface API owns the final responder, version, expiry and
policy checks and derives any one-time grant from the stored request.

Once a decision is recorded, verify an earlier version's confirmation
against the attention's immutable digest and scope. The Surface API can
then replay the same principal's recorded command with the original
message ID, decision kind, and request version. A fresh command cannot
decide a closed request.

Connector approvals keep the existing `inputDigest` confirmation. When a
runtime has no readable scoped proposal, a responder can deny through A2A
and can use the Surface API to make any other supported decision. A tenant
reader has no right to the proposal or to decide the request.
