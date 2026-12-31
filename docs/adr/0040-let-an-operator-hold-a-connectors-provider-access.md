# ADR-0040: Let an operator hold a connector's access to its provider

- Status: Proposed
- Date: 2026-12-31
- Issue: [#234](https://github.com/dac-plane/dac-plane/issues/234)
- Refines: [ADR-0022](0022-govern-connectors-at-a-control-plane-gateway.md)
- Builds on: [ADR-0036](0036-decide-connector-calls-on-attempt-exposure.md)

## Context

[ADR-0022](0022-govern-connectors-at-a-control-plane-gateway.md) describes connectors whose owner has an account at the
external application: the owner consents there, the adapter holds the resulting credential, and removing the connection
revokes it there.

Web search has no such account. The operator chooses one search provider for the deployment, and access to it is the
same for every user. There is nothing for an owner to sign in to, and nothing to revoke at the provider when one owner
stops using it. The connector contract still requires an authorization URL, a proof of consent and a revocation.

## Decision

**The operator configures the provider, in the adapter.** The provider's kind, address and any key are the adapter's
configuration. They never reach dac-plane, a contract or a schema. The kind is required and has no default, so a
deployment sends queries nowhere until an operator chooses where. Without one the adapter does not start, and with no
registered connector the gateway offers no search tool.

**The owner still consents, on a page the adapter serves.** `begin_authorization` returns that page's URL with a random
state that expires and works once. Opening the page changes nothing; submitting it gives the browser a confirmation
proof, which `complete_authorization` requires. Consent stays tied to the owner's browser, as it is for an OAuth
connector, and the contract does not change.

**Removing a connection ends that owner's use, not the operator's access.** The adapter deletes the connection's pending
consent, refuses its later calls and never authorizes it again. The provider's key is shared, so
`revoke_connection` does not touch it. Replacing or withdrawing it is the operator's action.

**The first such connector is web search.** `adapters/websearch` offers one read-only tool, `web_search`, which returns
titles, URLs and snippets. It does not fetch pages: that lets the model choose where the adapter connects, and needs its
own decision about egress. Its results are recorded as observed exposure like any connector result (ADR-0036).

## Consequences

- Grants, approvals, call ceilings, audit and exposure work as they do for any connector, with no change to dac-plane.
- The query itself leaves the company. A grant with `ask` lets a person read each query before it is sent.
- Every user's queries reach the provider as the operator. The provider cannot tell users apart; dac-plane's records can.
- The adapter keeps a small state file of connections and recorded results, but no credential.
- An interrupted search is recorded as failed and is not sent again. The agent can search again in a new call.

## Alternatives

- **Let the runtime use its model provider's hosted search.** The query and results would bypass grants and records.
- **Add an authorization type for connectors without accounts.** It would change the contract, the schemas and every
  surface to save one page.
- **Ask each user for their own search key.** It suits few companies, and users would paste a secret into a form.
