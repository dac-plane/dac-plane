//go:build integration

package httpapi_test

import (
	"bufio"
	"bytes"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/a2asurface"
	"github.com/dac-plane/dac-plane/internal/application"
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

func TestSurfaceProvisionerPrincipalScope(t *testing.T) {
	principal := mustID[ids.Principal](t)
	s := newSurfaceWith(t, httpapi.Options{ProvisionerPrincipals: []ids.PrincipalID{principal}})
	if _, err := s.provisioner.CreatePrincipal(s.ctx, s.tenant, principal, identity.PrincipalService); err != nil {
		t.Fatal(err)
	}
	const service = "orchestrator"
	if err := s.provisioner.BindIdentity(s.ctx, s.tenant, principal, s.issuer.URL(), service); err != nil {
		t.Fatal(err)
	}
	s.registerRuntime(t)
	created := s.do(t, call{method: http.MethodPost, path: "/agents", as: service, key: "provisioner-agent", body: s.agentBody("Reviewer")})
	agent := decodeInto[lifecycle.Agent](t, created, http.StatusCreated)
	path := "/agents/" + agent.ID.String()
	s.do(t, call{method: http.MethodGet, path: path, as: service}).want(t, http.StatusOK)
	updated := s.do(t, call{method: http.MethodPut, path: path, as: service, key: "revise-agent", ifMatch: created.header.Get("ETag"), body: s.agentBody("Reviewer v2")})
	updated.want(t, http.StatusOK)
	s.do(t, call{method: http.MethodGet, path: path + "/revisions/1", as: service}).want(t, http.StatusOK)
	submit := s.submitBody()
	submit.Agent, submit.Provider, submit.EnvironmentProvider = agent.ID, ids.ProviderID{}, ids.ProviderID{}
	task := decodeInto[httpapi.TaskBody](t, s.do(t, call{method: http.MethodPost, path: "/tasks", as: service, key: "provisioner-task", body: submit}), http.StatusCreated)
	taskPath := "/tasks/" + task.Task.ID.String()
	s.do(t, call{method: http.MethodGet, path: taskPath, as: service}).want(t, http.StatusOK)
	s.do(t, call{method: http.MethodGet, path: taskPath, as: "other"}).want(t, http.StatusNotFound)
	s.do(t, call{method: http.MethodGet, path: taskPath + "/events", as: service}).want(t, http.StatusOK)
	latest := updated
	for _, verb := range []string{"suspend", "resume", "retire"} {
		latest = s.do(t, call{method: http.MethodPost, path: path + "/" + verb, as: service, key: verb + "-agent", ifMatch: latest.header.Get("ETag"), body: struct{}{}})
		latest.want(t, http.StatusOK)
	}
	for _, route := range []call{
		{method: http.MethodGet, path: "/providers"},
		{method: http.MethodGet, path: "/events"},
		{method: http.MethodGet, path: "/connections"},
		{method: http.MethodPost, path: "/connections"},
		{method: http.MethodPost, path: "/migration-passes"},
		{method: http.MethodPost, path: "/authority-grants/" + mustID[ids.Grant](t).String() + "/revoke"},
		{method: http.MethodPost, path: taskPath + "/spend-assertions"},
	} {
		route.as = service
		s.do(t, route).want(t, http.StatusForbidden)
	}
	s.do(t, call{method: http.MethodGet, path: "/providers", as: "owner"}).want(t, http.StatusOK)
	otherTenant, err := s.provisioner.CreateTenant(s.ctx, ids.TenantID{})
	if err != nil {
		t.Fatal(err)
	}
	foreign := *s
	foreign.tenant = otherTenant
	foreign.do(t, call{method: http.MethodGet, path: "/agents", as: service}).want(t, http.StatusUnauthorized)
}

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
	suspended := s.do(t, call{method: "POST", path: path + "/suspend", as: "owner", key: "suspend", ifMatch: read.header.Get("ETag"), body: struct{}{}})
	suspended.want(t, http.StatusOK)
	for _, active := range []reply{created, revised, read, suspended} {
		if got := active.header.Get("Link"); got != want {
			t.Fatalf("card link = %q, want %q", got, want)
		}
	}
	retired := s.do(t, call{method: "POST", path: path + "/retire", as: "owner", key: "retire", ifMatch: suspended.header.Get("ETag"), body: struct{}{}})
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
	owner := mustID[ids.Principal](t)
	s := newSurfaceWithOwner(t, httpapi.Options{ArtifactStores: download, ArtifactDownloads: fetcher,
		ProvisionerPrincipals: []ids.PrincipalID{owner}}, owner)
	s.registerRuntime(t)
	upstream := httptest.NewTLSServer(s.server.Config.Handler)
	defer upstream.Close()
	newGateway := func() *httptest.Server {
		t.Helper()
		server := httptest.NewUnstartedServer(nil)
		t.Cleanup(server.Close)
		h, err := a2asurface.New("https://"+server.Listener.Addr().String(), upstream.URL, upstream.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		server.Config.Handler = h
		server.StartTLS()
		return server
	}
	server := newGateway()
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
		"configuration": map[string]any{"returnImmediately": true, "historyLength": 1},
	}
	var result struct {
		Result struct {
			Task struct {
				ID      ids.TaskID        `json:"id"`
				Context ids.TaskID        `json:"contextId"`
				History []json.RawMessage `json:"history"`
			} `json:"task"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rpc("SendMessage", send), &result); err != nil || result.Result.Task.ID.IsZero() || result.Result.Task.Context != result.Result.Task.ID ||
		len(result.Result.Task.History) != 1 || !bytes.Contains(result.Result.Task.History[0], []byte("Review the work")) {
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
	taskPath := "/tasks/" + task.String()
	awaiting := decodeInto[httpapi.TaskBody](t, s.do(t, call{method: "GET", path: taskPath, as: "owner"}), 200)
	if len(awaiting.OpenAttention) != 1 {
		t.Fatalf("expected one attention request, got %d", len(awaiting.OpenAttention))
	}
	followUp := map[string]any{
		"messageId": "a2a-second-task", "contextId": task.String(), "role": "ROLE_USER",
		"parts": send["message"].(map[string]any)["parts"],
	}
	sendFollowUp := map[string]any{"message": followUp, "configuration": send["configuration"]}
	if err := json.Unmarshal(rpc("SendMessage", sendFollowUp), &result); err != nil || result.Result.Task.ID.IsZero() ||
		result.Result.Task.ID == task || result.Result.Task.Context != task {
		t.Fatalf("context-only message did not create another task in the conversation: %+v (%v)", result, err)
	}
	child := result.Result.Task.ID
	if err := json.Unmarshal(rpc("SendMessage", sendFollowUp), &result); err != nil || result.Result.Task.ID != child || result.Result.Task.Context != task {
		t.Fatalf("follow-up replay lost its task or context: %+v (%v)", result, err)
	}
	sdkCursor := qualifyA2ATaskReads(t, s, server, endpoint, task, child, "", "")

	a := awaiting.OpenAttention[0]
	reply := map[string]any{
		"message": map[string]any{"messageId": "a2a-test-answer", "taskId": task.String(), "contextId": task.String(), "role": "ROLE_USER",
			// A plain A2A client answers the single open question with text.
			"parts": []map[string]string{{"text": "Unit tests"}},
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
	revisionID, _ := review["revisionId"].(string)
	if revisionID == "" {
		t.Fatal("review action did not identify the result revision")
	}
	review["decision"] = "accept"
	message := reply["message"].(map[string]any)
	message["messageId"], message["parts"] = "a2a-test-review", []map[string]any{{"data": review}}
	if got := rpc("SendMessage", reply); !bytes.Contains(got, []byte("TASK_STATE_COMPLETED")) {
		t.Fatalf("final task = %s", got)
	}
	artifactPath := strings.TrimPrefix(artifactURL, server.URL)
	server.Close()
	server = newGateway()
	endpoint = server.URL + "/a2a/v1/tenants/" + s.tenant.String() + "/agents/" + agent.ID.String() + "/rpc"
	// The new process sees earlier interactions without relying on gateway memory.
	readHistory := func(limit int) []json.RawMessage {
		t.Helper()
		data := rpc("GetTask", map[string]any{"id": task.String(), "historyLength": limit})
		var body struct {
			Result struct{ History []json.RawMessage }
		}
		if err := json.Unmarshal(data, &body); err != nil {
			t.Fatal(err)
		}
		return body.Result.History
	}
	history := readHistory(100)
	if len(history) != 4 {
		t.Fatalf("history after question, answer replay, and review = %s", history)
	}
	if !bytes.Contains(history[0], []byte(`"messageId":"a2a-test-start"`)) {
		t.Fatalf("brief lost the original message ID after restart: %s", history[0])
	}
	for i, text := range []string{"Review the work", "Which tests should run?", "Unit tests", "accept"} {
		if !bytes.Contains(history[i], []byte(text)) {
			t.Fatalf("history message %d = %s, missing %q", i, history[i], text)
		}
	}
	if recent := readHistory(1); len(recent) != 1 || !bytes.Equal(recent[0], history[3]) {
		t.Fatalf("recent history = %s", recent)
	}
	if noHistory := readHistory(0); noHistory != nil {
		t.Fatalf("zero-length history = %s", noHistory)
	}
	reply["configuration"] = map[string]int{"historyLength": 1}
	if got := rpc("SendMessage", reply); !bytes.Contains(got, history[3]) {
		t.Fatalf("blocking review replay did not return the latest message: %s", got)
	}
	for _, as := range []string{"reader", "other"} {
		got := s.do(t, call{method: "GET", path: taskPath + "?history_limit=10", as: as})
		if as == "reader" {
			got.want(t, http.StatusOK)
		} else {
			got.want(t, http.StatusNotFound)
		}
		if bytes.Contains(got.body, []byte(`"history"`)) || bytes.Contains(got.body, []byte("Which tests should run?")) ||
			bytes.Contains(got.body, []byte("Unit tests")) {
			t.Fatalf("%s read private history: %s", as, got.body)
		}
	}
	artifactURL = server.URL + artifactPath

	if got := rpc("GetTask", map[string]any{"id": child.String(), "historyLength": 1}); !bytes.Contains(got, []byte(`"contextId":"`+task.String()+`"`)) ||
		!bytes.Contains(got, []byte(`"messageId":"a2a-second-task"`)) {
		t.Fatalf("child task lost context or source message: %s", got)
	}
	event := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "SendMessage", "params": sendFollowUp}
	checkRPCError := func(code string) {
		t.Helper()
		body, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		status, data := request(http.MethodPost, endpoint, body)
		if status != http.StatusOK || !bytes.Contains(data, []byte(`"code":`+code)) {
			t.Fatalf("invalid conversation request = %d %s, want RPC error %s", status, data, code)
		}
	}
	followUp["contextId"] = child.String()
	checkRPCError("-32602") // A replay cannot change conversations.
	followUp["taskId"], followUp["contextId"] = child.String(), child.String()
	checkRPCError("-32602") // An explicit task's context must match.
	delete(followUp, "taskId")
	followUp["messageId"], followUp["contextId"] = "context-other-owner", task.String()
	for _, caller := range []string{"other", "reader"} {
		token = s.token(t, caller)
		checkRPCError("-32001")
	}
	token = s.token(t, "owner")
	otherAgent := decodeInto[lifecycle.Agent](t, s.do(t, call{method: "POST", path: "/agents", as: "owner", key: "a2a-other-agent", body: s.agentBody("Other agent")}), http.StatusCreated)
	originalEndpoint := endpoint
	endpoint = strings.Replace(endpoint, agent.ID.String(), otherAgent.ID.String(), 1)
	checkRPCError("-32001")
	endpoint = originalEndpoint
	type taskPage struct {
		Tasks         []map[string]json.RawMessage
		NextPageToken string
		PageSize      int
		TotalSize     int
	}
	listPage := func(args map[string]any) taskPage {
		t.Helper()
		data := rpc("ListTasks", args)
		var result struct{ Result taskPage }
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatalf("decode task page %s: %v", data, err)
		}
		return result.Result
	}
	first := listPage(map[string]any{"contextId": task.String(), "pageSize": 1, "historyLength": 1})
	if first.TotalSize != 2 || first.PageSize != 1 || len(first.Tasks) != 1 || first.NextPageToken == "" ||
		string(first.Tasks[0]["id"]) != `"`+child.String()+`"` || string(first.Tasks[0]["contextId"]) != `"`+task.String()+`"` {
		t.Fatalf("first task page = %+v", first)
	}
	second := listPage(map[string]any{"contextId": task.String(), "pageSize": 1, "pageToken": first.NextPageToken, "historyLength": 1})
	if second.TotalSize != 2 || len(second.Tasks) != 1 || second.NextPageToken != "" || string(second.Tasks[0]["id"]) != `"`+task.String()+`"` ||
		second.Tasks[0]["artifacts"] != nil || !bytes.Contains(second.Tasks[0]["history"], []byte("accept")) {
		t.Fatalf("second task page = %+v", second)
	}
	completed := listPage(map[string]any{"status": "TASK_STATE_COMPLETED", "includeArtifacts": true})
	if completed.TotalSize != 1 || len(completed.Tasks) != 1 || !bytes.Contains(completed.Tasks[0]["artifacts"], []byte(artifactURL)) {
		t.Fatalf("completed task page = %+v", completed)
	}
	future := listPage(map[string]any{"statusTimestampAfter": time.Now().Add(time.Hour)})
	if future.TotalSize != 0 || len(future.Tasks) != 0 {
		t.Fatalf("future task page = %+v", future)
	}
	qualifyA2ATaskReads(t, s, server, endpoint, task, child, revisionID, sdkCursor)
}

func TestA2AConnectorProposalApprovalAndDenial(t *testing.T) {
	s := newSurface(t)
	s.registerRuntime(t)
	agent := decodeInto[lifecycle.Agent](t, s.do(t, call{method: "POST", path: "/agents", as: "owner", key: "connector-agent", body: s.agentBody("Reviewer")}), 201)
	request := s.submitBody()
	request.Agent = agent.ID
	request.Provider, request.EnvironmentProvider = ids.ProviderID{}, ids.ProviderID{}
	sub := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{method: "POST", path: "/tasks", as: "owner", key: "connector-task", body: request}), 201)
	connection, _, _ := prepareConnectorReview(t, s, sub)
	reviewGrant(t, s, sub.Task.ID, connection, identity.PermissionAsk)
	upstream := httptest.NewTLSServer(s.server.Config.Handler)
	defer upstream.Close()
	h, err := a2asurface.New("https://a2a.example", upstream.URL, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	rpc := func(actor, method string, args any) []byte {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": args})
		if err != nil {
			t.Fatal(err)
		}
		path := "/a2a/v1/tenants/" + s.tenant.String() + "/agents/" + agent.ID.String() + "/rpc"
		r := httptest.NewRequestWithContext(s.ctx, http.MethodPost, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+s.token(t, actor))
		r.Header.Set("A2A-Version", "1.0")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", method, actor, rec.Code, rec.Body)
		}
		return rec.Body.Bytes()
	}

	task := sub.Task.ID.String()
	for _, tc := range []struct{ decision, input string }{
		{"approve_once", `{"number":7}`},
		{"deny", `{"number":8}`},
	} {
		input := json.RawMessage(tc.input)
		pending, err := application.CallConnector(s.ctx, s.pool, s.tenant, sub.Attempt.ID, connection.ID, "get_issue", input)
		if !errors.Is(err, application.ErrConnectorApprovalPending) {
			t.Fatalf("%s call did not request approval: %v", tc.decision, err)
		}
		var result struct {
			Result struct {
				Status struct {
					Message struct {
						Parts []struct{ Data map[string]any }
					}
				}
			}
		}
		read := rpc("owner", "GetTask", map[string]string{"id": task})
		if err := json.Unmarshal(read, &result); err != nil || len(result.Result.Status.Message.Parts) != 2 {
			t.Fatalf("owner did not receive pending proposal: %s (%v)", read, err)
		}
		action := result.Result.Status.Message.Parts[1].Data
		if action["action"] != "approval" || action["inputDigest"] != string(pending.InputDigest) || !bytes.Contains(read, []byte(tc.input)) {
			t.Fatalf("proposal did not bind the exact connector input: %s", read)
		}
		reader := rpc("reader", "GetTask", map[string]string{"id": task})
		if bytes.Contains(reader, []byte(tc.input)) || bytes.Contains(reader, []byte(string(pending.InputDigest))) {
			t.Fatalf("tenant reader received private proposal: %s", reader)
		}
		action["decision"] = tc.decision
		reply := map[string]any{
			"message": map[string]any{"messageId": "connector-" + tc.decision, "taskId": task, "role": "ROLE_USER",
				"parts": []map[string]any{{"data": action}}},
			"configuration": map[string]bool{"returnImmediately": true},
		}
		if tc.decision == "approve_once" {
			action["inputDigest"] = string(identity.DigestOf([]byte("changed input")))
			if bad := rpc("owner", "SendMessage", reply); !bytes.Contains(bad, []byte(`"code":-32602`)) {
				t.Fatalf("changed input digest was not refused: %s", bad)
			}
			action["inputDigest"] = string(pending.InputDigest)
		}
		if accepted := rpc("owner", "SendMessage", reply); bytes.Contains(accepted, []byte(`"error"`)) {
			t.Fatalf("%s failed: %s", tc.decision, accepted)
		}
		history := rpc("owner", "GetTask", map[string]any{"id": task, "historyLength": 1})
		if !bytes.Contains(history, []byte(`"decision":"`+tc.decision+`"`)) || bytes.Contains(history, []byte(tc.input)) {
			t.Fatalf("%s history did not contain the decision alone: %s", tc.decision, history)
		}
		resumed, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, sub.Attempt.ID, pending.Operation, input)
		if tc.decision == "deny" {
			if !errors.Is(err, application.ErrConnectorDenied) || resumed.Execution != nil {
				t.Fatalf("denied call became executable: %+v %v", resumed, err)
			}
		} else if err != nil || resumed.Execution == nil || !bytes.Equal(resumed.Execution.Input, input) {
			t.Fatalf("approved call did not resume with the exact input: %+v %v", resumed, err)
		}
	}
}
