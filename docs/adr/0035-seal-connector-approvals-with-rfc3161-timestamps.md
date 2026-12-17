# ADR-0035: Seal connector approvals with RFC 3161 timestamps

- Status: Accepted
- Date: 2026-12-16
- Issue: [#209](https://github.com/dac-plane/dac-plane/issues/209)
- Refines: [ADR-0022](0022-govern-connectors-at-a-control-plane-gateway.md)

## Context

A customer who reads a connector's effect, such as a GitHub comment, can't
tell from dac-plane's records alone whether the approval existed before the
call. The grant, the call and the result carry times that dac-plane wrote
itself. An RFC 3161 token from a time-stamping authority (TSA) gives a time
that dac-plane can't move: the approval existed no later than the token's
`genTime`.

Four facts in the current code shape the design. `decide` issues the
allow-once or standing grant for an approval in the decision's transaction
(`internal/application/attention.go`), and the grant expires with the
approval request, at most ten minutes after the call asked for approval.
`callConnector` also issues a standing grant on its own, with no decision,
when the connection grant's permission is `always`
(`internal/application/connector_call.go`). `callConnector` retires a one-time
grant when it authorizes the call, so the stored grant row stops matching
the bytes that were sealed (`internal/application/connector_call.go`). The
connector path records a `ConnectorResult` and emits no `EnforcementReceipt`;
only governed actions do (`internal/worker/governed.go`). Connectors are
external adapters and never see grants.

## Decision

Sealing is off unless a tenant turns it on. The setting is `off`,
`best_effort` or `required`. The TSA URLs and the trust anchors are
configuration. No contract or schema names a TSA or any public log.

**What is sealed.** Two records, each as the exact bytes that
`contracts.CanonicalJSON` produces:

1. **A, the grant as issued.** The `AuthorityGrant` from `decide`, before any
   `retired_at` or `revoked_at` is set. Only a grant that names a decision is
   sealed. A grant that `callConnector` issues under an `always` permission
   records no approval, so there is nothing to seal and no lower bound to
   prove; the seal check skips it in every mode, and the customer sees that
   the call ran on standing permission.
2. **C, the `ConnectorResult`.** No new receipt type. The result's
   `operation_id` links it to the `ConnectorExecution` and to the one-time
   grant, which carry the same operation.

**Where they are kept.** A new table, `authority_seals`, keyed by tenant and
record, holds the sealed bytes, the token, the token's `genTime` and the
state (`pending`, `sealed` or `unsealed`). The grant table is not changed. A
row is inserted as `pending` and moves once, to `sealed` or `unsealed`; after
that it never changes, and its bytes never change at all.

**When.** `decide` inserts the grant and a `pending` seal row for A in the
same transaction. A background worker picks up `pending` rows and makes the
TSA request after commit, so no database transaction waits on the network.
C is sealed the same way after the result is recorded.

**Who checks before the call.** The gateway, in `callConnector`, before
`identity.Authorize`. It loads A's seal and verifies the token over the
stored bytes against the configured trust anchors. It also checks that those
bytes decode to the grant being spent, with the same ID, operation,
`input_digest` and scope. With `required`, a call whose approval is still
`pending` returns a retryable "approval not sealed" error, and the grant is
not spent. A token that fails verification, or a decision grant with no seal
row at all, such as one issued before the tenant turned sealing on, will
never verify: with `required` the call is denied, not retried, and needs a
new approval. With `best_effort`, the call proceeds, and a seal still `pending`
at that point, or missing, is recorded as `unsealed`. The customer
then sees that this call has no proven lower bound. If no TSA answers for C,
the result is sealed later, which only moves the upper bound later.

**The verifier.** In Go, on a maintained RFC 3161 library with strict DER
parsing. One candidate is `github.com/digitorus/timestamp`, which Sigstore's
timestamp authority depends on; the implementation PR makes the final
choice. Beyond the library, the verifier requires: the
message imprint over the sealed bytes; the `messageDigest` attribute; the
signature over the signed attributes; a signing-certificate attribute,
`ESSCertIDv2` or `ESSCertID`, that must be present and match the signer; the
critical `timeStamping` extended key usage; and a chain to a configured
anchor, valid at `genTime`. Revocation is not checked by default. A token is
judged by the chain as it stood at `genTime`, and a TSA certificate revoked
later for key compromise is handled by removing or replacing that anchor in
configuration. Until then, the gateway accepts tokens from that signer.
Removing an anchor is the only distrust path, and it distrusts every signer
under that root, including tokens issued before the compromise. An optional
OCSP or CRL check can follow in a later record.

**What the customer checks.** The customer gets A and C with their tokens,
and the `ConnectorExecution` with the approved input. The evidence belongs
to one call only when the execution's `grant_id` and `decision_id` are A's,
its operation is C's `operation_id`, and, for an allow-once grant, A's
`operation_id` is the same operation. The input must hash to A's
`input_digest` before it is used. From the effect's ID or URL in C's
output, the customer fetches the effect from the provider directly, such as
the comment from the GitHub API, and doesn't compare it against a bundled
copy. The published effect must match the approved input, such as the
comment's body and its repository and issue number.

Each time is an interval, not a point. A token's time runs from `genTime`
minus its `accuracy` to `genTime` plus its `accuracy`; a provider's time
covers its precision, a whole second for GitHub's `created_at`. The order
holds when A's latest time is no later than the provider's earliest time,
and the provider's latest time is no later than C's earliest time. A token
without `accuracy` gives no interval, so the order is reported as not
proven, not as failed. The customer's verifier uses its own trust anchors
and may check revocation itself; a token from a signer revoked for key
compromise proves nothing about order.

## Consequences

- Turning sealing on adds one TSA request per approval and one per result,
  both off the request path. With `required`, a TSA outage delays approved
  connector calls until a seal arrives. It never spends a grant, but it
  doesn't extend one either: if the grant expires before the seal arrives,
  the call is denied and needs a new approval.
- The new table needs a migration. Existing tenants are unaffected until they
  turn sealing on.
- Later records decide how the customer receives A, C, the approved input
  and the tokens through the Surface API, and which principals may read them, and whether runtime approvals in governed actions get the
  same seal.
- The order is proven only against the TSA's clock and the provider's
  `created_at`. A provider that lets the caller set that time doesn't give a
  bound.
