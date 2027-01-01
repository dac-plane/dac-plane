//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/platform/migrations"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	testpostgres "github.com/dac-plane/dac-plane/internal/testsupport/postgres"
)

// TestClosedChannelCountsUntilALaterRow: a closed row takes the channel off
// the origins a decision reads, as of that decision, and a later one puts it
// back. The database itself refuses to close anything else.
func TestClosedChannelCountsUntilALaterRow(t *testing.T) {
	ctx, pool := setupTestDB(t)
	f := seedExposure(t, ctx, pool, seedConnectorTenant(t, ctx, pool))
	unknown := func(channel store.ExposureChannelName) store.Exposure {
		return store.Exposure{Level: store.ExposureUnknown, Kind: store.ExposureChannel, Channel: channel}
	}
	closed := unknown(store.ChannelHostedModelTools)
	closed.Level, closed.Evidence = store.ExposureClosed, identity.EvidenceProbed
	inTx(t, ctx, pool, func(uow *store.UnitOfWork) {
		if _, err := store.AppendExposure(ctx, uow, f.tenant, f.attempt.ID, f.at, unknown(store.ChannelSandboxReads), unknown(store.ChannelHostedModelTools), closed, unknown(store.ChannelHostedModelTools)); err != nil {
			t.Fatal(err)
		}
	})
	rows, err := store.ListExposure(ctx, pool, f.tenant, f.attempt.ID)
	if err != nil || len(rows) != 4 || rows[2].Level != store.ExposureClosed || rows[2].Evidence != identity.EvidenceProbed || rows[1].Evidence != "" {
		t.Fatalf("ListExposure() = %+v, %v", rows, err)
	}
	for upTo, want := range map[uint64]int{2: 2, 3: 1, 4: 2} {
		origins, err := store.ListExposureOrigins(ctx, pool, f.tenant, f.attempt.ID, upTo)
		if err != nil || len(origins) != want {
			t.Errorf("origins up to %d = %+v, %v; want %d", upTo, origins, err, want)
		}
		if current := store.CurrentExposure(rows[:upTo]); len(current) != want {
			t.Errorf("current exposure up to %d = %+v, want %d", upTo, current, want)
		}
	}
	for name, values := range map[string]string{
		"closed brief":            `'closed', 'brief', null, 'declared'`,
		"closed sandbox reads":    `'closed', 'channel', 'sandbox_reads', 'declared'`,
		"closed host egress":      `'closed', 'channel', 'host_egress', 'probed'`,
		"closed before recording": `'closed', 'channel', 'before_recording', 'probed'`,
		"closed without evidence": `'closed', 'channel', 'local_execution', null`,
		"unknown with evidence":   `'unknown', 'channel', 'local_execution', 'declared'`,
		"brief with evidence":     `'unknown', 'brief', null, 'declared'`,
	} {
		_, err := pool.Exec(ctx, `insert into attempt_exposure (tenant_id, attempt_id, seq, recorded_at, level, kind, channel, evidence) values ($1, $2, 5, $3, `+values+`)`,
			f.tenant.String(), f.attempt.ID.String(), f.at)
		if err == nil || !strings.Contains(err.Error(), "violates check constraint") {
			t.Errorf("%s: insert error = %v, want a check violation", name, err)
		}
	}
}

// TestClosedChannelsRefuseDowngrade keeps recorded closures: schema 28 goes
// down only while there are none, and schema 27 records none.
func TestClosedChannelsRefuseDowngrade(t *testing.T) {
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
	f := seedExposure(t, ctx, pool, seedConnectorTenant(t, ctx, pool))
	add := func(e store.Exposure) {
		t.Helper()
		inTx(t, ctx, pool, func(uow *store.UnitOfWork) {
			if _, err := store.AppendExposure(ctx, uow, f.tenant, f.attempt.ID, f.at, e); err != nil {
				t.Fatal(err)
			}
		})
	}
	channel := store.Exposure{Level: store.ExposureUnknown, Kind: store.ExposureChannel, Channel: store.ChannelLocalExecution}
	add(channel)
	if _, err := provider.DownTo(ctx, 27); err != nil {
		t.Fatalf("DownTo(27) without closed channels error = %v", err)
	}
	if available, err := store.ClosedChannelsAvailable(ctx, pool); err != nil || available {
		t.Fatalf("ClosedChannelsAvailable() on schema 27 = %v, %v", available, err)
	}
	// The binary still records and reads exposure on the earlier schema.
	add(channel)
	if rows, err := store.ListExposure(ctx, pool, f.tenant, f.attempt.ID); err != nil || len(rows) != 2 {
		t.Fatalf("ListExposure() on schema 27 = %+v, %v", rows, err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	channel.Level, channel.Evidence = store.ExposureClosed, identity.EvidenceDeclared
	add(channel)
	if _, err := provider.DownTo(ctx, 27); err == nil || !strings.Contains(err.Error(), "cannot downgrade while closed channels") {
		t.Fatalf("DownTo(27) with a closed channel error = %v, want the refusal", err)
	}
}
