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
	"github.com/dac-plane/dac-plane/internal/rfc3161"
)

// sealGrantAsIssued records the grant's canonical bytes as a pending seal
// when the tenant seals its connector approvals (ADR-0035). With sealing off,
// or before the schema stores seals, it does nothing.
func sealGrantAsIssued(ctx context.Context, u *store.UnitOfWork, grant identity.AuthorityGrant, at time.Time) error {
	mode, err := store.GetSealingMode(ctx, u, grant.Tenant)
	if err != nil || mode == store.SealingOff {
		return err
	}
	return sealGrantPending(ctx, u, grant, at)
}

func sealGrantPending(ctx context.Context, u *store.UnitOfWork, grant identity.AuthorityGrant, at time.Time) error {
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

// CallOption adjusts one connector call.
type CallOption func(*callOptions)

type callOptions struct {
	sealAnchors rfc3161.Anchors
	tools       *toolDeclarations
}

// WithSealAnchors names the roots an approval's seal must chain to before the
// call it authorizes may run (ADR-0035). Without them, no seal verifies, so a
// tenant that requires sealing has its approved calls refused.
func WithSealAnchors(anchors rfc3161.Anchors) CallOption {
	return func(o *callOptions) { o.sealAnchors = anchors }
}

// WithConnectors names the connectors to ask whether a tool is read_only, for
// a tenant that lists its action class as a read (ADR-0036). Without them, no
// call counts as a read. The option remembers each answer, so a waiting call
// that is tried again does not ask again: make one for each gateway request,
// and do not share it between goroutines.
func WithConnectors(ports ConnectorPorts) CallOption {
	tools := &toolDeclarations{ports: ports, readOnly: map[declaredTool]bool{}}
	return func(o *callOptions) { o.tools = tools }
}

// checkApprovalSeal decides, in the call's transaction and before the grant is
// spent, whether a person's approval may be used under the tenant's sealing
// mode (ADR-0035). The seal is usable only when its token verifies over the
// stored bytes against anchors and those bytes are this grant: the same ID,
// operation, input digest and scope.
//
//   - off: always.
//   - best_effort: always. A seal still pending, or missing, is recorded
//     unsealed first, so the record says this use had no proven lower bound
//     and a token that arrives later is not attached to it.
//   - required: only with a usable seal. A pending seal is
//     ErrConnectorApprovalNotSealed, which the gateway waits on without
//     spending the grant. A missing seal, one settled unsealed, or one that
//     does not verify never will: ErrConnectorDenied.
//
// The seal row is locked so the worker's settle and this check cannot
// interleave.
func checkApprovalSeal(ctx context.Context, u *store.UnitOfWork, grant identity.AuthorityGrant, anchors rfc3161.Anchors, now time.Time) error {
	mode, err := store.GetSealingMode(ctx, u, grant.Tenant)
	if err != nil || mode == store.SealingOff {
		return err
	}
	seal, err := store.GetSealForUpdate(ctx, u, grant.Tenant, store.SealGrant, grant.ID.Untyped())
	if errors.Is(err, store.ErrNotFound) {
		if mode == store.SealingRequired {
			return ErrConnectorDenied
		}
		// A grant issued before the tenant turned sealing on: record that
		// this use has no seal.
		if err := sealGrantPending(ctx, u, grant, now); err != nil {
			return err
		}
		return store.SettleSeal(ctx, u, grant.Tenant, store.SealGrant, grant.ID.Untyped(), store.SealUnsealed, nil, time.Time{}, now)
	}
	if err != nil {
		return err
	}
	switch seal.State {
	case store.SealPending:
		if mode == store.SealingRequired {
			if !now.Before(grant.ExpiresAt) {
				// No seal can make an expired approval usable: leave it to
				// identity.Authorize, which refuses it as expired, rather
				// than keep the gateway waiting on it.
				return nil
			}
			return ErrConnectorApprovalNotSealed
		}
		return store.SettleSeal(ctx, u, grant.Tenant, store.SealGrant, grant.ID.Untyped(), store.SealUnsealed, nil, time.Time{}, now)
	case store.SealSealed:
		if mode == store.SealingRequired && !sealCoversGrant(seal, grant, anchors) {
			return ErrConnectorDenied
		}
		return nil
	default:
		if mode == store.SealingRequired {
			return ErrConnectorDenied
		}
		return nil
	}
}

// sealCoversGrant reports whether seal's token verifies over its stored bytes
// and those bytes are grant as issued.
func sealCoversGrant(seal store.Seal, grant identity.AuthorityGrant, anchors rfc3161.Anchors) bool {
	if anchors.Empty() {
		return false
	}
	if _, err := rfc3161.Verify(seal.Token, seal.Bytes, anchors); err != nil {
		return false
	}
	var sealed identity.AuthorityGrant
	if err := json.Unmarshal(seal.Bytes, &sealed); err != nil {
		return false
	}
	return sealed.ID == grant.ID && sealed.Tenant == grant.Tenant && sealed.Operation == grant.Operation &&
		sealed.InputDigest == grant.InputDigest && sealed.Scope == grant.Scope && sealed.Decision == grant.Decision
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
