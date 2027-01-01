# Let adapters declare closed exposure channels

Tracker: [#242](https://github.com/dac-plane/dac-plane/issues/242), follow-up 3 of
[ADR-0036](../docs/adr/0036-decide-connector-calls-on-attempt-exposure.md). Decisions:
[ADR-0041](../docs/adr/0041-close-exposure-channels-when-work-is-sent.md).

1. Contract: `sources.mediated` and `network.none` in `internal/contracts` and `adapterkit/wire`, offered by dac-plane.
2. Configuration: `DAC_CLOSED_CHANNELS`. Verify that the brief, sandbox reads and unknown names are refused.
3. Storage: migration 28 adds the `closed` level and the evidence. Verify up, down, the refused downgrade and that the
   database refuses to close any other channel.
4. Worker: close a channel in the transaction that commits the send, and send only to a connection that negotiated the
   capability, for a first start and for a migration restart. Verify configuration alone, capability alone and both.
5. Adapter endpoint: a connection without the capability reopens its provider's closed channels before it is ready.
6. Codex offers `sources.mediated` when commands run in an environment; its qualification fails on any hosted tool.
   E2B offers nothing new: its evidence covers IPv4 only.
7. User guide, configuration reference and the v0.9.0 release note.

Out of scope: trusted sources (#244) and a declaration on the brief (#243).
