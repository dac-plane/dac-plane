//go:build integration

package httpapi_test

import (
	"bufio"
	"bytes"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestSurfaceAgentCardDiscoveryLink(t *testing.T) {
	s := newSurfaceWith(t, httpapi.Options{A2APublicOrigin: "https://a2a.example/"})
	s.registerRuntime(t)
	created := s.do(t, call{method: "POST", path: "/agents", as: "owner", key: "discover", body: s.agentBody("Reviewer")})
	agent := decodeInto[lifecycle.Agent](t, created, http.StatusCreated)
	path := "/agents/" + agent.ID.String()
	want := "<https://a2a.example/a2a/v1/tenants/" + s.tenant.String() + path + `/.well-known/agent-card.json>; rel="https://dac-plane.dev/relations/a2a-agent-card"`
	revised := s.do(t, call{method: "PUT", path: path, as: "owner", key: "revise", ifMatch: created.header.Get("ETag"), body: s.agentBody("Updated reviewer")})
	revised.want(t, http.StatusOK)
	read := s.do(t, call{method: "GET", path: path, as: "owner"})
	read.want(t, http.StatusOK)
	for _, active := range []reply{created, revised, read} {
		if got := active.header.Get("Link"); got != want {
			t.Fatalf("card link = %q, want %q", got, want)
		}
	}
	retired := s.do(t, call{method: "POST", path: path + "/retire", as: "owner", key: "retire", ifMatch: read.header.Get("ETag"), body: struct{}{}})
	retired.want(t, http.StatusOK)
	readRetired := s.do(t, call{method: "GET", path: path, as: "owner"})
	readRetired.want(t, http.StatusOK)
	if retired.header.Get("Link") != "" || readRetired.header.Get("Link") != "" {
		t.Fatal("retired record still advertises a card")
	}
}

func TestA2ASendsAndAnswersASimulatorQuestion(t *testing.T) {
	download := &downloadStore{negotiated: true}
	download.server = httptest.NewTLSServer(download)
	t.Cleanup(download.server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(download.server.Certificate())
	fetcher, err := httpapi.NewArtifactFetcher([]string{download.server.URL}, roots)
	if err != nil {
		t.Fatal(err)
	}
	s := newSurfaceWith(t, httpapi.Options{ArtifactStores: download, ArtifactDownloads: fetcher})
	s.registerRuntime(t)
	upstream := httptest.NewTLSServer(s.server.Config.Handler)
	defer upstream.Close()
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	h, err := a2asurface.New("https://"+server.Listener.Addr().String(), upstream.URL, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = h
	server.StartTLS()
	agent := decodeInto[lifecycle.Agent](t, s.do(t, call{method: "POST", path: "/agents", as: "owner", key: "a2a-agent", body: s.agentBody("Reviewer")}), http.StatusCreated)
	token := s.token(t, "owner")
	endpoint := server.URL + "/a2a/v1/tenants/" + s.tenant.String() + "/agents/" + agent.ID.String() + "/rpc"
	request := func(method, target string, body []byte) (int, []byte) {
		t.Helper()
		r, err := http.NewRequestWithContext(s.ctx, method, target, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("A2A-Version", "1.0")
		res, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, data
	}
	rpc := func(method string, args any) []byte {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": args})
		if err != nil {
			t.Fatal(err)
		}
		status, data := request(http.MethodPost, endpoint, body)
		if status != http.StatusOK || bytes.Contains(data, []byte(`"error":`)) {
			t.Fatalf("%s = %d %s", method, status, data)
		}
		return data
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
	streamBody, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "SubscribeToTask", "params": map[string]string{"id": task.String()}})
	if err != nil {
		t.Fatal(err)
	}
	streamRequest, err := http.NewRequestWithContext(s.ctx, http.MethodPost, endpoint, bytes.NewReader(streamBody))
	if err != nil {
		t.Fatal(err)
	}
	streamRequest.Header.Set("Authorization", "Bearer "+token)
	streamRequest.Header.Set("A2A-Version", "1.0")
	streamResponse, err := server.Client().Do(streamRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer streamResponse.Body.Close()
	reader := bufio.NewReader(streamResponse.Body)
	if snapshot, err := reader.ReadString('\n'); err != nil || streamResponse.StatusCode != http.StatusOK || !strings.Contains(snapshot, task.String()) {
		t.Fatalf("initial stream = %d %q (%v)", streamResponse.StatusCode, snapshot, err)
	}
	s.observe(t, rt, sub,
		row(1, contracts.EntryRuntimeStarted, contracts.RuntimeStarted{NativeRef: "a2a-session"}),
		row(2, contracts.EntryAttentionRequested, contracts.AttentionRequested{
			NativeRef: "a2a-question", Kind: lifecycle.AttentionQuestion, ExpiresAt: time.Now().Add(time.Hour),
			Question: &lifecycle.Question{Prompts: []lifecycle.Prompt{{ID: "scope", Text: "Which tests should run?"}}},
		}),
	)
	stream, err := io.ReadAll(reader)
	if err != nil || !bytes.Contains(stream, []byte("Which tests should run?")) || !bytes.Contains(stream, []byte("TASK_STATE_INPUT_REQUIRED")) || !bytes.Contains(stream, []byte(`"statusUpdate"`)) {
		t.Fatalf("stream did not carry question: %s (%v)", stream, err)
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

	storeID := mustID[ids.Provider](t)
	download.store, err = simulator.NewByteArtifactStore(simulator.Config{Tenant: s.tenant, Provider: storeID})
	if err != nil {
		t.Fatal(err)
	}
	resultBytes := []byte("Unit tests passed.\n")
	continued, err := simulator.NewRuntime(simulator.Config{Tenant: s.tenant, Provider: s.provider}, simulator.RuntimeScenario{
		DefaultDecision: &simulator.RuntimeOp{Reply: simulator.Accepted(nil), Effect: simulator.TurnSteered},
	})
	if err != nil {
		t.Fatal(err)
	}
	continued.WithArtifactExport(download.store, map[string][]byte{"result": resultBytes})
	w, err := worker.New(s.pool, slog.New(slog.DiscardHandler), nil, worker.DefaultConfig(), "a2a-simulator",
		wiretest.Ports(t, s.pool, s.tenant, map[ids.ProviderID]contracts.Port{s.provider: continued},
			wiretest.ArtifactStores(map[ids.ProviderID]worker.ArtifactStorePort{s.provider: {Provider: storeID, Port: download.store}})))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Tick(s.ctx); err != nil {
		t.Fatal(err)
	}
	if got := decodeInto[lifecycle.AttentionRequest](t, s.do(t, call{method: "GET", path: "/attention/" + a.ID.String(), as: "owner"}), 200); got.State != lifecycle.AttentionDelivered {
		t.Fatalf("answer delivery state = %s", got.State)
	}
	s.observe(t, continued, sub,
		row(3, contracts.EntryDecisionConsumed, contracts.DecisionConsumed{NativeRef: "a2a-question"}),
		row(4, contracts.EntryResultProposed, contracts.ResultProposed{SessionRef: "a2a-session", TurnRef: "a2a-turn", SourceRevision: "source-a2a", Artifacts: []contracts.ArtifactDeclaration{
			{NativeRef: "result", Kind: lifecycle.ArtifactAgentClaim, Digest: identity.DigestOf(resultBytes), Size: uint64(len(resultBytes)), MediaType: "text/plain"},
		}}),
		row(5, contracts.EntryTurnFinished, contracts.TurnFinished{SessionRef: "a2a-session", TurnRef: "a2a-turn", Outcome: lifecycle.TurnCompleted, EndedAt: time.Now().UTC()}),
	)
	if err := w.Tick(s.ctx); err != nil {
		t.Fatal(err)
	}
	data := rpc("GetTask", map[string]string{"id": task.String()})
	var reviewed struct {
		Result struct {
			Artifacts []struct {
				Parts []struct{ URL string } `json:"parts"`
			} `json:"artifacts"`
			Status struct {
				Message struct {
					Parts []struct{ Data map[string]any } `json:"parts"`
				} `json:"message"`
			} `json:"status"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &reviewed); err != nil || len(reviewed.Result.Artifacts) != 1 || len(reviewed.Result.Artifacts[0].Parts) != 1 || len(reviewed.Result.Status.Message.Parts) != 2 {
		t.Fatalf("result awaiting review = %s (%v)", data, err)
	}
	artifactURL := reviewed.Result.Artifacts[0].Parts[0].URL
	if !strings.HasPrefix(artifactURL, strings.TrimSuffix(endpoint, "/rpc")+"/tasks/"+task.String()+"/artifacts/") {
		t.Fatalf("artifact URL = %s", artifactURL)
	}
	if status, got := request(http.MethodGet, artifactURL, nil); status != 200 || !bytes.Equal(got, resultBytes) {
		t.Fatalf("download = %d %q", status, got)
	}
	review := reviewed.Result.Status.Message.Parts[1].Data
	review["decision"] = "accept"
	message := reply["message"].(map[string]any)
	message["messageId"], message["parts"] = "a2a-test-review", []map[string]any{{"data": review}}
	if got := rpc("SendMessage", reply); !bytes.Contains(got, []byte("TASK_STATE_COMPLETED")) {
		t.Fatalf("final task = %s", got)
	}
}
