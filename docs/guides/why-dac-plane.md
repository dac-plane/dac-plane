# Why dac-plane

dac-plane is for companies that want users to delegate work to agents inside their own product. A task can outlast the
request that started it, pause for a decision, or produce a result someone needs to review. The product still needs to know
who asked for the work, what the agent was allowed to do, and what happened. You build the interface and choose the providers.
dac-plane manages the task and keeps a record of its attempts, approvals, budget, results and audit trail.

For example, a support platform could let its users delegate a bug investigation. An agent inspects a repository in a
sandbox, asks for approval before posting a GitHub comment, and returns its findings for review. The support platform
controls how users see the investigation. dac-plane records the approval and the result with the task.

## What makes it different

* **Headless.** dac-plane ships no user interface. You build the surface against the
  [Surface API](use/surface-api.md).
* **Multi-tenant for your customers.** Agents, tasks, providers and principals belong to a tenant, so one deployment can
  keep many customers apart.
* **It owns the work.** Tasks, attempts, approvals, budgets, artifacts, audit, results and reviews live in
  dac-plane. Runtimes and environments report what they did and never own it, so you can change one without losing the
  history. See [Concepts](concepts.md).
* **Scoped external access.** A connection grant names the tools an agent or task can call and when approval is required.
  dac-plane checks each connector call, while the connector adapter holds the external credential. See
  [Connect external applications](use/connectors.md).
* **Progress and cancellation.** A surface can resume reading task events after reconnecting. When a user cancels active
  work, dac-plane asks the runtime and environment to stop and tracks their confirmations. See
  [How a task moves](concepts.md#how-a-task-moves).
* **Open and self-hosted.** Apache-2.0, deployed and operated by you, with no hosted service and no separate license for
  embedding it in your product.

## What it is not

* **Not an assistant or an agent app.** There is no chat interface to give your users. If you want a finished assistant
  for yourself or your team, use one of those instead.
* **Not a persistent assistant.** dac-plane does not give an agent a conversation or a computer of its own. Work runs as
  tasks, and an environment is stopped when its attempt ends. Memory across tasks and routines are planned
  ([#150](https://github.com/dac-plane/dac-plane/issues/150),
  [#151](https://github.com/dac-plane/dac-plane/issues/151)).
* **Not an agent framework.** It does not define how an agent reasons. A runtime does that, and dac-plane runs and
  governs it.
* **Not a hosted service or a model provider.** You deploy it and bring your own runtimes, environments, stores and
  identity provider.
* **Not a replacement for a cloud vendor's agent platform.** Those host agent code on one cloud. dac-plane sits above
  providers, and such a platform could be one of them.

## How it relates to other tools

| If you are looking at | dac-plane's relationship |
|---|---|
| Finished assistants and coding-agent products, with their own UI and API | These are products you use. dac-plane is what you would build a product like them on. |
| Agent runtimes and SDKs, such as Codex | A runtime connects to dac-plane through an adapter. dac-plane ships one for Codex. |
| Sandbox and environment providers, such as E2B | An environment connects through an adapter. dac-plane ships one for E2B. |
| Applications your agents act in, such as GitHub | An application connects through a connector adapter, which keeps your users' credentials out of the surface and the runtime. dac-plane ships one for GitHub, and more can be added the same way. |
| Cloud vendors' agent hosting platforms | They host and operate agent code. They can serve as a provider behind an adapter, but dac-plane does not require any one cloud. |
| Agent protocols, such as MCP, A2A and ACP | These describe how an agent reaches tools (MCP), other agents (A2A) or an editor (ACP). dac-plane is the system that owns the lifecycle of delegated work. |

This list describes categories, not endorsements, and the field changes quickly. Check each tool's current documentation
before you decide.

## Next

* [Build an agent product](build-a-product.md): what you build, what dac-plane provides, and the decisions in order.
* [Getting started](getting-started.md): run it locally and take one task from submission to review.
