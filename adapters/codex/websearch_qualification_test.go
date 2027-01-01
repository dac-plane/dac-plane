//go:build codexqualification

package codexadapter

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/adapters/codex/appserver"
)

// TestPinnedAppServerOffersNoHostedTool runs the pinned app-server named
// by DAC_CODEX_APP_SERVER against a loopback endpoint that records the model
// request, and fails if the request offers a hosted tool, such as web_search,
// whose results would reach the model with no dac-plane record (#215). This is
// the evidence for hosted tools behind wire.CapabilitySourcesMediated.
// `just qualify-codex-web-search` runs it in a container with no network.
func TestPinnedAppServerOffersNoHostedTool(t *testing.T) {
	binary := os.Getenv("DAC_CODEX_APP_SERVER")
	if !filepath.IsAbs(binary) {
		t.Fatal("DAC_CODEX_APP_SERVER must name the pinned app-server by absolute path")
	}
	version, err := exec.Command(binary, "--version").Output()
	if err != nil || strings.TrimSpace(string(version)) != "codex-app-server "+AppServerVersion {
		t.Fatalf("app-server version = %q, err = %v; want %s", version, err, AppServerVersion)
	}

	requests := make(chan []byte, 8)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/responses") {
			select {
			case requests <- body:
			default:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"recording endpoint","type":"invalid_request_error"}}`)
	}))
	defer model.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dir := t.TempDir()
	native, err := appserver.Start(ctx, appserver.Config{Binary: binary, Home: filepath.Join(dir, "home"), Provider: "qualification", Model: "qualification-model", BaseURL: model.URL + "/v1", APIKeyEnv: "DAC_QUALIFICATION_PROVIDER_KEY", APIKey: "not-a-credential"})
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	go func() {
		for range native.Notifications {
		}
	}()
	go func() {
		for range native.Requests {
		}
	}()
	// The parameters the adapter starts a thread and a turn with.
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := native.Call(ctx, "thread/start", map[string]any{"cwd": dir, "model": "qualification-model", "modelProvider": "qualification", "approvalPolicy": "on-request", "sandbox": "workspace-write", "config": threadConfig(true)}, &started); err != nil {
		t.Fatal(err)
	}
	var turn json.RawMessage
	if err := native.Call(ctx, "turn/start", map[string]any{"threadId": started.Thread.ID, "input": []any{map[string]any{"type": "text", "text": "Reply with the word ready."}}}, &turn); err != nil {
		t.Fatal(err)
	}
	var body []byte
	select {
	case body = <-requests:
	case <-ctx.Done():
		t.Fatal("the app-server sent no model request")
	}
	var request struct {
		Tools []offeredTool `json:"tools"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("the model request is not JSON: %v", err)
	}
	functions := 0
	// The app-server runs function and custom tools itself, and a namespace
	// only groups tools. Any other type is one the model provider would run,
	// such as web_search.
	var check func(tools []offeredTool)
	check = func(tools []offeredTool) {
		for _, tool := range tools {
			t.Logf("offered: %s %s", tool.Type, tool.Name)
			switch tool.Type {
			case "function":
				functions++
			case "custom":
			case "namespace":
				if len(tool.Tools) == 0 {
					t.Fatalf("the model request offers namespace %q without naming its tools", tool.Name)
				}
				check(tool.Tools)
			default:
				t.Fatalf("the model request offers a %s tool, which the app-server does not run", tool.Type)
			}
		}
	}
	check(request.Tools)
	// A request without the agent's own tools would pass for the wrong reason.
	if functions == 0 {
		t.Fatalf("the model request carries no function tool among %d tools", len(request.Tools))
	}
	t.Logf("the model request offers %d tools, none of them hosted", len(request.Tools))
}

type offeredTool struct {
	Type  string        `json:"type"`
	Name  string        `json:"name"`
	Tools []offeredTool `json:"tools"`
}
