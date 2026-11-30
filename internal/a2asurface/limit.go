package a2asurface

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"sync"
	"time"
)

// waitPool bounds how many upstream-streaming and blocking-send slots a tenant
// may hold. A single global pool of maxTaskWaits lets one tenant hold every
// slot and 429 every other tenant, so the pool is split: a tenant is capped at
// a fair share while the whole process stays capped at maxTaskWaits.
type waitPool struct {
	mu           sync.Mutex
	global       int
	perTenant    map[string]int
	globalCap    int
	perTenantCap int
}

func newWaitPool(globalCap, perTenantCap int) *waitPool {
	return &waitPool{perTenant: make(map[string]int), globalCap: globalCap, perTenantCap: perTenantCap}
}

func (p *waitPool) tryAcquire(tenant string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.global >= p.globalCap || p.perTenant[tenant] >= p.perTenantCap {
		return false
	}
	p.global++
	p.perTenant[tenant]++
	return true
}

func (p *waitPool) release(tenant string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.global > 0 {
		p.global--
	}
	if p.perTenant[tenant] > 0 {
		p.perTenant[tenant]--
	}
	if p.perTenant[tenant] == 0 {
		// Drop an exhausted tenant so a long-running surface does not keep an
		// entry for every tenant that ever held a slot.
		delete(p.perTenant, tenant)
	}
}

// rateLimiter is a fixed-window limit per client key. It bounds the rate at
// which any one source may reach the surface, so a junk-bearer flood cannot
// drive unbounded upstream work.
type rateLimiter struct {
	mu      sync.Mutex
	windows map[string]*window
	limit   int
	window  time.Duration
}

type window struct {
	count int
	reset time.Time
}

func newRateLimiter(limit int, duration time.Duration) *rateLimiter {
	return &rateLimiter{windows: make(map[string]*window), limit: limit, window: duration}
}

func (l *rateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.windows) > 4096 {
		for k, w := range l.windows {
			if now.After(w.reset) {
				delete(l.windows, k)
			}
		}
	}
	w, ok := l.windows[key]
	if !ok || now.After(w.reset) {
		l.windows[key] = &window{count: 1, reset: now.Add(l.window)}
		return true
	}
	if w.count >= l.limit {
		return false
	}
	w.count++
	return true
}

// authCache remembers a failed upstream auth for a short while so repeated
// junk-bearer requests are refused locally instead of replaying the bearer
// against the Surface API on every call.
type authCache struct {
	mu   sync.Mutex
	seen map[string]authHit
	ttl  time.Duration
}

type authHit struct {
	status  int
	expires time.Time
}

func newAuthCache(ttl time.Duration) *authCache {
	return &authCache{seen: make(map[string]authHit), ttl: ttl}
}

// get returns the cached status for the bearer, and 0 when there is none.
func (c *authCache) get(key string, now time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	hit, ok := c.seen[key]
	if !ok || now.After(hit.expires) {
		delete(c.seen, key)
		return 0
	}
	return hit.status
}

func (c *authCache) put(key string, status int, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seen) > 4096 {
		for k, h := range c.seen {
			if now.After(h.expires) {
				delete(c.seen, k)
			}
		}
	}
	c.seen[key] = authHit{status: status, expires: now.Add(c.ttl)}
}

func authKey(tenant, agent, bearer string) string {
	sum := sha256.Sum256([]byte(tenant + "\x00" + agent + "\x00" + bearer))
	return hex.EncodeToString(sum[:])
}

func clientKey(r *http.Request) string {
	// Rate-limit by the peer address only, not the ephemeral source port, so a
	// client cannot evade the limit by rotating connections.
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
