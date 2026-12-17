package contracts

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit/wire"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	"github.com/dac-plane/dac-plane/internal/testsupport/schematest"
)

var (
	runtimeStartedContract = schematest.GoContract[RuntimeStarted](filepath.Join(schemaDir, "entry-runtime-started.schema.json"))
	turnStartedContract    = schematest.GoContract[TurnStarted](filepath.Join(schemaDir, "entry-turn-started.schema.json"))
	turnFinishedContract   = schematest.GoContract[TurnFinished](filepath.Join(schemaDir, "entry-turn-finished.schema.json"))
	observedContract       = schematest.GoContract[EnvironmentObserved](filepath.Join(schemaDir, "entry-environment-observed.schema.json"))
	outcomeContract        = schematest.GoContract[OperationOutcome](filepath.Join(schemaDir, "entry-operation-outcome.schema.json"))
	requestedContract      = schematest.GoContract[AttentionRequested](filepath.Join(schemaDir, "entry-attention-requested.schema.json"))
	consumedContract       = schematest.GoContract[DecisionConsumed](filepath.Join(schemaDir, "entry-decision-consumed.schema.json"))
	stoppedContract        = schematest.GoContract[RuntimeStopped](filepath.Join(schemaDir, "entry-runtime-stopped.schema.json"))
)

func TestClassifyEntryFollowsTheSpecification(t *testing.T) {
	for kind, want := range map[string]EntryClass{
		EntryRuntimeStarted:      EntryApply,
		EntryTurnFinished:        EntryApply,
		EntryEnvironmentObserved: EntryApply,
		EntryOperationOutcome:    EntryApply,
		EntryAttentionRequested:  EntryApply,
		EntryToolEffect:          EntryApply,
		EntryDecisionConsumed:    EntryApply,
		EntryRuntimeStopped:      EntryApply,
		"progress":               EntryProgress,
		"message.delta":          EntryProgress,
		"tool.finished":          EntryProgress,
		"custom.metric":          EntryProgress,
		"attempt.completed":      EntryRefuse,
		"task.succeeded":         EntryRefuse,
		"action.approved":        EntryRefuse,
		"environment.destroyed":  EntryRefuse,
		"tool.approved":          EntryRefuse,
		"scope.grant":            EntryRefuse,
		"permission.changed":     EntryRefuse,
		"attention.granted":      EntryRefuse,
		"decision.recorded":      EntryRefuse,
		"decision.delivered":     EntryRefuse,
	} {
		if got := ClassifyEntry(kind); got != want {
			t.Errorf("ClassifyEntry(%q) = %s, want %s", kind, got, want)
		}
	}
}

