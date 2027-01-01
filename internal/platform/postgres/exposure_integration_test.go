//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	"github.com/dac-plane/dac-plane/internal/platform/migrations"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	testpostgres "github.com/dac-plane/dac-plane/internal/testsupport/postgres"
)

// exposureFixture is an attempt with one connector call to record a result of.
type exposureFixture struct {
	connectorFixture
	attempt lifecycle.Attempt
	call    store.ConnectorCall
	at      time.Time
}

func seedExposure(t *testing.T, ctx context.Context, pool *pgxpool.Pool, f connectorFixture) exposureFixture {
	t.Helper()
	c := createActiveConnection(t, ctx, pool, f)
	at := time.Now().UTC().Truncate(time.Microsecond)
	task := createTaskInTx(t, ctx, pool, f.tenantFixture, at)
	var attempt lifecycle.Attempt
	inTx(t, ctx, pool, func(uow *store.UnitOfWork) { attempt = createAttempt(t, ctx, uow, f.tenantFixture, task, 1, at) })
	grant, err := lifecycle.NewConnectionGrant(mustID[ids.ConnGrant](t), c, f.principal, lifecycle.ConnectionGrantTerms{
		Task: task.ID, Tools: []string{"get_issue"}, Permission: identity.PermissionAsk, CallLimit: 2, ExpiresAt: at.Add(time.Hour),
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, ctx, pool, func(uow *store.UnitOfWork) {
		if err := store.InsertConnectionGrant(ctx, uow, grant); err != nil {
			t.Fatal(err)
		}
	})
	input := json.RawMessage(`{"number":7}`)
	call := store.ConnectorCall{
		Tenant: f.tenant, Operation: mustID[ids.Operation](t), Attempt: attempt.ID, Task: task.ID, Connection: c.ID,
		ConnectionGrant: grant.ID, Provider: f.connector, Tool: "get_issue", Input: input, InputDigest: identity.DigestOf(input),
		State: store.CallAwaitingApproval, CreatedAt: at,
	}
	return exposureFixture{connectorFixture: f, attempt: attempt, call: call, at: at}
}

// TestAttemptExposureIsNumberedAppendOnlyAndAnnounced covers #240's table:
// rows are numbered per attempt, a connector result holds its digest and no
// content, every row is announced with its level, kind and sequence number
// only, and no row can be changed or removed.
func TestAttemptExposureIsNumberedAppendOnlyAndAnnounced(t *testing.T) {
	ctx, pool := setupTestDB(t)
	f := seedExposure(t, ctx, pool, seedConnectorTenant(t, ctx, pool))
	result := identity.DigestOf([]byte(`{"title":"fixture issue"}`))
	inTx(t, ctx, pool, func(uow *store.UnitOfWork) {
		seq, err := store.AppendExposure(ctx, uow, f.tenant, f.attempt.ID, f.at,
			store.Exposure{Level: store.ExposureUnknown, Kind: store.ExposureBrief},
			store.Exposure{Level: store.ExposureUnknown, Kind: store.ExposureChannel, Channel: store.ChannelSandboxReads})
		if err != nil || seq != 2 {
			t.Fatalf("AppendExposure() = %d, %v; want 2", seq, err)
		}
		// The decision that opened the call read up to row 2.
		if err := store.InsertConnectorCall(ctx, uow, f.call, store.DecisionExposure{Seq: seq}); err != nil {
			t.Fatal(err)
		}
		seq, err = store.AppendExposure(ctx, uow, f.tenant, f.attempt.ID, f.at, store.Exposure{
			Level: store.ExposureObserved, Kind: store.ExposureConnectorResult,
			Connection: f.call.Connection, Tool: f.call.Tool, Operation: f.call.Operation, ResultDigest: result,
		})
		if err != nil || seq != 3 {
			t.Fatalf("AppendExposure(result) = %d, %v; want 3", seq, err)
		}
	})
	rows, err := store.ListExposure(ctx, pool, f.tenant, f.attempt.ID)
	if err != nil || len(rows) != 3 {
		t.Fatalf("ListExposure() = %+v, %v", rows, err)
	}
	if r := rows[2]; r.Seq != 3 || r.Level != store.ExposureObserved || r.Kind != store.ExposureConnectorResult || r.Connection != f.call.Connection ||
		r.Tool != "get_issue" || r.Operation != f.call.Operation || r.ResultDigest != result || !r.RecordedAt.Equal(f.at) {
		t.Fatalf("connector result row = %+v", r)
	}
	if latest, err := store.LatestExposure(ctx, pool, f.tenant, f.attempt.ID); err != nil || latest != 3 {
		t.Fatalf("LatestExposure() = %d, %v; want 3", latest, err)
	}
	var callExposure int64
	if err := pool.QueryRow(ctx, `select exposure_seq from connector_call where tenant_id=$1 and operation_id=$2`, f.tenant.String(), f.call.Operation.String()).Scan(&callExposure); err != nil || callExposure != 2 {
		t.Fatalf("connector_call.exposure_seq = %d, %v; want 2", callExposure, err)
	}

	// No column can hold a result's content.
	var columns []string
	if err := pool.QueryRow(ctx, `select array_agg(column_name::text order by ordinal_position) from information_schema.columns where table_name='attempt_exposure'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	want := []string{"tenant_id", "attempt_id", "seq", "level", "kind", "channel", "connection_id", "tool", "operation_id", "result_digest", "source_attempt_id", "source_seq", "recorded_at", "evidence"}
	if !slices.Equal(columns, want) {
		t.Fatalf("attempt_exposure columns = %v, want %v", columns, want)
	}

	// Each row is announced with its kind, level and sequence number only.
	events, err := pool.Query(ctx, `select event, from_state, to_state, version from durable_event where tenant_id=$1 and record_kind='attempt_exposure' and record_id=$2 order by version`, f.tenant.String(), f.attempt.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for events.Next() {
		var event, from, to string
		var version int64
		if err := events.Scan(&event, &from, &to, &version); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%d %s %s>%s", version, event, from, to))
	}
	if err := events.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"1 brief unknown>unknown", "2 channel unknown>unknown", "3 connector_result observed>observed"}; !slices.Equal(got, want) {
		t.Fatalf("exposure events = %v, want %v", got, want)
	}

	for name, stmt := range map[string]string{
		"update": `update attempt_exposure set level='unknown' where tenant_id=$1 and attempt_id=$2 and seq=3`,
		"delete": `delete from attempt_exposure where tenant_id=$1 and attempt_id=$2`,
	} {
		if _, err := pool.Exec(ctx, stmt, f.tenant.String(), f.attempt.ID.String()); err == nil || !strings.Contains(err.Error(), "immutable") {
			t.Fatalf("%s of exposure error = %v, want the immutability refusal", name, err)
		}
	}

	// Another tenant sees nothing of this attempt.
	other := seedTenant(t, ctx, pool)
	if rows, err := store.ListExposure(ctx, pool, other.tenant, f.attempt.ID); err != nil || len(rows) != 0 {
		t.Fatalf("cross-tenant ListExposure() = %+v, %v", rows, err)
	}
	if latest, err := store.LatestExposure(ctx, pool, other.tenant, f.attempt.ID); err != nil || latest != 0 {
		t.Fatalf("cross-tenant LatestExposure() = %d, %v", latest, err)
	}
	if _, err := tryTx(t, ctx, pool, func(u *store.UnitOfWork) (uint64, error) {
		return store.AppendExposure(ctx, u, other.tenant, f.attempt.ID, f.at, store.Exposure{Level: store.ExposureUnknown, Kind: store.ExposureBrief})
	}); err == nil {
		t.Fatal("exposure was appended to another tenant's attempt")
	}
}

// TestAttemptExposureColumnsRefuseWhatAKindForbids writes rows past Validate
// to show the table's own checks hold each kind to its shape.
func TestAttemptExposureColumnsRefuseWhatAKindForbids(t *testing.T) {
	ctx, pool := setupTestDB(t)
	f := seedExposure(t, ctx, pool, seedConnectorTenant(t, ctx, pool))
	inTx(t, ctx, pool, func(uow *store.UnitOfWork) {
		if err := store.InsertConnectorCall(ctx, uow, f.call, store.DecisionExposure{}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendExposure(ctx, uow, f.tenant, f.attempt.ID, f.at, store.Exposure{
			Level: store.ExposureObserved, Kind: store.ExposureConnectorResult, Connection: f.call.Connection, Tool: f.call.Tool,
			Operation: f.call.Operation, ResultDigest: identity.DigestOf([]byte("result")),
		}); err != nil {
			t.Fatal(err)
		}
	})
	digest := string(identity.DigestOf([]byte("other")))
	insert := `insert into attempt_exposure (tenant_id, attempt_id, seq, level, kind, channel, connection_id, tool, operation_id, result_digest, source_attempt_id, source_seq, recorded_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, now())`
	for name, args := range map[string][]any{
		"observed channel":           {2, "observed", "channel", "sandbox_reads", nil, nil, nil, nil, nil, nil},
		"channel without a name":     {2, "unknown", "channel", nil, nil, nil, nil, nil, nil, nil},
		"unknown connector result":   {2, "unknown", "connector_result", nil, f.call.Connection.String(), "get_issue", f.call.Operation.String(), digest, nil, nil},
		"result without a digest":    {2, "observed", "connector_result", nil, f.call.Connection.String(), "get_issue", f.call.Operation.String(), nil, nil, nil},
		"a result recorded twice":    {2, "observed", "connector_result", nil, f.call.Connection.String(), "get_issue", f.call.Operation.String(), digest, nil, nil},
		"brief naming a connection":  {2, "unknown", "brief", nil, f.call.Connection.String(), nil, nil, nil, nil, nil},
		"recovery without a source":  {2, "unknown", "recovery_context", nil, nil, nil, nil, nil, nil, nil},
		"recovery from a missed row": {2, "unknown", "recovery_context", nil, nil, nil, nil, nil, mustID[ids.Attempt](t).String(), 1},
		"recovery from itself":       {2, "observed", "recovery_context", nil, nil, nil, nil, nil, f.attempt.ID.String(), 1},
		"a sequence number reused":   {1, "unknown", "brief", nil, nil, nil, nil, nil, nil, nil},
		"sequence number zero":       {0, "unknown", "brief", nil, nil, nil, nil, nil, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			// Each refusal must come from its own constraint, not another one.
			want := "23514" // check_violation
			switch name {
			case "a result recorded twice", "a sequence number reused":
				want = "23505" // unique_violation
			case "recovery from a missed row":
				want = "23503" // foreign_key_violation
			}
			_, err := pool.Exec(ctx, insert, append([]any{f.tenant.String(), f.attempt.ID.String()}, args...)...)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != want {
				t.Fatalf("attempt_exposure insert of %s = %v, want SQLSTATE %s", name, err, want)
			}
		})
	}
	// The same statement accepts a well-formed row, so each refusal above is
	// the table's check and not the statement.
	if _, err := pool.Exec(ctx, insert, f.tenant.String(), f.attempt.ID.String(), 2, "unknown", "channel", "sandbox_reads", nil, nil, nil, nil, nil, nil); err != nil {
		t.Fatalf("well-formed row refused: %v", err)
	}
}

// TestAttemptExposureNumbersConcurrentWritersInCommitOrder holds the attempt
// lock as every writer does: concurrent appends wait instead of colliding, and
// the attempt's rows are numbered without a gap.
func TestAttemptExposureNumbersConcurrentWritersInCommitOrder(t *testing.T) {
	ctx, pool := setupTestDB(t)
	f := seedExposure(t, ctx, pool, seedConnectorTenant(t, ctx, pool))
	const writers = 8
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for range writers {
		wg.Go(func() {
			u, err := store.Begin(ctx, pool)
			if err != nil {
				errs <- err
				return
			}
			defer func() { _ = u.Rollback(ctx) }()
			if _, err := store.GetAttemptForUpdate(ctx, u, f.tenant, f.attempt.ID); err != nil {
				errs <- err
				return
			}
			if _, err := store.AppendExposure(ctx, u, f.tenant, f.attempt.ID, time.Now().UTC(), store.Exposure{Level: store.ExposureUnknown, Kind: store.ExposureChannel, Channel: store.ChannelHostEgress}); err != nil {
				errs <- err
				return
			}
			errs <- u.Commit(ctx)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	rows, err := store.ListExposure(ctx, pool, f.tenant, f.attempt.ID)
	if err != nil || len(rows) != writers {
		t.Fatalf("ListExposure() = %d rows, %v; want %d", len(rows), err, writers)
	}
	for i, r := range rows {
		if r.Seq != uint64(i+1) {
			t.Fatalf("row %d has seq %d", i, r.Seq)
		}
	}
}

// TestAttemptExposureRefusesDowngrade keeps recorded exposure: schema 26 goes
// down only while no attempt has any, and a binary on schema 25 records none.
func TestAttemptExposureRefusesDowngrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	databaseURL := testpostgres.Start(t)
	migrate(t, ctx, databaseURL)
	pool := openPool(t, ctx, databaseURL)
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if available, err := store.ExposureSchemaAvailable(ctx, pool); err != nil || !available {
		t.Fatalf("ExposureSchemaAvailable() at %d = %v, %v", migrations.CurrentVersion, available, err)
	}
	if _, err := provider.DownTo(ctx, 25); err != nil {
		t.Fatalf("DownTo(25) without exposure error = %v", err)
	}
	if available, err := store.ExposureSchemaAvailable(ctx, pool); err != nil || available {
		t.Fatalf("ExposureSchemaAvailable() on schema 25 = %v, %v", available, err)
	}
	var columns int
	if err := pool.QueryRow(ctx, `select count(*) from information_schema.columns where column_name='exposure_seq' or table_name='attempt_exposure'`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("schema 25 kept %d exposure columns, %v", columns, err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	f := seedExposure(t, ctx, pool, seedConnectorTenant(t, ctx, pool))
	inTx(t, ctx, pool, func(uow *store.UnitOfWork) {
		if _, err := store.AppendExposure(ctx, uow, f.tenant, f.attempt.ID, f.at, store.Exposure{Level: store.ExposureUnknown, Kind: store.ExposureBrief}); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := provider.DownTo(ctx, 25); err == nil || !strings.Contains(err.Error(), "cannot downgrade while attempt exposure exists") {
		t.Fatalf("DownTo(25) with exposure error = %v, want the refusal", err)
	}
	if version, err := provider.GetDBVersion(ctx); err != nil || version != 26 {
		t.Fatalf("refused downgrade left the schema at %d, %v; want 26", version, err)
	}
}
