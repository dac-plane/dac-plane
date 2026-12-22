//go:build integration

package httpapi_test

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/application"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/httpapi"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/rfc3161"
	"github.com/dac-plane/dac-plane/internal/testsupport/tsatest"
	"github.com/dac-plane/dac-plane/internal/testsupport/wiretest"
	"github.com/dac-plane/dac-plane/internal/worker"
)

// sealedApproval runs a connector call to the point where its owner has
// approved it, with the tenant's sealing set to mode (ADR-0035). It returns
// the waiting call, its exact input and the grant the approval issued.
func sealedApproval(t *testing.T, mode store.SealingMode) (*surface, httpapi.SubmissionBody, *wiretest.Wire, store.ConnectorCall, json.RawMessage, identity.AuthorityGrant) {
	t.Helper()
	s := newSurface(t)
	submission := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{method: "POST", path: "/tasks", as: "owner", key: "task", body: s.submitBody()}), 201)
	c, wire, _ := prepareConnectorReview(t, s, submission)
	reviewGrant(t, s, submission.Task.ID, c, identity.PermissionAsk)
	s.seed(t, func(u *store.UnitOfWork) error {
		_, err := store.SetSealingMode(s.ctx, u, s.tenant, mode, time.Now().UTC())
		return err
	})
	input, err := contracts.CanonicalJSON(json.RawMessage(`{"repo":"private/repository","number":7}`))
	if err != nil {
		t.Fatal(err)
	}
	pending, err := application.CallConnector(s.ctx, s.pool, s.tenant, submission.Attempt.ID, c.ID, "get_issue", input)
	if !errors.Is(err, application.ErrConnectorApprovalPending) {
		t.Fatalf("call before approval: %v", err)
	}
	open, err := store.ListOpenAttentionByAttempt(s.ctx, s.pool, s.tenant, submission.Attempt.ID)
	if err != nil || len(open) != 1 {
		t.Fatalf("approval: %+v %v", open, err)
	}
	s.do(t, call{method: "POST", path: "/attention/" + open[0].ID.String() + "/decisions", as: "owner", key: "approve-sealed", ifMatch: `"1"`, body: httpapi.DecisionRequest{Kind: lifecycle.DecisionApproveOnce}}).want(t, 201)
	grants, err := store.ListGrantsByAttempt(s.ctx, s.pool, s.tenant, submission.Attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range grants {
		if g.Mode == identity.GrantAllowOnce && g.Operation == pending.Operation {
			return s, submission, wire, pending, input, g
		}
	}
	t.Fatal("the approval issued no allow-once grant")
	return nil, httpapi.SubmissionBody{}, nil, store.ConnectorCall{}, nil, identity.AuthorityGrant{}
}

