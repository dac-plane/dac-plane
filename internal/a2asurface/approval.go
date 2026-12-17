package a2asurface

import (
	"context"
	"net/http"
)

type approvalScope struct {
	Class  string `json:"class"`
	Target string `json:"target,omitempty"`
}

type actionProposal struct {
	Attention        string        `json:"attention_id"`
	AttentionVersion uint64        `json:"attention_version"`
	Scope            approvalScope `json:"scope"`
	ActionDigest     string        `json:"action_digest"`
	Proposal         struct {
		Action  string `json:"action"`
		Command string `json:"command,omitempty"`
		CWD     string `json:"cwd,omitempty"`
		Input   string `json:"input,omitempty"`
		Path    string `json:"path,omitempty"`
	} `json:"proposal"`
}

func (h *handler) actionProposal(ctx context.Context, e endpoint, a attentionRecord) (actionProposal, int) {
	var p actionProposal
	status := h.readSurface(ctx, e, "/attention/"+a.ID+"/action-proposal", &p)
	if status != http.StatusOK {
		return p, status
	}
	if p.Attention != a.ID || p.AttentionVersion != a.Version || p.ActionDigest == "" || p.ActionDigest != a.ActionDigest {
		return p, http.StatusBadGateway
	}
	if p.Scope == (approvalScope{}) {
		// A legacy record with no scope cannot issue a one-time grant.
		return p, http.StatusNotFound
	}
	return p, http.StatusOK
}

type approvalConfirmation struct {
	InputDigest  string         `json:"inputDigest"`
	ActionDigest string         `json:"actionDigest"`
	Scope        *approvalScope `json:"scope"`
}

func (c approvalConfirmation) matchesAction(digest string, scope approvalScope) bool {
	return c.InputDigest == "" && digest != "" && c.ActionDigest == digest &&
		scope != (approvalScope{}) && c.Scope != nil && *c.Scope == scope
}

func (h *handler) matchesApproval(ctx context.Context, e endpoint, a attentionRecord, version uint64, decision string, c approvalConfirmation) bool {
	if decision != "approve_once" && decision != "deny" {
		return false
	}
	// The proposal read closes when the decision is recorded. Use the
	// immutable confirmation fields on the attention record for retries.
	// Only the original principal's key and decision payload can replay at
	// the Surface API. A fresh command cannot decide a closed request.
	if validID(a.Decision) && version < a.Version && c.matchesAction(a.ActionDigest, a.Scope) {
		return true
	}
	switch proposal, status := h.actionProposal(ctx, e, a); status {
	case http.StatusOK:
		return version == proposal.AttentionVersion && c.matchesAction(proposal.ActionDigest, proposal.Scope)
	case http.StatusNotFound:
		if c.ActionDigest != "" || c.Scope != nil {
			return false
		}
		if decision == "deny" {
			return true // The Surface API still checks responder and version.
		}
		connector, ok := h.connectorProposal(ctx, e, a)
		return ok && c.InputDigest == connector.InputDigest
	default:
		return false
	}
}
