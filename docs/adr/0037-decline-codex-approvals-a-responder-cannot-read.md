# ADR-0037: Decline Codex approvals a responder cannot read

- Status: Accepted
- Date: 2026-12-16
- Issues: [#217](https://github.com/dac-plane/dac-plane/issues/217), [#218](https://github.com/dac-plane/dac-plane/issues/218)
- Refines: [ADR-0032](0032-bind-action-proposals-to-attention.md)

## Context

[ADR-0032](0032-bind-action-proposals-to-attention.md) gave Codex command callbacks with extra permissions, a network
context, a policy amendment or a distinct callback kind a digest-only form. The responder sees an action class, a
`global` scope and a digest, and the Surface API still accepts `approve_once`. The adapter delivers it as `accept`.

In the pinned Codex app-server (0.165.0 at
[360319d8](https://github.com/openai/codex/blob/360319d8dee62d87e2d59fc0c21805d79519cfed/codex-rs/app-server/src/bespoke_event_handling.rs)),
`accept` is `ReviewDecision::Approved`. The command then runs with the additional permissions or network access its
callback asked for. A stdin callback writes to a running process, and a subcommand callback runs a command inside
another one. The responder was shown none of that.

A proposed execpolicy amendment is different. Codex applies it only for the `acceptWithExecpolicyAmendment` decision,
which the adapter never sends. On `accept` the command runs once, as an ordinary one does. Codex attaches an amendment
to most command prompts when the model honours prefix rules, so it is the common case, not an exception.

Every Codex file approval had the digest-only form too. Its digest covered the callback, which in 0.165.0 holds the
thread, turn, item, start time and reason, and no path. Under the adapter's `on-request` policy, Codex asks to approve a
patch only when it cannot keep the patch inside the writable roots. Those are the writes that most need their path
shown.

## Decision

The Codex adapter raises a runtime approval only with a typed proposal that shows everything an `accept` would do. It
declines any other approval callback as soon as it arrives, with `{"decision":"decline"}`, and raises no attention
request for it. Codex tells the model the action was declined, and the turn goes on.

A command callback gets a `process.exec` proposal when all of the following hold:

- it carries a command and a working directory;
- its `kind` is `command` or absent;
- it has no `approvalId`, `networkApprovalContext`, `additionalPermissions` or `proposedNetworkPolicyAmendments`.

A `proposedExecpolicyAmendment` does not stop a proposal, because the adapter never accepts the amendment. The evidence
digest still covers the whole callback, amendment included, so a reissued callback with a different amendment is
declined like any other changed callback.

A file-change callback gets an `fs.write` proposal when all of the following hold:

- the file-change item Codex started for the same item id writes exactly one absolute path;
- it adds, updates or deletes that path, without a move;
- the callback has no `grantRoot`.

Codex 0.165.0 sends the item, with each path and diff, before the callback, on the same ordered stream. The adapter
reads notifications and requests from two queues, so before it handles a request it first handles the notifications
already queued. The evidence digest covers the callback and the item's changes, so the action digest changes when any
path or diff changes. The adapter keeps an item's changes in memory from its start until it completes or its turn ends.

A grant root asks for writes anywhere under a directory for the rest of the session. The pinned Codex never sends one,
but an upgrade can, and it is declined until a decision covers it. A patch that writes more than one path, or moves a
file, is declined as well, because a proposal names one path.

Each decline leaves a `progress` observation that names the native method and reference, and a warning in the adapter
log. Neither carries the command or the callback.

No tenant setting turns approval of these callbacks back on. Showing them would need a proposal that names the
requested permissions, network target or every path exactly. That is a contract change, and it needs its own decision.

## Not decided here

[#217](https://github.com/dac-plane/dac-plane/issues/217) also suggests that the Surface API refuse `approve_once` on a
request that has no proposal. This decision leaves that open, because it would change rules other runtimes rely on:

- [ADR-0033](0033-confirm-runtime-approvals-over-a2a.md) lets a responder make any supported decision through the
  Surface API on a request without a readable proposal.
- The adapter guide tells an adapter to send the digest-only form when it cannot describe an effect.

A refusal for every runtime is not possible yet. Governed actions under
[ADR-0003](0003-provider-contract-semantics.md) raise digest-only approvals by design: the approval binds the exact
input digest and a scope, and the action is not a command or a path, so `wire.ActionProposal` cannot show it. Refusing
every approval without a proposal fails the governed action integration tests that
[ADR-0006](0006-sql-outbox-durability-decision.md) cites as evidence. The refusal needs a proposal form that can show
a governed action first. That is tracked in [#227](https://github.com/dac-plane/dac-plane/issues/227). Until then, the
Surface API and the A2A gateway accept the decisions they accept today. A digest-only request from another runtime can
still be approved through the Surface API. A Codex request never has that form, because the adapter declines it
instead.

## Consequences

The change is inside the Codex adapter. The wire contract, the schemas and the stored records stay the same.

On Codex, these can no longer be approved, and the model is told they were declined:

- a command that needs extra permissions, network access, terminal input or a subcommand approval;
- a patch outside the writable roots that writes more than one path, or that moves a file;
- a patch callback that asks for a writable root.

Approving any of these again needs a proposal that can show it: the requested permissions or network target, more than
one path, a move's source and destination, or a root. Each is a change to the proposal contract in `wire`, the JSON
Schema, the stored proposal and the Surface API. It needs its own decision.

An item's changes are held in memory only. After an adapter restart, a reissued file approval is declined unless
Codex starts its item again first.

A request that an earlier adapter binary raised for such a callback can no longer be approved after the upgrade. Codex
reissues the callback when the adapter restarts. The new binary declines it, and the stored request still names the
earlier session, so a decision on it is refused.
