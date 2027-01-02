package a2asurface

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTaskWaitLimit(t *testing.T) {
	h := &handler{pool: newWaitPool(1, 1)}
	if !h.acquireTaskWait(httptest.NewRecorder(), "t-1") {
		t.Fatal("available slot was refused")
	}
	w := httptest.NewRecorder()
	if h.acquireTaskWait(w, "t-1") || w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("overflow response: %d %v", w.Code, w.Header())
	}
	h.releaseTaskWait("t-1")
	if !h.acquireTaskWait(httptest.NewRecorder(), "t-1") {
		t.Fatal("released slot was not reused")
	}
	h.releaseTaskWait("t-1")
}

// A tenant capped at its fair share cannot hold every slot and starve the
// other tenants: once it reaches its share its further requests are refused
// even while the process-wide pool still has capacity.
func TestTaskWaitIsPartitionedPerTenant(t *testing.T) {
	h := &handler{pool: newWaitPool(8, 2)}
	for i := 0; i < 2; i++ {
		if !h.acquireTaskWait(httptest.NewRecorder(), "t-a") {
			t.Fatalf("tenant a slot %d was refused below its share", i)
		}
	}
	w := httptest.NewRecorder()
	if h.acquireTaskWait(w, "t-a") || w.Code != http.StatusTooManyRequests {
		t.Fatalf("tenant a over its share = %d, want 429", w.Code)
	}
	// Tenant b is unaffected: the process pool still has room.
	if !h.acquireTaskWait(httptest.NewRecorder(), "t-b") {
		t.Fatal("tenant b was starved by tenant a's share")
	}
	for i := 0; i < 2; i++ {
		h.releaseTaskWait("t-a")
	}
	h.releaseTaskWait("t-b")
	if !h.acquireTaskWait(httptest.NewRecorder(), "t-a") {
		t.Fatal("released tenant a slot was not reused")
	}
	h.releaseTaskWait("t-a")
}

