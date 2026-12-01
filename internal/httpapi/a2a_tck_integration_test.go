//go:build integration

package httpapi_test

import (
	"context"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/a2asurface"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/httpapi"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	"github.com/dac-plane/dac-plane/internal/simulator"
	"github.com/dac-plane/dac-plane/internal/testsupport/oidctest"
	"github.com/dac-plane/dac-plane/internal/testsupport/wiretest"
	"github.com/dac-plane/dac-plane/internal/worker"
)

const tckWellKnown = "/.well-known/agent-card.json"

func TestA2ATCK(t *testing.T) {
	dir := os.Getenv("DAC_A2A_TCK_DIR")
	if dir == "" {
		t.Skip("run with just qualify-a2a-tck")
	}
	owner := mustID[ids.Principal](t)
	s := newSurfaceWithOwner(t, httpapi.Options{ProvisionerPrincipals: []ids.PrincipalID{owner}}, owner)
	s.registerRuntime(t)
	agent := decodeInto[lifecycle.Agent](t, s.do(t, call{
		method: http.MethodPost, path: "/agents", as: "owner", key: "tck-agent", body: s.agentBody("dac-plane TCK"),
	}), http.StatusCreated)
	runTCKWorker(t, s)

	upstream := httptest.NewTLSServer(s.server.Config.Handler)
	defer upstream.Close()
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	origin := "https://" + server.Listener.Addr().String()
	gateway, err := a2asurface.New(origin, upstream.URL, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	s.issuer.Subject = "owner"
	token := s.issuer.Token(t, oidctest.Spec{Key: s.key, Claims: map[string]any{
		"exp": time.Now().Add(20 * time.Minute).Unix(),
	}})
	agentPath := "/a2a/v1/tenants/" + s.tenant.String() + "/agents/" + agent.ID.String()
	server.Config.Handler = tckRoutes(gateway, agentPath, token)
	server.StartTLS()
	checkTCKRoutes(t, server, agentPath)

	certFile := filepath.Join(t.TempDir(), "tck-server.pem")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(certFile, certificate, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(dir, ".venv", "bin", "python"),
		"run_tck.py", "--sut-host", server.URL, "--transport", "jsonrpc")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "SSL_CERT_FILE="+certFile, "NO_PROXY=127.0.0.1,::1", "no_proxy=127.0.0.1,::1", "PYTEST_ADDOPTS=")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Errorf("official A2A TCK: %v", err)
	}
	report := filepath.Join(dir, "reports", "compatibility.json")
	if info, err := os.Stat(report); err != nil || info.Size() == 0 {
		t.Fatalf("TCK produced no compatibility report at %s (%v)", report, err)
	}
	t.Logf("compatibility report: %s", report)
}

func checkTCKRoutes(t *testing.T, server *httptest.Server, agentPath string) {
	t.Helper()
	for _, check := range []struct {
		path, authorization string
		status              int
	}{
		{path: tckWellKnown, status: http.StatusOK},
		{path: agentPath + tckWellKnown, authorization: "Bearer invalid", status: http.StatusUnauthorized},
		{path: agentPath + "/other" + tckWellKnown, status: http.StatusNotFound},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+check.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if check.authorization != "" {
			req.Header.Set("Authorization", check.authorization)
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != check.status {
			t.Fatalf("TCK fixture GET %s: status %d, want %d", check.path, res.StatusCode, check.status)
		}
	}
}

// tckRoutes adapts discovery and authentication for one disposable agent.
// Requests and responses for the selected agent use the real gateway.
func tckRoutes(gateway http.Handler, agentPath, token string) http.Handler {
	mux := http.NewServeMux()
	rpcPath := agentPath + "/rpc"
	dispatch := func(w http.ResponseWriter, r *http.Request) {
		r = r.Clone(r.Context())
		switch r.URL.Path {
		case tckWellKnown:
			r.URL.Path = agentPath + tckWellKnown
			r.URL.RawPath = ""
		case rpcPath + "/":
			// The TCK's HTTPX client appends "/" to the advertised RPC URL.
			r.URL.Path = rpcPath
			r.URL.RawPath = ""
		}
		if len(r.Header.Values("Authorization")) == 0 {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		gateway.ServeHTTP(w, r)
	}
	mux.HandleFunc("GET "+tckWellKnown, dispatch)
	mux.HandleFunc("GET "+agentPath+tckWellKnown, dispatch)
	mux.HandleFunc("POST "+rpcPath, dispatch)
	mux.HandleFunc("POST "+rpcPath+"/{$}", dispatch)
	mux.HandleFunc("GET "+agentPath+"/tasks/{task}/artifacts/{artifact}", dispatch)
	return mux
}

func runTCKWorker(t *testing.T, s *surface) {
	t.Helper()
	environment, err := simulator.NewEnvironment(simulator.Config{Tenant: s.tenant, Provider: s.environmentProvider},
		simulator.EnvironmentScenario{Default: &simulator.EnvironmentOp{
			Reply: simulator.Accepted(nil), Effect: simulator.EnvironmentProvisioned,
		}})
	if err != nil {
		t.Fatal(err)
	}
	const native = "tck-question-${operation_id}"
	expires := time.Now().Add(time.Hour).UTC()
	runtime, err := simulator.NewRuntime(simulator.Config{Tenant: s.tenant, Provider: s.provider},
		simulator.RuntimeScenario{Default: &simulator.RuntimeOp{
			Reply: simulator.Accepted(nil), Effect: simulator.TurnStarted,
			Stream: &simulator.StreamScript{Frames: []contracts.StreamFrame{simulator.RowsFrame(false,
				row(1, contracts.EntryRuntimeStarted, contracts.RuntimeStarted{NativeRef: "tck-session-${operation_id}"}),
				row(2, contracts.EntryAttentionRequested, contracts.AttentionRequested{
					NativeRef: native, Kind: lifecycle.AttentionQuestion, ExpiresAt: expires,
					Question: &lifecycle.Question{Prompts: []lifecycle.Prompt{{ID: "answer", Text: "What should I do next?"}}},
				}),
			)}},
			AfterDecision: &simulator.StreamScript{Frames: []contracts.StreamFrame{simulator.RowsFrame(false,
				row(3, contracts.EntryDecisionConsumed, contracts.DecisionConsumed{NativeRef: native}),
				row(4, contracts.EntryAttentionRequested, contracts.AttentionRequested{
					NativeRef: "tck-followup-${operation_id}", Kind: lifecycle.AttentionQuestion, ExpiresAt: expires,
					Question: &lifecycle.Question{Prompts: []lifecycle.Prompt{{ID: "detail", Text: "What else should I know?"}}},
				}),
			)}},
		}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := worker.DefaultConfig()
	cfg.PollInterval, cfg.ObserveInterval = 50*time.Millisecond, 100*time.Millisecond
	// The worker watches accepted operations serially. Bound the idle
	// time of a scripted stream so later tasks can reach their first wait.
	cfg.ObserveIdle = 25 * time.Millisecond
	ports := wiretest.Ports(t, s.pool, s.tenant, map[ids.ProviderID]contracts.Port{
		s.provider: runtime, s.environmentProvider: environment,
	})
	w, err := worker.New(s.pool, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})),
		nil, cfg, "a2a-tck", ports)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := w.Run(ctx); err != nil {
			t.Errorf("TCK fixture worker: %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}
