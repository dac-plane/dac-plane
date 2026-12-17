package connectorgateway

import (
	"sync"
	"time"

	"github.com/dac-plane/dac-plane/internal/ids"
)

const (
	// requestsPerTenant and requestsPerReplica bound how fast attempts may
	// reach the database through the gateway, per second on one replica. A
	// tenant may use at most a quarter of the replica's budget.
	requestsPerTenant  = 100
	requestsPerReplica = 400
	// globalSlots bounds the calls a replica holds open at once; one tenant
	// may hold at most tenantSlots of them, so a tenant whose calls wait for
	// approvals cannot block every other tenant.
	globalSlots = 64
	tenantSlots = 16
)

// tenantRate is a one-second fixed window, per tenant under a replica-wide
// cap. It is charged only after the gateway token verifies, so requests
// without a valid token never use any budget. The counts hold only the
// current second, so they never outgrow the tenants active in it.
//
// The replica cap is shared max-min fairly: once it is spent, a tenant is
// still admitted while it is under its fair share of the cap, the cap divided
// by the tenants active this second and at least one. So tenants that spend
// the cap together cannot lock out another tenant. Past the cap only fair
// shares are admitted, and never more than the cap again, so the total stays
// within twice the cap.
type tenantRate struct {
	mu          sync.Mutex
	tenantLimit int
	globalLimit int
	second      int64
	total       int
	counts      map[ids.TenantID]int
}

func newTenantRate(tenantLimit, globalLimit int) *tenantRate {
	return &tenantRate{tenantLimit: tenantLimit, globalLimit: globalLimit, counts: make(map[ids.TenantID]int)}
}

func (r *tenantRate) allow(tenant ids.TenantID, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if second := now.Unix(); second != r.second {
		r.second, r.total = second, 0
		clear(r.counts)
	}
	used := r.counts[tenant]
	if used >= r.tenantLimit {
		return false
	}
	if r.total >= 2*r.globalLimit {
		return false
	}
	if r.total >= r.globalLimit {
		active := len(r.counts)
		if used == 0 {
			active++
		}
		if used >= max(1, r.globalLimit/active) {
			return false
		}
	}
	r.total++
	r.counts[tenant]++
	return true
}

// slotPool bounds open calls per replica and per tenant.
type slotPool struct {
	mu        sync.Mutex
	global    int
	perTenant map[ids.TenantID]int
	globalCap int
	tenantCap int
}

func newSlotPool(globalCap, tenantCap int) *slotPool {
	return &slotPool{perTenant: make(map[ids.TenantID]int), globalCap: globalCap, tenantCap: tenantCap}
}

func (p *slotPool) tryAcquire(tenant ids.TenantID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.global >= p.globalCap || p.perTenant[tenant] >= p.tenantCap {
		return false
	}
	p.global++
	p.perTenant[tenant]++
	return true
}

func (p *slotPool) release(tenant ids.TenantID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.global > 0 {
		p.global--
	}
	if p.perTenant[tenant] > 1 {
		p.perTenant[tenant]--
		return
	}
	delete(p.perTenant, tenant)
}