func TestWorkLifecycleUsesSurfaceAPI(t *testing.T) {
	const api = "/v1/tenants/" + tenantID
	var (
		mu            sync.Mutex
		state         = "running"
		submission    []byte
		submissionKey string
		writes        int
	)
	h := newTestSurface(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer owner" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET " + api + "/agents/" + agentID:
			upstreamAgent(w, "Reviewer", "active", 1)
		case "POST " + api + "/tasks":
			payload, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			key := r.Header.Get("Idempotency-Key")
			if writes == 0 {
				submission, submissionKey = payload, key
			}
			if key == "" || key != submissionKey || !bytes.Equal(payload, submission) {
				t.Errorf("submission changed on retry: %s %s", key, payload)
			}
			writes++
			w.WriteHeader(http.StatusCreated)
			writeJSON(w, map[string]any{"task": map[string]string{"task_id": taskID}})
		case "GET " + api + "/tasks/" + taskID:
			w.Header().Set("ETag", `"2"`)
			view := map[string]any{"task": map[string]any{"task_id": taskID, "tenant_id": tenantID, "agent": map[string]string{"agent_id": agentID},
				"state": state, "updated_at": time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC), "version": 2}}
			if state == "waiting_input" {
				view["open_attention"] = []map[string]any{{"attention_id": otherID, "task_id": taskID, "kind": "question", "version": 2}}
			}
			if state == "ready_for_review" || state == "succeeded" {
				view["revisions"] = []map[string]any{{"revision": map[string]any{"revision_id": otherID, "artifact_ids": []string{otherID}}}}
			}
			writeJSON(w, view)
		case "GET " + api + "/tasks/" + taskID + "/events":
			if state == "running" {
				state = "waiting_input"
			}
			writeJSON(w, map[string]any{"events": []int{1}, "next_cursor": "cursor", "reset": true})
		case "GET " + api + "/attention/" + otherID + "/question":
			writeJSON(w, map[string]any{"attention_version": 2, "question": map[string]any{"prompts": []map[string]string{{"id": "scope", "text": "Which tests?"}}}})
		case "GET " + api + "/attention/" + otherID:
			writeJSON(w, map[string]any{"attention_id": otherID, "task_id": taskID, "kind": "question", "version": 2})
		case "POST " + api + "/attention/" + otherID + "/decisions":
			var got struct {
				Kind   string `json:"kind"`
				Digest string `json:"answer_digest"`
			}
			if json.NewDecoder(r.Body).Decode(&got) != nil || got.Kind != "answer" || got.Digest != answerDigest(map[string][]string{"scope": {"unit"}}) || r.Header.Get("If-Match") != `"2"` {
				t.Errorf("invalid answer command: %+v", got)
			}
			state = "ready_for_review"
			w.WriteHeader(http.StatusCreated)
			writeJSON(w, struct{}{})
		case "POST " + api + "/tasks/" + taskID + "/reviews":
			if r.Header.Get("If-Match") != `"2"` {
				t.Error("review lacked the task version")
			}
			state = "succeeded"
			w.WriteHeader(http.StatusCreated)
			writeJSON(w, struct{}{})
		case "GET " + api + "/tasks/" + taskID + "/artifacts/" + otherID + "/content":
			_, _ = fmt.Fprint(w, "artifact bytes")
		default:
			http.NotFound(w, r)
		}
	})
	call := func(method string, params any) string {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		res := request(h, "POST", path+"/rpc", "owner", "1.0", string(body))
		if res.Code != 200 || strings.Contains(res.Body.String(), `"error":`) {
			t.Fatalf("%s: %d %s", method, res.Code, res.Body)
		}
		return res.Body.String()
	}
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	start := map[string]any{
		"message":       map[string]any{"messageId": id.String(), "role": "ROLE_USER", "parts": []map[string]string{{"text": "Review the change."}}},
		"configuration": map[string]bool{"returnImmediately": true},
	}
	for range 2 {
		if got := call("SendMessage", start); !strings.Contains(got, taskID) {
			t.Fatalf("submission result %s", got)
		}
	}
	if got := call("SubscribeToTask", map[string]string{"id": taskID}); !strings.Contains(got, "id: cursor") || !strings.Contains(got, "Which tests?") {
		t.Fatalf("stream did not expose question %s", got)
	}
	follow := func(key string, action map[string]any) map[string]any {
		return map[string]any{
			"message":       map[string]any{"messageId": key, "taskId": taskID, "contextId": taskID, "role": "ROLE_USER", "parts": []map[string]any{{"data": action}}},
			"configuration": map[string]bool{"returnImmediately": true},
		}
	}
	// A context ID names a conversation, so a reply without a task ID answers nothing.
	untargeted := follow("untargeted", map[string]any{"action": "answer", "attentionId": otherID,
		"attentionVersion": 2, "answers": map[string][]string{"scope": {"unit"}}})
	delete(untargeted["message"].(map[string]any), "taskId")
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "SendMessage", "params": untargeted})
	if err != nil {
		t.Fatal(err)
	}
	if got := request(h, "POST", path+"/rpc", "owner", "1.0", string(body)).Body.String(); !strings.Contains(got, `"code":-32005`) {
		t.Fatalf("reply without a task ID = %s", got)
	}
	if got := call("SendMessage", follow("answer", map[string]any{"action": "answer", "attentionId": otherID,
		"attentionVersion": 2, "answers": map[string][]string{"scope": {"unit"}}})); !strings.Contains(got, "revisionId") {
		t.Fatalf("answer did not expose the review %s", got)
	}
	if got := call("SendMessage", follow("review", map[string]any{"action": "review", "revisionId": otherID,
		"taskVersion": 2, "decision": "accept"})); !strings.Contains(got, "TASK_STATE_COMPLETED") {
		t.Fatalf("review did not complete the task %s", got)
	}
	artifact := request(h, "GET", path+"/tasks/"+taskID+"/artifacts/"+otherID, "owner", "", "")
	if artifact.Code != 200 || artifact.Body.String() != "artifact bytes" || !strings.HasPrefix(artifact.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("artifact response %d %s", artifact.Code, artifact.Body)
	}
}

