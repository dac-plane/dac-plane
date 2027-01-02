# Connect external applications

Connect GitHub when an agent needs to look up an issue, list repositories, or
leave an issue comment. For example, a support team can let an agent read issues
as it triages requests and require a person to approve each comment before it is
posted. dac-plane keeps the GitHub credential in the connector and records
which work used it.

## Set up your company's GitHub App { #reference-github-connector }

A GitHub organization owner or App manager sets up the App. Your platform team
deploys the GitHub connector and makes it available to your company's tenant.

1. Choose an HTTPS callback URL on the connector that employees' browsers can
   reach, such as `https://connect.example.com/github/callback`. Choose the
   page in your product where employees return after consent.
2. In your GitHub organization's settings, open **Developer settings**,
   **GitHub Apps**, then **New GitHub App**. Enter a name employees will
   recognize, your product's home page, and the callback URL from step 1.
   Keep user access tokens expiring. Turn off webhooks and leave the option
   to request user authorization during installation unchecked. Employees
   authorize their own connections from your product.
3. Under **Repository permissions**, use **Issues: Read-only** for issue
   lookup or **Issues: Read and write** if agents should also post comments.
   **Metadata: Read-only** is enough to list repositories. For an internal App
   owned by the company that installs it, select **Only on this account**.
4. Create the App. Open **Install App**, choose the company account, and
   select **Only select repositories**. Start with the repositories where the
   team wants the agent to work. A connection acts on behalf of the employee
   who authorized it, so that employee needs access to the selected repositories.
