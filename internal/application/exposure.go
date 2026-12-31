package application

import (
	"context"
	"time"

	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/ids"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
)

// startChannels are the channels into every attempt that dac-plane cannot
// see (ADR-0036). A channel is closed only by the operator's configuration
// together with the adapter's negotiated capability, which nothing offers
// yet, so each is recorded as unknown. Sandbox reads are never closed.
var startChannels = []store.ExposureChannelName{
	store.ChannelSandboxReads,
	store.ChannelHostedModelTools,
	store.ChannelLocalExecution,
	store.ChannelHostEgress,
	store.ChannelEnvironmentNetwork,
}

// startExposure is what a new attempt is exposed to before it receives
// anything: the brief, whose authorship dac-plane cannot establish, and each
// channel it cannot see.
func startExposure() []store.Exposure {
	out := []store.Exposure{{Level: store.ExposureUnknown, Kind: store.ExposureBrief}}
	for _, channel := range startChannels {
		out = append(out, store.Exposure{Level: store.ExposureUnknown, Kind: store.ExposureChannel, Channel: channel})
	}
	return out
}

// RecordAttemptStart records a new attempt's unknown exposure, in the
// transaction that inserts it. Before the exposure schema it records nothing
// (ADR-0011).
func RecordAttemptStart(ctx context.Context, u *store.UnitOfWork, tenant ids.TenantID, attempt ids.AttemptID, at time.Time) error {
	available, err := store.ExposureSchemaAvailable(ctx, u)
	if err != nil || !available {
		return err
	}
	_, err = store.AppendExposure(ctx, u, tenant, attempt, at, startExposure()...)
	return err
}

// ensureExposure returns the attempt's last exposure sequence number. An
// attempt with none started before recording began: it is first recorded with
// the before_recording channel and its unknown exposure, so whatever it
// received in that window never counts as absent. The caller holds the
// attempt's row lock.
func ensureExposure(ctx context.Context, u *store.UnitOfWork, tenant ids.TenantID, attempt ids.AttemptID, at time.Time) (uint64, error) {
	seq, err := store.LatestExposure(ctx, u, tenant, attempt)
	if err != nil || seq != 0 {
		return seq, err
	}
	entries := append([]store.Exposure{{Level: store.ExposureUnknown, Kind: store.ExposureChannel, Channel: store.ChannelBeforeRecording}}, startExposure()...)
	return store.AppendExposure(ctx, u, tenant, attempt, at, entries...)
}

// readExposure returns the exposure sequence number a connector decision on
// the attempt reads, or zero before the exposure schema. Reading changes no
// decision. The caller holds the attempt's row lock, so no row numbered at or
// below the result can commit later.
func readExposure(ctx context.Context, u *store.UnitOfWork, tenant ids.TenantID, attempt ids.AttemptID, at time.Time) (uint64, error) {
	available, err := store.ExposureSchemaAvailable(ctx, u)
	if err != nil || !available {
		return 0, err
	}
	return ensureExposure(ctx, u, tenant, attempt, at)
}

// CarryExposure records in target the exposure of the source attempt whose
// recovery context it receives: one recovery_context row per source row, at
// that row's level. The caller holds the source's row lock and inserted
// target in this transaction. Before the exposure schema it records nothing.
func CarryExposure(ctx context.Context, u *store.UnitOfWork, tenant ids.TenantID, source, target ids.AttemptID, at time.Time) error {
	available, err := store.ExposureSchemaAvailable(ctx, u)
	if err != nil || !available {
		return err
	}
	if _, err := ensureExposure(ctx, u, tenant, source, at); err != nil {
		return err
	}
	rows, err := store.ListExposure(ctx, u, tenant, source)
	if err != nil {
		return err
	}
	carried := make([]store.Exposure, 0, len(rows))
	for _, r := range rows {
		carried = append(carried, store.Exposure{Level: r.Level, Kind: store.ExposureRecoveryContext, SourceAttempt: source, SourceSeq: r.Seq})
	}
	_, err = store.AppendExposure(ctx, u, tenant, target, at, carried...)
	return err
}

// RecordConnectorExposure records a connector result as observed exposure of
// the call's attempt, in the transaction that records the result and so
// before the result is returned. It records the result's digest, never its
// content. Before the exposure schema it records nothing.
func RecordConnectorExposure(ctx context.Context, u *store.UnitOfWork, call store.ConnectorCall, result contracts.ConnectorResult, at time.Time) error {
	available, err := store.ExposureSchemaAvailable(ctx, u)
	if err != nil || !available {
		return err
	}
	if _, err := store.GetAttemptForUpdate(ctx, u, call.Tenant, call.Attempt); err != nil {
		return err
	}
	if _, err := ensureExposure(ctx, u, call.Tenant, call.Attempt, at); err != nil {
		return err
	}
	_, err = store.AppendExposure(ctx, u, call.Tenant, call.Attempt, at, store.Exposure{
		Level: store.ExposureObserved, Kind: store.ExposureConnectorResult,
		Connection: call.Connection, Tool: call.Tool, Operation: call.Operation, ResultDigest: result.OutputDigest,
	})
	return err
}
