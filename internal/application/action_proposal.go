package application

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit/wire"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ActionProposal is the exact effect and the version a responder can decide.
type ActionProposal struct {
	Attention lifecycle.AttentionRequest
	Effect    wire.ActionProposal
}

func (a entryApplier) toolEffect(ctx context.Context, entry contracts.Entry, effect contracts.ActionEffect) (entryOutcome, error) {
	native, err := store.GetAttentionNative(ctx, a.uow, a.event.Tenant, a.event.Provider, effect.NativeRef)
	if errors.Is(err, store.ErrNotFound) {
		return a.refuse(ctx, entry, lifecycle.RejectWrongRecord)
	}
	if err != nil {
		return 0, err
	}
	attention, err := store.GetAttention(ctx, a.uow, a.event.Tenant, native.Attention)
	if err != nil {
		return 0, err
	}
	if attention.Attempt != a.event.Attempt || attention.Provider != a.event.Provider ||
		string(native.ActionClass) != effect.Proposal.Action || !matchesActionProposal(attention, effect.Proposal, a.step.At) {
		return a.refuse(ctx, entry, lifecycle.RejectWrongRecord)
	}
	err = store.InsertActionProposal(ctx, a.uow, attention.Tenant, attention.ID, effect.Proposal)
	switch {
	case errors.Is(err, store.ErrSchemaUnavailable):
		return entryProgress, nil
	case errors.Is(err, store.ErrPayloadMismatch):
		return a.refuse(ctx, entry, lifecycle.RejectWrongRecord)
	case err != nil:
		return 0, err
	default:
		return entryApplied, nil
	}
}

func matchesActionProposal(request lifecycle.AttentionRequest, proposal wire.ActionProposal, now time.Time) bool {
	return request.Kind == lifecycle.AttentionActionApproval && request.State == lifecycle.AttentionPending &&
		now.Before(request.ExpiresAt) && string(request.ActionDigest) == proposal.Digest()
}

// GetActionProposal serves evidence only to a named responder for a pending
// approval. A tenant reader has no implicit right to the proposed effect.
func GetActionProposal(ctx context.Context, pool *pgxpool.Pool, actor identity.AuthorizationContext, id ids.AttentionID) (ActionProposal, error) {
	var view ActionProposal
	err := read(ctx, pool, actor, func(r *reader) error {
		request, err := store.GetAttention(ctx, r.uow, r.principal.Tenant, id)
		if err != nil {
			return err
		}
		if !slices.Contains(request.Responders, r.principal.ID) {
			return ErrNotFound
		}
		effect, err := store.GetActionProposal(ctx, r.uow, r.principal.Tenant, id)
		if err != nil {
			return err
		}
		if !matchesActionProposal(request, effect, time.Now()) {
			return ErrNotFound
		}
		view = ActionProposal{Attention: request, Effect: effect}
		return nil
	})
	return view, err
}

// checkActionProposal refuses an approval of a runtime request unless a
// stored proposal shows the exact action it binds (ADR-0037). Only a schema
// that predates proposals approves without one (ADR-0011).
func checkActionProposal(ctx context.Context, u *unit, request lifecycle.AttentionRequest) error {
	proposal, err := store.GetActionProposal(ctx, u.uow, request.Tenant, request.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		migrated, err := store.ActionProposalsMigrated(ctx, u.uow)
		if err != nil || !migrated {
			return err
		}
	case err != nil:
		return err
	case string(request.ActionDigest) == proposal.Digest():
		return nil
	}
	return &lifecycle.TransitionError{Code: lifecycle.RejectDecisionNotAllowed, Change: lifecycle.Change{
		Tenant: request.Tenant, Record: lifecycle.RecordAttention, RecordID: request.ID.Untyped(),
		Event: "decide", From: string(request.State), Version: request.Version,
	}}
}