func TestContractConformanceActionProposal(t *testing.T) {
	digest := string(identity.DigestOf([]byte("provider input")))
	command := wire.ActionProposal{Action: "process.exec", Command: "printf '<ok>'", CWD: "/workspace", EvidenceDigest: digest}
	write := wire.ActionProposal{Action: "fs.write", Path: "/workspace/result.txt", EvidenceDigest: digest}
	governedInput := `{"resource":"screen","value":"safe"}`
	governed := wire.ActionProposal{Action: "resource.mutate", Input: governedInput, EvidenceDigest: string(identity.DigestOf([]byte(governedInput)))}
	if governed.Digest() != governed.EvidenceDigest {
		t.Fatalf("input proposal digest = %s, want the digest of its input", governed.Digest())
	}
	proposal := schematest.GoContract[wire.ActionProposal](filepath.Join(schemaDir, "action-proposal.schema.json"))
	effect := schematest.GoContract[ActionEffect](filepath.Join(schemaDir, "entry-tool-effect.schema.json"))
	for _, value := range []wire.ActionProposal{command, write, governed} {
		for _, f := range []fixture{
			{proposal, schematest.Marshal(t, value)},
			{effect, schematest.Marshal(t, ActionEffect{NativeRef: "effect-1", Proposal: value})},
		} {
			if err := schematest.Accepts(t, schematest.Compile(t, f.contract.Schema), f.data); err != nil {
				t.Fatal(err)
			}
			if err := f.contract.GoAccept(f.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, invalid := range []wire.ActionProposal{
		{Action: "process.exec", Command: command.Command, CWD: command.CWD, Path: write.Path, EvidenceDigest: digest},
		{Action: "process.exec", Command: command.Command, EvidenceDigest: digest},
		{Action: "fs.write", Path: "\x00", EvidenceDigest: digest},
		{Action: "fs.write", Path: write.Path, EvidenceDigest: "sha256:short"},
		{Action: "process.exec", Command: command.Command, CWD: command.CWD, Input: governedInput, EvidenceDigest: digest},
		{Action: "fs.write", Path: write.Path, Input: governedInput, EvidenceDigest: digest},
		{Action: "resource.mutate", EvidenceDigest: digest},
		{Action: "resource.mutate", Input: governedInput, Path: write.Path, EvidenceDigest: governed.EvidenceDigest},
		{Action: "Resource.Mutate", Input: governedInput, EvidenceDigest: governed.EvidenceDigest},
	} {
		data := schematest.Marshal(t, invalid)
		if err := proposal.GoAccept(data); err == nil {
			t.Errorf("Go accepted %s", data)
		}
		if err := schematest.Accepts(t, schematest.Compile(t, proposal.Schema), data); err == nil {
			t.Errorf("schema accepted %s", data)
		}
	}
	// The schema cannot recompute a digest or parse JSON text, so only Go
	// refuses an input that does not match its digest or is not JSON.
	for _, invalid := range []wire.ActionProposal{
		{Action: "resource.mutate", Input: governedInput, EvidenceDigest: digest},
		{Action: "resource.mutate", Input: "not json", EvidenceDigest: string(identity.DigestOf([]byte("not json")))},
	} {
		if err := proposal.GoAccept(schematest.Marshal(t, invalid)); err == nil {
			t.Errorf("Go accepted %+v", invalid)
		}
	}
}

func entryFor(t *testing.T, kind string, payload any) Entry {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	return Entry{Sequence: 1, UpdatedSequence: 1, Kind: kind, Payload: data, PayloadHash: identity.DigestOf(data)}
}

func TestDecodeEntryRejectsSmuggledFieldsAndBadPayloads(t *testing.T) {
	if _, err := DecodeEntry[RuntimeStarted](entryFor(t, EntryRuntimeStarted, RuntimeStarted{NativeRef: "s-1"})); err != nil {
		t.Fatalf("valid runtime.started: %v", err)
	}
	if stopped, err := DecodeEntry[RuntimeStopped](entryFor(t, EntryRuntimeStopped, RuntimeStopped{HadActiveRun: false})); err != nil || stopped.HadActiveRun {
		t.Fatalf("valid runtime.stopped false = %+v, %v", stopped, err)
	}
	smuggled := entryFor(t, EntryRuntimeStarted, map[string]any{"native_ref": "s-1", "attempt_id": "another"})
	omitted := Entry{Sequence: 1, UpdatedSequence: 1, Kind: EntryRuntimeStarted, PayloadHash: identity.DigestOf([]byte("x")), PayloadOmitted: true}
	huge := entryFor(t, EntryRuntimeStarted, RuntimeStarted{NativeRef: strings.Repeat("s", 10)})
	huge.Payload = []byte(`{"native_ref":"` + strings.Repeat("s", MaxInlinePayload) + `"}`)
	for name, entry := range map[string]Entry{"identity smuggled": smuggled, "payload omitted": omitted, "over the inline limit": huge} {
		if _, err := DecodeEntry[RuntimeStarted](entry); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: DecodeEntry() = %v, want ErrInvalid", name, err)
		}
	}
}

func entryFixtures(t *testing.T) map[string]fixture {
	t.Helper()
	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	failed := TurnFinished{
		SessionRef: "s-1", TurnRef: "t-1", Outcome: lifecycle.TurnFailed, EndedAt: now,
		Failure: &lifecycle.TurnFailure{Code: lifecycle.TurnFailureToolFailed, Summary: "tool exited 1", DetailsDigest: identity.DigestOf([]byte("trace"))},
	}
	return map[string]fixture{
		"runtime started": {runtimeStartedContract, schematest.Marshal(t, RuntimeStarted{NativeRef: "s-1"})},
		"turn started":    {turnStartedContract, schematest.Marshal(t, TurnStarted{NativeRef: "t-1", SessionRef: "s-1"})},
		"turn completed":  {turnFinishedContract, schematest.Marshal(t, TurnFinished{SessionRef: "s-1", TurnRef: "t-1", Outcome: lifecycle.TurnCompleted, EndedAt: now})},
		"turn failed":     {turnFinishedContract, schematest.Marshal(t, failed)},
		"observed":        {observedContract, schematest.Marshal(t, EnvironmentObserved{ResourceRef: "box-1", State: lifecycle.RunRunning, Sequence: 2, ObservedAt: now})},
		"outcome":         {outcomeContract, schematest.Marshal(t, OperationOutcome{State: lifecycle.OperationSucceeded})},
		"requested question": {requestedContract, schematest.Marshal(t, AttentionRequested{
			NativeRef: "widget-1", Kind: lifecycle.AttentionQuestion, ExpiresAt: now.Add(time.Hour),
		})},
		"requested question with text": {requestedContract, schematest.Marshal(t, AttentionRequested{
			NativeRef: "widget-3", Kind: lifecycle.AttentionQuestion, ExpiresAt: now.Add(time.Hour),
			Question: &lifecycle.Question{Prompts: []lifecycle.Prompt{
				{ID: "scope", Header: "Scope", Text: "Which tests should run?", Options: []lifecycle.PromptOption{{Label: "unit"}, {Label: "all", Description: "Unit and integration"}}, Other: true},
			}},
		})},
		"requested approval": {requestedContract, schematest.Marshal(t, AttentionRequested{
			NativeRef: "widget-2", Kind: lifecycle.AttentionActionApproval, Action: "fs.write",
			ActionDigest: identity.DigestOf([]byte(`{"path":"main.go"}`)), ExpiresAt: now.Add(time.Hour),
		})},
		"consumed": {consumedContract, schematest.Marshal(t, DecisionConsumed{NativeRef: "widget-1"})},
		"stopped":  {stoppedContract, schematest.Marshal(t, RuntimeStopped{HadActiveRun: true})},
	}
}

func TestContractConformanceEntryPayloads(t *testing.T) {
	fixtures := entryFixtures(t)
	for name, f := range fixtures {
		if err := f.contract.GoAccept(f.data); err != nil {
			t.Errorf("%s: Go rejected its own fixture: %v", name, err)
		}
		if err := schematest.Accepts(t, schematest.Compile(t, f.contract.Schema), f.data); err != nil {
			t.Errorf("%s: schema rejected Go fixture %s: %v", name, f.data, err)
		}
	}
	for _, tc := range []struct {
		name, base string
		change     func(map[string]any)
	}{
		{"runtime started smuggling an attempt", "runtime started", func(d map[string]any) { d["attempt_id"] = "x" }},
		{"runtime started empty ref", "runtime started", func(d map[string]any) { d["native_ref"] = "" }},
		{"turn started without session", "turn started", func(d map[string]any) { delete(d, "session_ref") }},
		{"failed turn without failure", "turn failed", func(d map[string]any) { delete(d, "failure") }},
		{"completed turn with failure", "turn failed", func(d map[string]any) { d["outcome"] = "completed" }},
		{"turn unknown outcome", "turn completed", func(d map[string]any) { d["outcome"] = "idle" }},
		{"observed unknown state", "observed", func(d map[string]any) { d["state"] = "paused" }},
		{"observed zero sequence", "observed", func(d map[string]any) { d["sequence"] = 0 }},
		{"outcome uncertain", "outcome", func(d map[string]any) { d["state"] = "uncertain" }},
		{"requested empty native ref", "requested question", func(d map[string]any) { d["native_ref"] = "" }},
		{"requested unknown kind", "requested question", func(d map[string]any) { d["kind"] = "suggestion" }},
		{"requested approval without action", "requested approval", func(d map[string]any) { d["action"] = "" }},
		{"requested approval without digest", "requested approval", func(d map[string]any) { d["action_digest"] = "" }},
		{"requested question carries an action", "requested question", func(d map[string]any) { d["action"] = "fs.write" }},
		{"requested bad action class", "requested approval", func(d map[string]any) { d["action"] = "FS.Write" }},
		{"requested bad digest", "requested approval", func(d map[string]any) { d["action_digest"] = "md5:zz" }},
		{"requested question carries scope", "requested question", func(d map[string]any) { d["scope"] = map[string]any{"class": "global"} }},
		{"question text on an approval", "requested approval", func(d map[string]any) {
			d["question"] = map[string]any{"prompts": []any{map[string]any{"id": "a", "text": "Why?"}}}
		}},
		{"question without prompts", "requested question with text", func(d map[string]any) { d["question"] = map[string]any{"prompts": []any{}} }},
		{"question prompt without text", "requested question with text", func(d map[string]any) {
			d["question"] = map[string]any{"prompts": []any{map[string]any{"id": "a"}}}
		}},
		{"question prompt marked secret", "requested question with text", func(d map[string]any) {
			d["question"] = map[string]any{"prompts": []any{map[string]any{"id": "a", "text": "Token?", "secret": true}}}
		}},
		{"question accepts other without options", "requested question with text", func(d map[string]any) {
			d["question"] = map[string]any{"prompts": []any{map[string]any{"id": "a", "text": "Why?", "other": true}}}
		}},
		{"consumed empty native ref", "consumed", func(d map[string]any) { d["native_ref"] = "" }},
		{"consumed smuggles an attention", "consumed", func(d map[string]any) { d["attention_id"] = "x" }},
		{"stopped without active-run flag", "stopped", func(d map[string]any) { delete(d, "had_active_run") }},
		{"stopped smuggles a stop proof", "stopped", func(d map[string]any) { d["confirmed"] = true }},
	} {
		base := fixtures[tc.base]
		data := schematest.Mutate(t, base.data, tc.change)
		if err := schematest.Accepts(t, schematest.Compile(t, base.contract.Schema), data); err == nil {
			t.Errorf("%s: schema accepted %s", tc.name, data)
		}
		if err := base.contract.GoAccept(data); err == nil {
			t.Errorf("%s: Go accepted %s", tc.name, data)
		}
	}
}