func sealWorker(t *testing.T, s *surface, wire *wiretest.Wire, tsa *tsatest.TSA) *worker.Worker {
	t.Helper()
	server := httptest.NewServer(tsa)
	t.Cleanup(server.Close)
	sealer, err := worker.NewSealer([]string{server.URL}, tsa.Anchors)
	if err != nil {
		t.Fatal(err)
	}
	w, err := worker.New(s.pool, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, worker.DefaultConfig(), "seal-worker", worker.WithPorts(wire.Registry), worker.WithSealer(sealer))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func sealState(t *testing.T, s *surface, kind store.SealKind, record ids.AnyID) store.SealState {
	t.Helper()
	seal, err := store.GetSeal(s.ctx, s.pool, s.tenant, kind, record)
	if errors.Is(err, store.ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return seal.State
}

func TestRequiredSealingHoldsTheCallUntilTheApprovalIsSealed(t *testing.T) {
	s, submission, wire, pending, input, grant := sealedApproval(t, store.SealingRequired)
	tsa := tsatest.New(t)
	if state := sealState(t, s, store.SealGrant, grant.ID.Untyped()); state != store.SealPending {
		t.Fatalf("approval seal = %q, want pending in the decision's transaction", state)
	}
	_, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input, application.WithSealAnchors(tsa.Anchors))
	if !errors.Is(err, application.ErrConnectorApprovalNotSealed) || !errors.Is(err, application.ErrConnectorApprovalPending) {
		t.Fatalf("call before the seal = %v, want ErrConnectorApprovalNotSealed", err)
	}
	if g, err := store.GetGrant(s.ctx, s.pool, s.tenant, grant.ID); err != nil || !g.RetiredAt.IsZero() {
		t.Fatalf("waiting for the seal spent the grant: %+v %v", g, err)
	}

	w := sealWorker(t, s, wire, tsa)
	if err := w.Seal(s.ctx); err != nil {
		t.Fatal(err)
	}
	seal, err := store.GetSeal(s.ctx, s.pool, s.tenant, store.SealGrant, grant.ID.Untyped())
	if err != nil || seal.State != store.SealSealed {
		t.Fatalf("approval seal after the worker: %+v %v", seal, err)
	}
	if _, err := rfc3161.Verify(seal.Token, seal.Bytes, tsa.Anchors); err != nil {
		t.Fatalf("stored token does not verify over the stored bytes: %v", err)
	}

	authorized, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input, application.WithSealAnchors(tsa.Anchors))
	if err != nil || authorized.Execution == nil || authorized.Execution.Grant != grant.ID {
		t.Fatalf("sealed approval did not authorize the call: %+v %v", authorized, err)
	}

	if err := w.Tick(s.ctx); err != nil {
		t.Fatal(err)
	}
	result, err := application.ConnectorCallResult(s.ctx, s.pool, s.tenant, pending.Operation)
	if err != nil || result.Result == nil {
		t.Fatalf("result: %+v %v", result, err)
	}
	if state := sealState(t, s, store.SealConnectorResult, pending.Operation.Untyped()); state != store.SealPending {
		t.Fatalf("result seal = %q, want pending in the result's transaction", state)
	}
	if err := w.Seal(s.ctx); err != nil {
		t.Fatal(err)
	}
	if state := sealState(t, s, store.SealConnectorResult, pending.Operation.Untyped()); state != store.SealSealed {
		t.Fatalf("result seal after the worker = %q, want sealed", state)
	}
}

func TestRequiredSealingRefusesASealFromAnUntrustedAuthority(t *testing.T) {
	s, submission, wire, pending, input, grant := sealedApproval(t, store.SealingRequired)
	stranger := tsatest.New(t)
	if err := sealWorker(t, s, wire, stranger).Seal(s.ctx); err != nil {
		t.Fatal(err)
	}
	if state := sealState(t, s, store.SealGrant, grant.ID.Untyped()); state != store.SealSealed {
		t.Fatalf("approval seal = %q, want sealed", state)
	}
	trusted := tsatest.New(t)
	if _, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input, application.WithSealAnchors(trusted.Anchors)); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("call on an untrusted seal = %v, want ErrConnectorDenied", err)
	}
	// The refusal is terminal: the call is settled denied, and a retry is
	// refused without recording the use again.
	if c, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, pending.Operation); err != nil || c.State != store.CallDenied {
		t.Fatalf("refused call = %+v, %v; want denied", c, err)
	}
	if _, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input, application.WithSealAnchors(trusted.Anchors)); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("retry after the refusal = %v, want ErrConnectorDenied", err)
	}
}

func TestRequiredSealingRefusesEverySealWithoutAnchors(t *testing.T) {
	// A fresh approval, sealed by an authority the gateway would trust, so
	// only the missing anchors can refuse it.
	s, submission, wire, pending, input, grant := sealedApproval(t, store.SealingRequired)
	tsa := tsatest.New(t)
	if err := sealWorker(t, s, wire, tsa).Seal(s.ctx); err != nil {
		t.Fatal(err)
	}
	if state := sealState(t, s, store.SealGrant, grant.ID.Untyped()); state != store.SealSealed {
		t.Fatalf("approval seal = %q, want sealed", state)
	}
	if _, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("call without anchors = %v, want ErrConnectorDenied", err)
	}
	if g, err := store.GetGrant(s.ctx, s.pool, s.tenant, grant.ID); err != nil || !g.RetiredAt.IsZero() {
		t.Fatalf("a refused call spent the grant: %+v %v", g, err)
	}
}

