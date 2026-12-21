package application

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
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

// checkApprovalSeal decides, in the call's transaction, whether the grant a
// person's approval issued may be used under the tenant's sealing mode:
//
//   - off: always.
//   - best_effort: always; a seal still pending is settled unsealed first, so
//     the record says this use had no proven lower bound and a token that
//     arrives later is not attached to it.
//   - required: only once sealed. A pending seal is ErrConnectorApprovalNotSealed,
//     which the gateway waits on; a grant with no seal, or one settled
//     unsealed, is refused.
//
// The seal row is locked so a settle by the worker and this check cannot
// interleave.
func checkApprovalSeal(ctx context.Context, u *store.UnitOfWork, tenant ids.TenantID, grant ids.GrantID, now time.Time) error {
	mode, err := store.GetSealingMode(ctx, u, tenant)
	if err != nil || mode == store.SealingOff {
		return err
	}
	seal, err := store.GetSealForUpdate(ctx, u, tenant, store.SealGrant, grant.Untyped())
	if errors.Is(err, store.ErrNotFound) {
		if mode == store.SealingRequired {
			return ErrConnectorDenied
		}
		return nil
	}
	if err != nil {
		return err
	}
	switch seal.State {
	case store.SealSealed:
		return nil
	case store.SealPending:
		if mode == store.SealingRequired {
			return ErrConnectorApprovalNotSealed
		}
		return store.SettleSeal(ctx, u, tenant, store.SealGrant, grant.Untyped(), store.SealUnsealed, nil, time.Time{}, now)
	default:
		if mode == store.SealingRequired {
			return ErrConnectorDenied
		}
		return nil
	}
}

// SealConnectorResult records, in the transaction that stores a connector's
// answer, a pending seal over that answer when the call ran on a person's
// approval and the tenant seals its approvals (ADR-0035). The sealed bytes
// are built from the stored call, so a replayed answer seals the same bytes.
func SealConnectorResult(ctx context.Context, u *store.UnitOfWork, tenant ids.TenantID, operation ids.OperationID, at time.Time) error {
	mode, err := store.GetSealingMode(ctx, u, tenant)
	if err != nil || mode == store.SealingOff {
		return err
	}
	call, err := store.GetConnectorCall(ctx, u, tenant, operation)
	if err != nil {
		return err
	}
	if call.Result == nil || call.Execution == nil || call.Execution.Decision.IsZero() {
		return nil
	}
	body, err := ConnectorResultSealBytes(call)
	if err != nil {
		return err
	}
	return store.InsertPendingSeal(ctx, u, store.Seal{
		Tenant: tenant, Kind: store.SealConnectorResult, Record: operation.Untyped(),
		Bytes: body, CreatedAt: at.UTC().Truncate(time.Microsecond),
	})
}

// ConnectorResultSealBytes is the exact form of a connector result that its
// seal covers: which approval and grant authorized the call, the digests of
// its input and output, whether the application refused it, and when it
// completed. The output itself is bound through its digest, so a large
// output never makes the seal too large to store.
func ConnectorResultSealBytes(call store.ConnectorCall) ([]byte, error) {
	if call.Result == nil || call.Execution == nil {
		return nil, errors.New("seal: the call has no recorded result")
	}
	raw, err := json.Marshal(struct {
		Operation    ids.OperationID `json:"operation_id"`
		Grant        ids.GrantID     `json:"grant_id"`
		Decision     ids.DecisionID  `json:"decision_id"`
		InputDigest  identity.Digest `json:"input_digest"`
		OutputDigest identity.Digest `json:"output_digest"`
		IsError      bool            `json:"is_error"`
		CompletedAt  time.Time       `json:"completed_at"`
	}{call.Operation, call.Execution.Grant, call.Execution.Decision, call.InputDigest, call.Result.OutputDigest, call.Result.IsError, call.Result.CompletedAt.UTC()})
	if err != nil {
		return nil, err
	}
	return contracts.CanonicalJSON(raw)
}
