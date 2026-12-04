# Negotiate question text on adapter connections

Tracker: [#170](https://github.com/dac-plane/dac-plane/issues/170).

1. Add the optional `attention.question` capability to the control plane and
   the adapters that send question text. Verify that selection belongs to the
   connection, including after it reconnects.
2. Gate Codex questions on `start_turn` negotiation and decline unsupported
   native requests with empty answers. Use the existing stream recovery signal
   if a connection without the capability encounters buffered question text.
   Verify no question is journaled on a legacy start and no text crosses a
   legacy connection during replay.
3. Record the rollout contract and run the Codex, kit, simulator conformance,
   adapter transport and guide checks before opening the PR.
