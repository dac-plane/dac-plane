package worker

import (
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
)

// Ports resolves the port of a tenant's provider in one role. A provider may
// hold ports in several roles under one identity: a harness provider is both
// a runtime and an environment. Port returns nil when the provider has no
// port in that role now; with the wire transport that means no live
// connection on this replica, so the worker claims no work for it.
type Ports interface {
	Port(tenant ids.TenantID, provider ids.ProviderID, role contracts.Role) contracts.Port
	// ArtifactStore returns the artifact store a runtime exports to.
	ArtifactStore(tenant ids.TenantID, producer ids.ProviderID) (ArtifactStorePort, bool)
}

// WithPorts resolves every provider port through ports instead of the maps
// given to New and the role options.
func WithPorts(ports Ports) func(*Worker) {
	return func(w *Worker) { w.lookup = ports }
}

// WithClosedChannels sets the exposure channels the operator states are closed
// (ADR-0041).
func WithClosedChannels(closed identity.ClosedChannels) func(*Worker) {
	return func(w *Worker) { w.closed = closed }
}

// requiring restricts port to the adapter connections that negotiated
// capability, or returns nil when none did. No capability restricts nothing.
func requiring(port contracts.Port, capability contracts.Capability) contracts.Port {
	if capability == "" {
		return port
	}
	scoped, ok := port.(contracts.CapabilityScoped)
	if !ok {
		return nil
	}
	return scoped.Requiring(capability)
}

// port returns the provider's port in role, or nil.
func (w *Worker) port(tenant ids.TenantID, provider ids.ProviderID, role contracts.Role) contracts.Port {
	if w.lookup != nil {
		return w.lookup.Port(tenant, provider, role)
	}
	var byRole map[ids.ProviderID]contracts.Port
	switch role {
	case contracts.RoleEnvironment:
		byRole = w.environments
	case contracts.RoleEnforcement:
		byRole = w.enforcement
	}
	for _, ports := range []map[ids.ProviderID]contracts.Port{byRole, w.ports} {
		if port := ports[provider]; port != nil && port.Role() == role {
			return port
		}
	}
	return nil
}

// artifactStore returns the artifact store a runtime exports to.
func (w *Worker) artifactStore(tenant ids.TenantID, producer ids.ProviderID) (ArtifactStorePort, bool) {
	if w.lookup != nil {
		return w.lookup.ArtifactStore(tenant, producer)
	}
	binding, ok := w.artifacts[producer]
	return binding, ok
}
