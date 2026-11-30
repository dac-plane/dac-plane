// Package a2asurface projects agent cards and task status through the public Surface API.
package a2asurface

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	agentRoute   = "/a2a/v1/tenants/{tenant}/agents/{agent}"
	version      = "1.0"
	maxTaskWaits = 32
	// perTenantWaits caps how many upstream-streaming and blocking-send slots a
	// single tenant may hold, so one tenant cannot exhaust the shared pool and
	// 429 every other tenant (the process-wide cap stays maxTaskWaits).
	perTenantWaits = maxTaskWaits / 4
	// rateLimit and rateWindow bound how many requests one client may send per
	// window, so a junk-bearer flood cannot drive unbounded upstream work.
	rateLimit  = 30
	rateWindow = time.Second
	// authCacheTTL is how long a refused bearer is remembered locally before
	// it is offered to the Surface API again.
	authCacheTTL = 30 * time.Second
)

// New serves tenant-scoped A2A discovery and RPC using only the configured Surface API.
func New(publicOrigin, surfaceOrigin string, transport http.RoundTripper) (http.Handler, error) {
	public, err := origin(publicOrigin)
	if err != nil {
		return nil, fmt.Errorf("public origin: %w", err)
	}
	surface, err := origin(surfaceOrigin)
	if err != nil {
		return nil, fmt.Errorf("Surface API origin: %w", err)
	}
	h := &handler{
		public: public, surface: surface,
		pool:   newWaitPool(maxTaskWaits, perTenantWaits),
		limits: newRateLimiter(rateLimit, rateWindow),
		auth:   newAuthCache(authCacheTTL),
		client: &http.Client{
			Transport:     transport,
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+agentRoute+"/.well-known/agent-card.json", h.card)
	mux.HandleFunc("POST "+agentRoute+"/rpc", h.rpc)
	mux.HandleFunc("GET "+agentRoute+"/tasks/{task}/artifacts/{artifact}", h.artifact)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.limits.allow(clientKey(r), time.Now()) {
			w.Header().Set("Retry-After", "1")
			httpFailure(w, http.StatusTooManyRequests)
			return
		}
		mux.ServeHTTP(w, r)
	}), nil
}

func origin(raw string) (url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.EscapedPath() != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return url.URL{}, errors.New("an HTTPS origin without credentials, path, query or fragment is required")
	}
	return *u, nil
}

type handler struct {
	public, surface url.URL
	client          *http.Client
	pool            *waitPool
	limits          *rateLimiter
	auth            *authCache
}

// Agent data is projected from the published Surface API fields. In particular,
// the response type has no field for instructions, principals or provider IDs.
type agentRecord struct {
	ID       string `json:"agent_id"`
	Tenant   string `json:"tenant_id"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	State    string `json:"state"`
	Revision uint32 `json:"revision"`
}

type endpoint struct {
	tenant, agent, authorization string
}

func (h *handler) activeAgent(r *http.Request) (endpoint, agentRecord, int) {
	var agent agentRecord
	e := endpoint{tenant: r.PathValue("tenant"), agent: r.PathValue("agent")}
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return e, agent, http.StatusUnauthorized
	}
	fields := strings.Fields(headers[0])
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return e, agent, http.StatusUnauthorized
	}
	e.authorization = "Bearer " + fields[1]
	if !validID(e.tenant) || !validID(e.agent) {
		return e, agent, http.StatusNotFound
	}
	key := authKey(e.tenant, e.agent, fields[1])
	now := time.Now()
	if cached := h.auth.get(key, now); cached != 0 {
		return e, agent, cached
	}
	status := h.readSurface(r.Context(), e, "/agents/"+e.agent, &agent)
	if status >= 400 && status < 500 {
		// A refused bearer is remembered briefly so a repeating bad token is
		// answered locally instead of replayed to the Surface API on every call.
		h.auth.put(key, status, now)
	}
	if status != http.StatusOK {
		return e, agent, status
	}
	if agent.ID != e.agent || agent.Tenant != e.tenant || agent.Name == "" || agent.Role == "" || agent.Revision == 0 {
		return e, agent, http.StatusBadGateway
	}
	switch agent.State {
	// A suspended agent takes no new task, which the Surface API refuses. Its
	// card and existing tasks stay served (ADR-0030).
	case "active", "suspended":
		return e, agent, http.StatusOK
	case "retired":
		return e, agent, http.StatusNotFound
	default:
		return e, agent, http.StatusBadGateway
	}
}

func validID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.Version() == 7 && id.String() == value
}

func (h *handler) readSurface(ctx context.Context, e endpoint, resource string, into any) int {
	status, _ := h.callSurface(ctx, e, http.MethodGet, resource, nil, "", "", into)
	return status
}

func (h *handler) callSurface(ctx context.Context, e endpoint, method, resource string, payload any, key, etag string, into any) (int, string) {
	upstream := h.surface
	upstream.Path, upstream.RawQuery, _ = strings.Cut("/v1/tenants/"+e.tenant+resource, "?")
	var encoded []byte
	if payload != nil {
		var err error
		encoded, err = json.Marshal(payload)
		if err != nil {
			return http.StatusBadGateway, ""
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, upstream.String(), bytes.NewReader(encoded))
	if err != nil {
		return http.StatusBadGateway, ""
	}
	req.Header.Set("Authorization", e.authorization)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		if etag != "" {
			req.Header.Set("If-Match", etag)
		}
	}
	res, err := h.client.Do(req)
	if err != nil {
		return http.StatusBadGateway, ""
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated || res.StatusCode == http.StatusAccepted {
		const limit = 4 << 20
		body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
		if err != nil || len(body) > limit || json.Unmarshal(body, into) != nil {
			return http.StatusBadGateway, ""
		}
	} else if res.StatusCode < 400 || res.StatusCode >= 500 {
		return http.StatusBadGateway, ""
	}
	return res.StatusCode, res.Header.Get("ETag")
}

func (h *handler) card(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	e, agent, status := h.activeAgent(r)
	if status != http.StatusOK {
		httpFailure(w, status)
		return
	}
	rpc := h.public
	rpc.Path = "/a2a/v1/tenants/" + e.tenant + "/agents/" + e.agent + "/rpc"
	type skill struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Tags        []string `json:"tags"`
	}
	type binding struct {
		URL             string `json:"url"`
		ProtocolBinding string `json:"protocolBinding"`
		ProtocolVersion string `json:"protocolVersion"`
	}
	card := map[string]any{
		"name":                agent.Name,
		"description":         agent.Role,
		"version":             strconv.FormatUint(uint64(agent.Revision), 10),
		"supportedInterfaces": []binding{{URL: rpc.String(), ProtocolBinding: "JSONRPC", ProtocolVersion: version}},
		"capabilities":        map[string]bool{"streaming": true},
		"defaultInputModes":   []string{"text/plain", "application/json"},
		"defaultOutputModes":  []string{"application/json"},
		"skills": []skill{{
			ID: "delegated-work", Name: "Delegate work",
			Description: "Submit a task and follow its status.",
			Tags:        []string{"task"},
		}},
		"securitySchemes": map[string]any{"surfaceBearer": map[string]any{
			"httpAuthSecurityScheme": map[string]string{"scheme": "Bearer", "bearerFormat": "JWT"},
		}},
		"securityRequirements": []map[string]any{{"schemes": map[string]any{
			"surfaceBearer": map[string][]string{"list": {}},
		}}},
	}
	writeJSON(w, card)
}

func httpFailure(w http.ResponseWriter, status int) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	http.Error(w, http.StatusText(status), status)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
