package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
)

// exposureSchemaVersion is the first schema with attempt_exposure (ADR-0036).
// A binary serving an earlier schema during a rollout decides connector calls
// as before and records no exposure (ADR-0011).
const exposureSchemaVersion = 26

// ExposureSchemaAvailable reports whether the database records exposure.
func ExposureSchemaAvailable(ctx context.Context, q Querier) (bool, error) {
	version, err := SchemaVersion(ctx, q)
	return version >= exposureSchemaVersion, err
}

// exposureRulesSchemaVersion is the first schema with exposure rules in the
// tenant policy. Before it no tenant can have a rule, and decisions record
// only the exposure sequence they read.
const exposureRulesSchemaVersion = 27

// ExposureRulesAvailable reports whether the database stores exposure rules.
func ExposureRulesAvailable(ctx context.Context, q Querier) (bool, error) {
	version, err := SchemaVersion(ctx, q)
	return version >= exposureRulesSchemaVersion, err
}

// closedChannelsSchemaVersion is the first schema that records a channel as
// closed. Before it every channel stays unknown.
const closedChannelsSchemaVersion = 28

// ClosedChannelsAvailable reports whether the database records closed channels.
func ClosedChannelsAvailable(ctx context.Context, q Querier) (bool, error) {
	version, err := SchemaVersion(ctx, q)
	return version >= closedChannelsSchemaVersion, err
}

// ExposureLevel separates what dac-plane holds evidence of from what it
// cannot see (ADR-0036). The two levels are never merged.
type ExposureLevel string

const (
	// ExposureObserved is content dac-plane delivered to the attempt whose
	// author it cannot establish as trusted.
	ExposureObserved ExposureLevel = "observed"
	// ExposureUnknown is a channel into the attempt dac-plane cannot see.
	ExposureUnknown ExposureLevel = "unknown"
	// ExposureClosed is a channel the operator's configuration and the
	// serving adapter both state is closed (ADR-0041). It takes the channel's
	// earlier entry off the unknown list; a later entry puts it back.
	ExposureClosed ExposureLevel = "closed"
)

// ExposureKind is what an exposure entry records.
type ExposureKind string

const (
	ExposureConnectorResult ExposureKind = "connector_result"
	ExposureBrief           ExposureKind = "brief"
	ExposureRecoveryContext ExposureKind = "recovery_context"
	ExposureChannel         ExposureKind = "channel"
)

// ExposureChannelName names a channel recorded as unknown exposure.
type ExposureChannelName string

const (
	ChannelSandboxReads       = ExposureChannelName(identity.ChannelSandboxReads)
	ChannelHostedModelTools   = ExposureChannelName(identity.ChannelHostedModelTools)
	ChannelLocalExecution     = ExposureChannelName(identity.ChannelLocalExecution)
	ChannelHostEgress         = ExposureChannelName(identity.ChannelHostEgress)
	ChannelEnvironmentNetwork = ExposureChannelName(identity.ChannelEnvironmentNetwork)
	// ChannelBeforeRecording marks an attempt that started before recording
	// began, so what it received in that window never counts as absent.
	ChannelBeforeRecording = ExposureChannelName(identity.ChannelBeforeRecording)
)

func (c ExposureChannelName) valid() bool {
	switch c {
	case ChannelSandboxReads, ChannelHostedModelTools, ChannelLocalExecution, ChannelHostEgress, ChannelEnvironmentNetwork, ChannelBeforeRecording:
		return true
	}
	return false
}

// closable reports whether an adapter capability covers the channel.
func (c ExposureChannelName) closable() bool {
	return c == ChannelHostedModelTools || c == ChannelLocalExecution || c == ChannelEnvironmentNetwork
}

// Exposure is one source that reached an attempt. A connector result holds
// its connection, tool, operation and the digest of the result, never the
// result itself. Recovery context names the row of the earlier attempt it
// carries. Evidence backs an operator's statement that a channel is closed: a
// closed channel has it, and the runtime host's egress may have it while it
// stays unknown. Seq numbers an attempt's rows from 1 in commit order.
type Exposure struct {
	Tenant        ids.TenantID
	Attempt       ids.AttemptID
	Seq           uint64
	Level         ExposureLevel
	Kind          ExposureKind
	Channel       ExposureChannelName
	Evidence      identity.ChannelEvidence
	Connection    ids.ConnectionID
	Tool          string
	Operation     ids.OperationID
	ResultDigest  identity.Digest
	SourceAttempt ids.AttemptID
	SourceSeq     uint64
	RecordedAt    time.Time
}

