//go:build integration

package migrations_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/platform/migrations"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	testpostgres "github.com/dac-plane/dac-plane/internal/testsupport/postgres"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func openMigrated(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", testpostgres.Start(t))
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("db.Close() error = %v", err)
		}
	})
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatalf("NewProvider() error = %v", err)
	}
	// No provider.Close: it would close db, which the caller still needs.
	// t.Cleanup above owns the connection lifetime.
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("Up() error = %v", err)
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		t.Fatalf("GetDBVersion() error = %v", err)
	}
	if version != migrations.CurrentVersion {
		t.Fatalf("GetDBVersion() = %d, want %d", version, migrations.CurrentVersion)
	}
	return db
}

func TestMigrationFreshAppliesAndReapplyIsNoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db, err := sql.Open("pgx", testpostgres.Start(t))
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatalf("NewProvider() error = %v", err)
	}
	// No provider.Close here: it would close db before the assertions below.
	first, err := provider.Up(ctx)
	if err != nil {
		t.Fatalf("Up() error = %v", err)
	}
	if len(first) == 0 {
		t.Fatal("Up() applied no migrations on a fresh database")
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		t.Fatalf("GetDBVersion() error = %v", err)
	}
	if version != migrations.CurrentVersion {
		t.Fatalf("GetDBVersion() = %d, want %d", version, migrations.CurrentVersion)
	}

	second, err := provider.Up(ctx)
	if err != nil {
		t.Fatalf("second Up() error = %v", err)
	}
	if len(second) != 0 {
		t.Fatalf("second Up() applied %d migrations, want a no-op", len(second))
	}

	var outboxIndex string
	if err := db.QueryRowContext(ctx, `
		select indexname from pg_indexes where schemaname = 'public' and indexname = 'outbox_pending'
	`).Scan(&outboxIndex); err != nil {
		t.Fatalf("outbox_pending index is not observable: %v", err)
	}
}

func TestMigrationDownThenUpRestoresSchema(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatalf("NewProvider() error = %v", err)
	}
	for v := migrations.CurrentVersion; v >= 1; v-- {
		if _, err := provider.ApplyVersion(ctx, v, false); err != nil {
			t.Fatalf("ApplyVersion(%d, down) error = %v", v, err)
		}
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil {
		t.Fatalf("GetDBVersion() error = %v", err)
	}
	if version != 0 {
		t.Fatalf("GetDBVersion() after down = %d, want 0", version)
	}
	var remaining int
	if err := db.QueryRowContext(ctx, `
		select count(*) from pg_catalog.pg_tables
		where schemaname = 'public' and tablename in ('task', 'outbox', 'audit_event')
	`).Scan(&remaining); err != nil {
		t.Fatalf("count product tables after down: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("product tables after down = %d, want 0", remaining)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("Up() after down error = %v", err)
	}
	version, err = provider.GetDBVersion(ctx)
	if err != nil {
		t.Fatalf("GetDBVersion() error = %v", err)
	}
	if version != migrations.CurrentVersion {
		t.Fatalf("GetDBVersion() after re-up = %d, want %d", version, migrations.CurrentVersion)
	}
}

func TestMigrationRefusesToDropHookStageEvidence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	if _, err := db.ExecContext(ctx, `insert into hook_stage_evidence (tenant_id,operation_id,kind,input_digest,output_digest,duration_ns,response_digest,usage) values ($1,$2,'post_action',$3,$4,1,$5,'[]'::jsonb)`, f.tenant, f.operation, digest(), digest(), digest()); err != nil {
		t.Fatalf("insert hook stage evidence: %v", err)
	}
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.ApplyVersion(ctx, 9, false); err == nil || !strings.Contains(err.Error(), "cannot downgrade while enriched hook evidence exists") {
		t.Fatalf("ApplyVersion(9, down) error = %v, want data-preserving refusal", err)
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil || version != migrations.CurrentVersion {
		t.Fatalf("version after refused downgrade = %d, %v", version, err)
	}
}

func TestMigrationPreservesTaskMessagesOnDowngrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	if _, err := db.ExecContext(ctx, `insert into task_message (tenant_id, task_id, context_id, message_id) values ($1,$2,$2,'original-message')`, f.tenant, f.task); err != nil {
		t.Fatalf("insert task message: %v", err)
	}
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.ApplyVersion(ctx, 21, false); err == nil || !strings.Contains(err.Error(), "cannot downgrade while task messages exist") {
		t.Fatalf("ApplyVersion(21, down) error = %v, want data-preserving refusal", err)
	}
	var message string
	if err := db.QueryRowContext(ctx, `select message_id from task_message where tenant_id = $1 and task_id = $2`, f.tenant, f.task).Scan(&message); err != nil || message != "original-message" {
		t.Fatalf("message after refused downgrade = %q, %v", message, err)
	}
}

func TestMigrationRefusesToDropActorIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	if _, err := db.ExecContext(ctx, `insert into identity_binding (issuer, subject, tenant_id, principal_id, enabled, updated_at) values ('https://issuer.example', 'user-1', $1, $2, true, now())`, f.tenant, f.principal); err != nil {
		t.Fatalf("insert identity binding: %v", err)
	}
	for _, bad := range []struct{ issuer, subject string }{{"http://issuer.example", "user-1"}, {"https://issuer.example/?q", "user-1"}, {"https://issuer.example", "user 1"}} {
		if _, err := db.ExecContext(ctx, `insert into identity_binding (issuer, subject, tenant_id, principal_id, enabled, updated_at) values ($1, $2, $3, $4, true, now())`, bad.issuer, bad.subject, f.tenant, f.principal); err == nil {
			t.Fatalf("schema accepted binding %q %q", bad.issuer, bad.subject)
		}
	}
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.ApplyVersion(ctx, 10, false); err == nil || !strings.Contains(err.Error(), "cannot downgrade while version 10 actor identity exists") {
		t.Fatalf("ApplyVersion(10, down) error = %v, want identity-preserving refusal", err)
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil || version != migrations.CurrentVersion {
		t.Fatalf("version after refused downgrade = %d, %v", version, err)
	}
}

