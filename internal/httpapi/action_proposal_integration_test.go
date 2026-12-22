//go:build integration

package httpapi_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit/wire"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/httpapi"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	"github.com/dac-plane/dac-plane/internal/platform/migrations"
)

func TestActionProposalOverHTTP(t *testing.T) {
	s := newSurface(t)
	sub := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{method: "POST", path: "/tasks", as: "owner", key: "approval", body: s.submitBody()}), http.StatusCreated)
	rt := s.dispatch(t, sub.Operation.ID)
	taskEvents := "/tasks/" + sub.Task.ID.String() + "/events"
	page := func(path string) httpapi.EventPageBody {
		return decodeInto[httpapi.EventPageBody](t, s.do(t, call{method: "GET", path: path, as: "owner"}), http.StatusOK)
	}
	cursors := map[string]string{taskEvents: page(taskEvents).NextCursor, "/events": page("/events").NextCursor}

	proposal := wire.ActionProposal{
		Action: "process.exec", Command: "printf '<ok>\\n' > result.txt", CWD: "/workspace",
		EvidenceDigest: string(identity.DigestOf([]byte("provider input"))),
	}
	request := contracts.AttentionRequested{
		NativeRef: "approval-1", Kind: lifecycle.AttentionActionApproval, Action: "process.exec",
		ActionDigest: identity.Digest(proposal.Digest()), ExpiresAt: time.Now().Add(time.Hour),
		Scope: identity.Scope{Class: identity.ScopeGlobal},
	}
	changed := proposal
	changed.Command = "printf different"
	start := row(1, contracts.EntryRuntimeStarted, contracts.RuntimeStarted{NativeRef: "session-1"})
	raise := row(2, contracts.EntryAttentionRequested, request)
	mismatch := row(3, contracts.EntryToolEffect, contracts.ActionEffect{NativeRef: request.NativeRef, Proposal: changed})
	s.observe(t, rt, sub, start, raise, mismatch)

	list := decodeInto[httpapi.AttentionListBody](t, s.do(t, call{method: "GET", path: "/attention", as: "owner"}), http.StatusOK)
	if len(list.Attention) != 1 {
		t.Fatalf("open attention = %v, want one request", list.Attention)
	}
	attention := list.Attention[0]
	path := "/attention/" + attention.ID.String()
	read := func(actor string) reply {
		return s.do(t, call{method: "GET", path: path + "/action-proposal", as: actor})
	}
	read("owner").want(t, http.StatusNotFound)

	effect := row(4, contracts.EntryToolEffect, contracts.ActionEffect{NativeRef: request.NativeRef, Proposal: proposal})
	s.observe(t, rt, sub, start, raise, mismatch, effect)
	s.observe(t, rt, sub, start, raise, mismatch, effect)
	for _, actor := range []string{"reader", "other"} {
		read(actor).want(t, http.StatusNotFound)
	}
	response := read("owner")
	body := decodeInto[httpapi.ActionProposalBody](t, response, http.StatusOK)
	if response.header.Get("ETag") != `"1"` || response.header.Get("Cache-Control") != "no-store" ||
		body.Attention != attention.ID || body.AttentionVersion != 1 || body.Proposal != proposal || body.Scope != request.Scope {
		t.Fatalf("proposal = %+v, headers = %v", body, response.header)
	}
	var raw struct {
		Proposal json.RawMessage `json:"proposal"`
	}
	if err := json.Unmarshal(response.body, &raw); err != nil {
		t.Fatal(err)
	}
	if identity.DigestOf(raw.Proposal) != attention.ActionDigest || body.ActionDigest != attention.ActionDigest {
		t.Fatalf("served proposal %s does not hash to %s", raw.Proposal, attention.ActionDigest)
	}

	for _, stream := range []string{"/events", taskEvents} {
		events := page(stream + "?after=" + cursors[stream]).Events
		created, waiting := -1, -1
		for i, event := range events {
			switch {
			case event.Record == lifecycle.RecordAttention && event.RecordID == attention.ID.Untyped() && event.Event == "create":
				if created != -1 || event.RecordVersion != 1 || event.To != "pending" || event.Task == nil || *event.Task != sub.Task.ID {
					t.Fatalf("%s invalid attention creation: %+v", stream, event)
				}
				created = i
			case event.Record == lifecycle.RecordAttempt && event.RecordID == sub.Attempt.ID.Untyped() && event.To == "waiting_input":
				waiting = i
			}
		}
		if created < 0 || waiting <= created {
			t.Fatalf("%s: attention creation at %d, attempt wait at %d", stream, created, waiting)
		}
	}
	s.assertStream(t, taskEvents, cursors[taskEvents], page(taskEvents+"?after="+cursors[taskEvents]).Events, func() {
		s.do(t, call{method: "POST", path: path + "/decisions", as: "owner", key: "deny", ifMatch: response.header.Get("ETag"),
			body: httpapi.DecisionRequest{Kind: lifecycle.DecisionDeny}}).want(t, http.StatusCreated)
	})
	read("owner").want(t, http.StatusNotFound)
	// The attempt's exposure (schema 26) is refused first; schema 24's own
	// refusal is covered by TestActionProposalRefusesDowngrade.
	if err := downgradeProposalSchema(t, s); err == nil ||
		!strings.Contains(err.Error(), "cannot downgrade while attempt exposure exists") {
		t.Fatalf("downgrade with a stored proposal = %v", err)
	}
}

