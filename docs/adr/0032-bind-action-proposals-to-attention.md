# ADR-0032: Bind action proposals to attention requests

- Status: Accepted
- Date: 2026-12-01
- Issue: [#161](https://github.com/dac-plane/dac-plane/issues/161)

## Context

A runtime can raise an action approval with an action class, scope and digest.
The surface needs the exact command or target path to show the responder what
the approval covers. Connector approvals already keep their arguments in a
dedicated call record. Runtime-native approvals are raised before a decision
can create a grant or a provider operation to deliver it. The Codex adapter
receives the proposed command in the native callback and previously kept only
its hash and the callback identifiers.

## Decision

Record creation in the lifecycle log at attention version 1 in the transaction
that inserts the request. Record it before moving the attempt into
`waiting_input`. Both the tenant and task streams carry this event.

When a runtime can describe the exact effect, send a typed proposal in a
`tool.effect` observation following `attention.requested` in the same frame.
Use `command` and `cwd` for `process.exec`, or the exact `path` for `fs.write`.
The command can contain up to 8,192 Unicode characters, and each path up to
4,096. Each proposal carries an `evidence_digest` over its underlying provider
input. Keep separate environment values, file contents, runtime explanations
and raw provider input outside the proposal and its durable record.

The attention's `action_digest` is SHA-256 over the compact UTF-8 proposal JSON.
Write fields in the order `action`, `command`, `cwd`, `path`, `evidence_digest`
and omit fields for the other action. Use Go's `json.Marshal` string escaping,
including for `<`, `>`, `&`, U+2028 and U+2029. A client can also hash the
exact bytes of the returned `proposal` member. Literal arguments in a command
are part of its exact text.

Ingestion resolves the native reference within the authenticated provider and
verifies the attempt, action class and digest. PostgreSQL stores the verified
proposal in an immutable row keyed by tenant and attention ID. The decision
still uses the attention ETag. The Surface API rechecks the digest against the
pending, unexpired request and returns the proposal and version only to a
named responder. Public events carry lifecycle metadata.

The pinned [Codex command callback](https://github.com/openai/codex/blob/360319d8dee62d87e2d59fc0c21805d79519cfed/codex-rs/app-server/src/bespoke_event_handling.rs#L723)
supplies the command and working directory for ordinary execution approvals.
The adapter binds them to a hash of the callback parameters and rejects a
reissued callback if those parameters change. Codex file approvals have an
optional grant root, which can cover more than one path. Those approvals and
command callbacks with extra permissions, policy amendments or a distinct
callback kind keep the digest-only form.

## Compatibility

Older binaries accept the existing `attention.requested` payload and
acknowledge `tool.effect` as progress. A new binary serving a schema before
migration 00024 also acknowledges the optional proposal as progress and
continues to accept and decide the request. Existing requests and proposals
acknowledged during that rollout have no backfill. A downgrade from 00024
is refused once the database contains a proposal.