// TestMigrationAdapterBindingsAndRefuseDowngrade checks that an adapter
// identity binds to exactly one registered provider, that only a runtime
// names an artifact store, that provider provisioning changes carry their
// provider, and that version 12 cannot be dropped while it holds data.
func TestMigrationAdapterBindingsAndRefuseDowngrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	store := mustID[ids.Provider](t)
	exec := func(query string, args ...any) error {
		_, err := db.ExecContext(ctx, query, args...)
		return err
	}
	if err := exec(`insert into provider_registration (tenant_id, provider_id, role, updated_at) values ($1, $2, 'artifact_store', now())`, f.tenant, store); err != nil {
		t.Fatalf("register store: %v", err)
	}
	if err := exec(`insert into provider_registration (tenant_id, provider_id, role, artifact_store_id, updated_at) values ($1, $2, 'runtime', $3, now())`, f.tenant, f.provider, store); err != nil {
		t.Fatalf("register runtime: %v", err)
	}
	if err := exec(`insert into provider_registration (tenant_id, provider_id, role, artifact_store_id, updated_at) values ($1, $2, 'environment', $3, now())`, f.tenant, mustID[ids.Provider](t), store); err == nil {
		t.Fatal("schema accepted an artifact store on an environment")
	}
	if err := exec(`insert into provider_registration (tenant_id, provider_id, role, artifact_store_id, updated_at) values ($1, $2, 'runtime', $3, now())`, f.tenant, mustID[ids.Provider](t), mustID[ids.Provider](t)); err == nil {
		t.Fatal("schema accepted an unregistered artifact store")
	}
	if err := exec(`insert into provider_registration (tenant_id, provider_id, role, updated_at) values ($1, $2, 'environment', now())`, f.tenant, f.provider); err != nil {
		t.Fatalf("register the runtime as an environment too: %v", err)
	}
	if err := exec(`insert into provider_registration (tenant_id, provider_id, role, artifact_store_id, updated_at) values ($1, $2, 'runtime', $3, now())`, f.tenant, mustID[ids.Provider](t), f.provider); err == nil {
		t.Fatal("schema accepted an artifact store registered only as a runtime and an environment")
	}
	if err := exec(`insert into adapter_binding (issuer, subject, tenant_id, provider_id, role, enabled, updated_at) values ('https://issuer.example', 'adapter-1', $1, $2, 'runtime', true, now())`, f.tenant, f.provider); err != nil {
		t.Fatalf("bind adapter: %v", err)
	}
	if err := exec(`insert into adapter_binding (issuer, subject, tenant_id, provider_id, role, enabled, updated_at) values ('https://issuer.example', 'adapter-1', $1, $2, 'environment', true, now())`, f.tenant, f.provider); err == nil {
		t.Fatal("one identity bound to a second registration")
	}
	if err := exec(`insert into adapter_binding (issuer, subject, tenant_id, provider_id, role, enabled, updated_at) values ('https://issuer.example', 'adapter-2', $1, $2, 'enforcement', true, now())`, f.tenant, f.provider); err == nil {
		t.Fatal("identity bound to an unregistered role")
	}
	if err := exec(`insert into provisioning_change (operation, tenant_id, provider_id, issuer, subject) values ('bind_adapter', $1, $2, 'https://issuer.example', 'adapter-1')`, f.tenant, f.provider); err != nil {
		t.Fatalf("record bind_adapter: %v", err)
	}
	if err := exec(`insert into provisioning_change (operation, tenant_id, issuer, subject) values ('bind_adapter', $1, 'https://issuer.example', 'adapter-1')`, f.tenant); err == nil {
		t.Fatal("bind_adapter recorded without its provider")
	}
	if err := exec(`insert into provisioning_change (operation, tenant_id) values ('create_tenant', $1)`, f.tenant); err != nil {
		t.Fatalf("record create_tenant after version 12: %v", err)
	}
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.ApplyVersion(ctx, 12, false); err == nil || !strings.Contains(err.Error(), "cannot downgrade while version 12 adapter registrations exist") {
		t.Fatalf("ApplyVersion(12, down) error = %v, want registration-preserving refusal", err)
	}
	if version, err := provider.GetDBVersion(ctx); err != nil || version != migrations.CurrentVersion {
		t.Fatalf("version after refused downgrade = %d, %v", version, err)
	}
}

func TestMigrationSurfaceEventsPositionAtCommitAndRefuseDowngrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	if _, err := db.ExecContext(ctx, `insert into durable_event (tenant_id, event_id, record_kind, record_id, event, from_state, to_state, version, occurred_at) values ($1, $2, 'attempt', $3, 'start', 'starting', 'executing', 2, now())`, f.tenant, mustID[ids.Any](t), f.attempt); err != nil {
		t.Fatalf("insert event: %v", err)
	}
	var task sql.NullString
	if err := db.QueryRowContext(ctx, `select task_id::text from event_position where tenant_id = $1`, f.tenant).Scan(&task); err != nil || task.String != f.task {
		t.Fatalf("event position task = %v, %v; want %s", task, err, f.task)
	}
	if _, err := db.ExecContext(ctx, `update event_position set task_id = null`); err == nil {
		t.Fatal("event position updated")
	}
	if _, err := db.ExecContext(ctx, `update event_stream set generation = 2`); err != nil {
		t.Fatal(err)
	}
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.ApplyVersion(ctx, 11, false); err == nil || !strings.Contains(err.Error(), "event stream generation has advanced") {
		t.Fatalf("ApplyVersion(11, down) error = %v, want generation-preserving refusal", err)
	}
	if version, err := provider.GetDBVersion(ctx); err != nil || version != migrations.CurrentVersion {
		t.Fatalf("version after refused downgrade = %d, %v", version, err)
	}
}