func TestBestEffortSealingRecordsAnUnsealedUse(t *testing.T) {
	s, submission, wire, pending, input, grant := sealedApproval(t, store.SealingBestEffort)
	authorized, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input)
	if err != nil || authorized.Execution == nil {
		t.Fatalf("best-effort call waited for its seal: %+v %v", authorized, err)
	}
	if state := sealState(t, s, store.SealGrant, grant.ID.Untyped()); state != store.SealUnsealed {
		t.Fatalf("approval seal = %q, want unsealed", state)
	}
	// A token that arrives later is not attached to a use that had none.
	if err := sealWorker(t, s, wire, tsatest.New(t)).Seal(s.ctx); err != nil {
		t.Fatal(err)
	}
	if state := sealState(t, s, store.SealGrant, grant.ID.Untyped()); state != store.SealUnsealed {
		t.Fatalf("approval seal after the worker = %q, want unsealed", state)
	}
}

func TestSealingOffRecordsNoSeal(t *testing.T) {
	s, submission, _, pending, input, grant := sealedApproval(t, store.SealingOff)
	if _, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input); err != nil {
		t.Fatalf("call with sealing off: %v", err)
	}
	if state := sealState(t, s, store.SealGrant, grant.ID.Untyped()); state != "" {
		t.Fatalf("sealing off recorded a seal: %q", state)
	}
}

func TestRequiredSealingRefusesAnApprovalThatExpiredUnsealed(t *testing.T) {
	s, submission, _, pending, input, grant := sealedApproval(t, store.SealingRequired)
	if _, err := s.pool.Exec(s.ctx, `update authority_grant set expires_at = issued_at + interval '1 microsecond' where tenant_id = $1 and grant_id = $2`, s.tenant.String(), grant.ID.String()); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input); !errors.Is(err, application.ErrConnectorDenied) {
			t.Fatalf("call %d on an expired, unsealed approval = %v, want ErrConnectorDenied", i+1, err)
		}
	}
	if state := sealState(t, s, store.SealGrant, grant.ID.Untyped()); state != store.SealPending {
		t.Fatalf("approval seal = %q, want still pending", state)
	}
}

