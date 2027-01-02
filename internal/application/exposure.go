package application

import (
	"context"
	"slices"
	"time"

	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

// startChannels are the channels into every attempt that dac-plane cannot
// see (ADR-0036). Each is recorded as unknown; CloseChannels may close some
// when the attempt's work is sent. Sandbox reads are never closed.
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
// transaction that inserts it. declared adds the submitter's statement that the
// brief carries third-party content, as observed exposure. The brief's unknown
// entry stays, so a declaration can only add to what a rule matches.
//
// Before the exposure schema it records nothing (ADR-0011), and refuses a
// declaration instead of losing it.
func RecordAttemptStart(ctx context.Context, u *store.UnitOfWork, tenant ids.TenantID, attempt ids.AttemptID, declared bool, at time.Time) error {
	available, err := store.ExposureSchemaAvailable(ctx, u)
	if err != nil {
		return err
	}
	if !available {
		if declared {
			return ErrSchemaUnavailable
		}
		return nil
	}
	entries := startExposure()
	if declared {
		entries = append(entries, store.Exposure{Level: store.ExposureObserved, Kind: store.ExposureBrief})
	}
	_, err = store.AppendExposure(ctx, u, tenant, attempt, at, entries...)
	return err
}

// briefDeclared reports whether the attempt's record holds the submitter's
// declaration about the brief, its own or carried from an earlier attempt.
func briefDeclared(ctx context.Context, u *store.UnitOfWork, tenant ids.TenantID, attempt ids.AttemptID) (bool, error) {
	available, err := store.ExposureSchemaAvailable(ctx, u)
	if err != nil || !available {
		return false, err
	}
	seq, err := store.LatestExposure(ctx, u, tenant, attempt)
	if err != nil {
		return false, err
	}
	origins, err := store.ListExposureOrigins(ctx, u, tenant, attempt, seq)
	return slices.ContainsFunc(origins, func(o store.ExposureOrigin) bool {
		return o.Level == store.ExposureObserved && o.Kind == store.ExposureBrief
	}), err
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

// exposureView is what one connector decision reads of its attempt's
// exposure. seq is zero before the exposure schema, and rules false before the
// rules schema, when no tenant can have a rule (ADR-0011).
type exposureView struct {
	seq     uint64
	rules   bool
	reading identity.ExposureReading
}

// readExposure returns what a connector decision on the attempt reads. The
// caller holds the attempt's row lock, so no row numbered at or below the
// view's sequence number can commit later.
func readExposure(ctx context.Context, u *store.UnitOfWork, tenant ids.TenantID, attempt ids.AttemptID, at time.Time) (exposureView, error) {
	var view exposureView
	available, err := store.ExposureSchemaAvailable(ctx, u)
	if err != nil || !available {
		return view, err
	}
	if view.seq, err = ensureExposure(ctx, u, tenant, attempt, at); err != nil {
		return view, err
	}
	if view.rules, err = store.ExposureRulesAvailable(ctx, u); err != nil || !view.rules {
		return view, err
	}
	origins, err := store.ListExposureOrigins(ctx, u, tenant, attempt, view.seq)
	if err != nil {
		return view, err
	}
	for _, o := range origins {
		if o.Level == store.ExposureObserved {
			view.reading.Observed = true
		} else {
			view.reading.Unknown = append(view.reading.Unknown, unknownChannel(o))
		}
	}
	return view, nil
}

// unknownChannel names an unknown origin as the tenant's rules do, where the
// brief is a channel like the others.
func unknownChannel(o store.ExposureOrigin) identity.ExposureChannel {
	if o.Kind == store.ExposureBrief {
		return identity.ChannelBrief
	}
	return identity.ExposureChannel(o.Channel)
}

// ExposureReason is one source behind an approval an exposure rule asked for:
// an observed connector result, a brief declared to carry third-party content,
// or a channel dac-plane cannot see. It carries no content.
type ExposureReason struct {
	Level      store.ExposureLevel
	Channel    identity.ExposureChannel
	Connection ids.ConnectionID
	Tool       string
	Operation  ids.OperationID
}

// exposureReasons returns each source that matched a rule which asked for the
// call's approval, as the decision that opened the call read them. Rows are
// append-only, so the reasons do not change while the approval waits.
func exposureReasons(ctx context.Context, q store.Querier, call store.ConnectorCall) ([]ExposureReason, error) {
	recorded, err := store.GetCallExposure(ctx, q, call.Tenant, call.Operation)
	if err != nil || recorded.Rules == nil {
		return nil, err
	}
	observed, unknown := recorded.Rules.OnObserved, recorded.Rules.OnUnknown
	if !observed.Asks() && !unknown.Asks() {
		return nil, nil
	}
	origins, err := store.ListExposureOrigins(ctx, q, call.Tenant, call.Attempt, recorded.Seq)
	if err != nil {
		return nil, err
	}
	var out []ExposureReason
	seen := map[ExposureReason]bool{}
	for _, o := range origins {
		reason := ExposureReason{Level: o.Level, Connection: o.Connection, Tool: o.Tool, Operation: o.Operation}
		matched := observed.Asks()
		if o.Kind == store.ExposureBrief {
			reason.Channel = identity.ChannelBrief
		}
		if o.Level == store.ExposureUnknown {
			reason.Channel = unknownChannel(o)
			matched = unknown.Asks() && unknown.MatchesChannel(reason.Channel)
		}
		// An attempt and the recovery context it received share channels.
		if matched && !seen[reason] {
			seen[reason] = true
			out = append(out, reason)
		}
	}
	return out, nil
}

// toolDeclarations asks connectors which tools they declare read_only, and
// remembers what they said.
type toolDeclarations struct {
	ports    ConnectorPorts
	readOnly map[declaredTool]bool
}

type declaredTool struct {
	connection ids.ConnectionID
	tool       string
}

// connectorToolReadOnly reports whether the connector declares tool read_only.
// It is asked only when the tenant's policy lists the action class as a read,
// since the flag alone exempts nothing, and only for a connection of the
// task's owner. A connector that cannot answer has declared nothing, so the
// call counts as effectful. It holds no lock while it waits for the connector.
func connectorToolReadOnly(ctx context.Context, pool *pgxpool.Pool, tools *toolDeclarations, tenant ids.TenantID, attempt ids.AttemptID, connection ids.ConnectionID, tool string) (bool, error) {
	if tools == nil {
		return false, nil
	}
	policy, err := store.GetPolicy(ctx, pool, tenant)
	if err != nil || !slices.Contains(policy.Exposure.Reads, lifecycle.ConnectorAction(tool)) {
		return false, err
	}
	key := declaredTool{connection, tool}
	if readOnly, asked := tools.readOnly[key]; asked {
		return readOnly, nil
	}
	a, err := store.GetAttempt(ctx, pool, tenant, attempt)
	if err != nil {
		return false, err
	}
	task, err := store.GetTask(ctx, pool, tenant, a.Task)
	if err != nil {
		return false, err
	}
	c, err := store.GetConnection(ctx, pool, tenant, connection)
	if err != nil || c.Owner != task.Owner || c.State != lifecycle.ConnectionActive {
		return false, err
	}
	catalogue, err := connectorTools(ctx, tools.ports, c, time.Now().UTC())
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	tools.readOnly[key] = err == nil && slices.ContainsFunc(catalogue.Tools, func(t contracts.ConnectorTool) bool { return t.Name == tool && t.ReadOnly })
	return tools.readOnly[key], nil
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
	// A channel closed in the source let nothing through to carry.
	for _, r := range store.CurrentExposure(rows) {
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