func TestConnectorApprovalRequiresTheVisibleProposal(t *testing.T) {
	const api = "/v1/tenants/" + tenantID
	const digest = "sha256:proposal-digest"
	h := newTestSurface(t, func(w http.ResponseWriter, r *http.Request) {
		attention := map[string]any{"attention_id": otherID, "task_id": taskID, "kind": "action_approval", "state": "pending", "action_digest": digest, "version": 2}
		switch r.Method + " " + r.URL.Path {
		case "GET " + api + "/agents/" + agentID:
			upstreamAgent(w, "Reviewer", "active", 1)
		case "GET " + api + "/tasks/" + taskID:
			writeJSON(w, map[string]any{"task": map[string]any{"task_id": taskID, "tenant_id": tenantID, "agent": map[string]string{"agent_id": agentID},
				"state": "waiting_input", "updated_at": time.Now(), "version": 2}, "open_attention": []any{attention}})
		case "GET " + api + "/attention/" + otherID:
			writeJSON(w, attention)
		case "GET " + api + "/attention/" + otherID + "/connector-call":
			if r.Header.Get("Authorization") != "Bearer owner" {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, map[string]any{"attention_id": otherID, "attention_version": 2, "connection_id": otherID, "tool": "update_ticket", "input": map[string]string{"title": "Verified"}, "input_digest": digest,
				"exposure_reasons": []any{map[string]any{"level": "observed", "connection_id": agentID, "tool": "web_search", "operation_id": taskID}, map[string]any{"level": "unknown", "channel": "host_egress"}}})
		case "POST " + api + "/attention/" + otherID + "/decisions":
			var got map[string]string
			if json.NewDecoder(r.Body).Decode(&got) != nil || len(got) != 1 || got["kind"] != "approve_once" || r.Header.Get("If-Match") != `"2"` || r.Header.Get("Authorization") != "Bearer owner" {
				t.Errorf("invalid command: %+v", got)
			}
			w.WriteHeader(http.StatusCreated)
			writeJSON(w, struct{}{})
		default:
			http.NotFound(w, r)
		}
	})
	get := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":%q}}`, taskID)
	if owner := request(h, "POST", path+"/rpc", "owner", "1.0", get).Body.String(); !strings.Contains(owner, "update_ticket") || !strings.Contains(owner, "approve_once") {
		t.Fatalf("owner proposal = %s", owner)
	} else if want := fmt.Sprintf(`"exposureReasons":[{"connectionId":%q,"level":"observed","operationId":%q,"tool":"web_search"},{"channel":"host_egress","level":"unknown"}]`, agentID, taskID); !strings.Contains(owner, want) || !strings.Contains(owner, "policy asks for this approval") {
		t.Fatalf("owner proposal = %s, want %s", owner, want)
	}
	if reader := request(h, "POST", path+"/rpc", "reader", "1.0", get).Body.String(); strings.Contains(reader, "update_ticket") || strings.Contains(reader, "exposureReasons") || strings.Contains(reader, "approve_once") {
		t.Fatalf("reader received owner-only proposal = %s", reader)
	}
	approve := func(bearer, inputDigest string) string {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"approval","taskId":%q,"role":"ROLE_USER","parts":[{"data":{"action":"approval","decision":"approve_once","attentionId":%q,"attentionVersion":2,"inputDigest":%q}}]},"configuration":{"returnImmediately":true}}}`, taskID, otherID, inputDigest)
		return request(h, "POST", path+"/rpc", bearer, "1.0", body).Body.String()
	}
	if got := approve("reader", digest); !strings.Contains(got, `"code":-32602`) {
		t.Fatalf("reader approval = %s", got)
	}
	if got := approve("owner", "sha256:changed"); !strings.Contains(got, `"code":-32602`) {
		t.Fatalf("changed proposal approval = %s", got)
	}
	if got := approve("owner", digest); !strings.Contains(got, `"result"`) || strings.Contains(got, `"error"`) {
		t.Fatalf("owner approval = %s", got)
	}
}

// Text answers one open question with one prompt, and decides nothing else.
func TestTextReply(t *testing.T) {
	const api = "/v1/tenants/" + tenantID
	question := map[string]any{"attention_id": otherID, "task_id": taskID, "kind": "question", "state": "pending", "version": 2}
	approval := map[string]any{"attention_id": agentID, "task_id": taskID, "kind": "action_approval", "state": "pending", "version": 1}
	answered := map[string]any{"attention_id": otherID, "task_id": taskID, "kind": "question", "state": "decided", "version": 3}
	recorded := []any{map[string]any{"id": otherID, "kind": "answer", "content": map[string]any{"answers": map[string][]string{"scope": {"unit"}}}}}
	for name, c := range map[string]struct {
		state     string
		open      []any
		history   []any
		prompts   int
		accepted  bool
		decisions int
	}{
		"single question":          {state: "waiting_input", open: []any{question}, prompts: 1, accepted: true, decisions: 1},
		"question beside approval": {state: "waiting_input", open: []any{approval, question}, prompts: 1, accepted: true, decisions: 1},
		"retry of recorded answer": {state: "running", history: recorded, accepted: true},
		"retry before consumption": {state: "waiting_input", open: []any{answered}, history: recorded, accepted: true},
		"approval only":            {state: "waiting_input", open: []any{approval}},
		"result awaiting review":   {state: "ready_for_review"},
		"two questions":            {state: "waiting_input", open: []any{question, question}},
		"two prompts":              {state: "waiting_input", open: []any{question}, prompts: 2},
		"other recorded answer":    {state: "running", history: []any{map[string]any{"id": otherID, "kind": "answer", "content": map[string]any{"answers": map[string][]string{"scope": {"all"}}}}}},
	} {
		t.Run(name, func(t *testing.T) {
			var decisions int
			h := newTestSurface(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET " + api + "/agents/" + agentID:
					upstreamAgent(w, "Reviewer", "active", 1)
				case "GET " + api + "/tasks/" + taskID:
					writeJSON(w, map[string]any{"task": map[string]any{"task_id": taskID, "tenant_id": tenantID, "agent": map[string]string{"agent_id": agentID},
						"state": c.state, "updated_at": time.Now(), "version": 2}, "open_attention": c.open, "history": c.history})
				case "GET " + api + "/attention/" + otherID + "/question":
					prompts := []map[string]string{{"id": "scope", "text": "Which tests?"}, {"id": "when", "text": "When?"}}
					writeJSON(w, map[string]any{"attention_version": 2, "question": map[string]any{"prompts": prompts[:c.prompts]}})
				case "POST " + api + "/attention/" + otherID + "/decisions":
					var got struct {
						Kind   string              `json:"kind"`
						Answer map[string][]string `json:"answer"`
						Digest string              `json:"answer_digest"`
					}
					if json.NewDecoder(r.Body).Decode(&got) != nil || got.Kind != "answer" || got.Digest != answerDigest(map[string][]string{"scope": {"unit"}}) ||
						len(got.Answer["scope"]) != 1 || r.Header.Get("If-Match") != `"2"` || r.Header.Get("Idempotency-Key") == "" {
						t.Errorf("invalid answer command: %+v", got)
					}
					decisions++
					w.WriteHeader(http.StatusCreated)
					writeJSON(w, struct{}{})
				default:
					if r.Method != http.MethodGet {
						t.Errorf("unexpected command %s %s", r.Method, r.URL.Path)
					}
					http.NotFound(w, r)
				}
			})
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"text","taskId":%q,"role":"ROLE_USER","parts":[{"text":"unit"}]},"configuration":{"returnImmediately":true}}}`, taskID)
			got := request(h, "POST", path+"/rpc", "owner", "1.0", body).Body.String()
			if accepted := !strings.Contains(got, `"error":`); accepted != c.accepted || decisions != c.decisions {
				t.Fatalf("accepted = %t, decisions = %d: %s", accepted, decisions, got)
			}
		})
	}
}