// TestActionProposalRefusesDowngrade keeps a stored proposal: schema 24 goes
// down only while none exists. It stores the proposal on schema 25, where no
// attempt records exposure, so the refusal is schema 24's own.
func TestActionProposalRefusesDowngrade(t *testing.T) {
	s := newSurface(t)
	db, err := sql.Open("pgx", s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	migrator, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.DownTo(s.ctx, 25); err != nil {
		t.Fatal(err)
	}
	sub := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{method: "POST", path: "/tasks", as: "owner", key: "approval", body: s.submitBody()}), http.StatusCreated)
	rt := s.dispatch(t, sub.Operation.ID)
	proposal := wire.ActionProposal{Action: "fs.write", Path: "/workspace/result.txt", EvidenceDigest: string(identity.DigestOf([]byte("provider input")))}
	s.observe(t, rt, sub,
		row(1, contracts.EntryRuntimeStarted, contracts.RuntimeStarted{NativeRef: "session-1"}),
		row(2, contracts.EntryAttentionRequested, contracts.AttentionRequested{
			NativeRef: "approval-1", Kind: lifecycle.AttentionActionApproval, Action: "fs.write",
			ActionDigest: identity.Digest(proposal.Digest()), ExpiresAt: time.Now().Add(time.Hour),
			Scope: identity.Scope{Class: identity.ScopeGlobal},
		}),
		row(3, contracts.EntryToolEffect, contracts.ActionEffect{NativeRef: "approval-1", Proposal: proposal}),
	)
	list := decodeInto[httpapi.AttentionListBody](t, s.do(t, call{method: "GET", path: "/attention", as: "owner"}), http.StatusOK)
	if len(list.Attention) != 1 {
		t.Fatalf("open attention = %v, want one request", list.Attention)
	}
	s.do(t, call{method: "GET", path: "/attention/" + list.Attention[0].ID.String() + "/action-proposal", as: "owner"}).want(t, http.StatusOK)
	if err := downgradeProposalSchema(t, s); err == nil ||
		!strings.Contains(err.Error(), "cannot downgrade while attention action proposals exist") {
		t.Fatalf("downgrade with a stored proposal = %v", err)
	}
}

func TestActionApprovalBeforeTheProposalSchema(t *testing.T) {
	s := newSurface(t)
	if err := downgradeProposalSchema(t, s); err != nil {
		t.Fatal(err)
	}
	sub := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{method: "POST", path: "/tasks", as: "owner", key: "approval", body: s.submitBody()}), http.StatusCreated)
	rt := s.dispatch(t, sub.Operation.ID)
	proposal := wire.ActionProposal{Action: "fs.write", Path: "/workspace/result.txt", EvidenceDigest: string(identity.DigestOf([]byte("provider input")))}
	s.observe(t, rt, sub,
		row(1, contracts.EntryRuntimeStarted, contracts.RuntimeStarted{NativeRef: "session-1"}),
		row(2, contracts.EntryAttentionRequested, contracts.AttentionRequested{
			NativeRef: "approval-1", Kind: lifecycle.AttentionActionApproval, Action: "fs.write",
			ActionDigest: identity.Digest(proposal.Digest()), ExpiresAt: time.Now().Add(time.Hour),
			Scope: identity.Scope{Class: identity.ScopeGlobal},
		}),
		row(3, contracts.EntryToolEffect, contracts.ActionEffect{NativeRef: "approval-1", Proposal: proposal}),
	)
	list := decodeInto[httpapi.AttentionListBody](t, s.do(t, call{method: "GET", path: "/attention", as: "owner"}), http.StatusOK)
	if len(list.Attention) != 1 {
		t.Fatalf("open attention = %v, want one request", list.Attention)
	}
	path := "/attention/" + list.Attention[0].ID.String()
	s.do(t, call{method: "GET", path: path + "/action-proposal", as: "owner"}).want(t, http.StatusNotFound)
	s.do(t, call{method: "POST", path: path + "/decisions", as: "owner", key: "deny", ifMatch: `"1"`,
		body: httpapi.DecisionRequest{Kind: lifecycle.DecisionDeny}}).want(t, http.StatusCreated)
}

func downgradeProposalSchema(t *testing.T, s *surface) error {
	t.Helper()
	db, err := sql.Open("pgx", s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	migrator, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	_, err = migrator.DownTo(s.ctx, 23)
	return err
}
