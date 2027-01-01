//go:build integration

package application_test

import (
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/application"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
)

// wantStartExposure checks that rows begin with a new attempt's unknown
// exposure (ADR-0036): the brief and each channel dac-plane cannot see, in
// order, numbered from 1.
func wantStartExposure(t *testing.T, rows []store.Exposure) {
	t.Helper()
	want := []store.Exposure{{Kind: store.ExposureBrief}}
	for _, channel := range []store.ExposureChannelName{store.ChannelSandboxReads, store.ChannelHostedModelTools, store.ChannelLocalExecution, store.ChannelHostEgress, store.ChannelEnvironmentNetwork} {
		want = append(want, store.Exposure{Kind: store.ExposureChannel, Channel: channel})
	}
	if len(rows) < len(want) {
		t.Fatalf("exposure = %+v, want at least the %d start rows", rows, len(want))
	}
	for i, w := range want {
		r := rows[i]
		if r.Seq != uint64(i+1) || r.Level != store.ExposureUnknown || r.Kind != w.Kind || r.Channel != w.Channel {
			t.Fatalf("exposure row %d = %+v, want unknown %s %s at seq %d", i, r, w.Kind, w.Channel, i+1)
		}
	}
}

func listExposure(t *testing.T, f *fixture, attempt ids.AttemptID) []store.Exposure {
	t.Helper()
	rows, err := store.ListExposure(f.ctx, f.pool, f.tenant, attempt)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// wantCarriedExposure checks that target holds, after its own start rows, one
// recovery_context row per row of source, at that row's level and naming it.
// Rows the target's own start added follow them, and are returned.
func wantCarriedExposure(t *testing.T, f *fixture, source, target ids.AttemptID) []store.Exposure {
	t.Helper()
	sourceRows, targetRows := listExposure(t, f, source), listExposure(t, f, target)
	wantStartExposure(t, targetRows)
	carried := targetRows[6:]
	if len(sourceRows) == 0 || len(carried) < len(sourceRows) {
		t.Fatalf("target carries %d rows of the source's %d: %+v", len(carried), len(sourceRows), targetRows)
	}
	carried, added := carried[:len(sourceRows)], carried[len(sourceRows):]
	for i, r := range carried {
		s := sourceRows[i]
		if r.Kind != store.ExposureRecoveryContext || r.Level != s.Level || r.SourceAttempt != source || r.SourceSeq != s.Seq || r.Seq != uint64(7+i) {
			t.Fatalf("carried row %d = %+v, want recovery context of %+v", i, r, s)
		}
	}
	return added
}

// TestSubmittedAttemptRecordsItsUnknownExposure covers #240: a new attempt
// records its brief and every channel it cannot see, as unknown, in the
// transaction that creates it, and nothing else.
func TestSubmittedAttemptRecordsItsUnknownExposure(t *testing.T) {
	t.Parallel()
	f := newFixture(t, lifecycle.HarnessLive)
	s := f.submit(t, f.submitCommand("exposure-submit"))
	rows := listExposure(t, f, s.Attempt.ID)
	wantStartExposure(t, rows)
	if len(rows) != 6 {
		t.Fatalf("new attempt exposure = %+v, want only the start rows", rows)
	}
}

// TestReworkAttemptCarriesNoEarlierExposure covers #240: a reworked attempt
// starts from the brief alone, with a fresh environment and no earlier result
// or context, so it records its own unknown exposure and carries none of the
// attempt before it.
func TestReworkAttemptCarriesNoEarlierExposure(t *testing.T) {
	t.Parallel()
	g := newResultFixture(t)
	g.propose(t, true)
	revision := g.finalize(t)
	cmd := g.reviewCommand(t, revision, "exposure-rework", lifecycle.DispositionRequestChanges)
	cmd.Rework = &application.ReworkTerms{Provider: g.provider, EnvironmentProvider: g.environmentProvider, Deadline: time.Now().Add(time.Hour), Unit: "tokens", Amount: 600}
	view, err := application.ReviewResult(g.ctx, g.pool, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if view.Rework == nil || view.Rework.Attempt.ID == g.s.Attempt.ID {
		t.Fatalf("review scheduled no rework attempt: %+v", view.Rework)
	}
	rows := listExposure(t, g.fixture, view.Rework.Attempt.ID)
	wantStartExposure(t, rows)
	for _, r := range rows {
		if r.Kind == store.ExposureRecoveryContext || !r.SourceAttempt.IsZero() {
			t.Fatalf("rework attempt carried earlier exposure: %+v", rows)
		}
	}
	if len(rows) != 6 {
		t.Fatalf("rework attempt exposure = %+v, want only the start rows", rows)
	}
}