// A declaration reaches the submission, is left out when it is not made, and is
// refused on a reply, where nothing would record it.
func TestExternalContentDeclaration(t *testing.T) {
	const api = "/v1/tenants/" + tenantID
	var submissions []map[string]any
	h := newTestSurface(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET " + api + "/agents/" + agentID:
			upstreamAgent(w, "Reviewer", "active", 1)
		case "POST " + api + "/tasks":
			var got map[string]any
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			submissions = append(submissions, got)
			w.WriteHeader(http.StatusCreated)
			writeJSON(w, map[string]any{"task": map[string]string{"task_id": taskID}})
		case "GET " + api + "/tasks/" + taskID:
			writeJSON(w, map[string]any{"task": map[string]any{"task_id": taskID, "tenant_id": tenantID, "agent": map[string]string{"agent_id": agentID}, "state": "running", "updated_at": time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC), "version": 2}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	send := func(target, metadata string) string {
		return request(h, "POST", path+"/rpc", "owner", "1.0", fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m",%s"role":"ROLE_USER","parts":[{"text":"Summarise this email"}]},"metadata":%s,"configuration":{"returnImmediately":true}}}`, target, metadata)).Body.String()
	}
	for _, metadata := range []string{`{"dacPlaneExternalContent":true}`, `{"dacPlaneExternalContent":false}`, `{}`} {
		if got := send("", metadata); !strings.Contains(got, taskID) {
			t.Fatalf("submission with %s = %s", metadata, got)
		}
	}
	if len(submissions) != 3 || submissions[0]["external_content"] != true {
		t.Fatalf("submissions = %+v, want the first declared", submissions)
	}
	for _, undeclared := range submissions[1:] {
		if _, present := undeclared["external_content"]; present {
			t.Fatalf("undeclared submission = %+v", undeclared)
		}
	}
	// Any reply to this task is refused, so the message shows which check did it.
	if got := send(fmt.Sprintf(`"taskId":%q,`, taskID), `{"dacPlaneExternalContent":true}`); !strings.Contains(got, "applies only to a new task") {
		t.Errorf("declared reply = %s, want the declaration refused", got)
	}
	if got := send("", `{"dacPlaneExternalContent":"yes"}`); !strings.Contains(got, `"code":-32602`) {
		t.Errorf("declaration of a wrong type = %s, want it refused", got)
	}
	if len(submissions) != 3 {
		t.Fatal("a refused message was submitted")
	}
}
