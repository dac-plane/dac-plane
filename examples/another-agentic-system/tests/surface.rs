//! Provisioning acceptance tests against the public HTTPS Surface API.

use std::{env, fs, time::Duration};

use orch_provisioner_dac_plane::{
    A2aDiscovery, AgentClient, AgentState, DiscoveryError, Error, Profile,
};
use reqwest::{Certificate, StatusCode, Url};
use secrecy::{ExposeSecret, SecretString};
use uuid::Uuid;

#[test]
fn refuses_an_origin_that_could_expose_or_override_the_surface_path() {
    for origin in [
        "http://127.0.0.1",
        "https://operator:password@127.0.0.1",
        "https://127.0.0.1/v1",
        "https://127.0.0.1/?token=example",
        "https://127.0.0.1/#fragment",
    ] {
        let parsed = Url::parse(origin).expect("well-formed test URL");
        let result = AgentClient::new(parsed, Uuid::nil(), Duration::from_secs(5), None);
        assert!(matches!(result, Err(Error::InvalidOrigin)), "{origin}");
    }
}

#[tokio::test]
#[ignore = "requires a reachable HTTPS Surface API and a provisioned service principal"]
async fn provision_agent_record() -> Result<(), Box<dyn std::error::Error>> {
    let origin = Url::parse(&env::var("DAC_187_SURFACE_URL")?)?;
    let tenant = env::var("DAC_187_TENANT")?.parse()?;
    let other_tenant = env::var("DAC_187_OTHER_TENANT")?.parse()?;
    let ca = Certificate::from_pem(&fs::read(env::var("DAC_187_SURFACE_CA")?)?)?;
    let token = SecretString::from(env::var("DAC_187_SURFACE_TOKEN")?);
    let other_token = SecretString::from(env::var("DAC_187_OTHER_TOKEN")?);
    let client = AgentClient::new(
        origin.clone(),
        tenant,
        Duration::from_secs(10),
        Some(ca.clone()),
    )?;
    let session = client.session(&token);
    let create_key = Uuid::now_v7().to_string();
    let mut profile = Profile {
        name: format!("Provisioning check {create_key}"),
        role: "Reviews the submitted work".into(),
        instructions: "Keep the findings brief.".into(),
        provider_id: env::var("DAC_187_RUNTIME")?.parse()?,
        environment_provider_id: env::var("DAC_187_ENVIRONMENT")?.parse()?,
    };

    let account = SecretString::from("billing/fixture-owner");
    let created = session
        .create_with_billing_account(&create_key, &profile, &account)
        .await?;
    let agent = created.revision.agent_id;
    assert_eq!(created.revision.tenant_id, tenant);
    assert_eq!(created.revision.revision, 1);
    assert_eq!(created.state, AgentState::Active);
    assert_eq!(
        session
            .create_with_billing_account(&create_key, &profile, &account)
            .await?
            .revision
            .agent_id,
        agent
    );
    let current = session.read(agent).await?;
    assert_eq!(current.etag, created.etag);
    assert_eq!(current.card_url, created.card_url);
    assert!(
        current
            .billing_account
            .as_ref()
            .is_some_and(|stored| stored.expose_secret() == account.expose_secret())
    );
    assert!(
        client
            .session(&other_token)
            .read(agent)
            .await?
            .billing_account
            .is_none()
    );
    assert!(matches!(
        session
            .create_with_billing_account(
                &create_key,
                &profile,
                &SecretString::from("billing/other-owner")
            )
            .await,
        Err(Error::Status(StatusCode::UNPROCESSABLE_ENTITY))
    ));
    let discovery = if let Ok(card_origin) = env::var("DAC_187_A2A_ORIGIN") {
        let expected = Url::parse(&format!(
            "{}/a2a/v1/tenants/{tenant}/agents/{agent}/.well-known/agent-card.json",
            card_origin.trim_end_matches('/')
        ))?;
        assert_eq!(created.card_url.as_ref(), Some(&expected));
        if let Ok(path) = env::var("DAC_187_A2A_CA") {
            let gateway_ca = Certificate::from_pem(&fs::read(path)?)?;
            let probe = A2aDiscovery::new(
                Url::parse(&card_origin)?,
                Duration::from_secs(10),
                Some(gateway_ca),
            )?;
            let route = probe.verify(tenant, agent, &current, &token).await?;
            assert_eq!(route.card_url, expected);
            assert!(
                route
                    .rpc_url
                    .path()
                    .ends_with(&format!("/agents/{agent}/rpc"))
            );
            assert!(matches!(
                probe.verify(other_tenant, agent, &current, &token).await,
                Err(DiscoveryError::InactiveBinding)
            ));
            let invalid = SecretString::from("invalid.test.bearer");
            assert!(matches!(
                probe.verify(tenant, agent, &current, &invalid).await,
                Err(DiscoveryError::HttpStatus(StatusCode::UNAUTHORIZED))
            ));
            Some(probe)
        } else {
            None
        }
    } else {
        None
    };

    profile.instructions = "Use a numbered list.".into();
    assert!(matches!(
        session
            .create_with_billing_account(&create_key, &profile, &account)
            .await,
        Err(Error::Status(StatusCode::UNPROCESSABLE_ENTITY))
    ));
    let revised = session
        .revise(
            agent,
            &current.etag,
            &format!("{create_key}-revision-2"),
            &profile,
        )
        .await?;
    assert_eq!(revised.revision.revision, 2);
    assert_eq!(revised.card_url, created.card_url);
    assert_eq!(
        session.revision(agent, 1).await?.profile.instructions,
        "Keep the findings brief."
    );
    assert_eq!(
        session.revision(agent, 2).await?.profile.instructions,
        "Use a numbered list."
    );

    assert!(matches!(
        session
            .retire(agent, &created.etag, &format!("{create_key}-stale-retire"))
            .await,
        Err(Error::Status(StatusCode::PRECONDITION_FAILED))
    ));
    assert!(matches!(
        client
            .session(&other_token)
            .retire(agent, &revised.etag, &format!("{create_key}-wrong-owner"))
            .await,
        Err(Error::Status(StatusCode::FORBIDDEN))
    ));
    let foreign = AgentClient::new(origin, other_tenant, Duration::from_secs(10), Some(ca))?;
    assert!(matches!(
        foreign.session(&token).read(agent).await,
        Err(Error::Status(StatusCode::UNAUTHORIZED))
    ));
    assert!(matches!(
        session.read(Uuid::now_v7()).await,
        Err(Error::Status(StatusCode::NOT_FOUND))
    ));

    let suspend_key = format!("{create_key}-suspend");
    assert!(matches!(
        client
            .session(&other_token)
            .suspend(agent, &revised.etag, &suspend_key)
            .await,
        Err(Error::Status(StatusCode::FORBIDDEN))
    ));
    let suspended = session.suspend(agent, &revised.etag, &suspend_key).await?;
    assert_eq!(suspended.state, AgentState::Suspended);
    assert_eq!(suspended.card_url, created.card_url);
    assert_eq!(suspended.revision.revision, revised.revision.revision);
    assert_eq!(
        session
            .suspend(agent, &revised.etag, &suspend_key)
            .await?
            .etag,
        suspended.etag
    );
    assert!(matches!(
        session
            .resume(agent, &revised.etag, &format!("{create_key}-stale-resume"))
            .await,
        Err(Error::Status(StatusCode::PRECONDITION_FAILED))
    ));
    let resume_key = format!("{create_key}-resume");
    let resumed = session.resume(agent, &suspended.etag, &resume_key).await?;
    assert_eq!(resumed.state, AgentState::Active);
    assert_eq!(resumed.revision.agent_id, agent);
    assert_eq!(resumed.card_url, created.card_url);
    assert_eq!(
        session
            .resume(agent, &suspended.etag, &resume_key)
            .await?
            .etag,
        resumed.etag
    );
    if let Some(probe) = &discovery {
        probe.verify(tenant, agent, &resumed, &token).await?;
    }
    let retired = session
        .retire(agent, &resumed.etag, &format!("{create_key}-retire"))
        .await?;
    assert_eq!(retired.state, AgentState::Retired);
    assert!(retired.card_url.is_none());
    assert_eq!(retired.revision.revision, 2);
    if let Some(probe) = discovery {
        assert!(matches!(
            probe.verify(tenant, agent, &revised, &token).await,
            Err(DiscoveryError::HttpStatus(StatusCode::NOT_FOUND))
        ));
        assert!(matches!(
            probe.verify(tenant, agent, &retired, &token).await,
            Err(DiscoveryError::InactiveBinding)
        ));
    }
    assert_eq!(session.read(agent).await?.state, AgentState::Retired);
    assert_eq!(
        session
            .retire(agent, &resumed.etag, &format!("{create_key}-retire"))
            .await?
            .etag,
        retired.etag
    );
    let plain = session
        .create(&format!("{create_key}-unbilled"), &profile)
        .await?;
    assert!(plain.billing_account.is_none());
    session
        .retire(
            plain.revision.agent_id,
            &plain.etag,
            &format!("{create_key}-unbilled-retire"),
        )
        .await?;
    Ok(())
}
