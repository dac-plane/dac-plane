package httpapi

import (
	"net/http"

	"github.com/dac-plane/dac-plane/adapterkit/wire"
	"github.com/dac-plane/dac-plane/internal/application"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
)

// ActionProposalBody describes the exact effect bound to the attention digest.
type ActionProposalBody struct {
	Attention        ids.AttentionID     `json:"attention_id"`
	AttentionVersion uint64              `json:"attention_version"`
	Scope            identity.Scope      `json:"scope,omitzero"`
	ActionDigest     identity.Digest     `json:"action_digest"`
	Proposal         wire.ActionProposal `json:"proposal"`
}

func (a *API) getActionProposal(w http.ResponseWriter, r *http.Request, actor identity.AuthorizationContext) error {
	id, err := pathID[ids.Attention](r, "attention")
	if err != nil {
		return err
	}
	view, err := application.GetActionProposal(r.Context(), a.pool, actor, id)
	if err != nil {
		return err
	}
	w.Header().Set("ETag", etag(view.Attention.Version))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, ActionProposalBody{
		Attention: id, AttentionVersion: view.Attention.Version, Scope: view.Attention.Scope,
		ActionDigest: view.Attention.ActionDigest, Proposal: view.Effect,
	})
	return nil
}
