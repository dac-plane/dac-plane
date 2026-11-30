use std::time::Duration;

use reqwest::{Certificate, Client, Response, StatusCode, Url, redirect::Policy};
use secrecy::{ExposeSecret, SecretString};
use serde::Deserialize;
use thiserror::Error;
use uuid::Uuid;

use crate::{AgentSnapshot, AgentState, is_https_origin};

const MAX_RESPONSE: usize = 64 * 1024;

/// An authenticated discovery client for a single deployed A2A gateway.
pub struct A2aDiscovery {
    origin: Url,
    http: Client,
}

/// The validated card and JSON-RPC endpoints. Contains no credentials.
#[derive(Debug, PartialEq, Eq)]
pub struct A2aRoute {
    /// Authenticated card URL.
    pub card_url: Url,
    /// Authenticated A2A 1.0 JSON-RPC URL.
    pub rpc_url: Url,
}

/// Discovery failed before the route could be marked ready.
#[derive(Debug, Error)]
pub enum DiscoveryError {
    /// The configured A2A base must be an HTTPS origin.
    #[error("A2A discovery requires an HTTPS origin")]
    InvalidOrigin,
    /// No active agent record matches the supplied binding.
    #[error("the agent record does not match the active binding")]
    InactiveBinding,
    /// The discovery link does not match the configured origin and record.
    #[error("the agent record does not advertise the expected A2A card URL")]
    InvalidCardUrl,
    /// The card did not advertise the expected A2A 1.0 interface.
    #[error("the agent card did not advertise the expected A2A 1.0 JSON-RPC interface")]
    InvalidInterface,
    /// The RPC endpoint did not answer the read-only probe as expected.
    #[error("the A2A JSON-RPC endpoint did not answer the readiness probe")]
    InvalidProbe,
    /// The HTTP endpoint returned an unexpected status.
    #[error("A2A discovery returned HTTP {0}")]
    HttpStatus(StatusCode),
    /// An HTTP request or response failed.
    #[error("A2A discovery request failed")]
    Transport(#[source] reqwest::Error),
    /// A response exceeded the discovery payload limit.
    #[error("A2A discovery response exceeded 64 KiB")]
    ResponseTooLarge,
}

impl From<reqwest::Error> for DiscoveryError {
    fn from(error: reqwest::Error) -> Self {
        Self::Transport(error.without_url())
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Card {
    supported_interfaces: Vec<Interface>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Interface {
    url: String,
    protocol_binding: String,
    protocol_version: String,
}

#[derive(Deserialize)]
struct Probe {
    jsonrpc: String,
    id: u8,
    error: ProbeError,
}

#[derive(Deserialize)]
struct ProbeError {
    code: i32,
}

impl A2aDiscovery {
    /// Build a discovery client with its own TLS roots and request timeout.
    pub fn new(
        origin: Url,
        timeout: Duration,
        ca: Option<Certificate>,
    ) -> Result<Self, DiscoveryError> {
        if !is_https_origin(&origin) {
            return Err(DiscoveryError::InvalidOrigin);
        }
        let http = Client::builder()
            .https_only(true)
            .redirect(Policy::none())
            .timeout(timeout)
            .tls_certs_merge(ca)
            .build()?;
        Ok(Self { origin, http })
    }

    /// Verify a card and its RPC endpoint for the tenant and agent in a trusted
    /// binding. The bearer is used only on the configured origin and these
    /// two exact paths. The probe makes no task or lifecycle changes.
    pub async fn verify(
        &self,
        tenant: Uuid,
        agent: Uuid,
        snapshot: &AgentSnapshot,
        token: &SecretString,
    ) -> Result<A2aRoute, DiscoveryError> {
        if snapshot.state != AgentState::Active
            || snapshot.revision.tenant_id != tenant
            || snapshot.revision.agent_id != agent
        {
            return Err(DiscoveryError::InactiveBinding);
        }
        let path = format!("/a2a/v1/tenants/{tenant}/agents/{agent}");
        let mut card_url = self.origin.clone();
        card_url.set_path(&format!("{path}/.well-known/agent-card.json"));
        let mut rpc_url = self.origin.clone();
        rpc_url.set_path(&format!("{path}/rpc"));
        if snapshot.card_url.as_ref() != Some(&card_url) {
            return Err(DiscoveryError::InvalidCardUrl);
        }

        let response = self
            .http
            .get(card_url.clone())
            .bearer_auth(token.expose_secret())
            .send()
            .await?;
        check_interface(&read_response(response).await?, &rpc_url)?;

        let response = self
            .http
            .post(rpc_url.clone())
            .bearer_auth(token.expose_secret())
            .header("A2A-Version", "1.0")
            .json(&serde_json::json!({
                "jsonrpc": "2.0",
                "id": 1,
                "method": "GetTask",
                "params": {"id": "00000000-0000-7000-8000-000000000000", "historyLength": 0},
            }))
            .send()
            .await?;
        let probe: Probe = serde_json::from_slice(&read_response(response).await?)
            .map_err(|_| DiscoveryError::InvalidProbe)?;
        if probe.jsonrpc != "2.0" || probe.id != 1 || probe.error.code != -32001 {
            return Err(DiscoveryError::InvalidProbe);
        }
        Ok(A2aRoute { card_url, rpc_url })
    }
}

fn check_interface(body: &[u8], rpc_url: &Url) -> Result<(), DiscoveryError> {
    let card: Card = serde_json::from_slice(body).map_err(|_| DiscoveryError::InvalidInterface)?;
    if !matches!(card.supported_interfaces.as_slice(), [interface]
        if interface.url == rpc_url.as_str()
            && interface.protocol_binding == "JSONRPC"
            && interface.protocol_version == "1.0")
    {
        return Err(DiscoveryError::InvalidInterface);
    }
    Ok(())
}

async fn read_response(mut response: Response) -> Result<Vec<u8>, DiscoveryError> {
    if response.status() != StatusCode::OK {
        return Err(DiscoveryError::HttpStatus(response.status()));
    }
    let mut body = Vec::new();
    while let Some(chunk) = response.chunk().await? {
        if chunk.len() > MAX_RESPONSE - body.len() {
            return Err(DiscoveryError::ResponseTooLarge);
        }
        body.extend_from_slice(&chunk);
    }
    Ok(body)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rejects_cards_that_could_route_the_bearer_elsewhere() {
        let target = "https://a2a.example/expected/rpc";
        let url = Url::parse(target).expect("valid test URL");
        let card = |rpc: &str, version: &str| {
            serde_json::json!({"supportedInterfaces": [{
                "url": rpc, "protocolBinding": "JSONRPC", "protocolVersion": version,
            }]})
            .to_string()
        };
        assert!(check_interface(card(target, "1.0").as_bytes(), &url).is_ok());
        for body in [
            card("https://other.example/expected/rpc", "1.0"),
            card("https://a2a.example/another/rpc", "1.0"),
            card(target, "0.3"),
            r#"{"supportedInterfaces":[]}"#.to_owned(),
        ] {
            assert!(matches!(
                check_interface(body.as_bytes(), &url),
                Err(DiscoveryError::InvalidInterface)
            ));
        }
    }
}
