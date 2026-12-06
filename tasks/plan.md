# Verify connector revocation during an active call

Tracker: [#137](https://github.com/dac-plane/dac-plane/issues/137).

1. Verify the merged connector implementation against ADR-0022 through ADR-0024
   and rerun Surface API, adapter and live runtime qualification.
2. Revoke a grant through the Surface API while a connector call is paused on
   either side of its external effect. Verify the worker sends a cancel frame,
   records the adapter's evidence and dispatches the original call only once.
3. Run the live GitHub adapter qualification when a dedicated consented fixture
   is available. Track its result separately from the simulator and live Codex
   runs.
