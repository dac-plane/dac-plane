//go:build integration

package provision_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	"github.com/dac-plane/dac-plane/internal/platform/migrations"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/provision"
	testpostgres "github.com/dac-plane/dac-plane/internal/testsupport/postgres"
)

const (
	issuer  = "https://issuer.example/realms/a"
	subject = "248289761001"
)

var provisionedAt = time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)

func setup(t *testing.T) (context.Context, *pgxpool.Pool, *provision.Provisioner) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	databaseURL := testpostgres.Start(t)
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	_ = db.Close()
	pool, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	provisioner, err := provision.New(pool, func() time.Time { return provisionedAt })
	if err != nil {
		t.Fatal(err)
	}
	return ctx, pool, provisioner
}

func mustID[K any](t *testing.T) ids.ID[K] {
	t.Helper()
	id, err := ids.New[K]()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func changes(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tenant ids.TenantID) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select operation from provisioning_change where tenant_id = $1 order by change_id`, tenant.String())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var operations []string
	for rows.Next() {
		var operation string
		if err := rows.Scan(&operation); err != nil {
			t.Fatal(err)
		}
		operations = append(operations, operation)
	}
	return operations
}

func TestProvisionIdentityLifecycle(t *testing.T) {
	ctx, pool, p := setup(t)
	requested := mustID[ids.Tenant](t)
	tenant, err := p.CreateTenant(ctx, requested)
	if err != nil || tenant != requested {
		t.Fatalf("CreateTenant() = %v, %v", tenant, err)
	}
	if again, err := p.CreateTenant(ctx, tenant); err != nil || again != tenant {
		t.Fatalf("repeated CreateTenant() = %v, %v", again, err)
	}
	principal, err := p.CreatePrincipal(ctx, tenant, ids.PrincipalID{}, identity.PrincipalHuman)
	if err != nil {
		t.Fatalf("CreatePrincipal() error = %v", err)
	}
	if _, err := p.CreatePrincipal(ctx, tenant, principal, identity.PrincipalService); !errors.Is(err, provision.ErrConflict) {
		t.Fatalf("CreatePrincipal(other kind) error = %v, want ErrConflict", err)
	}
	if err := p.BindIdentity(ctx, tenant, principal, issuer, subject); err != nil {
		t.Fatalf("BindIdentity() error = %v", err)
	}
	if err := p.BindIdentity(ctx, tenant, principal, issuer, subject); err != nil {
		t.Fatalf("repeated BindIdentity() error = %v", err)
	}
	resolved, err := store.ResolveIdentityBinding(ctx, pool, issuer, subject, tenant)
	if err != nil || resolved.ID != principal || resolved.Kind != identity.PrincipalHuman {
		t.Fatalf("ResolveIdentityBinding() = %+v, %v", resolved, err)
	}
	binding, err := store.GetIdentityBinding(ctx, pool, tenant, issuer, subject)
	if err != nil || !binding.Enabled || !binding.UpdatedAt.Equal(provisionedAt) {
		t.Fatalf("GetIdentityBinding() = %+v, %v", binding, err)
	}

	other, err := p.CreatePrincipal(ctx, tenant, ids.PrincipalID{}, identity.PrincipalHuman)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.BindIdentity(ctx, tenant, other, issuer, subject); !errors.Is(err, provision.ErrConflict) {
		t.Fatalf("rebinding to another principal error = %v, want ErrConflict", err)
	}

	if err := p.UnbindIdentity(ctx, tenant, issuer, subject); err != nil {
		t.Fatalf("UnbindIdentity() error = %v", err)
	}
	if _, err := store.ResolveIdentityBinding(ctx, pool, issuer, subject, tenant); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("resolve after unbind error = %v, want ErrNotFound", err)
	}
	if err := p.UnbindIdentity(ctx, tenant, issuer, "never-bound"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unbind unknown identity error = %v, want ErrNotFound", err)
	}
	if err := p.BindIdentity(ctx, tenant, principal, issuer, subject); err != nil {
		t.Fatalf("re-enable binding error = %v", err)
	}

	want := []string{"create_tenant", "create_tenant", "create_principal", "bind_identity", "bind_identity", "create_principal", "unbind_identity", "bind_identity"}
	if got := changes(t, ctx, pool, tenant); !slices.Equal(got, want) {
		t.Fatalf("provisioning changes = %v, want %v", got, want)
	}
}

func TestProvisionBindingIsScopedToItsTenant(t *testing.T) {
	ctx, pool, p := setup(t)
	first, _ := p.CreateTenant(ctx, ids.TenantID{})
	second, _ := p.CreateTenant(ctx, ids.TenantID{})
	firstPrincipal, err := p.CreatePrincipal(ctx, first, ids.PrincipalID{}, identity.PrincipalHuman)
	if err != nil {
		t.Fatal(err)
	}
	secondPrincipal, err := p.CreatePrincipal(ctx, second, ids.PrincipalID{}, identity.PrincipalHuman)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.BindIdentity(ctx, first, firstPrincipal, issuer, subject); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveIdentityBinding(ctx, pool, issuer, subject, second); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("binding leaked into another tenant: %v", err)
	}
	if err := p.BindIdentity(ctx, second, firstPrincipal, issuer, subject); err == nil {
		t.Fatal("bound a principal of another tenant")
	}
	if err := p.BindIdentity(ctx, second, secondPrincipal, issuer, subject); err != nil {
		t.Fatal(err)
	}
	for tenant, want := range map[ids.TenantID]ids.PrincipalID{first: firstPrincipal, second: secondPrincipal} {
		if resolved, err := store.ResolveIdentityBinding(ctx, pool, issuer, subject, tenant); err != nil || resolved.ID != want {
			t.Fatalf("tenant %s resolved %+v, %v; want %s", tenant, resolved, err, want)
		}
	}
	if _, err := store.ResolveIdentityBinding(ctx, pool, "https://other.example", subject, first); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("subject matched under another issuer: %v", err)
	}
}

func TestProvisionTenantReaderGrantAndRevoke(t *testing.T) {
	ctx, pool, p := setup(t)
	tenant, _ := p.CreateTenant(ctx, ids.TenantID{})
	principal, err := p.CreatePrincipal(ctx, tenant, ids.PrincipalID{}, identity.PrincipalService)
	if err != nil {
		t.Fatal(err)
	}
	reader := func() bool {
		u, err := store.Begin(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = u.Rollback(ctx) }()
		enabled, err := store.LockTenantReader(ctx, u, tenant, principal)
		if err != nil {
			t.Fatal(err)
		}
		return enabled
	}
	if reader() {
		t.Fatal("reader before grant")
	}
	if err := p.SetTenantReader(ctx, tenant, principal, true); err != nil || !reader() {
		t.Fatalf("grant: %v, reader %v", err, reader())
	}
	if err := p.SetTenantReader(ctx, tenant, principal, false); err != nil || reader() {
		t.Fatalf("revoke: %v, reader %v", err, reader())
	}
	if err := p.SetTenantReader(ctx, tenant, mustID[ids.Principal](t), true); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("grant to unknown principal error = %v", err)
	}
}

func TestProvisioningChangesAreImmutable(t *testing.T) {
	ctx, pool, p := setup(t)
	tenant, _ := p.CreateTenant(ctx, ids.TenantID{})
	if _, err := pool.Exec(ctx, `update provisioning_change set operation = 'grant_reader' where tenant_id = $1`, tenant.String()); err == nil {
		t.Fatal("provisioning change updated")
	}
	if _, err := pool.Exec(ctx, `delete from provisioning_change where tenant_id = $1`, tenant.String()); err == nil {
		t.Fatal("provisioning change deleted")
	}
}

func TestProvisionCommandWritesJSON(t *testing.T) {
	ctx, pool, p := setup(t)
	open := func(context.Context) (*provision.Provisioner, func(), error) { return p, func() {}, nil }
	run := func(args ...string) map[string]string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := provision.Run(ctx, args, &stdout, &stderr, open); code != provision.ExitOK {
			t.Fatalf("Run(%v) = %d: %s", args, code, stderr.String())
		}
		var result map[string]string
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			t.Fatalf("output %q: %v", stdout.String(), err)
		}
		return result
	}
	tenant := run("tenant")["tenant_id"]
	principal := run("principal", "-tenant", tenant, "-kind", "service")["principal_id"]
	run("bind", "-tenant", tenant, "-principal", principal, "-issuer", issuer, "-subject", "ci-runner")
	run("grant-reader", "-tenant", tenant, "-principal", principal)
	tenantID, _ := ids.Parse[ids.Tenant](tenant)
	if resolved, err := store.ResolveIdentityBinding(ctx, pool, issuer, "ci-runner", tenantID); err != nil || resolved.ID.String() != principal || resolved.Kind != identity.PrincipalService {
		t.Fatalf("resolved %+v, %v", resolved, err)
	}

	var stdout, stderr bytes.Buffer
	code := provision.Run(ctx, []string{"bind", "-tenant", tenant, "-principal", principal, "-issuer", "http://plain.example", "-subject", "x"}, &stdout, &stderr, open)
	if code != provision.ExitUsage || stdout.Len() != 0 {
		t.Fatalf("plaintext issuer: code %d stdout %q", code, stdout.String())
	}
}

func TestProvisionAdapterLifecycle(t *testing.T) {
	ctx, pool, p := setup(t)
	tenant, err := p.CreateTenant(ctx, ids.TenantID{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.RegisterProvider(ctx, mustID[ids.Tenant](t), ids.ProviderID{}, contracts.RoleRuntime, nil, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("RegisterProvider(unknown tenant) error = %v, want ErrNotFound", err)
	}
	environment, err := p.RegisterProvider(ctx, tenant, ids.ProviderID{}, contracts.RoleEnvironment, nil, "")
	if err != nil {
		t.Fatalf("RegisterProvider(environment) error = %v", err)
	}
	if _, err := p.RegisterProvider(ctx, tenant, ids.ProviderID{}, contracts.RoleRuntime, &environment, ""); !errors.Is(err, provision.ErrConflict) {
		t.Fatalf("RegisterProvider(store is an environment) error = %v, want ErrConflict", err)
	}
	artifactStore, err := p.RegisterProvider(ctx, tenant, ids.ProviderID{}, contracts.RoleArtifactStore, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := p.RegisterProvider(ctx, tenant, ids.ProviderID{}, contracts.RoleRuntime, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := p.RegisterProvider(ctx, tenant, runtime, contracts.RoleRuntime, &artifactStore, ""); err != nil || again != runtime {
		t.Fatalf("RegisterProvider(add store) = %v, %v", again, err)
	}
	// A harness provider is both a runtime and an environment.
	if again, err := p.RegisterProvider(ctx, tenant, runtime, contracts.RoleEnvironment, nil, ""); err != nil || again != runtime {
		t.Fatalf("RegisterProvider(second role) = %v, %v", again, err)
	}

	if err := p.BindAdapter(ctx, tenant, mustID[ids.Provider](t), contracts.RoleRuntime, issuer, subject); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("BindAdapter(unregistered) error = %v, want ErrNotFound", err)
	}
	if err := p.BindAdapter(ctx, tenant, artifactStore, contracts.RoleRuntime, issuer, subject); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("BindAdapter(unregistered role) error = %v, want ErrNotFound", err)
	}
	if err := p.BindAdapter(ctx, tenant, runtime, contracts.RoleRuntime, issuer, subject); err != nil {
		t.Fatalf("BindAdapter() error = %v", err)
	}
	if err := p.BindAdapter(ctx, tenant, runtime, contracts.RoleRuntime, issuer, subject); err != nil {
		t.Fatalf("repeated BindAdapter() error = %v", err)
	}
	if err := p.BindAdapter(ctx, tenant, runtime, contracts.RoleEnvironment, issuer, subject); !errors.Is(err, provision.ErrConflict) {
		t.Fatalf("BindAdapter(second registration) error = %v, want ErrConflict", err)
	}
	resolved, err := store.ResolveAdapterBinding(ctx, pool, issuer, subject)
	if err != nil || resolved.Provider != runtime || resolved.Tenant != tenant || resolved.Role != contracts.RoleRuntime ||
		resolved.ArtifactStore == nil || *resolved.ArtifactStore != artifactStore {
		t.Fatalf("ResolveAdapterBinding() = %+v, %v", resolved, err)
	}

	unbound, err := p.UnbindAdapter(ctx, issuer, subject)
	if err != nil || unbound.Provider != runtime || unbound.Enabled {
		t.Fatalf("UnbindAdapter() = %+v, %v", unbound, err)
	}
	if _, err := store.ResolveAdapterBinding(ctx, pool, issuer, subject); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("resolve after unbind error = %v, want ErrNotFound", err)
	}
	if _, err := p.UnbindAdapter(ctx, issuer, "never-bound"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unbind unknown adapter error = %v, want ErrNotFound", err)
	}

	want := []string{"create_tenant", "register_provider", "register_provider", "register_provider", "register_provider", "register_provider", "bind_adapter", "bind_adapter", "unbind_adapter"}
	if got := changes(t, ctx, pool, tenant); !slices.Equal(got, want) {
		t.Fatalf("provisioning changes = %v, want %v", got, want)
	}
}

func TestProvisionQualifyHarnessSeedsOnce(t *testing.T) {
	ctx, pool, p := setup(t)
	tenant, err := p.CreateTenant(ctx, ids.TenantID{})
	if err != nil {
		t.Fatal(err)
	}
	artifactStore, err := p.RegisterProvider(ctx, tenant, ids.ProviderID{}, contracts.RoleArtifactStore, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.QualifyHarness(ctx, tenant, artifactStore, lifecycle.HarnessLive); !errors.Is(err, provision.ErrConflict) {
		t.Fatalf("QualifyHarness(not a runtime) error = %v, want ErrConflict", err)
	}
	runtime, err := p.RegisterProvider(ctx, tenant, ids.ProviderID{}, contracts.RoleRuntime, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	harness, err := p.QualifyHarness(ctx, tenant, runtime, lifecycle.HarnessLive)
	if err != nil || harness.Mode != lifecycle.HarnessLive || harness.Version != 1 {
		t.Fatalf("QualifyHarness() = %+v, %v", harness, err)
	}
	if again, err := p.QualifyHarness(ctx, tenant, runtime, lifecycle.HarnessLive); err != nil || !again.UpdatedAt.Equal(harness.UpdatedAt) {
		t.Fatalf("repeated QualifyHarness() = %+v, %v; want the existing qualification", again, err)
	}
	if _, err := p.QualifyHarness(ctx, tenant, runtime, lifecycle.HarnessShadow); !errors.Is(err, provision.ErrConflict) {
		t.Fatalf("QualifyHarness(other mode) error = %v, want ErrConflict", err)
	}
	stored, err := store.GetHarness(ctx, pool, tenant, runtime)
	if err != nil || stored.Mode != lifecycle.HarnessLive {
		t.Fatalf("stored harness = %+v, %v", stored, err)
	}
	var changes int
	if err := pool.QueryRow(ctx, `select count(*) from provisioning_change where operation = 'qualify_harness' and tenant_id = $1 and provider_id = $2`, tenant.String(), runtime.String()).Scan(&changes); err != nil || changes != 1 {
		t.Fatalf("qualify_harness changes = %d, %v; want one", changes, err)
	}
}

func TestProvisionSetPolicyAdvancesTheGenerationOnce(t *testing.T) {
	ctx, pool, p := setup(t)
	tenant, err := p.CreateTenant(ctx, ids.TenantID{})
	if err != nil {
		t.Fatal(err)
	}
	ask := map[identity.ActionClass]identity.Permission{"process.exec": identity.PermissionAsk, "fs.write": identity.PermissionAsk}
	denies := []identity.DenyPolicy{{Action: "fs.write", Target: "/etc"}}
	policy, err := p.SetPolicy(ctx, tenant, ask, ask, denies, identity.ExposureRules{})
	if err != nil || policy.Generation != 2 {
		t.Fatalf("SetPolicy() = %+v, %v; want generation 2", policy, err)
	}
	stored, err := store.GetPolicy(ctx, pool, tenant)
	if err != nil || stored.Generation != 2 || stored.Effective("process.exec") != identity.PermissionAsk || !slices.Equal(stored.Denies, denies) {
		t.Fatalf("GetPolicy() = %+v, %v", stored, err)
	}
	if again, err := p.SetPolicy(ctx, tenant, ask, ask, denies, identity.ExposureRules{}); err != nil || again.Generation != 2 {
		t.Fatalf("repeated SetPolicy() = %+v, %v; want generation 2 unchanged", again, err)
	}
	if got := changes(t, ctx, pool, tenant); !slices.Equal(got, []string{"create_tenant", "set_policy"}) {
		t.Fatalf("changes after a repeat = %v", got)
	}
	rules := identity.ExposureRules{
		Actions: map[identity.ActionClass]identity.ExposureRule{"connector.send_mail": {OnObserved: identity.ExposureAsk}},
		Reads:   []identity.ActionClass{"connector.get_issue"},
	}
	for range 2 {
		ruled, err := p.SetPolicy(ctx, tenant, ask, ask, denies, rules)
		if err != nil || ruled.Generation != 3 || !ruled.Exposure.Equal(rules) {
			t.Fatalf("SetPolicy() with exposure rules = %+v, %v; want generation 3 once", ruled, err)
		}
	}
	cleared, err := p.SetPolicy(ctx, tenant, nil, nil, nil, identity.ExposureRules{})
	if err != nil || cleared.Generation != 4 || !cleared.Exposure.IsZero() || cleared.Effective("process.exec") != identity.PermissionNever || len(cleared.Denies) != 0 {
		t.Fatalf("clearing SetPolicy() = %+v, %v", cleared, err)
	}
	if got := changes(t, ctx, pool, tenant); !slices.Equal(got, []string{"create_tenant", "set_policy", "set_policy", "set_policy"}) {
		t.Fatalf("changes = %v", got)
	}
	if _, err := p.SetPolicy(ctx, mustID[ids.Tenant](t), ask, ask, nil, identity.ExposureRules{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("SetPolicy(unknown tenant) error = %v, want ErrNotFound", err)
	}
	if _, err := p.SetPolicy(ctx, tenant, map[identity.ActionClass]identity.Permission{"fs.write": "sometimes"}, ask, nil, identity.ExposureRules{}); !errors.Is(err, identity.ErrInvalid) {
		t.Fatalf("SetPolicy(unknown permission) error = %v, want ErrInvalid", err)
	}
}

func TestProvisionSetPolicyRefusesAStaleGeneration(t *testing.T) {
	ctx, pool, p := setup(t)
	tenant, err := p.CreateTenant(ctx, ids.TenantID{})
	if err != nil {
		t.Fatal(err)
	}
	provision.SetBeforePolicyUpdate(p, func() {
		if _, err := pool.Exec(ctx, `update policy set generation = generation + 1 where tenant_id = $1`, tenant.String()); err != nil {
			t.Errorf("concurrent policy change: %v", err)
		}
	})
	ask := map[identity.ActionClass]identity.Permission{"process.exec": identity.PermissionAsk}
	if _, err := p.SetPolicy(ctx, tenant, ask, ask, nil, identity.ExposureRules{}); !errors.Is(err, provision.ErrConflict) {
		t.Fatalf("SetPolicy() under a concurrent change error = %v, want ErrConflict", err)
	}
	stored, err := store.GetPolicy(ctx, pool, tenant)
	if err != nil || stored.Generation != 2 || len(stored.Settings) != 0 {
		t.Fatalf("policy after the conflict = %+v, %v; want only the concurrent change", stored, err)
	}
	if got := changes(t, ctx, pool, tenant); !slices.Equal(got, []string{"create_tenant"}) {
		t.Fatalf("changes after the conflict = %v", got)
	}
}

func TestProvisionSetPolicyCommandWritesJSON(t *testing.T) {
	ctx, _, p := setup(t)
	open := func(context.Context) (*provision.Provisioner, func(), error) { return p, func() {}, nil }
	run := func(args ...string) map[string]string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := provision.Run(ctx, args, &stdout, &stderr, open); code != provision.ExitOK {
			t.Fatalf("Run(%v) = %d: %s", args, code, stderr.String())
		}
		var result map[string]string
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			t.Fatalf("output %q: %v", stdout.String(), err)
		}
		return result
	}
	tenant := run("tenant")["tenant_id"]
	policy := []string{"set-policy", "-tenant", tenant, "-settings", `{"process.exec":"ask","fs.write":"ask"}`, "-ceiling", `{"process.exec":"ask","fs.write":"ask"}`}
	if got := run(policy...); got["tenant_id"] != tenant || got["generation"] != "2" {
		t.Fatalf("set-policy = %v", got)
	}
	if got := run(policy...); got["generation"] != "2" {
		t.Fatalf("repeated set-policy = %v", got)
	}
}

func TestProvisionSetSealingRecordsEachChangeOnce(t *testing.T) {
	ctx, pool, unconfigured := setup(t)
	tenant, err := unconfigured.CreateTenant(ctx, ids.TenantID{})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []store.SealingMode{store.SealingBestEffort, store.SealingRequired} {
		if err := unconfigured.SetSealing(ctx, tenant, mode); !errors.Is(err, provision.ErrSealingNotConfigured) {
			t.Fatalf("SetSealing(%s) without a TSA = %v, want ErrSealingNotConfigured", mode, err)
		}
	}
	if err := unconfigured.SetSealing(ctx, tenant, store.SealingOff); err != nil {
		t.Fatalf("SetSealing(off) without a TSA: %v", err)
	}
	if got := changes(t, ctx, pool, tenant); !slices.Equal(got, []string{"create_tenant"}) {
		t.Fatalf("refused or unchanged modes recorded changes: %v", got)
	}
	p, err := provision.New(pool, time.Now, provision.WithSealing())
	if err != nil {
		t.Fatal(err)
	}
	policy, err := store.GetPolicy(ctx, pool, tenant)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []store.SealingMode{store.SealingRequired, store.SealingRequired, store.SealingOff} {
		if err := p.SetSealing(ctx, tenant, mode); err != nil {
			t.Fatalf("SetSealing(%s): %v", mode, err)
		}
	}
	if mode, err := store.GetSealingMode(ctx, pool, tenant); err != nil || mode != store.SealingOff {
		t.Fatalf("GetSealingMode() = %q, %v; want off", mode, err)
	}
	if got := changes(t, ctx, pool, tenant); !slices.Equal(got, []string{"create_tenant", "set_sealing", "set_sealing"}) {
		t.Fatalf("changes = %v, want one per real change", got)
	}
	if after, err := store.GetPolicy(ctx, pool, tenant); err != nil || after.Generation != policy.Generation {
		t.Fatalf("SetSealing moved the policy generation: %+v, %v", after, err)
	}
	if err := p.SetSealing(ctx, mustID[ids.Tenant](t), store.SealingRequired); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("SetSealing(unknown tenant) error = %v, want ErrNotFound", err)
	}
}
