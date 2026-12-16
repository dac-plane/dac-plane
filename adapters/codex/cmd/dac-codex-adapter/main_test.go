package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// startEnv sets every required setting, with an app-server path that does not
// exist, so a start that passes the execution check fails at the version check.
func startEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("not-a-credential\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"DAC_ADAPTER_URL": "wss://dac-plane.invalid:9443", "DAC_PROVIDER_ID": "01a167fd-51d9-7d22-8a3b-6c5d4e3f2a10",
		"DAC_CODEX_APP_SERVER": filepath.Join(dir, "missing-app-server"), "DAC_CODEX_HOME": filepath.Join(dir, "home"),
		"DAC_CODEX_STATE": filepath.Join(dir, "adapter.db"), "DAC_CODEX_WORKSPACE": "/workspace",
		"DAC_CODEX_MODEL": "m", "DAC_CODEX_MODEL_PROVIDER": "p", "DAC_CODEX_BASE_URL": "https://example.invalid/v1",
		"DAC_CODEX_API_KEY_FILE": key, "DAC_ENVIRONMENT_ATTACH_KEY_FILE": "", "DAC_CODEX_EXEC_SERVER_URL": "",
		"DAC_CODEX_ALLOW_LOCAL_EXEC": "",
	} {
		t.Setenv(name, value)
	}
}

func attachEnvironment(t *testing.T) {
	t.Helper()
	key := filepath.Join(t.TempDir(), "attach-key")
	if err := os.WriteFile(key, []byte("attach\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DAC_CODEX_EXEC_SERVER_URL", "wss://8765-{resource}.example.invalid")
	t.Setenv("DAC_ENVIRONMENT_ATTACH_KEY_FILE", key)
}

const passedExecutionCheck = "Codex app-server must be exactly"

// Without an exec-server, Codex would run agent commands in this container,
// beside the adapter's credentials and state (#216).
func TestStartRefusesLocalExecutionUnlessAllowed(t *testing.T) {
	for _, allow := range []string{"", "false", " false "} {
		startEnv(t)
		t.Setenv("DAC_CODEX_ALLOW_LOCAL_EXEC", allow)
		err := run()
		if err == nil || !strings.Contains(err.Error(), "DAC_CODEX_ALLOW_LOCAL_EXEC") {
			t.Fatalf("allow=%q: err = %v", allow, err)
		}
	}
}

func TestStartRejectsAnUnclearLocalExecutionSetting(t *testing.T) {
	for _, allow := range []string{"1", "yes", "TRUE", "on"} {
		startEnv(t)
		t.Setenv("DAC_CODEX_ALLOW_LOCAL_EXEC", allow)
		if err := run(); err == nil || err.Error() != "DAC_CODEX_ALLOW_LOCAL_EXEC must be true or false" {
			t.Fatalf("allow=%q: err = %v", allow, err)
		}
	}
}

func TestStartAllowsLocalExecutionWhenSetForDevelopment(t *testing.T) {
	startEnv(t)
	t.Setenv("DAC_CODEX_ALLOW_LOCAL_EXEC", "true")
	if err := run(); err == nil || !strings.Contains(err.Error(), passedExecutionCheck) {
		t.Fatalf("err = %v", err)
	}
}

// A configured exec-server keeps local execution off, with or without the
// development setting, so a profile layered on one that sets it still starts.
func TestStartWithAnExecServerIgnoresTheLocalSetting(t *testing.T) {
	for _, allow := range []string{"", "false", "true"} {
		startEnv(t)
		attachEnvironment(t)
		t.Setenv("DAC_CODEX_ALLOW_LOCAL_EXEC", allow)
		if err := run(); err == nil || !strings.Contains(err.Error(), passedExecutionCheck) {
			t.Fatalf("allow=%q: err = %v", allow, err)
		}
	}
}

func TestStartStillRequiresTheExecServerSettingsTogether(t *testing.T) {
	startEnv(t)
	t.Setenv("DAC_CODEX_EXEC_SERVER_URL", "wss://8765-{resource}.example.invalid")
	t.Setenv("DAC_CODEX_ALLOW_LOCAL_EXEC", "true")
	if err := run(); err == nil || !strings.Contains(err.Error(), "must be set together") {
		t.Fatalf("err = %v", err)
	}
}
