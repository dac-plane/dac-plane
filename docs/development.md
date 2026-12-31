# Development guide

Use this guide when you are changing dac-plane or its in-tree adapters.

| What you want to do | Start here |
|---|---|
| Set up a checkout and verify a change | [Prerequisites](#prerequisites) and [Running tests](#running-tests) |
| Work on an adapter in this repository | [Adapter modules](#adapter-modules) |
| Verify a runtime, environment, store, or connector against a real provider | [Provider qualification](development/qualification/README.md) |
| Build an adapter against dac-plane's public protocol | [Write an adapter](guides/extend/adapters.md) |
| Set up dac-plane for a company or product | [Build an agent product](guides/build-a-product.md) |

## Prerequisites

- Go 1.27.5 or a newer Go 1.27 patch release
- [just](https://just.systems) 1.57 or newer
- Docker, for integration tests and the Compose stack

Every check is a recipe in the root `justfile`, and CI calls the same recipes. Run `just` to list them.

## Running tests

Run the narrowest recipe that covers your change.

| Recipe | What it runs |
|---|---|
| `just test` | Unit tests, with no external services |
| `just test-integration` | Tests against a pinned PostgreSQL 16 container, started with Docker |
| `just test-contracts` | JSON Schema conformance and the contract coverage guards |
| `just test-conformance` | The adapter protocol conformance suite |
| `just qualify-a2a-task-reads` | Task paging and history through the [official A2A Python client](guides/use/a2a-surface.md#run-protocol-qualification) |
| `just qualify-a2a-tck` | The [official A2A JSON-RPC compatibility suite](guides/use/a2a-surface.md#run-protocol-qualification) |
| `just test-codex-adapter`, `just test-e2b-adapter` | One provider adapter's tests |
| `just test-stack` | A clean TLS Compose stack, driven through the full public API lifecycle |
| `just ci-fast` | The broad local gate, with no deployment or integration suites |
| `just ci` | Everything CI runs, one after another |

Before opening a pull request, run the focused checks for your change and `git diff --check`. Pull requests run the full gate in parallel.

## Running the stack

`just stack-up` starts the reference deployment with simulated providers, and `just stack-down` stops it. The [development profile](../deploy/compose/README.md#development-profile) explains what it generates. Its issuer, identities and results are test fixtures, not evidence that a real provider behaves correctly.

## Adapter modules

| Role | Module documentation |
|---|---|
| Runtime | [Codex](../adapters/codex/README.md) |
| Environment | [E2B](../adapters/e2b/README.md) · [Kubernetes](guides/deploy/kubernetes-environments.md) |
| Artifact store | [S3-compatible storage](../adapters/s3/README.md) |
| Connector | [GitHub](../adapters/github/README.md) · [Web search](../adapters/websearch/README.md) |

When adding an adapter, document its build, configuration, and component tests
next to the implementation. Put procedures that exercise a deployment or a
combination of providers in the [qualification index](development/qualification/README.md).
Put company setup and usage in the [product guides](guides/overview.md).

## Repository layout

| Path | What it holds |
|---|---|
| `cmd/dac-plane` | The dac-plane process |
| `internal/` | Application modules |
| `adapterkit/` | The adapter kit, a separate Go module |
| `adapters/` | The Codex, E2B and S3 adapters, each a separate Go module |
| `contracts/` | The JSON Schema and OpenAPI contracts, tested against the Go types |
| `deploy/compose/` | The reference deployment |
| `docs/` | Architecture, decision records and release notes |
| `architecture-explore/` | Retained research. Evidence, not the active product. |
