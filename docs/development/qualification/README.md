# Provider qualification

Use these tests to verify a specific revision against a real provider or a
combination of providers. Start with the [local checks](../../development.md#running-tests)
for the code you changed, then choose the qualification that covers the behavior
you need to verify.

| What you need to verify | Recipe or procedure | Test scope |
|---|---|---|
| Codex runtime behavior | `just qualify-codex-runtime` · [Codex adapter](../../../adapters/codex/README.md) | Live model and Codex runtime with the qualification stack's simulated environment |
| Codex reaching the connector gateway | `just qualify-codex-connector` · [Connector profile](../../../deploy/compose/README.md#connector-profile) | Live Codex with a simulated connector |
| GitHub API behavior through the connector | `just qualify-github-connector` · [GitHub adapter qualification](../../../adapters/github/README.md#live-qualification) | Real GitHub App and fixture repository, with calls made directly to the adapter |
| Approval and revocation for a GitHub write through Codex | `just qualify-codex-github-connector` · [Codex and GitHub runbook](codex-github.md) | Live model, Codex runtime, dac-plane gateway, and real GitHub App |
| Codex in a managed sandbox with stored artifacts | `just qualify-providers` · [Provider qualification evidence](../../architecture/provider-qualification-75.md) | Codex, E2B, and SeaweedFS in one deployment |

## Record a result

Record the run on the issue that owns the qualification. Include the tested
revision or image digests, command, provider versions, fixture scope, and
observed outcomes. Link the workflow run or sanitized report if available.
State which providers were simulated so the result can be used for the right
release decision.

Use a scenario page here when contributors need shared stack setup, fixture
preparation, assertions, or cleanup. Link to component instructions where they
already exist. Document setup for a single adapter alongside its source.

[Back to the development guide](../../development.md)