5. Give the platform team the App's **Client ID** and store its **Client
   secret** in the company's secret manager. Configure the connector with those
   credentials, the exact callback URL, the product's return page, and a
   persistent encrypted vault with a separately stored key. Register the
   connector for the company's tenant and enable the connector gateway so
   the runtime can reach it. See the [GitHub connector settings](../reference/configuration.md#dac-github-adapter)
   and [gateway settings](../reference/configuration.md#connector-gateway).

Each company uses the App configured for its deployment. Employees authorize
that App from the product.

## Connect an employee's GitHub account { #register-and-authorize }

While signed in to the product, the employee starts a GitHub connection and
follows the link to GitHub. They confirm the work account and review the access
GitHub requests. After consent, the product finishes connecting the account
using the proof delivered to the browser. Check that the connection is active
and shows the expected GitHub account before granting access.

## Grant access and verify the first task { #calls-and-approvals }

1. As the connection owner, grant access to one task or to an agent running
   your own work. Select the tools it needs, set an expiry and a maximum number
   of calls per task, and choose whether each call needs approval.
2. Try a read first. For example, ask the agent for the title and status of a
   known issue in an installed repository. Check that the result matches
   GitHub and that the call appears in the audit trail.
3. For comments, choose **Ask** on the grant. Check the proposed repository,
   issue, and exact comment text before approving or denying the call.
   A denial is final for that input under that grant: the agent is not asked
   again unless you grant access again. An approval that ends without your
   decision, because the request or the approval expired, is asked for again
   the next time the agent makes the call.
   GitHub attributes a successful comment to the employee through the App.
   Tenant policy can enforce stricter limits than the grant.

The connector reads issue details, lists the first 30 accessible repositories,
and posts issue comments. Select only the tools the task needs.

## Let agents search the web { #web-search }

The web search connector gives agents one read-only tool, `web_search`. It
returns titles, links and short snippets from a search service your company
chooses. It does not open the pages it finds. Agents have no web search until
you set it up and grant it.

1. Your platform team runs a [SearXNG](https://docs.searxng.org/) instance with
   its `json` format enabled, and deploys the connector with that instance's
   address. There is no default search service. See the
   [web search settings](../reference/configuration.md#dac-websearch-adapter).
   Then register the connector for the company's tenant, as for GitHub.
2. A user starts a web search connection in your product. There is no account to
   sign in to: the link opens a page of the connector where they allow it. The
   link works once.
3. The user grants `web_search` to a task or an agent, with an expiry and a
   maximum number of calls.

Each query leaves your company, so choose **Ask** on the grant when a person
should read it first. Results are text from strangers. dac-plane records each one
in [what the attempt has been exposed to](#attempt-exposure).

Removing the connection ends that user's searches. The connector's access to the
search service belongs to your platform team and does not change.

## Revoke or troubleshoot access

| Situation | What to do |
|---|---|
| An agent or task no longer needs access | Revoke its grant. Further calls and undelivered results under that grant are blocked, including during a running task. A write GitHub already accepted can remain visible. |
| An account should be disconnected | Have the connection owner remove it. This revokes its grants and GitHub credentials. Confirm that it reaches **Removed**. |
| A repository or issue is missing | Check that the App is installed on the repository, the connected account can access it, and the grant includes the tool. |
| The connection stays pending | Check that the employee returned to the product after consent and that the callback URL in GitHub exactly matches the connector's configured URL. |

A withheld result does not mean the external operation failed or was rolled
back. dac-plane retains the outcome for reconciliation. Check the external
application as an authorized operator rather than asking the agent to repeat
the operation. Revocation cannot recall information already delivered.

During offboarding, remove the employee's repository access in GitHub. To
withdraw the App's access to a private repository for everyone, remove that
repository from the App installation.

## Prove an approval came before the call { #sealed-approvals }

Turn on sealing when a customer must be able to check that a person approved a
connector call before it ran, without trusting dac-plane's own clock. Each
approval, and each result of a call it authorized, is then time-stamped by an
RFC 3161 time-stamping authority (TSA) you choose. The token proves that the
approval existed no later than the TSA's time.

1. Give every replica the TSAs and the roots their tokens chain to, in
   `DAC_SEALING_TSA_URLS` and `DAC_SEALING_TRUST_ANCHORS_FILE`
   ([configuration](../reference/configuration.md)). The TSAs are tried in
   order; list a second one so an outage at the first does not hold calls.
2. Turn sealing on for the tenant with
   [`set-sealing`](../reference/cli.md#set-sealing):
   `best_effort` to record seals without ever holding a call, or `required`
   to hold each approved call until its approval is sealed. `set-sealing`
   refuses either mode when the TSAs are not configured, and a replica
   without them refuses to start while a tenant seals.

A seal is requested after the approval is committed, so no request waits on
the TSA. With `required`, a call approved while every TSA is down waits for
its seal and is not counted as used; if the approval expires first, the call
is refused, and the agent's next call asks for a new approval. An approval
whose seal will never verify is handled the same way. Calls that run on a
standing `always`
permission involve no approval and are not sealed.

## What each attempt has been exposed to { #attempt-exposure }

dac-plane records, for each attempt, what reached it that it cannot vouch for
([ADR-0036](https://github.com/dac-plane/dac-plane/blob/main/docs/adr/0036-decide-connector-calls-on-attempt-exposure.md)).
The record is append-only and kept at two levels that are never merged:

- **Observed**: each connector result, recorded by its digest in the
  transaction that stores the result, before the agent receives it. The
  result's content is never copied into the record. A result withheld from
  the agent, for example after its grant is revoked, is recorded too. So is a
  brief its submitter [declared](#external-content) to carry third-party
  content.
- **Unknown**: what dac-plane cannot see. Every new attempt records its brief
  and the channels into it: sandbox reads, hosted model tools, local
  execution, the runtime host's egress and the environment's network. Some can
  be [closed](#closed-channels); the rest stay unknown.

An attempt restarted from another's recovery context by a migration carries
that attempt's record with it. A reworked attempt starts from the brief alone,
so it carries nothing from the attempt before it but the brief's declaration.
Sub-agents share their
attempt's record.

Each connector decision records how far into the record it read, and what an
exposure rule would have made of it. With no rules, grants and policy decide
calls as before.

Recording starts once the database is migrated to schema 26. An attempt that
started earlier is first recorded with a `before_recording` entry, so what it
received before then is never taken as absent. The task's events announce each
entry by its kind and level only (see [events](surface-api.md#events)).

### Declare third-party content in a brief { #external-content }

If your product puts text from outside into a brief, such as a customer's email
or an issue body, submit the task with `external_content: true`. Over A2A, set
`metadata.dacPlaneExternalContent`. dac-plane then records the brief as
observed exposure, so an [exposure rule](#exposure-rules) on observed exposure
applies from the agent's first connector call.

The declaration can only tighten a decision. The brief also stays on the unknown
list, and leaving the declaration out says nothing about the brief: dac-plane
never treats it as trusted. Keep the field the same when you retry a
submission.

### Close a channel { #closed-channels }

dac-plane records a channel as closed only when two statements agree
([ADR-0041](https://github.com/dac-plane/dac-plane/blob/main/docs/adr/0041-close-exposure-channels-when-work-is-sent.md)):
your platform team names it in
[`DAC_CLOSED_CHANNELS`](../reference/configuration.md#dac-plane), and the
connected adapter offers the capability that covers it.

| Channel | Capability | Offered by |
|---|---|---|
| `hosted_model_tools`, `local_execution` | `sources.mediated` | Codex, when commands run in the environment |
| `environment_network` | `network.none` | No shipped adapter yet |
| `host_egress` | None | Stays unknown; the statement is recorded |

The brief and sandbox reads are never closed. Each statement is recorded with
its evidence: `declared`, or `probed` if your team ran a test of that channel
and it passed.

The channel closes when the attempt's work is sent, and the work goes only to a
connection that offered the capability. So does everything sent later, such as
an answer to the agent's question. If an adapter without the capability connects
while the attempt is still running, or is the only one left to send to, the
channel is unknown again for the rest of that attempt.

## Ask before an exposed agent acts { #exposure-rules }

Text an agent reads can try to steer it. An exposure rule makes dac-plane ask a
person, or refuse, when an attempt that has read such text makes a connector
call. Rules are part of the tenant's policy, set by your platform team with
[`set-policy`](../reference/cli.md#set-policy), one action at a time. A rule
can only tighten a decision, never loosen it.

Use `ask` on observed exposure for actions that send data out of your company,
such as posting a comment or sending mail. The call then runs without asking
until the agent has received a connector result, and needs an approval after
that. If the brief was [declared](#external-content) to carry third-party
content, the first call needs one too. Leave the rest on `monitor`. An `ask` on unknown exposure asks on every
call of that action, because the brief and sandbox reads are always unknown. To
ask only when a channel you expect to be closed is not, list that channel in
`unknown_channels`.

Before you enforce a rule,
[count the approvals it would add](../operate/index.md#exposure-monitoring).

The approval lists why it was raised: the connection, tool and operation of each
result the attempt received, a brief declared to carry third-party content, and
each unseen channel the rule covers. It never
includes the results' content. An approval covers that one call; the next one
asks again.

The policy or the attempt's record can change while a call waits for approval.
dac-plane checks the waiting call again while the agent's request is open, for
up to two minutes, and after that when the agent retries the same tool with the
same arguments. If a `deny` rule now applies, it cancels the approval and
refuses the call. If the policy no longer asks, it cancels the approval and
runs the call. Without a retry, the approval stays open until someone decides
it or it expires, ten minutes after it was raised.

## Deployment controls { #runtime-network-boundary }

Allow the GitHub connector to reach GitHub, and the web search connector to
reach your search service. Each also needs dac-plane and, if it uses client
credentials, the token issuer. Restrict the runtime host to dac-plane
and what its adapter needs: your model provider, the token issuer, the
artifact store and the environment's exec-servers. Keep agent commands in an
environment with no internet access. Configure this in your deployment
firewall or egress proxy; the reference pilot stack
[confines its runtime adapter](../deploy/index.md#runtime-confinement) this
way.
Before onboarding employees, verify that an agent can use GitHub through its
grant and that a direct GitHub request from the runtime host is blocked.

Each dac-plane replica limits connector calls per tenant: 100 gateway requests
per second out of 400 for the replica, and 16 calls open at once out of 64.
When the replica's requests are spent, each tenant is still admitted up to its
fair share of them, so other tenants cannot lock it out. A call waiting
for an approval holds its place. A request without a valid gateway token is
refused before it counts, so it cannot use a tenant's limits. When a limit is
reached the gateway answers `429`, and the call can be retried.

Product teams implementing these screens can use the
[connections and grants API reference](surface-api.md#connections-and-grants).
