package connectorgateway

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/jackc/pgx/v5/pgxpool"
)

type noPorts struct{}

func (noPorts) Port(ids.TenantID, ids.ProviderID, contracts.Role) contracts.Port { return nil }

// unreachableGateway has a pool that cannot connect, so a request that passes
// the token and the budget stops at the attempt check with 403.
func unreachableGateway(t *testing.T) (*Gateway, *Tokens) {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://dac@127.0.0.1:1/dac?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	tokens, err := NewTokens(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(pool, noPorts{}, tokens, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return g, tokens
}

func newIDs(t *testing.T) (ids.TenantID, ids.AttemptID) {
	t.Helper()
	tenant, err := ids.New[ids.Tenant]()
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := ids.New[ids.Attempt]()
	if err != nil {
		t.Fatal(err)
	}
	return tenant, attempt
}

func post(g *Gateway, bearer string) int {
	r := httptest.NewRequest(http.MethodPost, Path, nil)
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w.Code
}

// The advisory's reproduction, inverted: requests without a valid token are
// refused without spending any budget, so a signed request still reaches the
// attempt check afterwards.
func TestUnauthenticatedRequestsSpendNoBudget(t *testing.T) {
	g, tokens := unreachableGateway(t)
	tenant, attempt := newIDs(t)
	for i := range 3 * requestsPerTenant {
		bearer := ""
		if i%2 == 1 {
			bearer = "dacg1.forged.token.mac"
		}
		if code := post(g, bearer); code != http.StatusUnauthorized {
			t.Fatalf("request %d without a valid token = %d, want 401", i, code)
		}
	}
	if code := post(g, tokens.Issue(tenant, attempt)); code != http.StatusForbidden {
		t.Fatalf("signed request after the flood = %d, want 403 from the attempt check", code)
	}
}

func TestTenantRateIsPerTenant(t *testing.T) {
	r := newTenantRate(3, 100)
	a, _ := newIDs(t)
	b, _ := newIDs(t)
	now := time.Unix(1_000, 0)
	for i := range 3 {
		if !r.allow(a, now) {
			t.Fatalf("tenant a request %d refused within its budget", i)
		}
	}
	if r.allow(a, now) {
		t.Fatal("tenant a exceeded its budget")
	}
	if !r.allow(b, now) {
		t.Fatal("tenant b refused because tenant a spent its budget")
	}
	if !r.allow(a, now.Add(time.Second)) {
		t.Fatal("tenant a refused in the next second")
	}
}

func TestTenantRateSharesTheReplicaCapFairly(t *testing.T) {
	r := newTenantRate(4, 8)
	now := time.Unix(1_000, 0)
	tenants := make([]ids.TenantID, 3)
	for i := range tenants {
		tenants[i], _ = newIDs(t)
	}
	heavyA, heavyB, late := tenants[0], tenants[1], tenants[2]
	for range 4 {
		if !r.allow(heavyA, now) || !r.allow(heavyB, now) {
			t.Fatal("heavy tenants refused within their budgets")
		}
	}
	// The cap of 8 is spent. The late tenant's fair share is 8/3 = 2.
	if !r.allow(late, now) || !r.allow(late, now) {
		t.Fatal("a tenant under its fair share was locked out by tenants that spent the cap")
	}
	if r.allow(late, now) {
		t.Fatal("a tenant was admitted past its fair share of a spent cap")
	}
	if r.allow(heavyA, now) {
		t.Fatal("a heavy tenant was admitted past a spent cap")
	}
	for range 20 {
		other, _ := newIDs(t)
		r.allow(other, now)
	}
	if r.total > 16 {
		t.Fatalf("total = %d, want at most twice the cap", r.total)
	}
	if !r.allow(heavyA, now.Add(time.Second)) || len(r.counts) != 1 {
		t.Fatal("the window did not reset in the next second")
	}
}

func TestSlotPoolKeepsATenantToItsShare(t *testing.T) {
	p := newSlotPool(4, 2)
	tenants := make([]ids.TenantID, 3)
	for i := range tenants {
		tenants[i], _ = newIDs(t)
	}
	a, b, c := tenants[0], tenants[1], tenants[2]
	if !p.tryAcquire(a) || !p.tryAcquire(a) {
		t.Fatal("tenant a refused within its share")
	}
	if p.tryAcquire(a) {
		t.Fatal("tenant a took more than its share")
	}
	if !p.tryAcquire(b) || !p.tryAcquire(b) {
		t.Fatal("tenant b refused while tenant a held its share")
	}
	if p.tryAcquire(c) {
		t.Fatal("tenant c acquired past the global cap")
	}
	p.release(a)
	if !p.tryAcquire(c) {
		t.Fatal("tenant c refused after a slot was released")
	}
	p.release(a)
	if _, ok := p.perTenant[a]; ok {
		t.Fatal("a tenant with no slots keeps an entry")
	}
}
