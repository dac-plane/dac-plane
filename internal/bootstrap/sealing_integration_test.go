//go:build integration

package bootstrap

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/config"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/platform/migrations"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/provision"
	testpostgres "github.com/dac-plane/dac-plane/internal/testsupport/postgres"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestNewRefusesASealingTenantWithoutATimeStampingAuthority(t *testing.T) {
	ctx := context.Background()
	databaseURL := testpostgres.Start(t)
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	migrator, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
	pool, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	p, err := provision.New(pool, time.Now, provision.WithSealing())
	if err != nil {
		t.Fatal(err)
	}
	tenant, err := p.CreateTenant(ctx, ids.TenantID{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DatabaseURL: databaseURL, DatabaseConnectTimeout: 30 * time.Second}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	if err := p.SetSealing(ctx, tenant, store.SealingRequired); err != nil {
		t.Fatal(err)
	}
	if application, err := New(ctx, cfg, logger); err == nil || !strings.Contains(err.Error(), tenant.String()) {
		if application != nil {
			application.Close()
		}
		t.Fatalf("New() with a sealing tenant and no TSA = %v, want an error naming %s", err, tenant)
	}

	if err := p.SetSealing(ctx, tenant, store.SealingOff); err != nil {
		t.Fatal(err)
	}
	application, err := New(ctx, cfg, logger)
	if err != nil {
		t.Fatalf("New() once the tenant turned sealing off: %v", err)
	}
	application.Close()
}
