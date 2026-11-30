package a2asurface

import (
	"net/http"
	"testing"
	"time"
)

func TestRateLimiterBurstsThenRefuses(t *testing.T) {
	l := newRateLimiter(2, time.Hour)
	now := time.Unix(1_700_000_000, 0)
	if !l.allow("client", now) {
		t.Fatal("fixed window did not accept its first request")
	}
	if !l.allow("client", now) {
		t.Fatal("fixed window did not accept its second request")
	}
	if l.allow("client", now) {
		t.Fatal("fixed window accepted a request beyond its limit")
	}
	if !l.allow("other", now) {
		t.Fatal("a different client was refused by another's window")
	}
	// A fresh window reopens the client's budget.
	if !l.allow("client", now.Add(2*time.Hour)) {
		t.Fatal("a new window did not reopen the budget")
	}
}

func TestAuthCacheRemembersARefusal(t *testing.T) {
	c := newAuthCache(time.Minute)
	now := time.Unix(1_700_000_000, 0)
	key := authKey(tenantID, agentID, "junk")
	if got := c.get(key, now); got != 0 {
		t.Fatalf("cold cache = %d, want 0", got)
	}
	c.put(key, http.StatusUnauthorized, now)
	if got := c.get(key, now.Add(time.Second)); got != http.StatusUnauthorized {
		t.Fatalf("cached refusal = %d, want 401", got)
	}
	if got := c.get(key, now.Add(2*time.Minute)); got != 0 {
		t.Fatalf("expired refusal = %d, want 0", got)
	}
	// A different bearer shares nothing.
	if got := c.get(authKey(tenantID, agentID, "other"), now); got != 0 {
		t.Fatalf("cross-bearer cache hit = %d, want 0", got)
	}
}

// A refused bearer must be answered locally on its next request instead of
// being replayed to the Surface API, while a good bearer keeps its live card.
func TestActiveAgentCachesAuthRefusal(t *testing.T) {
	var calls int
	h := newTestSurface(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer owner" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		upstreamAgent(w, "Reviewer", "active", 1)
	})
	for i := 0; i < 2; i++ {
		if res := request(h, "GET", cardPath, "bad-token", "", ""); res.Code != http.StatusUnauthorized {
			t.Fatalf("bad token refusal %d = %d", i, res.Code)
		}
	}
	if calls != 1 {
		t.Fatalf("bad token upstream calls = %d, want the second refused locally", calls)
	}
	if res := request(h, "GET", cardPath, "owner", "", ""); res.Code != http.StatusOK {
		t.Fatalf("good token card = %d", res.Code)
	}
}
