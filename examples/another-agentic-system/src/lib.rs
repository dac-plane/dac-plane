//! Agent record provisioning through dac-plane's public Surface API v1.

mod discovery;

pub use discovery::{A2aDiscovery, A2aRoute, DiscoveryError};

use std::time::Duration;

use reqwest::header::{CONTENT_TYPE, ETAG, HeaderValue, IF_MATCH, LINK};
use reqwest::{Certificate, Client, Method, Response, StatusCode, Url, redirect::Policy};
use secrecy::{ExposeSecret, SecretString};
use serde::{Deserialize, Serialize};
use thiserror::Error;
use uuid::Uuid;

/// A complete agent profile. Revisions replace the whole profile.
#[derive(Deserialize, Serialize)]
pub struct Profile {
    /// Unique name among active agents in the tenant.
    pub name: String,
    /// The agent's purpose.
    pub role: String,
    /// Private standing instructions.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub instructions: String,
    /// Registered default runtime.
    pub provider_id: Uuid,
    /// Registered default environment.
    pub environment_provider_id: Uuid,
}

/// A current or historical agent profile.
#[derive(Deserialize)]
pub struct AgentRevision {
    /// Tenant that holds the agent.
    pub tenant_id: Uuid,
    /// Stable record identifier.
    pub agent_id: Uuid,
    /// Profile revision, unchanged by retirement.
    pub revision: u32,
    /// Instructions and provider defaults for this revision.
    #[serde(flatten)]
    pub profile: Profile,
}

/// The current agent record and its write precondition.
pub struct AgentSnapshot {
    /// Current profile revision.
    pub revision: AgentRevision,
    /// Current lifecycle state.
    pub state: AgentState,
    /// The account fixed at creation, visible only to the creator.
    pub billing_account: Option<SecretString>,
    /// Pass this exact ETag on versioned writes.
    pub etag: HeaderValue,
    /// Card advertised by the Surface API, if enabled. Authenticate to it only
    /// after checking that it belongs to the deployment's configured A2A origin.
    pub card_url: Option<Url>,
}

/// Whether dac-plane accepts new tasks for the agent record.
#[derive(Debug, Clone, Copy, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
pub enum AgentState {
    /// Available for task delegation.
    Active,
    /// New work is paused. Accepted work and discovery remain available.
    Suspended,
    /// Closed to new delegation. Existing history remains readable.
    Retired,
}

#[derive(Deserialize)]
struct CurrentAgent {
    #[serde(flatten)]
    revision: AgentRevision,
    state: AgentState,
    billing_account: Option<String>,
}

#[derive(Serialize)]
struct CreateAgent<'a> {
    #[serde(flatten)]
    profile: &'a Profile,
    #[serde(skip_serializing_if = "Option::is_none")]
    billing_account: Option<&'a str>,
}

/// Surface API client error. It never includes an upstream response body.
#[derive(Debug, Error)]
pub enum Error {
    /// The base must be an HTTPS origin without user info, query, or fragment.
    #[error("dac-plane Surface API requires an HTTPS origin")]
    InvalidOrigin,
    /// Request construction, transport, or response decoding failed.
    #[error("dac-plane Surface API request failed")]
    Transport(#[source] reqwest::Error),
    /// The Surface API returned an unexpected status.
    #[error("dac-plane Surface API returned {0}")]
    Status(StatusCode),
    /// The current agent response did not provide a write precondition.
    #[error("dac-plane agent response omitted its ETag")]
    MissingEtag,
}

impl From<reqwest::Error> for Error {
    fn from(error: reqwest::Error) -> Self {
        Self::Transport(error.without_url())
    }
}

/// An agent-management client confined to one Surface API origin and tenant.
pub struct AgentClient {
    origin: Url,
    tenant: Uuid,
    http: Client,
}

impl AgentClient {
    /// Build the client from an HTTPS origin and an optional deployment CA.
    pub fn new(
        origin: Url,
        tenant: Uuid,
        timeout: Duration,
        ca: Option<Certificate>,
    ) -> Result<Self, Error> {
        if !is_https_origin(&origin) {
            return Err(Error::InvalidOrigin);
        }
        let http = Client::builder()
            .https_only(true)
            .redirect(Policy::none())
            .timeout(timeout)
            .tls_certs_merge(ca)
            .build()?;
        Ok(Self {
            origin,
            tenant,
            http,
        })
    }

    /// Use a tenant-bound Surface API access token for this operation sequence.
    pub fn session<'a>(&'a self, token: &'a SecretString) -> AgentSession<'a> {
        AgentSession {
            client: self,
            token,
        }
    }
}

fn is_https_origin(url: &Url) -> bool {
    url.scheme() == "https"
        && url.path() == "/"
        && url.host_str().is_some()
        && url.username().is_empty()
        && url.password().is_none()
        && url.query().is_none()
        && url.fragment().is_none()
}

/// Agent record operations authorized by one bearer.
pub struct AgentSession<'a> {
    client: &'a AgentClient,
    token: &'a SecretString,
}

