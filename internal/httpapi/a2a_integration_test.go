//go:build integration

package httpapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/a2asurface"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/httpapi"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
)

func TestA2ASendsAndAnswersASimulatorQuestion(t *testing.T) {
	s := newSurface(t)
	s.registerRuntime(t)
	upstream := httptest.NewTLSServer(s.server.Config.Handler)
	defer upstream.Close()
	h, err := a2asurface.New("https://a2a.example", upstream.URL, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	agent := decodeInto[lifecycle.Agent](t, s.do(t, call{method: "POST", path: "/agents", as: "owner", key: "a2a-agent", body: s.agentBody("Reviewer")}), http.StatusCreated)
	token := s.token(t, "owner")
	endpoint := "/a2a/v1/tenants/" + s.tenant.String() + "/agents/" + agent.ID.String() + "/rpc"
	rpc := func(method string, args any) []byte {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": args})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(s.ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("A2A-Version", "1.0")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || strings.Contains(w.Body.String(), `"error":`) {
			t.Fatalf("%s = %d %s", method, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	send := map[string]any{
		"message":       map[string]any{"messageId": "a2a-test-start", "role": "ROLE_USER", "parts": []map[string]string{{"text": "Review the work"}}},
		"metadata":      map[string]any{"dacPlaneDeadline": time.Now().UTC().Add(time.Hour)},
		"configuration": map[string]bool{"returnImmediately": true},
	}
	var result struct {
		Result struct {
			Task struct {
				ID ids.TaskID `json:"id"`
			} `json:"task"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rpc("SendMessage", send), &result); err != nil || result.Result.Task.ID.IsZero() {
		t.Fatalf("submitted task: %v", err)
	}
	task := result.Result.Task.ID
	if err := json.Unmarshal(rpc("SendMessage", send), &result); err != nil || result.Result.Task.ID != task {
		t.Fatalf("submission replay returned another task: %v", err)
	}
	view := decodeInto[httpapi.TaskBody](t, s.do(t, call{method: "GET", path: "/tasks/" + task.String(), as: "owner"}), 200)
	if view.Attempt == nil {
		t.Fatal("submitted task had no attempt")
	}
	op, err := store.GetOperationByAttempt(s.ctx, s.pool, s.tenant, view.Attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	rt := s.dispatch(t, op.ID)
	sub := httpapi.SubmissionBody{Task: view.Task, Attempt: *view.Attempt, Operation: op}
	s.observe(t, rt, sub,
		row(1, contracts.EntryRuntimeStarted, contracts.RuntimeStarted{NativeRef: "a2a-session"}),
		row(2, contracts.EntryAttentionRequested, contracts.AttentionRequested{
			NativeRef: "a2a-question", Kind: lifecycle.AttentionQuestion, ExpiresAt: time.Now().Add(time.Hour),
			Question: &lifecycle.Question{Prompts: []lifecycle.Prompt{{ID: "scope", Text: "Which tests should run?"}}},
		}),
	)
	stream := rpc("SubscribeToTask", map[string]string{"id": task.String()})
	if !bytes.Contains(stream, []byte("Which tests should run?")) || !bytes.Contains(stream, []byte("TASK_STATE_INPUT_REQUIRED")) {
		t.Fatalf("stream did not carry question: %s", stream)
	}
	list := decodeInto[httpapi.AttentionListBody](t, s.do(t, call{method: "GET", path: "/attention", as: "owner"}), 200)
	if len(list.Attention) != 1 {
		t.Fatalf("expected one attention request, got %d", len(list.Attention))
	}
	a := list.Attention[0]
	reply := map[string]any{
		"message": map[string]any{"messageId": "a2a-test-answer", "taskId": task.String(), "contextId": task.String(), "role": "ROLE_USER",
			"parts": []map[string]any{{"data": map[string]any{
				"action": "answer", "attentionId": a.ID.String(), "attentionVersion": a.Version, "answers": map[string][]string{"scope": {"Unit tests"}},
			}}},
		},
		"configuration": map[string]bool{"returnImmediately": true},
	}
	rpc("SendMessage", reply)
	rpc("SendMessage", reply)
	decided := decodeInto[lifecycle.AttentionRequest](t, s.do(t, call{method: "GET", path: "/attention/" + a.ID.String(), as: "owner"}), 200)
	answer, err := store.GetDecisionAnswer(s.ctx, s.pool, s.tenant, decided.Decision)
	if err != nil || len(answer["scope"]) != 1 || answer["scope"][0] != "Unit tests" {
		t.Fatalf("recorded answer %v, error %v", answer, err)
	}
}
