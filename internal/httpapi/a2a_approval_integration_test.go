//go:build integration

package httpapi_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit/wire"
	"github.com/dac-plane/dac-plane/internal/a2asurface"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/httpapi"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/simulator"
	"github.com/dac-plane/dac-plane/internal/testsupport/wiretest"
	"github.com/dac-plane/dac-plane/internal/worker"
)

func TestA2ARuntimeApprovalAndDenial(t *testing.T) {
	s := newSurface(t)
	s.registerRuntime(t)
	s.seed(t, func(u *store.UnitOfWork) error {
		settings := map[identity.ActionClass]identity.Permission{"process.exec": identity.PermissionAsk, "fs.write": identity.PermissionAsk}
		_, err := store.UpdatePolicyGeneration(s.ctx, u, store.PolicyUpdate{
			Tenant: s.tenant, ExpectedGeneration: 1, NextGeneration: 1, Settings: settings, Ceiling: settings, At: s.at,
		})
		return err
	})
	agent := decodeInto[lifecycle.Agent](t, s.do(t, call{
		method: "POST", path: "/agents", as: "owner", key: "approval-agent", body: s.agentBody("Reviewer"),
	}), http.StatusCreated)
	upstream := httptest.NewTLSServer(s.server.Config.Handler)
	t.Cleanup(upstream.Close)
	h, err := a2asurface.New("https://a2a.example", upstream.URL, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewTLSServer(h)
	t.Cleanup(gateway.Close)
	endpoint := gateway.URL + "/a2a/v1/tenants/" + s.tenant.String() + "/agents/" + agent.ID.String() + "/rpc"
	tokens := map[string]string{"owner": s.token(t, "owner"), "reader": s.token(t, "reader")}
	type status struct {
		State   string
		Message struct {
			Parts []struct{ Data map[string]any }
		}
	}
	type result struct {
		Status status
		Task   struct{ Status status }
	}
	rpc := func(t *testing.T, actor, method string, params any, wantCode int) (result, []byte) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tokens[actor])
		req.Header.Set("A2A-Version", "1.0")
		res, err := gateway.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var raw json.RawMessage
		var reply struct {
			Result result
			Error  struct{ Code int }
		}
		if err := json.NewDecoder(res.Body).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &reply); err != nil || res.StatusCode != http.StatusOK ||
			res.Header.Get("Cache-Control") != "no-store" || reply.Error.Code != wantCode {
			t.Fatalf("%s as %s: HTTP %d, %s (%v), want RPC error code %d", method, actor, res.StatusCode, raw, err, wantCode)
		}
		return reply.Result, raw
	}
	const providerInput = `{"env":{"PRIVATE":"underlying-provider-input"}}`
	for _, tc := range []struct {
		decision lifecycle.DecisionKind
		proposal wire.ActionProposal
	}{
		{lifecycle.DecisionApproveOnce, wire.ActionProposal{Action: "process.exec", Command: "printf '<ok>\\n'", CWD: "/workspace"}},
		{lifecycle.DecisionDeny, wire.ActionProposal{Action: "fs.write", Path: "/workspace/result.txt"}},
	} {
		t.Run(string(tc.decision), func(t *testing.T) {
			request := s.submitBody()
			request.Agent, request.Provider, request.EnvironmentProvider = agent.ID, ids.ProviderID{}, ids.ProviderID{}
			sub := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{
				method: "POST", path: "/tasks", as: "owner", key: "runtime-" + string(tc.decision), body: request,
			}), http.StatusCreated)
			rt := s.dispatch(t, sub.Operation.ID)
			scope := identity.Scope{Class: identity.ScopeSubject, Target: "review-workspace"}
			proposal := tc.proposal
			proposal.EvidenceDigest = string(identity.DigestOf([]byte(providerInput)))
			// Native request references are unique within a provider.
			nativeRef, session := "approval-"+string(tc.decision), "runtime-session-"+string(tc.decision)
			s.observe(t, rt, sub,
				row(1, contracts.EntryRuntimeStarted, contracts.RuntimeStarted{NativeRef: session}),
				row(2, contracts.EntryAttentionRequested, contracts.AttentionRequested{
					NativeRef: nativeRef, Kind: lifecycle.AttentionActionApproval, Action: identity.ActionClass(proposal.Action),
					ActionDigest: identity.Digest(proposal.Digest()), Scope: scope, ExpiresAt: time.Now().Add(time.Hour),
				}),
				row(3, contracts.EntryToolEffect, contracts.ActionEffect{NativeRef: nativeRef, Proposal: proposal}),
			)
			task := sub.Task.ID.String()
			get := map[string]string{"id": task}
			pending, raw := rpc(t, "owner", "GetTask", get, 0)
			parts := pending.Status.Message.Parts
			if pending.Status.State != "TASK_STATE_INPUT_REQUIRED" || len(parts) != 2 {
				t.Fatalf("missing approval action: %s", raw)
			}
			action := parts[1].Data
			expectedProposal := map[string]string{"action": proposal.Action}
			if proposal.Command != "" {
				expectedProposal["command"], expectedProposal["cwd"] = proposal.Command, proposal.CWD
			} else {
				expectedProposal["path"] = proposal.Path
			}
			projected, err := json.Marshal(action["proposal"])
			expected, _ := json.Marshal(expectedProposal)
			if err != nil || !bytes.Equal(projected, expected) || action["actionDigest"] != proposal.Digest() ||
				action["action"] != "approval" || !bytes.Contains(raw, []byte(`"choices":["approve_once","deny"]`)) ||
				bytes.Contains(raw, []byte(proposal.EvidenceDigest)) || bytes.Contains(raw, []byte("underlying-provider-input")) {
				t.Fatalf("approval projection = %s", raw)
			}
			if visible, ok := action["scope"].(map[string]any); !ok || visible["class"] != string(scope.Class) || visible["target"] != scope.Target {
				t.Fatalf("scoped approval = %s", raw)
			}
			attentionPath := "/attention/" + action["attentionId"].(string)
			s.do(t, call{method: "GET", path: attentionPath + "/action-proposal", as: "reader"}).want(t, http.StatusNotFound)
			reader, raw := rpc(t, "reader", "GetTask", get, 0)
			if reader.Status.State != "TASK_STATE_INPUT_REQUIRED" || bytes.Contains(raw, []byte(`"proposal"`)) ||
				bytes.Contains(raw, []byte(`"scope"`)) || bytes.Contains(raw, []byte(proposal.Digest())) ||
				bytes.Contains(raw, []byte("approve_once")) {
				t.Fatalf("tenant reader approval = %s", raw)
			}

			confirmation := map[string]any{
				"action": "approval", "attentionId": action["attentionId"], "attentionVersion": action["attentionVersion"],
				"actionDigest": action["actionDigest"], "scope": action["scope"], "decision": string(tc.decision),
			}
			send := func(actor, id string, part map[string]any, code int) result {
				t.Helper()
				v, _ := rpc(t, actor, "SendMessage", map[string]any{
					"message":       map[string]any{"messageId": id, "role": "ROLE_USER", "taskId": task, "contextId": task, "parts": []map[string]any{part}},
					"configuration": map[string]bool{"returnImmediately": true},
				}, code)
				return v
			}
			for _, invalid := range []struct {
				field string
				value any
			}{
				{"actionDigest", string(identity.DigestOf([]byte("different action")))},
				{"scope", identity.Scope{Class: scope.Class, Target: "different-workspace"}},
				{"scope", identity.Scope{Class: identity.ScopeGlobal}},
				{"scope", nil},
				{"attentionVersion", uint64(2)},
			} {
				original := confirmation[invalid.field]
				confirmation[invalid.field] = invalid.value
				send("owner", "decision", map[string]any{"data": confirmation}, -32602)
				confirmation[invalid.field] = original
			}
			send("owner", "plain-text", map[string]any{"text": string(tc.decision)}, -32602)
			send("reader", "decision", map[string]any{"data": confirmation}, -32602)
			readAttention := func() lifecycle.AttentionRequest {
				return decodeInto[lifecycle.AttentionRequest](t, s.do(t, call{method: "GET", path: attentionPath, as: "owner"}), http.StatusOK)
			}
			if a := readAttention(); a.State != lifecycle.AttentionPending || a.Version != 1 || !a.Decision.IsZero() {
				t.Fatalf("invalid confirmation changed the approval: %+v", a)
			}
			decided := send("owner", "decision", map[string]any{"data": confirmation}, 0)
			if len(decided.Task.Status.Message.Parts) != 0 {
				t.Fatalf("recorded decision still offered an approval: %+v", decided)
			}
			first := readAttention()
			send("owner", "decision", map[string]any{"data": confirmation}, 0)
			send("owner", "different-message-id", map[string]any{"data": confirmation}, -32602)
			confirmation["scope"] = identity.Scope{Class: scope.Class, Target: "different-workspace"}
			send("owner", "decision", map[string]any{"data": confirmation}, -32602)
			confirmation["scope"] = action["scope"]
			if replayed := readAttention(); replayed.Version != first.Version || replayed.Decision != first.Decision {
				t.Fatalf("retry changed the recorded approval: before=%+v after=%+v", first, replayed)
			}
			completeA2AApproval(t, s, sub, readAttention, tc.decision, nativeRef, session)
			send("owner", "decision", map[string]any{"data": confirmation}, 0)
			review, raw := rpc(t, "owner", "GetTask", get, 0)
			if review.Status.State != "TASK_STATE_INPUT_REQUIRED" || len(review.Status.Message.Parts) != 2 ||
				review.Status.Message.Parts[1].Data["action"] != "review" {
				t.Fatalf("result did not reach final review: %s", raw)
			}
			action = review.Status.Message.Parts[1].Data
			action["decision"] = "accept"
			if got := send("owner", "review", map[string]any{"data": action}, 0); got.Task.Status.State != "TASK_STATE_COMPLETED" {
				t.Fatalf("task did not complete: %+v", got)
			}
		})
	}
}

