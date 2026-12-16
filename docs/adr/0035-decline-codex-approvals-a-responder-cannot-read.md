# ADR-0035: Decline Codex approvals a responder cannot read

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

Each decline leaves a `progress` observation that names the native method and reference, and a warning in the adapter
log. Neither carries the command or the callback.

No tenant setting turns approval of these callbacks back on. Showing them would need a proposal that names the
requested permissions or network target exactly. That is a contract change, and it needs its own decision.

## Consequences

On Codex, a command that needs extra permissions, network access, terminal input or a subcommand approval cannot be
approved. The model is told it was declined and can try another way.

The change is inside the Codex adapter. The wire contract, the schemas and the stored records stay the same. The Surface
API and the A2A gateway still accept the decisions they accept today. A digest-only request from another runtime can
still be approved through the Surface API.

A request that an earlier adapter binary raised for such a callback can no longer be approved after the upgrade. Codex
reissues the callback when the adapter restarts. The new binary declines it, and the stored request still names the
earlier session, so a decision on it is refused.