// TestMigrationSurfaceEventsBackfillKeepsRecordVersionOrder writes events
// whose recorded times run backwards across a record's versions before
// version 11, then upgrades: each record's versions must stay in order.
func TestMigrationSurfaceEventsBackfillKeepsRecordVersionOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db, err := sql.Open("pgx", testpostgres.Start(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 10); err != nil {
		t.Fatalf("UpTo(10) error = %v", err)
	}
	f := seedCore(t, ctx, db)
	base := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	insert := func(record string, version int, at time.Time) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `insert into durable_event (tenant_id, event_id, record_kind, record_id, event, from_state, version, occurred_at) values ($1, $2, 'attempt', $3, 'start', 'starting', $4, $5)`,
			f.tenant, mustID[ids.Any](t), record, version, at); err != nil {
			t.Fatalf("insert v%d: %v", version, err)
		}
	}
	insert(f.attempt, 1, base)
	insert(f.attempt, 2, base.Add(2*time.Hour))
	insert(f.attempt, 3, base.Add(time.Hour))
	other := mustID[ids.Attempt](t)
	insert(other, 1, base.Add(90*time.Minute))
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("Up() error = %v", err)
	}
	rows, err := db.QueryContext(ctx, `select e.record_id::text, e.version from event_position p join durable_event e on e.event_id = p.event_id where p.tenant_id = $1 order by p.position`, f.tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	last := map[string]int{}
	var count int
	for rows.Next() {
		var record string
		var version int
		if err := rows.Scan(&record, &version); err != nil {
			t.Fatal(err)
		}
		if version <= last[record] {
			t.Fatalf("record %s version %d after version %d", record, version, last[record])
		}
		last[record] = version
		count++
	}
	if count != 4 {
		t.Fatalf("positioned %d of 4 events", count)
	}
	var next int64
	if err := db.QueryRowContext(ctx, `select nextval('event_position_seq')`).Scan(&next); err != nil || next != 5 {
		t.Fatalf("next position after backfill = %d, %v; want 5", next, err)
	}
}

type fixture struct {
	tenant    string
	principal string
	task      string
	attempt   string
	operation string
	provider  string
}

func mustID[K any](t *testing.T) string {
	t.Helper()
	id, err := ids.New[K]()
	if err != nil {
		t.Fatalf("ids.New() error = %v", err)
	}
	return id.String()
}

func seedCore(t *testing.T, ctx context.Context, db *sql.DB) fixture {
	t.Helper()
	f := fixture{
		tenant:    mustID[ids.Tenant](t),
		principal: mustID[ids.Principal](t),
		task:      mustID[ids.Task](t),
		attempt:   mustID[ids.Attempt](t),
		operation: mustID[ids.Operation](t),
		provider:  mustID[ids.Provider](t),
	}
	now := time.Now().UTC()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}
	exec(`insert into tenant (id) values ($1)`, f.tenant)
	exec(`insert into principal (tenant_id, principal_id, kind) values ($1, $2, 'human')`, f.tenant, f.principal)
	exec(`insert into policy (tenant_id, generation) values ($1, 1)`, f.tenant)
	exec(`insert into task (tenant_id, task_id, owner_id, state, version, created_at, updated_at)
		values ($1, $2, $3, 'queued', 1, $4, $4)`, f.tenant, f.task, f.principal, now)
	exec(`insert into attempt (tenant_id, attempt_id, task_id, number, state, version, created_at, updated_at)
		values ($1, $2, $3, 1, 'executing', 1, $4, $4)`, f.tenant, f.attempt, f.task, now)
	exec(`insert into provider_operation (tenant_id, operation_id, attempt_id, provider_id, state, version, created_at, updated_at)
		values ($1, $2, $3, $4, 'dispatched', 1, $5, $5)`, f.tenant, f.operation, f.attempt, f.provider, now)
	return f
}

