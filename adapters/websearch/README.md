# Web search connector

This separate Go module implements the `connector` provider role with one
read-only tool, `web_search`. It returns up to 10 results, each with a title, URL
and snippet. It does not fetch pages.

The operator chooses the search provider; there is no default. `searxng`, the
only kind so far, uses the JSON API of a [SearXNG](https://docs.searxng.org/)
instance you run. Enable that format in the instance's `settings.yml`, or it
answers `403`:

```yaml
search:
  formats: [html, json]
```

Build with `go build ./cmd/dac-websearch-adapter`, or use the root Docker target
`dac-websearch-adapter`. The image is not part of release publication.

Configure the variables in
[`docs/guides/reference/configuration.md`](../../docs/guides/reference/configuration.md#dac-websearch-adapter),
register the provider and bind its identity for the tenant's `connector` role.
Give the process a private durable volume for its state file. One process owns
the file.

## Behavior

- **Consent.** There is no account to sign in to, so the owner confirms on a page
  this adapter serves
  ([ADR-0040](../../docs/adr/0040-let-an-operator-hold-a-connectors-provider-access.md)).
  The link expires and works once, and opening it is not consent.
- **Removal.** It ends that connection's use. It does not change the provider.
- **One send per call.** The call is recorded before the query is sent. A
  redelivered call returns the recorded result, and one interrupted by a restart
  is recorded as failed and never sent again.
- **Where queries go.** Only to the configured address. Redirects are not
  followed, and the query travels in the request body, not the URL.
- **Bounds.** Queries have at most 400 characters. Results are shortened to fit
  dac-plane's 32 KiB output limit, and provider errors are reported without the
  provider's response.

The state file holds connections and recorded results, but no credential. Results
can still be sensitive, so protect the file.

To add a provider, implement `Searcher` and name it in `searchProvider` in
`cmd/dac-websearch-adapter`.

## Tests

`just test-websearch-adapter` runs the tests against a fake provider, including
the published adapter conformance suite. No query leaves the machine.
