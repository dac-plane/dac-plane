# Configuration reference

dac-plane and its adapters are configured through environment variables. Secrets never go in a variable's value: a
variable ending in `_FILE` names a file that holds the secret, so it can come from the platform's secret mechanism,
such as a Compose or Kubernetes secret mounted as a file.

This page lists every variable each released binary reads. A test compares it with the source on every pull request,
so a variable added to a binary without a row here, or a row for a variable no binary reads, fails the build.

Durations use Go syntax, such as `90s`, `15m` or `1h`.

## dac-plane

The `dac-plane` binary. `serve` needs everything marked required; `migrate`, `health` and `provision` read only what they
use.

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DAC_DATABASE_URL` | yes | | PostgreSQL connection URL. Set this or `DAC_DATABASE_URL_FILE`, which names a file holding it, not both. |
| `DAC_DATABASE_CONNECT_TIMEOUT` | no | `10s` | How long to wait for PostgreSQL at startup. A positive duration. |
| `DAC_IDENTITY_CONFIG_FILE` | to serve | | Path of the [identity configuration file](#identity-configuration-file): the issuers whose tokens are accepted. |
| `DAC_TLS_CERT_FILE` | to serve | | PEM certificate chain served by the Surface API, the adapter endpoint and a non-loopback operations listener. |
| `DAC_TLS_KEY_FILE` | to serve | | PEM private key for `DAC_TLS_CERT_FILE`. |
| `DAC_SURFACE_ADDR` | no | `:8443` | Listen address of the Surface API, as `host:port`. |
| `DAC_A2A_PUBLIC_ORIGIN` | no | | HTTPS origin of the deployed A2A surface. Enables `Link` discovery on active agent record responses. |
| `DAC_SURFACE_PROVISIONER_PRINCIPALS` | for a scoped orchestrator | | Comma-separated service principal UUIDs limited to agent provisioning and delegated task routes. Set the same list on every Surface API replica before enabling the principals' OIDC bindings. |
| `DAC_ADAPTER_ADDR` | no | `:9443` | Listen address of the adapter endpoint, as `host:port`. |
| `DAC_OPS_ADDR` | no | `127.0.0.1:8081` | Listen address of the operations listener (health and readiness). On loopback it serves plain HTTP; on any other address it serves TLS. |
| `DAC_CONNECTOR_GATEWAY_URL` | no | | Runtime-reachable HTTPS `/connectors/mcp` endpoint; enable with the signing key. |
| `DAC_CONNECTOR_GATEWAY_KEY` | with gateway URL | | At least 32 random bytes shared across replicas; supports `_FILE`. |
| `DAC_ARTIFACT_DOWNLOAD_ORIGINS` | no | | Comma-separated HTTPS origins dac-plane may fetch artifact stores' presigned reads from, such as `https://artifact-store:8333`. Without it the Surface API serves artifact records but answers `503 artifact-unavailable` for their content. |
| `DAC_ARTIFACT_DOWNLOAD_CA_FILE` | no | system roots | PEM bundle of the roots that sign those origins' certificates. When set, it replaces the system roots. Requires `DAC_ARTIFACT_DOWNLOAD_ORIGINS`. |
| `DAC_SEALING_TSA_URLS` | no | | Comma-separated RFC 3161 time-stamping authority URLs that seal connector approvals for tenants with sealing on (ADR-0035), tried in order. Requires `DAC_SEALING_TRUST_ANCHORS_FILE`. |
| `DAC_SEALING_TRUST_ANCHORS_FILE` | with TSA URLs | | PEM bundle of the roots a time-stamp token must chain to. Requires `DAC_SEALING_TSA_URLS`. |
| `DAC_CLOSED_CHANNELS` | no | | Comma-separated exposure channels you state are [closed](../use/connectors.md#closed-channels): `hosted_model_tools`, `local_execution`, `environment_network` or `host_egress`. Add `=probed` to one if a test of it passed on this deployment; otherwise it is recorded as `declared`. A channel closes only if the adapter offers the capability too. Set the same list on every replica. |
| `DAC_DEPLOYMENT` | no | `production` | `production` or `development`. Production refuses an identity configuration that trusts a development issuer. |

## dac-a2a-surface

The [A2A surface](../use/a2a-surface.md) reads these command-line flags.

| Flag | Required | Default | Meaning |
|---|---|---|---|
| `-listen` | no | `127.0.0.1:8444` | HTTPS listener address. Choose a reachable bind address when running in a container. |
| `-public-origin` | yes | | HTTPS origin advertised in agent cards and artifact links. |
| `-surface-origin` | yes | | HTTPS origin of the public Surface API. The surface sends the caller's bearer to this origin. |
| `-surface-ca-file` | no | system roots | PEM bundle of additional roots for the Surface API certificate. |
| `-tls-cert-file` | yes | | PEM certificate chain for the A2A listener. |
| `-tls-key-file` | yes | | PEM private key for the listener certificate. |

## Every adapter

`dac-codex-adapter`, `dac-e2b-adapter`, `dac-s3-adapter`, `dac-github-adapter`, `dac-websearch-adapter` and `dac-kubernetes-adapter` all read these. An adapter authenticates with either
`DAC_ADAPTER_TOKEN_FILE` or the four client-credentials variables.

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DAC_ADAPTER_URL` | yes | | dac-plane's adapter endpoint, such as `wss://dac-plane:9443`. |
| `DAC_PROVIDER_ID` | yes | | The provider identifier registered with `dac-plane provision register-provider`. |
| `DAC_ADAPTER_CA_FILE` | no | system roots | PEM bundle of the roots that sign dac-plane's and the token endpoint's certificates. When set, it replaces the system roots. |
| `DAC_ADAPTER_TOKEN_FILE` | one way | | File holding a bearer token. It is read again for every connection, so something else can refresh it. |
| `DAC_ADAPTER_TOKEN_URL` | other way | | The identity provider's OAuth 2.0 token endpoint, for the client-credentials grant. |
| `DAC_ADAPTER_CLIENT_ID` | other way | | The adapter's client ID at that identity provider. |
| `DAC_ADAPTER_CLIENT_SECRET_FILE` | other way | | File holding the adapter's client secret. |
| `DAC_ADAPTER_SCOPE` | other way | | Scope requested with the token. Configure the identity provider so this scope yields a token for the adapter endpoint's audience. |

## dac-codex-adapter

The agent runtime adapter for Codex. It runs a pinned Codex app-server.

Run as `dac-codex-adapter egress-proxy`, the same binary is the runtime host's egress proxy. It reads
`DAC_CODEX_BASE_URL`, `DAC_ADAPTER_TOKEN_URL` and `DAC_CODEX_EXEC_SERVER_URL`, listens on port 3128 and opens a tunnel
only to the hosts and ports they name ([Deploy](../deploy/index.md#runtime-confinement)).

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DAC_CODEX_APP_SERVER` | yes | | Absolute path of the Codex app-server binary. Its version must match the one the adapter was built for. |
| `DAC_CODEX_HOME` | yes | | Persistent directory used as the app-server's home, isolated from any user's. |
| `DAC_CODEX_STATE` | yes | | Path of the adapter's persistent journal file. |
| `DAC_CODEX_WORKSPACE` | yes | | Absolute path of the workspace the agent works in. With `DAC_CODEX_EXEC_SERVER_URL` set, a path inside the environment. |
| `DAC_CODEX_MODEL` | yes | | The model the agent uses. |
| `DAC_CODEX_MODEL_PROVIDER` | yes | | Name of the model provider in the Codex configuration. |
| `DAC_CODEX_BASE_URL` | yes | | HTTPS base URL of the model provider's Responses API. |
| `DAC_CODEX_API_KEY_FILE` | yes | | File holding the model provider's API key. |
| `DAC_CODEX_EXEC_SERVER_URL` | with the next | | Runs agent commands inside the environment: the exec-server address of a provisioned resource, with `{resource}` standing for its identifier. Set it together with `DAC_ENVIRONMENT_ATTACH_KEY_FILE`, or neither. |
| `DAC_ENVIRONMENT_ATTACH_KEY_FILE` | with the previous | | File holding the key shared with the environment adapter, which lets this adapter attach to the resource's exec-server. |
| `DAC_CODEX_ALLOW_LOCAL_EXEC` | unless the previous two are set | `false` | `true` runs agent commands in the adapter's own container, beside its credentials and state, when no exec-server is set. For development only: the adapter logs a warning. Without it, or `DAC_CODEX_EXEC_SERVER_URL`, the adapter refuses to start. Ignored when `DAC_CODEX_EXEC_SERVER_URL` is set. |

The adapter turns off Codex's hosted web search, `web_search = "disabled"`. It does this when it launches the
app-server and again on every thread it starts or resumes, and there is no setting to turn it back on. Left unset, the
pinned Codex resolves the setting to `cached` and can offer the model a hosted search tool. That tool's results would
reach the model inside the model provider, where dac-plane neither sees nor records them. Turning it off closes that
path. It does not confine the commands the agent runs; where they run and the deployment's egress rules cover those.

## dac-e2b-adapter

The environment adapter for E2B sandboxes.

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DAC_E2B_BASE_URL` | yes | | E2B API origin, such as `https://api.e2b.app`. |
| `DAC_E2B_API_KEY_FILE` | yes | | File holding the E2B team API key. |
| `DAC_E2B_TEMPLATE_ID` | yes | | The E2B template each sandbox is created from. |
| `DAC_E2B_STATE` | yes | | Path of the adapter's persistent journal file. |
| `DAC_E2B_SANDBOX_TIMEOUT` | no | `1h` | How long a sandbox may live before E2B stops it. The Hobby plan allows up to `1h`, the Pro plan up to `24h`; a longer value fails every provision. |
| `DAC_ENVIRONMENT_ATTACH_KEY_FILE` | no | | File holding the key shared with the runtime adapter. When set, each sandbox starts an exec-server the runtime adapter attaches to, which needs a template that includes it. |

## dac-kubernetes-adapter

The [Kubernetes environment adapter](../deploy/kubernetes-environments.md) runs one exec-server pod per attempt.

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DAC_KUBE_NAMESPACE` | yes | | Dedicated namespace for attempt pods, their services, and the network policy. |
| `DAC_KUBE_RUNTIME_NAMESPACE` | yes | | Namespace of the runtime adapter pods allowed to reach the exec server. |
| `DAC_KUBE_RUNTIME_CLASS` | yes | | RuntimeClass of the environment pods. |
| `DAC_KUBE_IMAGE` | yes | | Digest-pinned image containing a compatible Codex exec server and workspace tools. |
| `DAC_KUBE_EXEC_PROXY_IMAGE` | yes | | Digest of the `dac-kubernetes-adapter` image used as the exec server's TLS sidecar. |
| `DAC_KUBE_EXEC_TLS_SECRET` | yes | | TLS secret in the environment namespace. Only the sidecar mounts it. |
| `DAC_KUBE_PROXY` | yes | | Stable HTTP proxy IP and TCP port, such as `10.0.1.20:3128`. |
| `DAC_KUBE_STATE` | yes | | Persistent journal file on a writable volume. |
| `DAC_ENVIRONMENT_ATTACH_KEY_FILE` | yes | | File holding at least 32 bytes of key material shared with the runtime adapter. |

## dac-s3-adapter

The artifact store adapter for an S3-compatible object store. `dac-s3-adapter provision` prepares the two buckets
with the operator's key; plain `dac-s3-adapter` serves with the adapter's key.

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DAC_S3_ENDPOINT` | yes | | HTTPS origin where the adapter reaches the store. |
| `DAC_S3_PUBLIC_ENDPOINT` | no | `DAC_S3_ENDPOINT` | HTTPS origin where the runtime reaches the store. Upload URLs are signed for this host. |
| `DAC_S3_REGION` | no | `us-east-1` | Signing region. |
| `DAC_S3_ACCESS_KEY_ID` | yes | | Access key ID: the adapter's key to serve, the operator's key to provision. |
| `DAC_S3_SECRET_ACCESS_KEY_FILE` | yes | | File holding the secret for `DAC_S3_ACCESS_KEY_ID`. |
| `DAC_S3_STAGING_BUCKET` | yes | | Bucket that receives uploads before they are committed. |
| `DAC_S3_OBJECTS_BUCKET` | yes | | Bucket that holds committed artifacts, under Object Lock. Must differ from the staging bucket. |
| `DAC_S3_CA_FILE` | no | system roots | PEM bundle of the roots that sign the store's certificate. |
| `DAC_S3_UPLOAD_TTL` | no | `15m` | How long an upload URL stays valid. At most `168h`. |
| `DAC_S3_RETENTION_DAYS` | no | `30` | `provision` only: default retention of committed artifacts, in days. |
| `DAC_S3_STAGING_DAYS` | no | `2` | `provision` only: days before an uncommitted upload expires. It must outlast the 24-hour artifact deadline plus `DAC_S3_UPLOAD_TTL`. |

## Identity configuration file

`DAC_IDENTITY_CONFIG_FILE` names a JSON file listing the OpenID Connect issuers whose access tokens dac-plane
accepts. Its schema is
[`identity-config.schema.json`](https://github.com/dac-plane/dac-plane/blob/main/contracts/jsonschema/config/identity-config.schema.json).

```json
{
  "issuers": [
    {
      "issuer": "https://id.example.com/realms/dac",
      "audience": "dac-plane-surface",
      "algorithms": ["RS256"],
      "max_token_lifetime_seconds": 900
    }
  ],
  "adapter_issuers": [
    {
      "issuer": "https://id.example.com/realms/dac",
      "audience": "dac-plane-adapters",
      "algorithms": ["RS256"],
      "max_token_lifetime_seconds": 900
    }
  ]
}
```

`issuers` authenticate Surface API callers and must list at least one. `adapter_issuers` authenticate adapters; with
none, no adapter can connect. One issuer may appear in both lists, but with a different audience in each, so a token
for one cannot be used on the other. Each entry has:

| Field | Required | Default | Meaning |
|---|---|---|---|
| `issuer` | yes | | The issuer URL: `https`, with no query or fragment. It must match the tokens' `iss` claim. |
| `audience` | yes | | The audience tokens must carry, 1 to 2048 visible ASCII characters. |
| `algorithms` | yes | | Signing algorithms to accept, from `RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`, `ES512` and `EdDSA`. Shared-secret algorithms are never accepted. |
| `max_token_lifetime_seconds` | yes | | Longest token lifetime accepted, 1 to 86400. |
| `clock_skew_seconds` | no | `30` | Clock difference tolerated when checking token times, 0 to 300. |
| `require_access_token_type` | no | `true` | Require tokens typed `at+jwt` (RFC 9068). Turn it off only for an issuer that cannot type access tokens, and use an audience that issuer grants for nothing else. |
| `development` | no | `false` | Marks the development profile's test issuer. A production deployment refuses a file that sets it. |

## dac-github-adapter

The reference GitHub App connector holds user credentials in its own sealed vault.
It also reads the variables in [Every adapter](#every-adapter).

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DAC_TENANT_ID` | yes | | Tenant whose connector registration this process serves. |
| `DAC_GITHUB_CLIENT_ID` | yes | | GitHub App client ID. |
| `DAC_GITHUB_CLIENT_SECRET_FILE` | yes | | File containing that App's OAuth client secret. |
| `DAC_GITHUB_CALLBACK_URL` | yes | | Exact HTTPS callback URL registered on the App. |
| `DAC_GITHUB_RETURN_URL` | no | | Fixed surface URL to return to after consent. |
| `DAC_GITHUB_CALLBACK_ADDR` | no | `127.0.0.1:9080` | Callback listener; put it behind a TLS reverse proxy on loopback. |
| `DAC_GITHUB_TLS_CERT_FILE` | off loopback | | Certificate for a callback listener exposed directly. |
| `DAC_GITHUB_TLS_KEY_FILE` | off loopback | | Private key for that certificate. |
| `DAC_GITHUB_VAULT_FILE` | yes | | Durable private encrypted bbolt file. One process owns it. |
| `DAC_GITHUB_VAULT_KEY_FILE` | yes | | Exactly 32 raw random bytes, held separately from the vault. |

## dac-websearch-adapter

The [web search connector](../use/connectors.md#web-search) sends queries to the search provider configured here.
It also reads the variables in [Every adapter](#every-adapter).

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `DAC_TENANT_ID` | yes | | Tenant whose connector registration this process serves. |
| `DAC_WEBSEARCH_PROVIDER` | yes | | The kind of search provider: `searxng`. There is no default. |
| `DAC_WEBSEARCH_URL` | yes | | The provider's root URL: HTTPS, or HTTP on loopback. A SearXNG instance must have its `json` format enabled. |
| `DAC_WEBSEARCH_CONFIRM_URL` | yes | | Public HTTPS URL, with a path, of the page where owners allow web search. |
| `DAC_WEBSEARCH_RETURN_URL` | no | | Fixed surface URL to return to after the owner confirms. |
| `DAC_WEBSEARCH_CONFIRM_ADDR` | no | `127.0.0.1:9081` | Listener for that page; put it behind a TLS reverse proxy on loopback. |
| `DAC_WEBSEARCH_TLS_CERT_FILE` | off loopback | | Certificate for a listener exposed directly. |
| `DAC_WEBSEARCH_TLS_KEY_FILE` | off loopback | | Private key for that certificate. |
| `DAC_WEBSEARCH_STATE_FILE` | yes | | Durable private file of connections and recorded results. One process owns it. |

## Connector gateway

`DAC_CONNECTOR_GATEWAY_URL` enables the connector MCP endpoint. Set it to the
runtime-reachable HTTPS URL ending in `/connectors/mcp` on the adapter listener.
Use the scheme, host and port the runtime adapters connect to: the Codex adapter
sends an attempt's token only to the origin of its own `DAC_ADAPTER_URL`, and
refuses a start that names a gateway anywhere else.
Configure `DAC_CONNECTOR_GATEWAY_KEY` with at least 32 random bytes, or provide
its file through `DAC_CONNECTOR_GATEWAY_KEY_FILE`. All replicas must use the same
key. Configure URL and key together; omitting both disables runtime gateway
access. Keep the key in deployment secrets and rotate it by restarting replicas;
rotation invalidates previously issued attempt tokens.

The gateway bounds requests to 100 per second and 64 concurrently per replica and waits at most two
minutes for a decision or connector result. The Codex adapter sets its MCP tool
timeout to 180 seconds. Its local mode-0600 journal retains the attempt bearer
for reconnect; protect that journal with the runtime adapter's other state.