// TestAnEndedApprovalIsAskedForAgain checks that a new call with the same
// input asks for a new approval when the last one ended without a person
// refusing it, while the ended call itself stays denied (ADR-0035).
func TestAnEndedApprovalIsAskedForAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode store.SealingMode
		end  func(t *testing.T, s *surface, submission httpapi.SubmissionBody, wire *wiretest.Wire, pending store.ConnectorCall, input json.RawMessage, grant identity.AuthorityGrant)
	}{
		{"its grant expired", store.SealingOff, func(t *testing.T, s *surface, submission httpapi.SubmissionBody, _ *wiretest.Wire, pending store.ConnectorCall, input json.RawMessage, grant identity.AuthorityGrant) {
			t.Helper()
			if _, err := s.pool.Exec(s.ctx, `update authority_grant set expires_at = issued_at + interval '1 microsecond' where tenant_id = $1 and grant_id = $2`, s.tenant.String(), grant.ID.String()); err != nil {
				t.Fatal(err)
			}
			if _, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input); !errors.Is(err, application.ErrConnectorDenied) {
				t.Fatalf("call on an expired grant = %v, want ErrConnectorDenied", err)
			}
		}},
		{"its seal will never verify", store.SealingRequired, func(t *testing.T, s *surface, submission httpapi.SubmissionBody, wire *wiretest.Wire, pending store.ConnectorCall, input json.RawMessage, _ identity.AuthorityGrant) {
			t.Helper()
			if err := sealWorker(t, s, wire, tsatest.New(t)).Seal(s.ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input, application.WithSealAnchors(tsatest.New(t).Anchors)); !errors.Is(err, application.ErrConnectorDenied) {
				t.Fatalf("call on an untrusted seal = %v, want ErrConnectorDenied", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, submission, wire, pending, input, grant := sealedApproval(t, tc.mode)
			tc.end(t, s, submission, wire, pending, input, grant)
			if c, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, pending.Operation); err != nil || c.State != store.CallDenied {
				t.Fatalf("ended call = %+v, %v; want denied", c, err)
			}
			retry, err := application.CallConnector(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Connection, "get_issue", input)
			if !errors.Is(err, application.ErrConnectorApprovalPending) || retry.Operation == pending.Operation || retry.ConnectionGrant != pending.ConnectionGrant {
				t.Fatalf("new call = %+v, %v; want a new approval request under the same connection grant", retry, err)
			}
			if _, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, submission.Attempt.ID, pending.Operation, input); !errors.Is(err, application.ErrConnectorDenied) {
				t.Fatalf("resuming the ended call = %v, want ErrConnectorDenied", err)
			}
		})
	}
}

// TestApprovalRequestEndings checks that an approval request that expired is
// asked for again, while one a person denied is final under its grant.
func TestApprovalRequestEndings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		again bool
	}{{"expired", true}, {"denied by a person", false}} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSurface(t)
			submission := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{method: "POST", path: "/tasks", as: "owner", key: "task", body: s.submitBody()}), 201)
			c, _, _ := prepareConnectorReview(t, s, submission)
			reviewGrant(t, s, submission.Task.ID, c, identity.PermissionAsk)
			input := json.RawMessage(`{"repo":"private/repository","number":7}`)
			pending, err := application.CallConnector(s.ctx, s.pool, s.tenant, submission.Attempt.ID, c.ID, "get_issue", input)
			if !errors.Is(err, application.ErrConnectorApprovalPending) {
				t.Fatal(err)
			}
			if tc.again {
				if _, err := s.pool.Exec(s.ctx, `update attention_request set expires_at = created_at + interval '1 microsecond' where tenant_id = $1 and operation_id = $2`, s.tenant.String(), pending.Operation.String()); err != nil {
					t.Fatal(err)
				}
				if err := application.ExpireConnectorApprovals(s.ctx, s.pool, s.tenant); err != nil {
					t.Fatal(err)
				}
			} else {
				open, err := store.ListOpenAttentionByAttempt(s.ctx, s.pool, s.tenant, submission.Attempt.ID)
				if err != nil || len(open) != 1 {
					t.Fatalf("approval request: %+v %v", open, err)
				}
				s.do(t, call{method: "POST", path: "/attention/" + open[0].ID.String() + "/decisions", as: "owner", key: "deny", ifMatch: `"1"`, body: httpapi.DecisionRequest{Kind: lifecycle.DecisionDeny}}).want(t, 201)
			}
			if ended, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, pending.Operation); err != nil || ended.State != store.CallDenied {
				t.Fatalf("ended call = %+v, %v; want denied", ended, err)
			}
			retry, err := application.CallConnector(s.ctx, s.pool, s.tenant, submission.Attempt.ID, c.ID, "get_issue", input)
			if tc.again && (!errors.Is(err, application.ErrConnectorApprovalPending) || retry.Operation == pending.Operation) {
				t.Fatalf("new call after an expired request = %+v, %v; want a new approval request", retry, err)
			}
			if !tc.again && !errors.Is(err, application.ErrConnectorDenied) {
				t.Fatalf("new call after a person denied it = %v, want ErrConnectorDenied", err)
			}
		})
	}
}
