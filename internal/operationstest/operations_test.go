//go:build operationstest

package operationstest

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/httpapi"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
)

const (
	tenantID   = "01a167fd-51d9-76ba-b563-496e2bd89646"
	providerID = "01a167fd-51d9-7d22-8a3b-6c5d4e3f2a10"
	// environmentProviderID is the development stack's simulated environment.
	environmentProviderID = "01a167fd-51d9-7d44-8a3b-6c5d4e3f2a12"
	currentImage          = "dac-plane:operations-current"
	nextImage             = "dac-plane:operations-next"
	oldImage              = "dac-plane:operations-old"
	simulatorImage        = "dac-sim-adapter:operations"
	controlRoot           = "http://127.0.0.1:19090"
)

type harness struct {
	t        *testing.T
	project  string
	replicaA string
	replicaB string
	client   *http.Client
	token    string
	// scenario overrides the simulator scenario file (DAC_SIM_SCENARIO).
	scenario string
}

func TestMultiReplicaFencing(t *testing.T) {
	h := newHarness(t, currentImage, currentImage)
	h.start()
	h.startSimulator()
	h.registerNextPause("after_effect")
	submitted := h.submit()
	h.waitNextPause("after_effect")

	first := h.waitClaim(submitted.Operation.ID, 1)
	claimant := h.replicaForOwner(first.owner)
	h.compose("pause", claimant)
	h.expireClaim(submitted.Operation.ID, submitted.Attempt.ID)
	winning := h.waitClaim(submitted.Operation.ID, first.epoch+1)
	t.Logf("claim takeover: %s epoch %d -> %s epoch %d", first.owner, first.epoch, winning.owner, winning.epoch)
	if winning.owner == first.owner {
		t.Fatalf("claim owner stayed %q after forced takeover", first.owner)
	}
	h.releaseNextPause("after_effect")
	t.Logf("released after-effect pause; operation=%s outbox=%s", h.operationState(submitted.Operation.ID), h.outboxState(submitted.Operation.ID))
	h.waitOperationState(submitted.Operation.ID, lifecycle.OperationAccepted)
	h.compose("unpause", claimant)
	h.waitStaleSettlement(claimant, submitted.Operation.ID)

	h.assertLedger(submitted.Operation.ID, 1)
	if evidence := h.ledgerEvidence(submitted.Operation.ID); evidence.Deliveries < 2 {
		t.Fatalf("delivery evidence = %+v, want the winning replay after takeover", evidence)
	}
	if state := h.operationState(submitted.Operation.ID); state != string(lifecycle.OperationAccepted) {
		t.Fatalf("operation state = %s, want accepted after winning replay and fenced stale settlement", state)
	}
}

func TestProcessKillAndRestart(t *testing.T) {
	h := newHarness(t, currentImage, currentImage)
	h.start()
	h.startSimulator()
	h.registerNextPause("before_effect")
	submitted := h.submit()
	h.waitNextPause("before_effect")

	first := h.waitClaim(submitted.Operation.ID, 1)
	claimant := h.replicaForOwner(first.owner)
	h.compose("stop", "-t", "0", claimant)
	h.expireClaim(submitted.Operation.ID, submitted.Attempt.ID)
	winning := h.waitClaim(submitted.Operation.ID, first.epoch+1)
	t.Logf("restart takeover: %s epoch %d -> %s epoch %d", first.owner, first.epoch, winning.owner, winning.epoch)
	h.compose("start", claimant)
	h.health(claimant)
	time.Sleep(time.Second)
	if state := h.operationState(submitted.Operation.ID); state != string(lifecycle.OperationAccepted) {
		t.Fatalf("replacement claim %s epoch %d left operation %s with ledger %+v; see #88", winning.owner, winning.epoch, state, h.ledgerEvidence(submitted.Operation.ID))
	}
	h.waitAttention()
	h.assertLedger(submitted.Operation.ID, 1)
}

