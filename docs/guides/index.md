# dac-plane

dac-plane is an open-source, self-hosted backend for running and governing AI agent tasks inside your product. You build
the surface your users work in, such as a web app, a Slack bot or an IDE extension, and choose the runtime and environment
providers that run the work.

When a user delegates work, dac-plane records the task, tracks each attempt, and keeps approvals, budgets, results and
reviews available through the Surface API. A user can return to the task, see what happened, and decide whether to cancel
the work or ask for changes. Task history stays in dac-plane when you change a runtime, environment or surface.

A support app could let a customer delegate a bug investigation to an agent, require approval before it posts a
GitHub comment, and show the customer the findings for review.

**[Try dac-plane locally](getting-started.md)** with simulated providers and no provider accounts.

[Give feedback](https://github.com/dac-plane/dac-plane/issues) · [Contribute](https://github.com/dac-plane/dac-plane/blob/main/CONTRIBUTING.md)

![dac-plane sits between the surfaces where people ask for work and the providers that do it. Surfaces call it through the Surface API. Agent runtimes, environments, enforcement gateways and artifact stores connect to it through adapters. An OIDC identity provider issues the tokens.](assets/overview.png)

- [Why dac-plane](why-dac-plane.md): see where it fits when you build an agent product.
- [Concepts](concepts.md): the records dac-plane owns and how work moves through them.
- [Build an agent product](build-a-product.md): what you build, what dac-plane provides, and the decisions in order.
- [Deploy](deploy/index.md) and [operate](operate/index.md) a deployment.
- [Use the Surface API](use/surface-api.md) from a surface, or [write an adapter](extend/adapters.md) for a provider.
- Reference: [configuration](reference/configuration.md), [command line](reference/cli.md) and the
  [Surface API](reference/api.html).

How the system is built and why is on GitHub: the
[architecture](https://github.com/dac-plane/dac-plane/blob/main/docs/architecture/README.md), the
[decision records](https://github.com/dac-plane/dac-plane/tree/main/docs/adr) and the
[releases](https://github.com/dac-plane/dac-plane/blob/main/RELEASES.md).
