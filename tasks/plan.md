# Open the exec-server connection again when it fails

Tracker: [#248](https://github.com/dac-plane/dac-plane/issues/248). [#263](https://github.com/dac-plane/dac-plane/pull/263)
fixed the qualification; this fixes the product, whose Codex adapter is exposed to the same gap.

1. Measure in a disposable kind cluster how long kube-proxy takes to route the exec Service after the environment is
   recorded as running, and how soon the adapter's first connection follows.
2. Hold the Service in each state before it is routed, across a real attempt's first connection. Verify what the
   attempt, a bare dial and Codex 0.165.0 do.
3. In the exec-server client, open a new TCP connection when one is refused or hangs, for a bounded time. Verify with
   tests that fail without it, and repeat step 2.

Out of scope: a start that fails before the adapter journals it, which leaves the attempt reconciling.
