package application

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/identity"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
)

// sealGrantAsIssued records the grant's canonical bytes as a pending seal
// when the tenant seals its connector approvals (ADR-0035). With sealing off,
// or before the schema stores seals, it does nothing.
func sealGrantAsIssued(ctx context.Context, u *store.UnitOfWork, grant identity.AuthorityGrant, at time.Time) error {
	mode, err := store.GetSealingMode(ctx, u, grant.Tenant)
	if err != nil || mode == store.SealingOff {
		return err
	}
	body, err := GrantSealBytes(grant)
	if err != nil {
		return err
	}
	return store.InsertPendingSeal(ctx, u, store.Seal{
		Tenant: grant.Tenant, Kind: store.SealGrant, Record: grant.ID.Untyped(),
		Bytes: body, CreatedAt: at.UTC().Truncate(time.Microsecond),
	})
}

// GrantSealBytes is the exact form of a grant that its seal covers: the
// grant as issued, with no retirement or revocation, in canonical JSON.
func GrantSealBytes(grant identity.AuthorityGrant) ([]byte, error) {
	grant.RetiredAt, grant.RevokedAt = time.Time{}, time.Time{}
	raw, err := json.Marshal(grant)
	if err != nil {
		return nil, err
	}
	return contracts.CanonicalJSON(raw)
}
