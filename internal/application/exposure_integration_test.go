//go:build integration

package application_test

import (
	"errors"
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

func (f *fixture) declaredCommand(nonce string) application.SubmitTask {
	cmd := f.submitCommand(nonce)
	cmd.ExternalContent = true
	return cmd
}

// wantDeclaredBrief checks that the declaration adds one observed brief entry
// after the start rows, which keep the brief's unknown entry.
func wantDeclaredBrief(t *testing.T, rows []store.Exposure) {
	t.Helper()
	wantStartExposure(t, rows)
	if len(rows) != 7 || rows[6].Level != store.ExposureObserved || rows[6].Kind != store.ExposureBrief {
		t.Fatalf("declared exposure = %+v, want the start rows and an observed brief", rows)
	}
}

// TestDeclaredBriefAddsObservedExposure covers #243: the submitter's
// declaration is recorded beside what every attempt records, and is part of
// what an idempotency key binds.
func TestDeclaredBriefAddsObservedExposure(t *testing.T) {
	t.Parallel()
	f := newFixture(t, lifecycle.HarnessLive)
	s := f.submit(t, f.declaredCommand("declared"))
	wantDeclaredBrief(t, listExposure(t, f, s.Attempt.ID))
	if again := f.submit(t, f.declaredCommand("declared")); again.Attempt.ID != s.Attempt.ID || len(listExposure(t, f, s.Attempt.ID)) != 7 {
		t.Fatal("a retried declaration was recorded again")
	}
	if _, err := application.Submit(f.ctx, f.pool, f.submitCommand("declared")); !errors.Is(err, application.ErrPayloadMismatch) {
		t.Fatalf("the same key without the declaration = %v, want a reused key", err)
	}
}

// TestReworkKeepsTheBriefsDeclaration: a reworked attempt receives the same
// brief, so it keeps the declaration, here one that an earlier migration
// carried, and nothing else.
func TestReworkKeepsTheBriefsDeclaration(t *testing.T) {
	t.Parallel()
	g := newResultFixture(t)
	source := g.submit(t, g.declaredCommand("declared-source"))
	u, err := store.Begin(g.ctx, g.pool)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = u.Rollback(g.ctx) }()
	for _, attempt := range []ids.AttemptID{source.Attempt.ID, g.s.Attempt.ID} {
		if _, err := store.GetAttemptForUpdate(g.ctx, u, g.tenant, attempt); err != nil {
			t.Fatal(err)
		}
	}
	if err := application.CarryExposure(g.ctx, u, g.tenant, source.Attempt.ID, g.s.Attempt.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := u.Commit(g.ctx); err != nil {
		t.Fatal(err)
	}
	g.propose(t, true)
	cmd := g.reviewCommand(t, g.finalize(t), "declared-rework", lifecycle.DispositionRequestChanges)
	cmd.Rework = &application.ReworkTerms{Provider: g.provider, EnvironmentProvider: g.environmentProvider, Deadline: time.Now().Add(time.Hour), Unit: "tokens", Amount: 600}
	view, err := application.ReviewResult(g.ctx, g.pool, cmd)
	if err != nil {
		t.Fatal(err)
	}
	wantDeclaredBrief(t, listExposure(t, g.fixture, view.Rework.Attempt.ID))
}

// TestSchema25RefusesADeclaration: before the exposure schema a declaration
// cannot be recorded, so it is refused rather than lost. Other submissions are
// accepted.
func TestSchema25RefusesADeclaration(t *testing.T) {
	t.Parallel()
	f := newFixtureAtVersion(t, lifecycle.HarnessLive, 25)
	if _, err := application.Submit(f.ctx, f.pool, f.declaredCommand("declared-25")); !errors.Is(err, application.ErrSchemaUnavailable) {
		t.Fatalf("declaration on schema 25 = %v, want unavailable", err)
	}
	// Nothing was recorded, so the key is still free.
	f.submit(t, f.submitCommand("declared-25"))
}
