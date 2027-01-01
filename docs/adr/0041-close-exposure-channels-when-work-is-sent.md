# ADR-0041: Close exposure channels when work is sent

- Status: Accepted
- Date: 2027-01-01
- Issue: [#242](https://github.com/dac-plane/dac-plane/issues/242)
- Builds on: [ADR-0036](0036-decide-connector-calls-on-attempt-exposure.md)

## Context

ADR-0036 records a channel as closed only when the operator's configuration and the serving adapter's negotiated
capability both say so. It leaves open when that is established, what happens when the adapter changes during an
attempt, where a probe's result comes from, and how the runtime host's egress is recorded.

An attempt is recorded before dac-plane knows which connection will serve it. Exposure rows are never changed, and a
capability belongs to one connection, not to a provider.

## Decision

**A new attempt records every channel as unknown, and a channel closes when the work is sent.** The transaction that
commits the send of `provision` or the first `start_turn` appends a `closed` entry for each channel the operator named
and the connected adapter's capability covers. The work then goes only to a connection that negotiated the capability.
Nothing has reached the attempt through the channel before that send. `sources.mediated` covers `hosted_model_tools`
and `local_execution`; `network.none` covers `environment_network`. The latest entry for a channel is the one that
counts.

**A later connection without the capability reopens the channel.** Before such a connection is ready, dac-plane appends
an unknown entry to each of its provider's live attempts that had the channel closed. A reopened channel stays unknown
for the rest of the attempt.

**The operator names closed channels in `DAC_CLOSED_CHANNELS`, and says whether a probe passed.** Each entry is a
channel name, recorded as `declared`, or `channel=probed`, recorded as `probed`. dac-plane does not run the probe: the
qualifications are run against a deployment by its operator. The brief and sandbox reads are refused.

**The runtime host's egress stays unknown.** An operator can name `host_egress`, and the statement is recorded on the
attempt with its evidence, but the channel stays on the unknown list. No adapter capability covers it: an adapter cannot
show that the host it runs on is confined, and `just check-pilot-egress` probes the released pilot stack, not the
operator's host.

**Codex offers `sources.mediated` only when commands run in an environment.** Hosted web search is off on every thread,
and `just qualify-codex-web-search` fails if the pinned app-server offers the model any hosted tool. **E2B does not
offer `network.none`.** Its live qualification still covers IPv4 HTTPS only.

## Limits

- A channel is closed on the word of the adapter and the operator. dac-plane cannot observe it.
- While connections with and without the capability serve one provider at the same time, work is sent to one that has
  it. If that one then goes away and the other was already connected, the channel is not reopened. Run one adapter
  version for each provider.

## Alternatives considered

- **Decide when the attempt is created:** rejected. The adapter may be connected to another replica, or not yet
  connected, and another connection may serve the attempt.
- **Add a capability for the host's egress:** rejected. The adapter would vouch for a boundary outside itself.
- **Let the adapter report the probe's result:** rejected. The probe runs outside the adapter, and the runtime is the
  party the content influences.

## Consequences

- Migration 28 adds the `closed` level and the evidence to `attempt_exposure`. Before it, channels stay unknown
  (ADR-0011).
- An adapter on an earlier kit offers neither capability, so its channels stay unknown.
- With nothing configured, nothing changes.