func TestBackupAndRestore(t *testing.T) {
	h := newHarness(t, currentImage, currentImage)
	h.start()
	h.startSimulator()
	submitted := h.submit()
	attention := h.waitAttention()
	answered := h.answer(attention)
	h.assertAnswerDelivered(submitted.Operation.ID, answered)
	h.waitTask(submitted.Task.ID, lifecycle.TaskReadyForReview)
	h.waitAttemptSettled(submitted.Attempt.ID)
	before := h.task(submitted.Task.ID)
	artifact := before.body.Revisions[0].Revision.Artifacts[0]
	metadataBefore := h.artifactMetadata(artifact)
	externalBefore := h.artifactEvidence(artifact)
	t.Logf("backup snapshot: artifact=%s metadata=%q digest=%s size=%d", artifact, metadataBefore, externalBefore.Digest, externalBefore.Size)

	h.compose("stop", "-t", "0", "replica-a", "replica-b")
	dump := h.composeBytes(nil, "exec", "-T", "postgres", "pg_dump", "-U", "dac_migrate", "-Fc", "dac")
	dumpPath := filepath.Join("..", "..", ".work", "operations", h.project+".dump")
	t.Cleanup(func() { _ = os.Remove(dumpPath) })
	if err := os.MkdirAll(filepath.Dir(dumpPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dumpPath, dump, 0o600); err != nil {
		t.Fatal(err)
	}
	h.compose("exec", "-T", "postgres", "dropdb", "-U", "dac_migrate", "--force", "dac")
	h.compose("exec", "-T", "postgres", "createdb", "-U", "dac_migrate", "-T", "template0", "dac")
	h.composeBytes(dump, "exec", "-T", "postgres", "pg_restore", "-U", "dac_migrate", "-d", "dac")
	h.compose("start", "replica-a", "replica-b")
	h.health("replica-a")
	h.health("replica-b")

	after := h.task(submitted.Task.ID)
	if !bytes.Equal(mustJSON(t, before.body), mustJSON(t, after.body)) {
		t.Fatalf("restored task differs\nbefore: %s\nafter:  %s", mustJSON(t, before.body), mustJSON(t, after.body))
	}
	if metadataAfter := h.artifactMetadata(artifact); metadataAfter != metadataBefore {
		t.Fatalf("artifact metadata after restore = %q, want %q", metadataAfter, metadataBefore)
	}
	if externalAfter := h.artifactEvidence(artifact); externalAfter != externalBefore {
		t.Fatalf("external artifact after restore = %+v, want %+v", externalAfter, externalBefore)
	}
	h.review(submitted.Task.ID, after)
	h.waitTask(submitted.Task.ID, lifecycle.TaskSucceeded)
}

func TestRollingUpgradeAcrossMigration(t *testing.T) {
	h := newHarness(t, oldImage, oldImage)
	// The previous release decodes an attention.requested entry strictly and
	// refuses the question text this release added, so the simulator raises a
	// question without text for the whole upgrade.
	h.scenario = "./scenario.dev.legacy.json"
	h.start()
	h.startSimulator()
	if generation := h.policyGeneration(); generation != "1" {
		t.Fatalf("policy generation written by the previous release = %q, want 1", generation)
	}
	submitted := h.submit()
	attention := h.waitAttention()

	h.replicaA = nextImage
	connectionsA := h.adapterConnections("replica-a")
	h.recreate("replica-a")
	h.waitAdapterReconnect("replica-a", connectionsA)
	h.taskOn("replica-a", submitted.Task.ID)
	h.replicaB = nextImage
	connectionsB := h.adapterConnections("replica-b")
	h.recreate("replica-b")
	h.waitAdapterReconnect("replica-b", connectionsB)
	h.taskOn("replica-b", submitted.Task.ID)
	// Both replicas run the new binary on the previous schema, and the task in
	// flight is unaffected (ADR-0011). The previous release already has schema
	// 18, so no operation waits for the migration; the next release that adds
	// one asserts its not-migrated answer here.
	h.compose("run", "--rm", "--no-deps", "migrate-next")
	h.health("replica-a")
	h.health("replica-b")
	if version := h.sql("select max(version_id) from goose_db_version where is_applied"); version != "26" {
		t.Fatalf("schema version = %q, want 26", version)
	}
	output, err := h.composeOutput("run", "--rm", "--no-deps", "old-schema-check")
	if err == nil || !strings.Contains(output, "schema version is outside the range") {
		t.Fatalf("old image at schema 26 = %v, output %q", err, output)
	}
	// This question was raised while the database was still at schema 18, so it
	// has no stored text and is answered by digest alone (ADR-0011, ADR-0026).
	apiRequest[struct{}](h, "replica-a", http.MethodGet, "/attention/"+attention.ID.String()+"/question", nil, nil, http.StatusNotFound)
	h.decide(attention)
	ready := h.waitTask(submitted.Task.ID, lifecycle.TaskReadyForReview)
	h.review(submitted.Task.ID, ready)
	h.waitTask(submitted.Task.ID, lifecycle.TaskSucceeded)
	h.assertEffectKind(submitted.Operation.ID, "turn_started", 1)
	// A provisioning change on the upgraded schema. Against v0.1.0 this was
	// also the first use of schema 16, which admits set_policy.
	h.compose("run", "--rm", "--no-deps", "-T", "provision-next", "provision", "set-policy", "-tenant", tenantID,
		"-settings", `{"process.exec":"ask"}`, "-ceiling", `{"process.exec":"ask"}`)
	if generation := h.policyGeneration(); generation != "2" {
		t.Fatalf("policy generation after set-policy = %q, want 2", generation)
	}
	if changes := h.sql(fmt.Sprintf(`select count(*) from provisioning_change where tenant_id='%s'::uuid and operation='set_policy'`, tenantID)); changes != "1" {
		t.Fatalf("recorded set_policy changes = %q, want 1", changes)
	}
	// On the new schema a surface creates an agent and delegates to it, and
	// the runtime, reconnected to the new binary, receives its instructions.
	request := h.agentRequest()
	agent := apiRequest[lifecycle.Agent](h, "replica-b", http.MethodPost, "/agents", map[string]string{
		"Idempotency-Key": "ops-agent-after-migration",
	}, request, http.StatusCreated).body
	delegated := h.submitTo(agent.ID)
	if delegated.Task.Agent == nil || *delegated.Task.Agent != (lifecycle.AgentReference{Agent: agent.ID, Revision: 1}) {
		t.Fatalf("delegated task agent = %+v", delegated.Task.Agent)
	}
	want := contracts.AgentInstructions{Role: request.Role, Instructions: request.Instructions}
	h.wait("delegated start_turn with agent instructions", func() bool {
		evidence := h.ledgerEvidence(delegated.Operation.ID)
		if evidence.Agent != nil && *evidence.Agent != want {
			t.Fatalf("runtime received agent %+v, want %+v", *evidence.Agent, want)
		}
		return evidence.Deliveries >= 1 && evidence.Agent != nil
	})
	t.Logf("upgrade evidence: schema=21 images=%s,%s ledger=%+v delegated=%+v", h.replicaA, h.replicaB, h.ledgerEvidence(submitted.Operation.ID), h.ledgerEvidence(delegated.Operation.ID))
}

func (h *harness) agentRequest() httpapi.AgentRequest {
	return httpapi.AgentRequest{
		Name: "Operations fixture", Role: "Completes the operations fixture", Instructions: "Report every step you take.",
		Provider: mustProviderID(h.t, providerID), EnvironmentProvider: mustProviderID(h.t, environmentProviderID),
	}
}

func newHarness(t *testing.T, replicaA, replicaB string) *harness {
	t.Helper()
	name := strings.ToLower(strings.TrimPrefix(t.Name(), "Test"))
	h := &harness{t: t, project: "dac-ops-" + name, replicaA: replicaA, replicaB: replicaB}
	h.client = stackClient(t)
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := h.composeOutput("logs", "--no-color", "--tail=300")
			path := filepath.Join("..", "..", ".work", "operations", h.project+".log")
			_ = os.MkdirAll(filepath.Dir(path), 0o700)
			_ = os.WriteFile(path, []byte(logs), 0o600)
			t.Logf("failure logs: %s", path)
		}
		_, _ = h.composeOutput("down", "-v", "--remove-orphans")
	})
	return h
}