func digest() string {
	return string(identity.DigestOf([]byte("fixture-bytes")))
}

func TestMigrationPreventsRetiredOneTimeAuthorityReuse(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	now := time.Now().UTC()
	grant := mustID[ids.Grant](t)
	if _, err := db.ExecContext(ctx, `
		insert into authority_grant (tenant_id, grant_id, attempt_id, provider_id, action, mode, operation_id, input_digest, granted_by, policy_generation, issued_at, expires_at, retired_at)
		values ($1, $2, $3, $4, 'fs.write', 'allow_once', $5, $6, $7, 1, $8, $9, $9)`,
		f.tenant, grant, f.attempt, f.provider, f.operation, digest(), f.principal, now, now.Add(time.Hour)); err != nil {
		t.Fatalf("insert retired grant: %v", err)
	}
	use := func(decidedAt time.Time) error {
		_, err := db.ExecContext(ctx, `
			insert into authority_use (tenant_id, operation_id, attempt_id, provider_id, action, input_digest, grant_id, source, granted_by, outcome, policy_generation, decided_at)
			values ($1, $2, $3, $4, 'fs.write', $5, $6, 'one_time_approval', $7, 'allowed', 1, $8)`,
			f.tenant, f.operation, f.attempt, f.provider, digest(), grant, f.principal, decidedAt)
		return err
	}
	if err := use(now); err != nil {
		t.Fatalf("first allowed use: %v", err)
	}
	if err := use(now.Add(time.Second)); err == nil {
		t.Fatal("second allowed use of a retired one-time grant succeeded")
	} else if !strings.Contains(err.Error(), "authority_use_one_time_single_allow") {
		t.Fatalf("second allowed use error = %v, want the one-time uniqueness violation", err)
	}
}

func TestMigrationPreventsStaleGrantGenerations(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	now := time.Now().UTC()
	if _, err := db.ExecContext(ctx, `update policy set generation = 2 where tenant_id = $1`, f.tenant); err != nil {
		t.Fatalf("advance policy generation: %v", err)
	}
	_, err := db.ExecContext(ctx, `
		insert into authority_grant (tenant_id, grant_id, attempt_id, provider_id, action, mode, operation_id, input_digest, granted_by, policy_generation, issued_at, expires_at)
		values ($1, $2, $3, $4, 'fs.write', 'allow_once', $5, $6, $7, 1, $8, $9)`,
		f.tenant, mustID[ids.Grant](t), f.attempt, f.provider, f.operation, digest(), f.principal, now, now.Add(time.Hour))
	if err == nil {
		t.Fatal("grant at a stale policy generation succeeded")
	} else if !strings.Contains(err.Error(), "stale grant generation") {
		t.Fatalf("stale grant error = %v, want the generation trigger refusal", err)
	}
}

func TestMigrationScopesCursorsAndBindingsToTenantAndAttempt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	otherTenant := mustID[ids.Tenant](t)
	if _, err := db.ExecContext(ctx, `insert into tenant (id) values ($1)`, otherTenant); err != nil {
		t.Fatalf("insert other tenant: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		insert into stream_cursor (tenant_id, attempt_id, operation_id, stream, generation, after_updated_sequence)
		values ($1, $2, $3, 'transcript', 1, 0)`, otherTenant, f.attempt, f.operation); err == nil {
		t.Fatal("cursor bound to another tenant's attempt succeeded")
	}
	if _, err := db.ExecContext(ctx, `
		insert into stream_cursor (tenant_id, attempt_id, operation_id, stream, generation, after_updated_sequence)
		values ($1, $2, $3, 'transcript', 1, 0)`, f.tenant, f.attempt, f.operation); err != nil {
		t.Fatalf("tenant-scoped cursor insert: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		insert into provider_operation (tenant_id, operation_id, attempt_id, provider_id, state, version, created_at, updated_at)
		values ($1, $2, $3, $4, 'dispatched', 1, now(), now())`,
		f.tenant, f.operation, f.attempt, f.provider); err == nil {
		t.Fatal("duplicate operation identity succeeded")
	}
}

