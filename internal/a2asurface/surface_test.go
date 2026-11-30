package a2asurface

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	tenantID = "01a167fd-51d9-76ba-b563-496e2bd89646"
	agentID  = "01a167fd-51d9-7d22-8a3b-6c5d4e3f2a10"
	taskID   = "01a167fd-51d9-7d44-8a3b-6c5d4e3f2a12"
	otherID  = "01a167fd-51d9-7a11-9f2e-5b4b3c2a1d00"
	path     = "/a2a/v1/tenants/" + tenantID + "/agents/" + agentID
	cardPath = path + "/.well-known/agent-card.json"
)

func newTestSurface(t *testing.T, upstream http.HandlerFunc) http.Handler {
	t.Helper()
	s := httptest.NewTLSServer(upstream)
	t.Cleanup(s.Close)
	h, err := New("https://a2a.example", s.URL, s.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func request(h http.Handler, method, path, token, version, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if version != "" {
		r.Header.Set("A2A-Version", version)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func upstreamAgent(w http.ResponseWriter, name, state string, revision int) {
	writeJSON(w, map[string]any{
		"agent_id": agentID, "tenant_id": tenantID, "name": name, "role": "Review changes",
		"state": state, "revision": revision, "instructions": "private instructions",
		"provider_id": "private provider", "created_by": "private principal",
	})
}

func TestAuthenticatedAgentCardTracksCurrentRevision(t *testing.T) {
	var revision atomic.Int32
	revision.Store(1)
	h := newTestSurface(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer owner":
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method != "GET" || r.URL.Path != "/v1/tenants/"+tenantID+"/agents/"+agentID:
			w.WriteHeader(http.StatusNotFound)
		case revision.Load() == 1:
			upstreamAgent(w, "Reviewer", "active", 1)
		case revision.Load() == 2:
			upstreamAgent(w, "Second name", "active", 2)
		case revision.Load() == 3:
			upstreamAgent(w, "Second name", "suspended", 2)
		default:
			upstreamAgent(w, "Second name", "retired", 2)
		}
	})
	for _, tc := range []struct {
		token, path string
		want        int
	}{
		{"", cardPath, http.StatusUnauthorized},
		{"another-tenant", cardPath, http.StatusUnauthorized},
		{"owner", strings.Replace(cardPath, agentID, otherID, 1), http.StatusNotFound},
	} {
		got := request(h, "GET", tc.path, tc.token, "", "")
		if got.Code != tc.want || got.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("card refusal = %d %s, want %d and no-store", got.Code, got.Body, tc.want)
		}
	}
	for _, tc := range []struct {
		revision int32
		name     string
		version  string
	}{{1, "Reviewer", "1"}, {2, "Second name", "2"}} {
		revision.Store(tc.revision)
		res := request(h, "GET", cardPath, "owner", "", "")
		var card struct {
			Name, Description, Version string
			Capabilities               struct{ Streaming bool }
			SupportedInterfaces        []struct{ URL, ProtocolVersion, ProtocolBinding string }
		}
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &card) != nil ||
			card.Name != tc.name || card.Description != "Review changes" || card.Version != tc.version ||
			!card.Capabilities.Streaming || len(card.SupportedInterfaces) != 1 {
			t.Fatalf("card = %d %s", res.Code, res.Body)
		}
		binding := card.SupportedInterfaces[0]
		if binding.URL != "https://a2a.example"+path+"/rpc" || binding.ProtocolVersion != "1.0" || binding.ProtocolBinding != "JSONRPC" {
			t.Fatalf("binding = %+v", binding)
		}
		for _, field := range []string{"instructions", "provider_id", "created_by", "private"} {
			if strings.Contains(res.Body.String(), field) {
				t.Fatalf("card exposed %q", field)
			}
		}
	}
	// A suspended agent keeps its card, so its existing tasks stay reachable.
	revision.Store(3)
	if res := request(h, "GET", cardPath, "owner", "", ""); res.Code != http.StatusOK {
		t.Fatalf("suspended card = %d %s", res.Code, res.Body)
	}
	revision.Store(4)
	if res := request(h, "GET", cardPath, "owner", "", ""); res.Code != http.StatusNotFound {
		t.Fatalf("retired card = %d %s", res.Code, res.Body)
	}
}

func TestGetTaskHonorsTenantAndAgentScope(t *testing.T) {
	h := newTestSurface(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer owner" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/tenants/" + tenantID + "/agents/" + agentID:
			upstreamAgent(w, "Reviewer", "active", 1)
		case "/v1/tenants/" + tenantID + "/tasks/" + taskID, "/v1/tenants/" + tenantID + "/tasks/" + otherID:
			id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
			agent := agentID
			if id == otherID {
				agent = otherID
			}
			writeJSON(w, map[string]any{"task": map[string]any{
				"task_id": id, "tenant_id": tenantID, "state": "waiting_input", "updated_at": time.Now().UTC(),
				"agent": map[string]string{"agent_id": agent}, "objective": "private objective",
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	taskCall := func(id string) string {
		return `{"jsonrpc":"2.0","id":"observe","method":"GetTask","params":{"id":"` + id + `"}}`
	}
	for _, tc := range []struct {
		name, version, body string
		errorCode           int
	}{
		{"valid", "1.0", taskCall(taskID), 0},
		{"another agent", "1.0", taskCall(otherID), -32001},
		{"unknown task", "1.0", taskCall(agentID), -32001},
		{"unsupported version", "0.3", taskCall(taskID), -32009},
		{"missing version", "", taskCall(taskID), -32009},
		{"malformed JSON", "1.0", "{", -32700},
		{"unsupported method", "1.0", `{"jsonrpc":"2.0","id":1,"method":"GetExtendedAgentCard"}`, -32601},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := request(h, "POST", path+"/rpc", "owner", tc.version, tc.body)
			var reply struct {
				Error  *rpcError
				Result struct {
					ID, ContextID string
					Status        struct{ State string }
				}
			}
			if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &reply) != nil {
				t.Fatalf("RPC response = %d %s", res.Code, res.Body)
			}
			if tc.errorCode != 0 {
				if reply.Error == nil || reply.Error.Code != tc.errorCode {
					t.Fatalf("RPC response = %s, want error %d", res.Body, tc.errorCode)
				}
			} else if reply.Error != nil || reply.Result.ID != taskID || reply.Result.ContextID != taskID ||
				reply.Result.Status.State != "TASK_STATE_INPUT_REQUIRED" || strings.Contains(res.Body.String(), "private objective") {
				t.Fatalf("RPC result = %s", res.Body)
			}
		})
	}
	if res := request(h, "POST", path+"/rpc", "wrong-tenant", "1.0", taskCall(taskID)); res.Code != http.StatusUnauthorized {
		t.Fatalf("wrong tenant RPC = %d %s", res.Code, res.Body)
	}
}

func TestSurfaceRedirectIsNeverFollowed(t *testing.T) {
	var calls atomic.Int32
	h := newTestSurface(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/redirect-target", http.StatusTemporaryRedirect)
	})
	res := request(h, "GET", cardPath, "owner", "", "")
	if res.Code != http.StatusBadGateway || res.Header().Get("Location") != "" || calls.Load() != 1 {
		t.Fatalf("redirect = %d, %d upstream requests", res.Code, calls.Load())
	}
}