// Validate reports whether e is consistent with its kind, as the table's
// checks require.
func (e Exposure) Validate() error {
	invalid := func(why string) error { return fmt.Errorf("%w: exposure %s", lifecycle.ErrInvalid, why) }
	if e.Tenant.IsZero() || e.Attempt.IsZero() || e.Seq == 0 || e.RecordedAt.IsZero() {
		return invalid("requires tenant, attempt, sequence and time")
	}
	if e.Level != ExposureObserved && e.Level != ExposureUnknown && (e.Level != ExposureClosed || e.Kind != ExposureChannel) {
		return invalid("level is invalid")
	}
	if e.Evidence != "" && e.Kind != ExposureChannel {
		return invalid("evidence belongs to a channel")
	}
	connector := !e.Connection.IsZero() || e.Tool != "" || !e.Operation.IsZero() || e.ResultDigest != ""
	source := !e.SourceAttempt.IsZero() || e.SourceSeq != 0
	switch e.Kind {
	case ExposureConnectorResult:
		if e.Level != ExposureObserved || e.Channel != "" || source || e.Connection.IsZero() || e.Operation.IsZero() {
			return invalid("connector result requires observed level, connection and operation only")
		}
		if err := lifecycle.ValidateToolName(e.Tool); err != nil {
			return err
		}
		if err := e.ResultDigest.Validate(); err != nil {
			return err
		}
	case ExposureBrief:
		if e.Channel != "" || connector || source {
			return invalid("brief carries no source detail")
		}
	case ExposureRecoveryContext:
		if e.Channel != "" || connector || e.SourceAttempt.IsZero() || e.SourceSeq == 0 || e.SourceAttempt == e.Attempt {
			return invalid("recovery context requires an earlier attempt's row only")
		}
	case ExposureChannel:
		if e.Level == ExposureObserved || !e.Channel.valid() || connector || source {
			return invalid("channel requires an unknown or closed level and a channel only")
		}
		if e.Level == ExposureClosed && (!e.Channel.closable() || e.Evidence == "") {
			return invalid("closed channel requires a channel a capability covers, and evidence")
		}
		if e.Level == ExposureUnknown && e.Evidence != "" && e.Channel != ChannelHostEgress {
			return invalid("unknown channel carries no evidence")
		}
		if e.Evidence != "" && e.Evidence != identity.EvidenceDeclared && e.Evidence != identity.EvidenceProbed {
			return invalid("evidence is invalid")
		}
	default:
		return invalid("kind is invalid")
	}
	return nil
}

// AppendExposure appends entries to an attempt's exposure, numbered after its
// last row, and records each as an event carrying only its level, kind and
// sequence number. The caller holds the attempt's row lock or inserted the
// attempt in this transaction, so rows are numbered in commit order. It
// returns the last sequence number written.
func AppendExposure(ctx context.Context, u *UnitOfWork, tenant ids.TenantID, attempt ids.AttemptID, at time.Time, entries ...Exposure) (uint64, error) {
	seq, err := LatestExposure(ctx, u, tenant, attempt)
	if err != nil {
		return 0, err
	}
	for _, e := range entries {
		seq++
		e.Tenant, e.Attempt, e.Seq, e.RecordedAt = tenant, attempt, seq, at
		if err := e.Validate(); err != nil {
			return 0, err
		}
		var sourceSeq any
		if e.SourceSeq != 0 {
			sourceSeq = int64(e.SourceSeq)
		}
		columns, values := "", ""
		args := []any{tenant.String(), attempt.String(), int64(seq), string(e.Level), string(e.Kind), textOrNil(string(e.Channel)),
			uuidOrNil(e.Connection), textOrNil(e.Tool), uuidOrNil(e.Operation), textOrNil(string(e.ResultDigest)),
			uuidOrNil(e.SourceAttempt), sourceSeq, at}
		if e.Evidence != "" {
			// An earlier schema has no evidence, and nothing records it there.
			columns, values, args = ", evidence", ", $14", append(args, string(e.Evidence))
		}
		if _, err := u.Exec(ctx, `
			insert into attempt_exposure (tenant_id, attempt_id, seq, level, kind, channel, connection_id, tool, operation_id,
			                              result_digest, source_attempt_id, source_seq, recorded_at`+columns+`)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13`+values+`)`, args...); err != nil {
			return 0, err
		}
		audit, err := ids.New[ids.Audit]()
		if err != nil {
			return 0, err
		}
		change := lifecycle.Change{Tenant: tenant, Record: lifecycle.RecordAttemptExposure, RecordID: attempt.Untyped(),
			Event: string(e.Kind), From: string(e.Level), To: string(e.Level), Version: seq}
		if err := appendHistory(ctx, u, change, change.Audit(audit, lifecycle.Actor{Kind: lifecycle.ActorSystem}, at), nil); err != nil {
			return 0, err
		}
	}
	return seq, nil
}

