//go:build integration

package httpapi_test

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/dac-plane/dac-plane/internal/ids"
)

// qualifyA2ATaskReads lets the independent SDK inspect the same durable
// conversation before and after review. Go drives the fixture's transitions.
func qualifyA2ATaskReads(t *testing.T, s *surface, server *httptest.Server, endpoint string, task, child ids.TaskID, revision, cursor string) string {
	t.Helper()
	if os.Getenv("DAC_A2A_READS_SDK") != "1" {
		return ""
	}
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	input := map[string]any{
		"agent_url": strings.TrimSuffix(endpoint, "/rpc"),
		"ca":        string(certificate),
		"owner":     s.token(t, "owner"),
		"task":      task.String(),
		"child":     child.String(),
		"revision":  revision,
		"cursor":    cursor,
	}
	completed := revision != ""
	if completed {
		input["reader"] = s.token(t, "reader")
		input["other"] = s.token(t, "other")
	}
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(s.ctx, "uv", "run", "--locked", "--script", "testdata/a2a_task_reads.py")
	cmd.Stdin = bytes.NewReader(data)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("A2A SDK reads (completed=%t): %v\n%s", completed, err, stderr.String())
	}
	next := strings.TrimSpace(string(output))
	if next == "" {
		t.Fatal("A2A SDK did not record the first page cursor")
	}
	t.Logf("A2A SDK verified two ordered pages, exact filtered totals, and history (completed=%t)", completed)
	return next
}
