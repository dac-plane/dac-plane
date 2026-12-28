# ADR-0039: Authorize connector result disclosure separately

- Status: Proposed
- Date: 2026-12-26
- Refines: [ADR-0022](0022-govern-connectors-at-a-control-plane-gateway.md),
  [ADR-0023](0023-recover-connector-calls-and-credential-removal.md)

## Context

Revocation and cancellation stop further execution. They cannot undo an external
effect that has already happened. An uncertain connector operation must remain
reconcilable even if the original runtime has lost authority. The recovered
result may contain sensitive information.

## Decision

Keep three decisions distinct:

- **Execution:** authorize the exact call and count it once, as today.
- **Reconciliation:** let the control plane observe and retain the outcome of
  that operation, including after revocation. Never repeat an uncertain effect.
- **Disclosure:** immediately before returning a recorded result, check that
  the attempt can still perform connector actions, the original connection is
  active, and the original connection grant is active and unexpired. An
  explicitly revoked action grant or current tenant policy deny also refuses
  disclosure.

The decision is scoped to the tenant, attempt and original operation. Reuse the
dispatch authority lock order; revocation committed before the disclosure
decision prevents access. A replacement grant does not revive access to an
earlier result. A consumed one-time approval or exhausted call count does not
itself deny the result of the already authorized call. Neither does normal
expiry of a one-time action approval while the original connection grant
remains valid: disclosure is not another execution.

Return a payload-free tool error if disclosure is denied. Do not modify the
operation outcome, charge another call, or ask the model to repeat it. Log the
refused disclosure using identifiers alone. The stored outcome and existing
authorization and revocation history remain available to the control plane.

## Consequences and limits

No schema, adapter protocol or Surface API change is required. This decision
does not add a result-retrieval endpoint or authorize an operator to read raw
results; any future endpoint needs its own authorization policy. An authorized
operator can reconcile with the external service independently of the runtime.

The decision is made before writing the response, not at the moment the runtime
receives it. Already-disclosed data cannot be recalled. This first change logs
refusals and preserves existing durable execution evidence; a dedicated durable
disclosure ledger remains a separate design question.
