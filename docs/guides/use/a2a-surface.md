# Discover agents over A2A

The development A2A surface runs as a separate process and reads dac-plane through the public Surface API.
It serves an authenticated A2A 1.0 agent card and answers JSON-RPC `GetTask` for work already delegated to
that agent. The card advertises task status reads with streaming disabled. Message handling and streaming
are tracked in [#187](https://github.com/dac-plane/dac-plane/issues/187).

## Run the surface

Start a dac-plane deployment and [create an agent](agents.md#create-an-agent) in its tenant. Use a TLS certificate
for the hostname clients use to reach the A2A surface. For a local development stack, reuse its certificate for
`localhost` and pass the stack's CA for the upstream connection:

```sh
go run ./cmd/dac-a2a-surface \
  -listen 127.0.0.1:8444 \
  -public-origin https://localhost:8444 \
  -surface-origin https://localhost:18443 \
  -surface-ca-file .work/stack/ca.crt \
  -tls-cert-file .work/stack/server.crt \
  -tls-key-file .work/stack/server.key
```

`-public-origin` is the HTTPS origin clients use for discovery and RPC. `-surface-origin` is the HTTPS origin
the process uses for Surface API calls. Supply `-surface-ca-file` if dac-plane uses a private CA.
The surface forwards each caller's Surface API bearer to that configured origin. A principal may discover
agents in its bound tenant. Retiring an agent removes its card from discovery.

## Read a card and task

Reuse the `token`, `tenant`, and `agent` variables from [Getting started](../getting-started.md) and
[Delegate work to agents](agents.md). Configure an orchestrator with the explicit card URL:

```sh
agent_url="https://localhost:8444/a2a/v1/tenants/$tenant/agents/$agent"
curl -fsS --cacert .work/stack/ca.crt \
  -H "Authorization: Bearer $token" "$agent_url/.well-known/agent-card.json"
```

The card shows the current agent name, role and revision. The supported interface points to the same agent's
JSON-RPC endpoint. To read the status of a task that you submitted to this agent through the Surface API:

```sh
jq -n --arg id "$task" '{jsonrpc:"2.0",id:1,method:"GetTask",params:{id:$id}}' |
  curl -fsS --cacert .work/stack/ca.crt \
    -H "Authorization: Bearer $token" -H 'A2A-Version: 1.0' \
    -H 'Content-Type: application/json' --data-binary @- "$agent_url/rpc"
```

The caller's Surface API permissions still govern the read. The RPC reports a task not found if the identifier
belongs to a different agent. Its result contains the task and context identifiers and current status.
