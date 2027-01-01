package postgres_test

import (
	"errors"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
)

func newExposureID[K any](t *testing.T) ids.ID[K] {
	t.Helper()
	id, err := ids.New[K]()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestExposureValidateHoldsEachKindToItsShape mirrors the table's checks, so
// a malformed entry is refused before it reaches the database.
func TestExposureValidateHoldsEachKindToItsShape(t *testing.T) {
	base := store.Exposure{Tenant: newExposureID[ids.Tenant](t), Attempt: newExposureID[ids.Attempt](t), Seq: 1, RecordedAt: time.Now()}
	result := base
	result.Level, result.Kind = store.ExposureObserved, store.ExposureConnectorResult
	result.Connection, result.Tool, result.Operation = newExposureID[ids.Connection](t), "get_issue", newExposureID[ids.Operation](t)
	result.ResultDigest = identity.DigestOf([]byte("result"))
	brief := base
	brief.Level, brief.Kind = store.ExposureUnknown, store.ExposureBrief
	channel := base
	channel.Level, channel.Kind, channel.Channel = store.ExposureUnknown, store.ExposureChannel, store.ChannelBeforeRecording
	carried := base
	carried.Level, carried.Kind, carried.SourceAttempt, carried.SourceSeq = store.ExposureObserved, store.ExposureRecoveryContext, newExposureID[ids.Attempt](t), 3
	closed := channel
	closed.Level, closed.Channel, closed.Evidence = store.ExposureClosed, store.ChannelHostedModelTools, identity.EvidenceDeclared
	egress := channel
	egress.Channel, egress.Evidence = store.ChannelHostEgress, identity.EvidenceProbed
	for name, e := range map[string]store.Exposure{"connector result": result, "brief": brief, "channel": channel, "recovery context": carried, "closed channel": closed, "host egress with evidence": egress} {
		if err := e.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v", name, err)
		}
	}

	for name, mutate := range map[string]func(*store.Exposure){
		"result without digest":     func(e *store.Exposure) { *e = result; e.ResultDigest = "" },
		"result with bad digest":    func(e *store.Exposure) { *e = result; e.ResultDigest = "sha256:short" },
		"unknown result":            func(e *store.Exposure) { *e = result; e.Level = store.ExposureUnknown },
		"result without connection": func(e *store.Exposure) { *e = result; e.Connection = ids.ConnectionID{} },
		"result with bad tool":      func(e *store.Exposure) { *e = result; e.Tool = "Get Issue" },
		"result naming a source":    func(e *store.Exposure) { *e = result; e.SourceSeq = 1 },
		"brief naming a tool":       func(e *store.Exposure) { *e = brief; e.Tool = "get_issue" },
		"observed channel":          func(e *store.Exposure) { *e = channel; e.Level = store.ExposureObserved },
		"unnamed channel":           func(e *store.Exposure) { *e = channel; e.Channel = "" },
		"unlisted channel":          func(e *store.Exposure) { *e = channel; e.Channel = "clipboard" },
		"recovery from itself":      func(e *store.Exposure) { *e = carried; e.SourceAttempt = e.Attempt },
		"recovery without seq":      func(e *store.Exposure) { *e = carried; e.SourceSeq = 0 },
		"closed brief":              func(e *store.Exposure) { *e = brief; e.Level = store.ExposureClosed },
		"closed recovery":           func(e *store.Exposure) { *e = carried; e.Level = store.ExposureClosed },
		"closed sandbox reads":      func(e *store.Exposure) { *e = closed; e.Channel = store.ChannelSandboxReads },
		"closed host egress":        func(e *store.Exposure) { *e = closed; e.Channel = store.ChannelHostEgress },
		"closed before recording":   func(e *store.Exposure) { *e = closed; e.Channel = store.ChannelBeforeRecording },
		"closed without evidence":   func(e *store.Exposure) { *e = closed; e.Evidence = "" },
		"closed on other evidence":  func(e *store.Exposure) { *e = closed; e.Evidence = "assumed" },
		"brief with evidence":       func(e *store.Exposure) { *e = brief; e.Evidence = identity.EvidenceDeclared },
		"unknown with evidence":     func(e *store.Exposure) { *e = closed; e.Level = store.ExposureUnknown },
		"no level":                  func(e *store.Exposure) { *e = brief; e.Level = "" },
		"no kind":                   func(e *store.Exposure) { *e = brief; e.Kind = "" },
		"no sequence":               func(e *store.Exposure) { *e = brief; e.Seq = 0 },
		"no tenant":                 func(e *store.Exposure) { *e = brief; e.Tenant = ids.TenantID{} },
		"no time":                   func(e *store.Exposure) { *e = brief; e.RecordedAt = time.Time{} },
	} {
		var e store.Exposure
		mutate(&e)
		if err := e.Validate(); !errors.Is(err, lifecycle.ErrInvalid) && !errors.Is(err, identity.ErrInvalid) {
			t.Errorf("%s: Validate() = %v, want an invalid-entry error", name, err)
		}
	}
}