func completeA2AApproval(t *testing.T, s *surface, sub httpapi.SubmissionBody, attention func() lifecycle.AttentionRequest, kind lifecycle.DecisionKind, nativeRef, session string) {
	t.Helper()
	storeID := mustID[ids.Provider](t)
	artifacts, err := simulator.NewByteArtifactStore(simulator.Config{Tenant: s.tenant, Provider: storeID})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := simulator.NewRuntime(simulator.Config{Tenant: s.tenant, Provider: s.provider}, simulator.RuntimeScenario{
		DefaultDecision: &simulator.RuntimeOp{Reply: simulator.Accepted(nil), Effect: simulator.TurnSteered},
	})
	if err != nil {
		t.Fatal(err)
	}
	output := []byte("Work finished after " + string(kind))
	rt.WithArtifactExport(artifacts, map[string][]byte{"result": output})
	w, err := worker.New(s.pool, slog.New(slog.DiscardHandler), nil, worker.DefaultConfig(), "a2a-approval-simulator",
		wiretest.Ports(t, s.pool, s.tenant, map[ids.ProviderID]contracts.Port{s.provider: rt},
			wiretest.ArtifactStores(map[ids.ProviderID]worker.ArtifactStorePort{s.provider: {Provider: storeID, Port: artifacts}})))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Tick(s.ctx); err != nil {
		t.Fatal(err)
	}
	a := attention()
	got := rt.Ledger().Sent()
	if a.State != lifecycle.AttentionDelivered || !slices.ContainsFunc(got, func(req contracts.Request) bool {
		var body struct {
			Kind      lifecycle.DecisionKind
			Decision  ids.DecisionID `json:"decision_id"`
			NativeRef string         `json:"native_ref"`
		}
		return req.Method == contracts.MethodSteerTurn && req.Operation == sub.Operation.ID &&
			json.Unmarshal(req.Arguments, &body) == nil && body.Decision == a.Decision && body.NativeRef == nativeRef && body.Kind == kind
	}) {
		t.Fatalf("runtime did not receive %s for %s: state=%s, deliveries=%+v", kind, nativeRef, a.State, got)
	}
	turn := session + "-turn"
	s.observe(t, rt, sub,
		row(4, contracts.EntryDecisionConsumed, contracts.DecisionConsumed{NativeRef: nativeRef}),
		row(5, contracts.EntryResultProposed, contracts.ResultProposed{
			SessionRef: session, TurnRef: turn, SourceRevision: "source-approval", Artifacts: []contracts.ArtifactDeclaration{
				{NativeRef: "result", Kind: lifecycle.ArtifactAgentClaim, Digest: identity.DigestOf(output), Size: uint64(len(output)), MediaType: "text/plain"},
			},
		}),
		row(6, contracts.EntryTurnFinished, contracts.TurnFinished{SessionRef: session, TurnRef: turn, Outcome: lifecycle.TurnCompleted, EndedAt: time.Now().UTC()}),
	)
	if a := attention(); a.State != lifecycle.AttentionConsumed {
		t.Fatalf("decision state = %s", a.State)
	}
	if err := w.Tick(s.ctx); err != nil {
		t.Fatal(err)
	}
}
