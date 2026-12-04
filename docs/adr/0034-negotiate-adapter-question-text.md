# ADR-0034: Negotiate adapter question text per connection

- Status: Accepted
- Date: 2026-12-04
- Issue: [#170](https://github.com/dac-plane/dac-plane/issues/170)
- Refines: [ADR-0026](0026-keep-question-and-answer-text-as-product-records.md), [ADR-0027](0027-attach-answer-text-at-send-time-and-enable-codex-questions.md)

## Context

Older binaries strictly decode `attention.requested` without the `question`
member. A runtime can otherwise wait indefinitely on a question that the
control plane rejected. A rolling deployment can also replace a connection
while the adapter has question text buffered for replay.

## Decision

A runtime adapter offers the optional `attention.question` capability. Each
connection may carry question text only after the control plane selects it.
Codex enables native user input when its `start_turn` arrived on such a
connection. If Codex asks on a turn without that support, the adapter replies
with empty answers and creates no attention request.

On a replacement connection without the capability, the adapter kit reports
`cursor_too_old` if a stream would replay buffered question text. This invokes
the existing stream recovery path without changing a journal entry's identity
or claiming that the receiver consumed it. A connection that selects the
capability can still replay the original entry. Digest-only attention entries
can travel on any connection.

## Consequences

Upgrade the control plane before relying on native questions in new turns.
The capability covers wire compatibility. The schema gate from ADR-0026
still determines when dac-plane can persist and serve the text.
