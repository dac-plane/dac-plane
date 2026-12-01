# Provision dac-plane agent records from Rust

This crate implements the public [agent provisioning API](../../docs/guides/use/agents.md)
for an orchestrator such as `another-agentic-system`. Create, read, revise, suspend, resume,
and retire records using a tenant-bound Surface API bearer. Retrieve pinned revisions by number.
Use `create_with_billing_account` to set an immutable account at creation. The account appears
on the creator's current record and is absent from revisions. Billing accounts and suspend/resume
require schema 22 or later. Reuse the original operation key, payload, and ETag when retrying.

When the deployment enables A2A discovery, the response includes the agent's card URL.
`A2aDiscovery::verify` matches an active record to the expected tenant, agent, and HTTPS gateway.
It uses the bearer only for the exact card and RPC URLs, and verifies the RPC endpoint with a
read-only request. Suspension pauses new delegation and preserves the record, card, and work
already accepted. Resume the agent before checking its readiness. The orchestrator binds each
person and agent kind to the correct record and verifies the route each time it fetches a card.

Run the offline tests with `cargo test --locked`. The HTTPS acceptance test also needs a
disposable deployment and the following configuration.

| Variable | Meaning |
| --- | --- |
| `DAC_187_SURFACE_URL` | HTTPS origin of the Surface API |
| `DAC_187_SURFACE_CA` | File containing the Surface API TLS certificate authority |
| `DAC_187_TENANT` | Tenant provisioned for the test |
| `DAC_187_SURFACE_TOKEN` | Token for the test orchestrator's service principal |
| `DAC_187_OTHER_TOKEN` | Token for a second service principal in the same tenant |
| `DAC_187_OTHER_TENANT` | Separate tenant to which the orchestrator has no access |
| `DAC_187_RUNTIME`, `DAC_187_ENVIRONMENT` | Provider IDs registered in the provisioning tenant |
| `DAC_187_A2A_ORIGIN` | Optional configured A2A origin to verify the returned discovery link |
| `DAC_187_A2A_CA` | CA file for the A2A gateway. Set with the A2A origin to exercise authenticated card and RPC discovery. |

Run `cargo test --locked provision_agent_record -- --ignored` to create, revise, suspend, resume,
and retire a test record. The test checks replay, stale-version refusal, account visibility, and
tenant isolation.