func TestMigrationEnforcesExpiryAndFences(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	now := time.Now().UTC()
	if _, err := db.ExecContext(ctx, `
		insert into spend_challenge (tenant_id, spend_id, principal_id, task_id, attempt_id, operation_id, amount, unit, nonce, state, version, expires_at, created_at, updated_at)
		values ($1, $2, $3, $4, $5, $6, 10, 'tokens', $7, 'pending', 1, $8, $8, $8)`,
		f.tenant, mustID[ids.Spend](t), f.principal, f.task, f.attempt, f.operation, digest(), now); err == nil {
		t.Fatal("spend challenge with no expiry window succeeded")
	}
	claim := mustID[ids.Claim](t)
	if _, err := db.ExecContext(ctx, `
		insert into maintenance_claim (tenant_id, claim_id, provider_id, resource_ref, state, version, updated_at)
		values ($1, $2, $3, 'worker-a', 'scheduled', 1, now())`,
		f.tenant, claim, f.provider); err != nil {
		t.Fatalf("insert claim: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		insert into maintenance_claim (tenant_id, claim_id, provider_id, resource_ref, state, version, updated_at)
		values ($1, $2, $3, 'worker-a', 'scheduled', 1, now())`,
		f.tenant, mustID[ids.Claim](t), f.provider); err == nil {
		t.Fatal("second claim row for the same resource succeeded")
	}
	audit := mustID[ids.Audit](t)
	if _, err := db.ExecContext(ctx, `
		insert into audit_event (tenant_id, audit_id, record_kind, record_id, actor_kind, principal_id, event, from_state, to_state, version, outcome, occurred_at)
		values ($1, $2, 'task', $3, 'principal', $4, 'dispatch', 'queued', 'running', 2, 'applied', now())`,
		f.tenant, audit, f.task, f.principal); err != nil {
		t.Fatalf("insert audit event: %v", err)
	}
	if _, err := db.ExecContext(ctx, `update audit_event set to_state = 'failed' where tenant_id = $1 and audit_id = $2`, f.tenant, audit); err == nil {
		t.Fatal("audit event mutation succeeded")
	} else if !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("audit mutation error = %v, want the immutability refusal", err)
	}
}

func TestMigrationDispatchColumnsAndShadowTable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	now := time.Now().UTC()
	outbox := mustID[ids.Any](t)
	if _, err := db.ExecContext(ctx, `
		insert into outbox (tenant_id, outbox_id, attempt_id, record_kind, record_id, event, payload, demand)
		values ($1, $2, $3, 'attempt', $4, 'dispatch', '{}', 'person')`,
		f.tenant, outbox, f.attempt, f.attempt); err != nil {
		t.Fatalf("insert person-demand outbox row: %v", err)
	}
	var attempts int
	var demand string
	var lastErr *string
	var exhaustedAt *time.Time
	if err := db.QueryRowContext(ctx, `
		select attempts, demand, last_error, exhausted_at from outbox where tenant_id = $1 and outbox_id = $2`,
		f.tenant, outbox).Scan(&attempts, &demand, &lastErr, &exhaustedAt); err != nil {
		t.Fatalf("read dispatch defaults: %v", err)
	}
	if attempts != 0 || demand != "person" || lastErr != nil || exhaustedAt != nil {
		t.Fatalf("dispatch defaults = (%d, %q, %v, %v), want (0, person, nil, nil)", attempts, demand, lastErr, exhaustedAt)
	}
	if _, err := db.ExecContext(ctx, `update outbox set demand = 'bulk' where tenant_id = $1 and outbox_id = $2`,
		f.tenant, outbox); err == nil {
		t.Fatal("outbox row with unknown demand succeeded")
	}
	var readyIndex string
	if err := db.QueryRowContext(ctx, `
		select indexname from pg_indexes where schemaname = 'public' and indexname = 'outbox_ready'
	`).Scan(&readyIndex); err != nil {
		t.Fatalf("outbox_ready index is not observable: %v", err)
	}
	shadow := mustID[ids.Any](t)
	if _, err := db.ExecContext(ctx, `
		insert into shadow_result (tenant_id, shadow_id, attempt_id, captured_at, summary, comparison_summary, evidence_digest)
		values ($1, $2, $3, $4, 'shadow ran', 'matches live', $5)`,
		f.tenant, shadow, f.attempt, now, digest()); err != nil {
		t.Fatalf("insert shadow result: %v", err)
	}
	if _, err := db.ExecContext(ctx, `update shadow_result set summary = 'edited' where tenant_id = $1 and shadow_id = $2`,
		f.tenant, shadow); err == nil {
		t.Fatal("shadow result mutation succeeded")
	} else if !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("shadow mutation error = %v, want the immutability refusal", err)
	}
}

func TestMigrationCommandRecordScopesNoncesAndChecksShape(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	other := mustID[ids.Principal](t)
	if _, err := db.ExecContext(ctx, `insert into principal (tenant_id, principal_id, kind) values ($1, $2, 'service')`, f.tenant, other); err != nil {
		t.Fatalf("seed second principal: %v", err)
	}
	now := time.Now().UTC()
	insert := func(principal, command, nonce, digest, result string) error {
		_, err := db.ExecContext(ctx, `
			insert into command_record (tenant_id, principal_id, command, nonce, request_digest, result, created_at)
			values ($1, $2, $3, $4, $5, $6::jsonb, $7)`,
			f.tenant, principal, command, nonce, digest, result, now)
		return err
	}
	if err := insert(f.principal, "submit_task", "n-1", digest(), `{}`); err != nil {
		t.Fatalf("insert command record: %v", err)
	}
	if err := insert(f.principal, "submit_task", "n-1", digest(), `{}`); err == nil {
		t.Fatal("duplicate (tenant, principal, command, nonce) succeeded")
	}
	// The same nonce is independent per principal and per command kind.
	if err := insert(other, "submit_task", "n-1", digest(), `{}`); err != nil {
		t.Fatalf("same nonce for another principal: %v", err)
	}
	if err := insert(f.principal, "assert_spend", "n-1", digest(), `{}`); err != nil {
		t.Fatalf("same nonce for another command: %v", err)
	}
	for name, args := range map[string][5]string{
		"empty nonce":       {f.principal, "submit_task", "", digest(), `{}`},
		"over-long nonce":   {f.principal, "submit_task", strings.Repeat("n", 129), digest(), `{}`},
		"empty command":     {f.principal, "", "n-2", digest(), `{}`},
		"malformed digest":  {f.principal, "submit_task", "n-3", "md5:abc", `{}`},
		"non-object result": {f.principal, "submit_task", "n-4", digest(), `[]`},
		"unknown principal": {mustID[ids.Principal](t), "submit_task", "n-5", digest(), `{}`},
	} {
		if err := insert(args[0], args[1], args[2], args[3], args[4]); err == nil {
			t.Errorf("%s: insert succeeded", name)
		}
	}
}

// TestMigrationQualifyHarnessAndRefuseDowngrade checks that a harness
// qualification provisioning change carries its provider and that version 13
// cannot be dropped while one is recorded.
func TestMigrationQualifyHarnessAndRefuseDowngrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	if _, err := db.ExecContext(ctx, `insert into provisioning_change (operation, tenant_id) values ('qualify_harness', $1)`, f.tenant); err == nil {
		t.Fatal("qualify_harness recorded without its provider")
	}
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 13); err != nil {
		t.Fatalf("DownTo(13) before testing version 13: %v", err)
	}
	if _, err := provider.ApplyVersion(ctx, 13, false); err != nil {
		t.Fatalf("ApplyVersion(13, down) on an empty history: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `insert into provisioning_change (operation, tenant_id, provider_id) values ('qualify_harness', $1, $2)`, f.tenant, f.provider); err != nil {
		t.Fatalf("record qualify_harness: %v", err)
	}
	if _, err := provider.DownTo(ctx, 13); err != nil {
		t.Fatalf("DownTo(13) before testing version 13 refusal: %v", err)
	}
	if _, err = provider.ApplyVersion(ctx, 13, false); err == nil || !strings.Contains(err.Error(), "cannot downgrade while version 13 harness qualifications exist") {
		t.Fatalf("ApplyVersion(13, down) error = %v, want qualification-preserving refusal", err)
	}
}

// TestMigrationSetPolicyAndRefuseDowngrade checks that a policy provisioning
// change names only its tenant and that version 16 cannot be dropped while one
// is recorded.
func TestMigrationSetPolicyAndRefuseDowngrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := openMigrated(t, ctx)
	f := seedCore(t, ctx, db)
	if _, err := db.ExecContext(ctx, `insert into provisioning_change (operation, tenant_id, provider_id) values ('set_policy', $1, $2)`, f.tenant, f.provider); err == nil {
		t.Fatal("set_policy recorded with a provider")
	}
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 16); err != nil {
		t.Fatalf("DownTo(16) before testing version 16: %v", err)
	}
	if _, err := provider.ApplyVersion(ctx, 16, false); err != nil {
		t.Fatalf("ApplyVersion(16, down) on an empty history: %v", err)
	}
	if _, err := db.ExecContext(ctx, `insert into provisioning_change (operation, tenant_id) values ('set_policy', $1)`, f.tenant); err == nil {
		t.Fatal("version 15 accepted set_policy")
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `insert into provisioning_change (operation, tenant_id) values ('set_policy', $1)`, f.tenant); err != nil {
		t.Fatalf("record set_policy: %v", err)
	}
	if _, err := provider.DownTo(ctx, 16); err != nil {
		t.Fatalf("DownTo(16) before testing version 16 refusal: %v", err)
	}
	if _, err = provider.ApplyVersion(ctx, 16, false); err == nil || !strings.Contains(err.Error(), "cannot downgrade while version 16 policy changes exist") {
		t.Fatalf("ApplyVersion(16, down) error = %v, want policy-change-preserving refusal", err)
	}
}

// TestLockedMigrationRunsWaitAndSchemaVersionReadsWithoutDDL runs two locked
// migrators at once against a fresh database: both finish at the current
// version, neither fails on a half-applied schema, and the serve-time read
// reports the version.
func TestLockedMigrationRunsWaitAndSchemaVersionReadsWithoutDDL(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	url := testpostgres.Start(t)
	pool, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if version, err := store.SchemaVersion(ctx, pool); err != nil || version != 0 {
		t.Fatalf("SchemaVersion() before migrate = %d, %v; want 0", version, err)
	}
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			db, err := sql.Open("pgx", url)
			if err != nil {
				errs <- err
				return
			}
			defer func() { _ = db.Close() }()
			provider, err := migrations.NewLockedProvider(db, migrations.Source)
			if err != nil {
				errs <- err
				return
			}
			_, err = provider.Up(ctx)
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent locked Up() error = %v", err)
		}
	}
	version, err := store.SchemaVersion(ctx, pool)
	if err != nil || version != migrations.CurrentVersion {
		t.Fatalf("SchemaVersion() = %d, %v; want %d", version, err, migrations.CurrentVersion)
	}
	if err := migrations.CheckServable(version); err != nil {
		t.Fatal(err)
	}
}