impl AgentSession<'_> {
    /// Create an agent. Reuse the operation key and profile when retrying.
    pub async fn create(
        &self,
        operation_key: &str,
        profile: &Profile,
    ) -> Result<AgentSnapshot, Error> {
        self.create_agent(operation_key, profile, None).await
    }

    /// Create an agent with an immutable billing account. Reuse the same key, profile and
    /// account on retries.
    pub async fn create_with_billing_account(
        &self,
        operation_key: &str,
        profile: &Profile,
        billing_account: &SecretString,
    ) -> Result<AgentSnapshot, Error> {
        self.create_agent(
            operation_key,
            profile,
            Some(billing_account.expose_secret()),
        )
        .await
    }

    async fn create_agent(
        &self,
        operation_key: &str,
        profile: &Profile,
        billing_account: Option<&str>,
    ) -> Result<AgentSnapshot, Error> {
        let response = self
            .request(Method::POST, "")
            .header("Idempotency-Key", operation_key)
            .json(&CreateAgent {
                profile,
                billing_account,
            })
            .send()
            .await?;
        snapshot(response, StatusCode::CREATED).await
    }

    /// Read the current record and its ETag.
    pub async fn read(&self, agent: Uuid) -> Result<AgentSnapshot, Error> {
        let response = self
            .request(Method::GET, &format!("/{agent}"))
            .send()
            .await?;
        snapshot(response, StatusCode::OK).await
    }

    /// Replace a profile using the ETag of the version read by the caller.
    pub async fn revise(
        &self,
        agent: Uuid,
        etag: &HeaderValue,
        operation_key: &str,
        profile: &Profile,
    ) -> Result<AgentSnapshot, Error> {
        let response = self
            .request(Method::PUT, &format!("/{agent}"))
            .header("Idempotency-Key", operation_key)
            .header(IF_MATCH, etag)
            .json(profile)
            .send()
            .await?;
        snapshot(response, StatusCode::OK).await
    }

    /// Read the profile pinned to an earlier revision.
    pub async fn revision(&self, agent: Uuid, revision: u32) -> Result<AgentRevision, Error> {
        let response = self
            .request(Method::GET, &format!("/{agent}/revisions/{revision}"))
            .send()
            .await?;
        Ok(expect(response, StatusCode::OK)?.json().await?)
    }

    /// Pause new delegation at the observed version. Replay with the original key and ETag.
    pub async fn suspend(
        &self,
        agent: Uuid,
        etag: &HeaderValue,
        operation_key: &str,
    ) -> Result<AgentSnapshot, Error> {
        self.change_state(agent, etag, operation_key, "suspend")
            .await
    }

    /// Allow new delegation at the observed version. Replay with the original key and ETag.
    pub async fn resume(
        &self,
        agent: Uuid,
        etag: &HeaderValue,
        operation_key: &str,
    ) -> Result<AgentSnapshot, Error> {
        self.change_state(agent, etag, operation_key, "resume")
            .await
    }

    /// Retire a record at the version observed by the caller.
    pub async fn retire(
        &self,
        agent: Uuid,
        etag: &HeaderValue,
        operation_key: &str,
    ) -> Result<AgentSnapshot, Error> {
        self.change_state(agent, etag, operation_key, "retire")
            .await
    }

    async fn change_state(
        &self,
        agent: Uuid,
        etag: &HeaderValue,
        operation_key: &str,
        action: &str,
    ) -> Result<AgentSnapshot, Error> {
        let response = self
            .request(Method::POST, &format!("/{agent}/{action}"))
            .header("Idempotency-Key", operation_key)
            .header(IF_MATCH, etag)
            .header(CONTENT_TYPE, "application/json")
            .body("{}")
            .send()
            .await?;
        snapshot(response, StatusCode::OK).await
    }

    fn request(&self, method: Method, suffix: &str) -> reqwest::RequestBuilder {
        let mut url = self.client.origin.clone();
        url.set_path(&format!(
            "/v1/tenants/{}/agents{suffix}",
            self.client.tenant
        ));
        self.client
            .http
            .request(method, url)
            .bearer_auth(self.token.expose_secret())
    }
}

fn expect(response: Response, expected: StatusCode) -> Result<Response, Error> {
    let status = response.status();
    if status == expected {
        Ok(response)
    } else {
        Err(Error::Status(status))
    }
}

async fn snapshot(response: Response, expected: StatusCode) -> Result<AgentSnapshot, Error> {
    let response = expect(response, expected)?;
    let etag = response
        .headers()
        .get(ETAG)
        .cloned()
        .ok_or(Error::MissingEtag)?;
    let card_url = response.headers().get_all(LINK).iter().find_map(card_link);
    let current: CurrentAgent = response.json().await?;
    Ok(AgentSnapshot {
        revision: current.revision,
        state: current.state,
        billing_account: current.billing_account.map(SecretString::from),
        etag,
        card_url,
    })
}

fn card_link(value: &HeaderValue) -> Option<Url> {
    let value = value.to_str().ok()?;
    let target = value
        .strip_prefix('<')?
        .strip_suffix(">; rel=\"https://dac-plane.dev/relations/a2a-agent-card\"")?;
    let url = Url::parse(target).ok()?;
    (url.scheme() == "https"
        && url.host_str().is_some()
        && url.username().is_empty()
        && url.password().is_none()
        && url.query().is_none()
        && url.fragment().is_none())
    .then_some(url)
}
