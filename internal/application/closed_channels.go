package application

import (
	"context"
	"slices"
	"time"

	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

// closingCapability returns the capability with which an adapter in role states
// that channels are closed, and those channels. Other roles have none.
func closingCapability(role contracts.Role) (contracts.Capability, []store.ExposureChannelName) {
	switch role {
	case contracts.RoleRuntime:
		return contracts.CapabilitySourcesMediated, []store.ExposureChannelName{store.ChannelHostedModelTools, store.ChannelLocalExecution}
	case contracts.RoleEnvironment:
		return contracts.CapabilityNetworkNone, []store.ExposureChannelName{store.ChannelEnvironmentNetwork}
	}
	return "", nil
}

// CloseChannels runs in the transaction that commits a send into an attempt: its
// start, its provision or an answer. On the first send it records as closed each channel the
// operator states is closed and port's adapter covers with its capability
// (ADR-0041); neither alone is enough. It returns the capability the serving
// connection must have negotiated, or none when no such channel is closed.
//
// On a later send, when only connections without the capability are left to
// serve a closed channel's attempt, it records the channel as unknown again.
//
// A runtime's first send also records the operator's statement about the
// host's egress, which stays unknown. The caller holds the attempt's row lock.
func CloseChannels(ctx context.Context, u *store.UnitOfWork, tenant ids.TenantID, attempt ids.AttemptID, role contracts.Role, port contracts.Port, stated identity.ClosedChannels, first bool, at time.Time) (contracts.Capability, error) {
	capability, channels := closingCapability(role)
	if capability == "" {
		return "", nil
	}
	available, err := store.ClosedChannelsAvailable(ctx, u)
	if err != nil || !available {
		return "", err
	}
	rows, err := store.ListExposure(ctx, u, tenant, attempt)
	if err != nil {
		return "", err
	}
	scoped, ok := port.(contracts.CapabilityScoped)
	capable := ok && scoped.Requiring(capability) != nil
	if reopened := reopening(rows, channels); len(reopened) != 0 {
		// Without any connection nothing is sent, so nothing reopens.
		if capable || port == nil {
			return capability, nil
		}
		_, err := store.AppendExposure(ctx, u, tenant, attempt, at, reopened...)
		return "", err
	}
	// An attempt without rows started before recording began, and what it
	// received then could have come through any channel.
	if !first || len(rows) == 0 {
		return "", nil
	}
	// A send that was not delivered is first again. A channel reopened since
	// stays unknown, and the host's egress is recorded once.
	recorded := func(channel store.ExposureChannelName) bool {
		return slices.ContainsFunc(rows, func(r store.Exposure) bool { return r.Channel == channel && r.Evidence != "" })
	}
	var entries []store.Exposure
	required := contracts.Capability("")
	if capable {
		for _, channel := range channels {
			if evidence, closed := stated[identity.ExposureChannel(channel)]; closed && !recorded(channel) {
				entries = append(entries, store.Exposure{Level: store.ExposureClosed, Kind: store.ExposureChannel, Channel: channel, Evidence: evidence})
				required = capability
			}
		}
	}
	if evidence, declared := stated[identity.ChannelHostEgress]; declared && role == contracts.RoleRuntime && !recorded(store.ChannelHostEgress) {
		entries = append(entries, store.Exposure{Level: store.ExposureUnknown, Kind: store.ExposureChannel, Channel: store.ChannelHostEgress, Evidence: evidence})
	}
	if len(entries) == 0 {
		return "", nil
	}
	_, err = store.AppendExposure(ctx, u, tenant, attempt, at, entries...)
	return required, err
}

// reopening returns an unknown entry for each of channels that is closed.
func reopening(rows []store.Exposure, channels []store.ExposureChannelName) []store.Exposure {
	var entries []store.Exposure
	for _, channel := range channels {
		if channelClosed(rows, channel) {
			entries = append(entries, store.Exposure{Level: store.ExposureUnknown, Kind: store.ExposureChannel, Channel: channel})
		}
	}
	return entries
}

// channelClosed reports whether the channel's latest row closed it.
func channelClosed(rows []store.Exposure, channel store.ExposureChannelName) bool {
	closed := false
	for _, r := range rows {
		if r.Kind == store.ExposureChannel && r.Channel == channel {
			closed = r.Level == store.ExposureClosed
		}
	}
	return closed
}

// ReopenChannels records as unknown again the closed channels of a provider's
// unfinished attempts, when one of its adapters connects without the capability
// that closed them: that adapter may serve them from now on.
func ReopenChannels(ctx context.Context, pool *pgxpool.Pool, registration contracts.ProviderRegistration, selected []contracts.Capability, at time.Time) error {
	capability, channels := closingCapability(registration.Role)
	if capability == "" || slices.Contains(selected, capability) {
		return nil
	}
	available, err := store.ClosedChannelsAvailable(ctx, pool)
	if err != nil || !available {
		return err
	}
	attempts, err := store.ListClosedChannelAttempts(ctx, pool, registration.Tenant, registration.Provider, channels)
	if err != nil {
		return err
	}
	for _, attempt := range attempts {
		if err := reopenAttempt(ctx, pool, registration.Tenant, attempt, channels, at); err != nil {
			return err
		}
	}
	return nil
}

func reopenAttempt(ctx context.Context, pool *pgxpool.Pool, tenant ids.TenantID, attempt ids.AttemptID, channels []store.ExposureChannelName, at time.Time) error {
	u, err := store.Begin(ctx, pool)
	if err != nil {
		return err
	}
	defer func() { _ = u.Rollback(ctx) }()
	if _, err := store.GetAttemptForUpdate(ctx, u, tenant, attempt); err != nil {
		return err
	}
	rows, err := store.ListExposure(ctx, u, tenant, attempt)
	if err != nil {
		return err
	}
	entries := reopening(rows, channels)
	if len(entries) == 0 {
		return nil
	}
	if _, err := store.AppendExposure(ctx, u, tenant, attempt, at, entries...); err != nil {
		return err
	}
	return u.Commit(ctx)
}
