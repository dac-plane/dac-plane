# Add exposure rules to tenant policy

Tracker: [#241](https://github.com/dac-plane/dac-plane/issues/241), follow-up 2 of
[ADR-0036](../docs/adr/0036-decide-connector-calls-on-attempt-exposure.md).

1. Policy: `on_observed` and `on_unknown` per action class, the channel filter and the read list, as a pure decision
   in `internal/identity` that can only keep or lower a permission. Verify with a table over every permission, mode and
   exposure, and the policy schema agreement test.
2. Storage: migration 27 adds the rules to `policy`, the evaluated rules to each connector decision and the `exposed`
   reason. A binary on an earlier schema decides as before (ADR-0011). Verify up, down and the refused downgrade.
3. Gateway: apply the rules after every existing check, under the same locks and in the same transaction. A call is a
   read only when the connector says `read_only` and the policy lists it; a failed lookup counts as not a read. A rule
   that starts to refuse a call waiting for approval cancels the approval.
4. Show the reasons on the approvals the rules raise, through the Surface API and A2A, without result content.
5. `provision set-policy -exposure`, the user guide and the v0.9.0 release note.

Out of scope: trusted sources (#244) and closed channels (#242).
