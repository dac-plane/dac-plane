package a2asurface

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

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