func (h *harness) start() {
	h.compose("down", "-v", "--remove-orphans")
	h.compose("up", "-d", "replica-a", "replica-b")
	h.health("replica-a")
	h.health("replica-b")
	h.token = h.clientCredentialsToken()
}

func (h *harness) startSimulator() {
	h.compose("up", "-d", "--no-deps", "sim-adapter-operations")
	deadline := time.Now().Add(30 * time.Second)
	for {
		response, err := http.Get(controlRoot + "/v1/ledger/runtime/01a167fd-51d9-7000-8000-000000000001")
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatal("simulator control did not become ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (h *harness) recreate(service string) {
	h.compose("up", "-d", "--no-deps", "--force-recreate", service)
	h.health(service)
}

func (h *harness) health(service string) {
	deadline := time.Now().Add(45 * time.Second)
	for {
		if _, err := h.composeOutput("exec", "-T", service, "/dac-plane", "health", "ready"); err == nil {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("%s did not become ready", service)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func (h *harness) registerNextPause(boundary string) {
	body := mustJSON(h.t, map[string]string{"role": "runtime", "boundary": boundary})
	response := plainRequest(h.t, http.MethodPost, controlRoot+"/v1/pauses", body)
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusCreated {
		data, _ := io.ReadAll(response.Body)
		h.t.Fatalf("register next pause = %d: %s", response.StatusCode, data)
	}
}

func (h *harness) waitNextPause(boundary string) {
	path := fmt.Sprintf("%s/v1/pauses/runtime/next/%s", controlRoot, boundary)
	h.wait("simulator pause", func() bool {
		response := plainRequest(h.t, http.MethodGet, path, nil)
		defer func() { _ = response.Body.Close() }()
		var body struct {
			Reached bool `json:"reached"`
		}
		return response.StatusCode == http.StatusOK && json.NewDecoder(response.Body).Decode(&body) == nil && body.Reached
	})
}

func (h *harness) releaseNextPause(boundary string) {
	path := fmt.Sprintf("%s/v1/pauses/runtime/next/%s/release", controlRoot, boundary)
	response := plainRequest(h.t, http.MethodPost, path, nil)
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		h.t.Fatalf("release next pause = %d", response.StatusCode)
	}
}

type claim struct {
	owner  string
	epoch  int
	status string
}

func (h *harness) waitClaim(operation ids.OperationID, minimumEpoch int) claim {
	var found claim
	h.wait("outbox claim", func() bool {
		line := h.sql(fmt.Sprintf(`select coalesce(claimed_by,''), lease_epoch, status from outbox where record_kind='provider_operation' and record_id='%s'::uuid`, operation))
		parts := strings.Split(line, "|")
		if len(parts) != 3 {
			return false
		}
		epoch, err := strconv.Atoi(parts[1])
		if err != nil || epoch < minimumEpoch || parts[0] == "" {
			return false
		}
		found = claim{owner: parts[0], epoch: epoch, status: parts[2]}
		return true
	})
	return found
}

func (h *harness) replicaForOwner(owner string) string {
	for _, service := range []string{"replica-a", "replica-b"} {
		logs, err := h.composeOutput("logs", "--no-color", service)
		if err == nil && strings.Contains(logs, owner) {
			return service
		}
	}
	h.t.Fatalf("worker owner %q was not present in replica logs", owner)
	return ""
}

func (h *harness) expireClaim(operation ids.OperationID, attempt ids.AttemptID) {
	h.sql(fmt.Sprintf(`update outbox set lease_expires_at=clock_timestamp()-interval '1 second' where record_kind='provider_operation' and record_id='%s'::uuid; update attempt set lease_expires_at=clock_timestamp()-interval '1 second' where attempt_id='%s'::uuid; select 'expired'`, operation, attempt))
}

func (h *harness) operationState(operation ids.OperationID) string {
	return h.sql(fmt.Sprintf(`select state from provider_operation where operation_id='%s'::uuid`, operation))
}

func (h *harness) outboxState(operation ids.OperationID) string {
	return h.sql(fmt.Sprintf(`select status||'|'||coalesce(claimed_by,'')||'|'||lease_epoch||'|'||coalesce(last_error,'') from outbox where record_kind='provider_operation' and record_id='%s'::uuid`, operation))
}

func (h *harness) waitOperationState(operation ids.OperationID, state lifecycle.OperationState) {
	h.wait("operation "+string(state), func() bool {
		return h.operationState(operation) == string(state)
	})
}

// waitAttemptSettled waits until no queued work is left for the attempt and no
// worker holds it. Reaching ready_for_review queues the environment stop, and
// its dispatch still writes the attempt, which would move updated_at under a
// snapshot taken before it finished.
func (h *harness) waitAttemptSettled(attempt ids.AttemptID) {
	h.wait("attempt settled", func() bool {
		return h.sql(fmt.Sprintf(`select (select count(*) from outbox where attempt_id='%[1]s'::uuid and status<>'done' and exhausted_at is null)
			+ (select count(*) from attempt where attempt_id='%[1]s'::uuid and lease_owner is not null)`, attempt)) == "0"
	})
}

func (h *harness) assertLedger(operation ids.OperationID, effects int) {
	h.wait("simulator effect", func() bool {
		body := h.ledgerEvidence(operation)
		if body.Effects > effects {
			h.t.Fatalf("operation applied %d effects, want at most %d", body.Effects, effects)
		}
		return body.Effects == effects && body.Deliveries >= 1
	})
}

type ledgerEvidence struct {
	Deliveries int `json:"deliveries"`
	Effects    int `json:"effects"`
	Cancels    int `json:"cancels"`
	Applied    []struct {
		Kind string `json:"kind"`
	} `json:"applied"`
	Agent  *contracts.AgentInstructions `json:"agent"`
	Answer lifecycle.Answer             `json:"answer"`
}

func (h *harness) ledgerEvidence(operation ids.OperationID) ledgerEvidence {
	response := plainRequest(h.t, http.MethodGet, fmt.Sprintf("%s/v1/ledger/runtime/%s", controlRoot, operation), nil)
	defer func() { _ = response.Body.Close() }()
	var body ledgerEvidence
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&body) != nil {
		h.t.Fatalf("runtime ledger unavailable: status %d", response.StatusCode)
	}
	return body
}

func (h *harness) assertEffectKind(operation ids.OperationID, kind string, count int) {
	h.wait("simulator "+kind+" effect", func() bool {
		body := h.ledgerEvidence(operation)
		found := 0
		for _, effect := range body.Applied {
			if effect.Kind == kind {
				found++
			}
		}
		if found > count {
			h.t.Fatalf("operation applied %d %s effects, want at most %d", found, kind, count)
		}
		return found == count
	})
}

type adapterConnectionCounts struct {
	runtime  int
	artifact int
}

func (h *harness) adapterConnections(replica string) adapterConnectionCounts {
	logs, err := h.composeOutput("logs", "--no-color", "sim-adapter-operations")
	if err != nil {
		return adapterConnectionCounts{}
	}
	var counts adapterConnectionCounts
	for line := range strings.Lines(logs) {
		if !strings.Contains(line, `msg="adapter connected"`) || !strings.Contains(line, "endpoint=wss://"+replica+":9443") {
			continue
		}
		switch {
		case strings.Contains(line, "role=runtime"):
			counts.runtime++
		case strings.Contains(line, "role=artifact_store"):
			counts.artifact++
		}
	}
	return counts
}

func (h *harness) waitAdapterReconnect(replica string, before adapterConnectionCounts) {
	h.wait("adapter reconnect to "+replica, func() bool {
		after := h.adapterConnections(replica)
		return after.runtime > before.runtime && after.artifact > before.artifact
	})
}

func (h *harness) waitStaleSettlement(replica string, operation ids.OperationID) {
	h.wait("stale settlement fencing", func() bool {
		logs, err := h.composeOutput("logs", "--no-color", replica)
		return err == nil && strings.Contains(logs, "stale dispatch settlement fenced") && strings.Contains(logs, operation.String())
	})
}

type artifactEvidence struct {
	Present bool   `json:"present"`
	Digest  string `json:"digest"`
	Size    uint64 `json:"size"`
}

func (h *harness) artifactEvidence(artifact ids.ArtifactID) artifactEvidence {
	response := plainRequest(h.t, http.MethodGet, controlRoot+"/v1/artifacts/"+artifact.String(), nil)
	defer func() { _ = response.Body.Close() }()
	var evidence artifactEvidence
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&evidence) != nil || !evidence.Present {
		h.t.Fatalf("artifact evidence unavailable: status %d", response.StatusCode)
	}
	return evidence
}

func (h *harness) artifactMetadata(artifact ids.ArtifactID) string {
	return h.sql(fmt.Sprintf(`select digest, size_bytes, writer_epoch, media_type, kind from artifact where artifact_id='%s'::uuid`, artifact))
}

func (h *harness) policyGeneration() string {
	return h.sql(fmt.Sprintf(`select generation from policy where tenant_id='%s'::uuid`, tenantID))
}

func (h *harness) submit() httpapi.SubmissionBody {
	return apiRequest[httpapi.SubmissionBody](h, "replica-a", http.MethodPost, "/tasks", map[string]string{
		"Idempotency-Key": "ops-submit-" + strconv.FormatInt(time.Now().UnixNano(), 10),
	}, httpapi.SubmitTaskRequest{
		Objective:          "Complete the operations fixture",
		AcceptanceCriteria: []string{"The task reaches ready_for_review"},
		Provider:           mustProviderID(h.t, providerID), EnvironmentProvider: mustProviderID(h.t, environmentProviderID),
		Demand: contracts.DemandPerson, Deadline: time.Now().UTC().Add(time.Hour),
		Unit: "tokens", Ceiling: 1000, Amount: 100,
	}, http.StatusCreated).body
}

// submitTo delegates the operations fixture task to an agent, which supplies
// the providers.
func (h *harness) submitTo(agent ids.AgentID) httpapi.SubmissionBody {
	return apiRequest[httpapi.SubmissionBody](h, "replica-a", http.MethodPost, "/tasks", map[string]string{
		"Idempotency-Key": "ops-delegate-" + strconv.FormatInt(time.Now().UnixNano(), 10),
	}, httpapi.SubmitTaskRequest{
		Agent:              agent,
		Objective:          "Complete the operations fixture for the agent",
		AcceptanceCriteria: []string{"The runtime received the agent's instructions"},
		Demand:             contracts.DemandPerson, Deadline: time.Now().UTC().Add(time.Hour),
		Unit: "tokens", Ceiling: 1000, Amount: 100,
	}, http.StatusCreated).body
}

func (h *harness) waitAttention() lifecycle.AttentionRequest {
	var attention lifecycle.AttentionRequest
	h.wait("attention", func() bool {
		body := apiRequest[httpapi.AttentionListBody](h, "replica-b", http.MethodGet, "/attention", nil, nil, http.StatusOK).body
		if len(body.Attention) == 0 {
			return false
		}
		attention = body.Attention[0]
		return true
	})
	return attention
}

// answer reads the question the simulated runtime asked and answers it in
// words, as a person would, returning the answer it sent.
func (h *harness) answer(attention lifecycle.AttentionRequest) lifecycle.Answer {
	question := apiRequest[httpapi.QuestionBody](h, "replica-a", http.MethodGet, "/attention/"+attention.ID.String()+"/question", nil, nil, http.StatusOK).body
	if len(question.Question.Prompts) != 1 {
		h.t.Fatalf("question = %+v, want the simulator's one prompt", question.Question)
	}
	answer := lifecycle.Answer{question.Question.Prompts[0].ID: {"Yes, go ahead."}}
	digest, err := answer.Digest()
	if err != nil {
		h.t.Fatal(err)
	}
	apiRequest[httpapi.DecisionBody](h, "replica-a", http.MethodPost, "/attention/"+attention.ID.String()+"/decisions", map[string]string{
		"Idempotency-Key": "ops-answer-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		"If-Match":        strconv.Quote(strconv.FormatUint(attention.Version, 10)),
	}, httpapi.DecisionRequest{Kind: lifecycle.DecisionAnswer, AnswerDigest: digest, Answer: answer}, http.StatusCreated)
	return answer
}

// assertAnswerDelivered waits for the simulated runtime to report the answer's
// text in the steer it received.
func (h *harness) assertAnswerDelivered(operation ids.OperationID, want lifecycle.Answer) {
	h.wait("the answer's text delivered to the runtime", func() bool {
		got := h.ledgerEvidence(operation).Answer
		if got == nil {
			return false
		}
		if err := got.VerifyDigest(mustDigest(h.t, want)); err != nil {
			h.t.Fatalf("delivered answer %v does not match what was sent %v", got, want)
		}
		return true
	})
}

func mustDigest(t *testing.T, answer lifecycle.Answer) identity.Digest {
	t.Helper()
	digest, err := answer.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func (h *harness) decide(attention lifecycle.AttentionRequest) {
	apiRequest[httpapi.DecisionBody](h, "replica-a", http.MethodPost, "/attention/"+attention.ID.String()+"/decisions", map[string]string{
		"Idempotency-Key": "ops-decision-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		"If-Match":        strconv.Quote(strconv.FormatUint(attention.Version, 10)),
	}, httpapi.DecisionRequest{Kind: lifecycle.DecisionAnswer, AnswerDigest: "sha256:da5f2e58d7277762a4907c15c2cba4a079b259f959e947966b9df6c68b23f267"}, http.StatusCreated)
}

type taskResponse struct {
	body   httpapi.TaskBody
	header http.Header
}

func (h *harness) task(task ids.TaskID) taskResponse {
	return h.taskOn("replica-b", task)
}

func (h *harness) taskOn(replica string, task ids.TaskID) taskResponse {
	response := apiRequest[httpapi.TaskBody](h, replica, http.MethodGet, "/tasks/"+task.String(), nil, nil, http.StatusOK)
	return taskResponse{response.body, response.header}
}

func (h *harness) waitTask(task ids.TaskID, state lifecycle.TaskState) taskResponse {
	var result taskResponse
	h.wait("task "+string(state), func() bool {
		result = h.task(task)
		return result.body.Task.State == state
	})
	return result
}

func (h *harness) review(task ids.TaskID, current taskResponse) {
	revision := current.body.Revisions[0].Revision
	apiRequest[httpapi.ReviewBody](h, "replica-a", http.MethodPost, "/tasks/"+task.String()+"/reviews", map[string]string{
		"Idempotency-Key": "ops-review-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		"If-Match":        current.header.Get("ETag"),
	}, httpapi.ReviewRequest{Revision: revision.ID, Disposition: lifecycle.DispositionAccept}, http.StatusCreated)
}

func (h *harness) wait(description string, condition func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		if condition() {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", description)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (h *harness) sql(query string) string {
	h.t.Helper()
	output := h.compose("exec", "-T", "postgres", "psql", "-X", "-U", "dac_migrate", "-d", "dac", "-At", "-F", "|", "-c", query)
	lines := strings.Split(strings.TrimSpace(output), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func (h *harness) compose(args ...string) string {
	h.t.Helper()
	output, err := h.composeOutput(args...)
	if err != nil {
		h.t.Fatalf("docker compose %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return output
}

func (h *harness) composeOutput(args ...string) (string, error) {
	h.t.Helper()
	output, err := h.composeBytesResultErr(nil, args...)
	return string(output), err
}

func (h *harness) composeBytes(input []byte, args ...string) []byte {
	h.t.Helper()
	output, err := h.composeBytesResultErr(input, args...)
	if err != nil {
		h.t.Fatalf("docker compose %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return output
}

func (h *harness) composeBytesResultErr(input []byte, args ...string) ([]byte, error) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		h.t.Fatal(err)
	}
	base := []string{"compose", "-p", h.project, "--env-file", filepath.Join(root, ".work/stack/compose.env"),
		"-f", filepath.Join(root, "deploy/compose/compose.yaml"),
		"-f", filepath.Join(root, "deploy/compose/compose.dev.yaml"),
		"-f", filepath.Join(root, "deploy/compose/compose.operations.yaml"),
		"--profile", "dev", "--profile", "operations"}
	command := exec.Command("docker", append(base, args...)...)
	command.Dir = root
	deploymentImage := currentImage
	if h.replicaA == oldImage && h.replicaB == oldImage {
		deploymentImage = oldImage
	}
	command.Env = append(os.Environ(),
		"DAC_PLANE_IMAGE="+deploymentImage,
		"DAC_REPLICA_A_IMAGE="+h.replicaA,
		"DAC_REPLICA_B_IMAGE="+h.replicaB,
		"DAC_NEXT_IMAGE="+nextImage,
		"DAC_OLD_IMAGE="+oldImage,
		"DAC_SIM_ADAPTER_IMAGE="+simulatorImage,
	)
	if h.scenario != "" {
		command.Env = append(command.Env, "DAC_SIM_SCENARIO="+h.scenario)
	}
	command.Stdin = bytes.NewReader(input)
	return command.CombinedOutput()
}

type apiResponse[T any] struct {
	body   T
	header http.Header
}

func apiRequest[T any](h *harness, replica, method, path string, headers map[string]string, body any, want int) apiResponse[T] {
	h.t.Helper()
	var input io.Reader
	if body != nil {
		input = bytes.NewReader(mustJSON(h.t, body))
	}
	target := "https://" + replica + ":8443/v1/tenants/" + tenantID + path
	request, err := http.NewRequest(method, target, input)
	if err != nil {
		h.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+h.token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := h.client.Do(request)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		h.t.Fatal(err)
	}
	if response.StatusCode != want {
		h.t.Fatalf("%s %s = %d, want %d: %s", method, path, response.StatusCode, want, data)
	}
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		h.t.Fatal(err)
	}
	return apiResponse[T]{value, response.Header.Clone()}
}

func (h *harness) clientCredentialsToken() string {
	secretPath := os.Getenv("DAC_STACK_SURFACE_CLIENT_SECRET_FILE")
	secret, err := os.ReadFile(secretPath)
	if err != nil {
		h.t.Fatal(err)
	}
	form := url.Values{"grant_type": {"client_credentials"}, "scope": {"dac-plane-surface"}}
	request, err := http.NewRequest(http.MethodPost, "https://issuer:8443/default/token", strings.NewReader(form.Encode()))
	if err != nil {
		h.t.Fatal(err)
	}
	request.SetBasicAuth("surface-owner", strings.TrimSpace(string(secret)))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := h.client.Do(request)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var body struct {
		AccessToken string `json:"access_token"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&body) != nil || body.AccessToken == "" {
		h.t.Fatalf("token endpoint = %d", response.StatusCode)
	}
	return body.AccessToken
}

func stackClient(t *testing.T) *http.Client {
	ca, err := os.ReadFile(os.Getenv("DAC_CA_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("development CA contains no certificate")
	}
	// The issuer is published on the port the compose files publish it on.
	issuerPort := os.Getenv("DAC_ISSUER_PORT")
	if issuerPort == "" {
		issuerPort = "18080"
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		mapped := map[string]string{
			"issuer:8443":    "127.0.0.1:" + issuerPort,
			"replica-a:8443": "127.0.0.1:18443",
			"replica-b:8443": "127.0.0.1:28443",
		}[address]
		if mapped == "" {
			return nil, fmt.Errorf("operations test refuses unexpected address %q", address)
		}
		return dialer.DialContext(ctx, network, mapped)
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 10 * time.Second}
}

func plainRequest(t *testing.T, method, target string, body []byte) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func mustProviderID(t *testing.T, text string) ids.ProviderID {
	id, err := ids.Parse[ids.Provider](text)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