// LatestExposure returns the attempt's last exposure sequence number, or zero
// when it has none.
func LatestExposure(ctx context.Context, q Querier, tenant ids.TenantID, attempt ids.AttemptID) (uint64, error) {
	var seq int64
	err := q.QueryRow(ctx, `select coalesce(max(seq), 0) from attempt_exposure where tenant_id = $1 and attempt_id = $2`,
		tenant.String(), attempt.String()).Scan(&seq)
	return uint64(seq), err
}

// ListExposure returns the attempt's exposure in sequence order.
func ListExposure(ctx context.Context, q Querier, tenant ids.TenantID, attempt ids.AttemptID) ([]Exposure, error) {
	rows, err := q.Query(ctx, `
		select seq, level, kind, coalesce(channel, ''), coalesce(connection_id::text, ''), coalesce(tool, ''),
		       coalesce(operation_id::text, ''), coalesce(result_digest, ''), coalesce(source_attempt_id::text, ''),
		       coalesce(source_seq, 0), recorded_at, coalesce(to_jsonb(attempt_exposure)->>'evidence', '')
		from attempt_exposure where tenant_id = $1 and attempt_id = $2 order by seq`,
		tenant.String(), attempt.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Exposure
	for rows.Next() {
		e := Exposure{Tenant: tenant, Attempt: attempt}
		var seq, sourceSeq int64
		var level, kind, channel, connection, operation, digest, source string
		if err := rows.Scan(&seq, &level, &kind, &channel, &connection, &e.Tool, &operation, &digest, &source, &sourceSeq, &e.RecordedAt, &e.Evidence); err != nil {
			return nil, err
		}
		e.Seq, e.SourceSeq, e.RecordedAt = uint64(seq), uint64(sourceSeq), e.RecordedAt.UTC()
		e.Level, e.Kind, e.Channel, e.ResultDigest = ExposureLevel(level), ExposureKind(kind), ExposureChannelName(channel), identity.Digest(digest)
		if connection != "" {
			if e.Connection, err = parseID[ids.Connection](`attempt_exposure.connection_id`, connection); err != nil {
				return nil, err
			}
		}
		if operation != "" {
			if e.Operation, err = parseID[ids.Operation](`attempt_exposure.operation_id`, operation); err != nil {
				return nil, err
			}
		}
		if source != "" {
			if e.SourceAttempt, err = parseID[ids.Attempt](`attempt_exposure.source_attempt_id`, source); err != nil {
				return nil, err
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CurrentExposure returns the rows that count: for each channel its latest row
// only, and none when that row closed it.
func CurrentExposure(rows []Exposure) []Exposure {
	latest := map[ExposureChannelName]uint64{}
	for _, r := range rows {
		if r.Kind == ExposureChannel {
			latest[r.Channel] = r.Seq
		}
	}
	var out []Exposure
	for _, r := range rows {
		if r.Level != ExposureClosed && (r.Kind != ExposureChannel || latest[r.Channel] == r.Seq) {
			out = append(out, r)
		}
	}
	return out
}

// ListClosedChannelAttempts returns the provider's unfinished attempts that
// last recorded one of channels as closed.
func ListClosedChannelAttempts(ctx context.Context, q Querier, tenant ids.TenantID, provider ids.ProviderID, channels []ExposureChannelName) ([]ids.AttemptID, error) {
	names := make([]string, len(channels))
	for i, channel := range channels {
		names[i] = string(channel)
	}
	rows, err := q.Query(ctx, `
		select a.attempt_id::text from attempt a
		where a.tenant_id = $1 and a.state not in ('migrated', 'completed', 'failed', 'terminated')
			and exists (select 1 from provider_operation o where o.tenant_id = a.tenant_id and o.attempt_id = a.attempt_id and o.provider_id = $2)
			and exists (
				select 1 from attempt_exposure e
				where e.tenant_id = a.tenant_id and e.attempt_id = a.attempt_id and e.level = 'closed' and e.channel = any($3)
					and not exists (select 1 from attempt_exposure later where later.tenant_id = e.tenant_id
						and later.attempt_id = e.attempt_id and later.channel = e.channel and later.seq > e.seq))
		order by a.attempt_id`, tenant.String(), provider.String(), names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ids.AttemptID
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		id, err := parseID[ids.Attempt](`attempt.attempt_id`, raw)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ExposureOrigin is a source behind an attempt's exposure. Recovery context is
// followed to the entry it carries, so an origin is a connector result, a
// brief or a channel.
type ExposureOrigin struct {
	Level      ExposureLevel
	Kind       ExposureKind
	Channel    ExposureChannelName
	Connection ids.ConnectionID
	Tool       string
	Operation  ids.OperationID
}

// ListExposureOrigins returns the origin of each of the attempt's exposure
// rows numbered up to upTo, in sequence order. Of a channel's rows only the
// latest counts, and a closed one is no origin.
func ListExposureOrigins(ctx context.Context, q Querier, tenant ids.TenantID, attempt ids.AttemptID, upTo uint64) ([]ExposureOrigin, error) {
	rows, err := q.Query(ctx, `
		with recursive origin as (
			select seq, level, kind, channel, connection_id, tool, operation_id, source_attempt_id, source_seq
			from attempt_exposure own where tenant_id = $1 and attempt_id = $2 and seq <= $3 and level <> 'closed'
				and not exists (select 1 from attempt_exposure later where later.tenant_id = $1 and later.attempt_id = $2
					and later.channel = own.channel and later.seq > own.seq and later.seq <= $3)
			union all
			select o.seq, o.level, e.kind, e.channel, e.connection_id, e.tool, e.operation_id, e.source_attempt_id, e.source_seq
			from origin o join attempt_exposure e
				on e.tenant_id = $1 and e.attempt_id = o.source_attempt_id and e.seq = o.source_seq
		)
		select level, kind, coalesce(channel, ''), coalesce(connection_id::text, ''), coalesce(tool, ''), coalesce(operation_id::text, '')
		from origin where kind <> 'recovery_context' order by seq`,
		tenant.String(), attempt.String(), int64(upTo))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExposureOrigin
	for rows.Next() {
		var o ExposureOrigin
		var connection, operation string
		if err := rows.Scan(&o.Level, &o.Kind, &o.Channel, &connection, &o.Tool, &operation); err != nil {
			return nil, err
		}
		if connection != "" {
			if o.Connection, err = parseID[ids.Connection](`attempt_exposure.connection_id`, connection); err != nil {
				return nil, err
			}
		}
		if operation != "" {
			if o.Operation, err = parseID[ids.Operation](`attempt_exposure.operation_id`, operation); err != nil {
				return nil, err
			}
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// DecisionExposure is what a connector decision records of the attempt's
// exposure: the last sequence number it read, and how the tenant's rules came
// out. Seq is zero before the exposure schema and Rules nil before the rules
// schema, and each then leaves its column out (ADR-0011).
type DecisionExposure struct {
	Seq   uint64
	Rules *identity.ExposureDecision
}

// extend adds the recorded columns to an insert's column list, its values
// and its arguments.
func (d DecisionExposure) extend(args []any) (columns, values string, out []any, err error) {
	if d.Seq != 0 {
		args = append(args, int64(d.Seq))
		columns, values = ", exposure_seq", fmt.Sprintf(", $%d", len(args))
	}
	if d.Rules != nil {
		raw, err := json.Marshal(d.Rules)
		if err != nil {
			return "", "", nil, err
		}
		args = append(args, string(raw))
		columns, values = columns+", exposure_decision", values+fmt.Sprintf(", $%d::jsonb", len(args))
	}
	return columns, values, args, nil
}

// GetCallExposure returns what the decision that opened a connector call
// recorded of the attempt's exposure. It is empty before the rules schema.
func GetCallExposure(ctx context.Context, q Querier, tenant ids.TenantID, operation ids.OperationID) (DecisionExposure, error) {
	available, err := ExposureRulesAvailable(ctx, q)
	if err != nil || !available {
		return DecisionExposure{}, err
	}
	var seq int64
	var rules *string
	err = q.QueryRow(ctx, `select coalesce(exposure_seq, 0), exposure_decision::text from connector_call where tenant_id = $1 and operation_id = $2`,
		tenant.String(), operation.String()).Scan(&seq, &rules)
	if isNoRows(err) {
		return DecisionExposure{}, ErrNotFound
	}
	if err != nil {
		return DecisionExposure{}, err
	}
	out := DecisionExposure{Seq: uint64(seq)}
	err = unmarshalPolicyPart(`connector_call.exposure_decision`, rules, &out.Rules)
	return out, err
}
