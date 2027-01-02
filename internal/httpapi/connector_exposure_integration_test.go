//go:build integration

package httpapi_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/application"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/httpapi"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	"github.com/dac-plane/dac-plane/internal/platform/migrations"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/simulator"
	"github.com/dac-plane/dac-plane/internal/testsupport/wiretest"
	"github.com/dac-plane/dac-plane/internal/worker"
)

// exposureCall is an attempt with an always-allowed connection grant for
// create_comment, ready for connector calls.
type exposureCall struct {
	submission httpapi.SubmissionBody
	connection lifecycle.Connection
	wire       *wiretest.Wire
	connector  *simulator.Connector
}

func prepareExposureCall(t *testing.T, s *surface, key string) exposureCall {
	t.Helper()
	return prepareExposureCallFor(t, s, key, s.submitBody())
}

func prepareExposureCallFor(t *testing.T, s *surface, key string, body httpapi.SubmitTaskRequest) exposureCall {
	t.Helper()
	submission := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{
		method: http.MethodPost, path: "/tasks", as: "owner", key: key, body: body,
	}), http.StatusCreated)
	connection, wire, connector := prepareConnectorReview(t, s, submission)
	grant, err := lifecycle.NewConnectionGrant(mustID[ids.ConnGrant](t), connection, s.owner, lifecycle.ConnectionGrantTerms{
		Task: submission.Task.ID, Tools: []string{"create_comment"}, Permission: identity.PermissionAlways, CallLimit: 5,
		ExpiresAt: time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond),
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	s.seed(t, func(u *store.UnitOfWork) error { return store.InsertConnectionGrant(s.ctx, u, grant) })
	return exposureCall{submission: submission, connection: connection, wire: wire, connector: connector}
}

func (e exposureCall) call(t *testing.T, s *surface, body string) store.ConnectorCall {
	t.Helper()
	call, err := application.CallConnector(s.ctx, s.pool, s.tenant, e.submission.Attempt.ID, e.connection.ID, "create_comment", json.RawMessage(`{"number":7,"body":"`+body+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	return call
}

func (e exposureCall) worker(t *testing.T, s *surface, cfg worker.Config) *worker.Worker {
	t.Helper()
	w, err := worker.New(s.pool, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, cfg, "connector-exposure", worker.WithPorts(e.wire.Registry))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (s *surface) exposure(t *testing.T, attempt ids.AttemptID) []store.Exposure {
	t.Helper()
	rows, err := store.ListExposure(s.ctx, s.pool, s.tenant, attempt)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// useExposure returns the exposure sequence numbers the attempt's recorded
// uses read, by outcome, in decision order; zero is a use recorded without one.
func (s *surface) useExposure(t *testing.T, attempt ids.AttemptID, outcome identity.UseOutcome) []int64 {
	t.Helper()
	rows, err := s.pool.Query(s.ctx, `select coalesce(exposure_seq, 0) from authority_use where tenant_id=$1 and attempt_id=$2 and outcome=$3 order by decided_at`, s.tenant.String(), attempt.String(), string(outcome))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			t.Fatal(err)
		}
		out = append(out, seq)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantStart(t *testing.T, rows []store.Exposure, from int) {
	t.Helper()
	kinds := []store.ExposureChannelName{"", store.ChannelSandboxReads, store.ChannelHostedModelTools, store.ChannelLocalExecution, store.ChannelHostEgress, store.ChannelEnvironmentNetwork}
	if len(rows) < from+len(kinds) {
		t.Fatalf("exposure = %+v, want the start rows from %d", rows, from)
	}
	for i, channel := range kinds {
		r, kind := rows[from+i], store.ExposureChannel
		if channel == "" {
			kind = store.ExposureBrief
		}
		if r.Seq != uint64(from+i+1) || r.Level != store.ExposureUnknown || r.Kind != kind || r.Channel != channel {
			t.Fatalf("exposure row %d = %+v, want unknown %s %s", from+i, r, kind, channel)
		}
	}
}

func wantObserved(t *testing.T, r store.Exposure, seq uint64, c store.ConnectorCall, result *contracts.ConnectorResult) {
	t.Helper()
	if result == nil || r.Seq != seq || r.Level != store.ExposureObserved || r.Kind != store.ExposureConnectorResult || r.Operation != c.Operation ||
		r.Connection != c.Connection || r.Tool != c.Tool || r.ResultDigest != result.OutputDigest {
		t.Fatalf("exposure row = %+v, want observed result %s at seq %d", r, c.Operation, seq)
	}
}

// TestConnectorResultsAreRecordedAsObservedExposure covers #240 end to end:
// an attempt starts with its unknown exposure, each connector result adds one
// observed row holding its digest before the result is returned, every
// decision records the sequence number it read without changing, public
// events carry levels, kinds and counts only, and recovery context carries
// the exposure behind it.
func TestConnectorResultsAreRecordedAsObservedExposure(t *testing.T) {
	s := newSurface(t)
	e := prepareExposureCall(t, s, "exposure-task")
	attempt := e.submission.Attempt.ID
	rows := s.exposure(t, attempt)
	wantStart(t, rows, 0)
	if len(rows) != 6 {
		t.Fatalf("new attempt exposure = %+v", rows)
	}

	first := e.call(t, s, "first comment")
	if got := s.useExposure(t, attempt, identity.UseAllowed); !slices.Equal(got, []int64{6}) {
		t.Fatalf("allowed use read exposure %v, want [6]", got)
	}
	var callExposure int64
	if err := s.pool.QueryRow(s.ctx, `select exposure_seq from connector_call where tenant_id=$1 and operation_id=$2`, s.tenant.String(), first.Operation.String()).Scan(&callExposure); err != nil || callExposure != 6 {
		t.Fatalf("connector_call.exposure_seq = %d, %v; want 6", callExposure, err)
	}
	if err := e.worker(t, s, worker.DefaultConfig()).Tick(s.ctx); err != nil {
		t.Fatal(err)
	}
	recorded, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, first.Operation)
	if err != nil || recorded.Result == nil || string(recorded.Result.Output) != `{"ok":true}` {
		t.Fatalf("recorded call = %+v, %v", recorded, err)
	}
	rows = s.exposure(t, attempt)
	if len(rows) != 7 {
		t.Fatalf("exposure after one result = %+v", rows)
	}
	wantObserved(t, rows[6], 7, first, recorded.Result)

	// Later decisions read the result's row; a denial records it too.
	second := e.call(t, s, "second comment")
	if _, err := application.CallConnector(s.ctx, s.pool, s.tenant, attempt, e.connection.ID, "get_issue", json.RawMessage(`{"number":7}`)); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("ungranted tool = %v, want denied", err)
	}
	if got := s.useExposure(t, attempt, identity.UseAllowed); !slices.Equal(got, []int64{6, 7}) {
		t.Fatalf("allowed uses read exposure %v, want [6 7]", got)
	}
	if got := s.useExposure(t, attempt, identity.UseDenied); !slices.Equal(got, []int64{7}) {
		t.Fatalf("denied use read exposure %v, want [7]", got)
	}
	if err := e.worker(t, s, worker.DefaultConfig()).Tick(s.ctx); err != nil {
		t.Fatal(err)
	}
	recordedSecond, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, second.Operation)
	if err != nil {
		t.Fatal(err)
	}
	rows = s.exposure(t, attempt)
	if len(rows) != 8 {
		t.Fatalf("exposure after two results = %+v", rows)
	}
	wantObserved(t, rows[7], 8, second, recordedSecond.Result)

	// The task's stream announces each row by its kind, level and count, and
	// nothing that names a source.
	taskEvents := "/tasks/" + e.submission.Task.ID.String() + "/events"
	var announced []map[string]any
	for cursor := ""; ; {
		path := taskEvents
		if cursor != "" {
			path += "?after=" + cursor
		}
		var page struct {
			Events     []json.RawMessage `json:"events"`
			NextCursor string            `json:"next_cursor"`
		}
		if err := json.Unmarshal(s.do(t, call{method: http.MethodGet, path: path, as: "owner"}).body, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Events) == 0 || page.NextCursor == cursor {
			break
		}
		for _, raw := range page.Events {
			var event map[string]any
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event["record_kind"] != string(lifecycle.RecordAttemptExposure) {
				continue
			}
			for _, secret := range []string{string(recorded.Result.OutputDigest), e.connection.ID.String(), first.Operation.String(), "create_comment", "sandbox_reads", "first comment"} {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("exposure event %s carries %q", raw, secret)
				}
			}
			announced = append(announced, event)
		}
		cursor = page.NextCursor
	}
	if len(announced) != len(rows) {
		t.Fatalf("announced %d exposure events for %d rows", len(announced), len(rows))
	}
	allowed := []string{"cursor", "task_id", "record_kind", "record_id", "record_version", "event", "from_state", "to_state", "occurred_at"}
	for i, event := range announced {
		for key := range event {
			if !slices.Contains(allowed, key) {
				t.Fatalf("exposure event carries %q: %v", key, event)
			}
		}
		r := rows[i]
		if event["record_id"] != attempt.String() || event["event"] != string(r.Kind) || event["from_state"] != string(r.Level) ||
			event["to_state"] != string(r.Level) || event["record_version"] != float64(r.Seq) {
			t.Fatalf("exposure event %d = %v, want %+v", i, event, r)
		}
	}

	// Another attempt that receives this one's recovery context carries each
	// row at its level.
	other := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{
		method: http.MethodPost, path: "/tasks", as: "owner", key: "exposure-recovery", body: s.submitBody(),
	}), http.StatusCreated)
	s.seed(t, func(u *store.UnitOfWork) error {
		if _, err := store.GetAttemptForUpdate(s.ctx, u, s.tenant, attempt); err != nil {
			return err
		}
		return application.CarryExposure(s.ctx, u, s.tenant, attempt, other.Attempt.ID, time.Now().UTC())
	})
	carried := s.exposure(t, other.Attempt.ID)
	wantStart(t, carried, 0)
	if len(carried) != 6+len(rows) {
		t.Fatalf("carried exposure = %+v", carried)
	}
	for i, r := range rows {
		c := carried[6+i]
		if c.Kind != store.ExposureRecoveryContext || c.Level != r.Level || c.SourceAttempt != attempt || c.SourceSeq != r.Seq {
			t.Fatalf("carried row %d = %+v, want the context of %+v", i, c, r)
		}
	}
}

// TestReconciledConnectorResultIsRecordedAsObservedExposure covers the
// reconcile path: a reply the worker never received leaves the call
// uncertain, and the result read back through read_call is recorded once.
func TestReconciledConnectorResultIsRecordedAsObservedExposure(t *testing.T) {
	s := newSurface(t)
	e := prepareExposureCall(t, s, "exposure-reconcile")
	attempt := e.submission.Attempt.ID
	queued := e.call(t, s, "reconciled comment")
	pause := e.connector.Control().Pause(queued.Operation, simulator.AfterEffect)
	defer pause.Release()
	cfg := worker.DefaultConfig()
	cfg.SendTimeout = 500 * time.Millisecond
	w := e.worker(t, s, cfg)
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	dispatch := make(chan error, 1)
	go func() { dispatch <- w.Tick(ctx) }()
	select {
	case <-pause.Reached():
	case <-ctx.Done():
		t.Fatal("connector call did not reach the simulator")
	}
	select {
	case err := <-dispatch:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("dispatch did not give up on the reply")
	}
	if call, err := store.GetConnectorCall(ctx, s.pool, s.tenant, queued.Operation); err != nil || call.Result != nil {
		t.Fatalf("call after a lost reply = %+v, %v; want no result", call, err)
	}
	if rows := s.exposure(t, attempt); len(rows) != 6 {
		t.Fatalf("exposure before any result = %+v", rows)
	}
	pause.Release()

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	var recorded store.ConnectorCall
	for recorded.Result == nil {
		if err := w.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		var err error
		if recorded, err = store.GetConnectorCall(ctx, s.pool, s.tenant, queued.Operation); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("reconcile did not record the result")
		}
	}
	reads := 0
	for _, request := range e.connector.Ledger().Sent() {
		if request.Operation == queued.Operation && request.Method == contracts.MethodReadCall {
			reads++
		}
	}
	if reads == 0 {
		t.Fatal("the result was not recovered through read_call")
	}
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	rows := s.exposure(t, attempt)
	if len(rows) != 7 {
		t.Fatalf("exposure after reconcile = %+v", rows)
	}
	wantObserved(t, rows[6], 7, queued, recorded.Result)
}

// TestExposureRecordingBeginsAtSchema26 covers ADR-0011 for #240: on schema
// 25 the gateway decides as before and records nothing. Once migrated, the
// first decision on an attempt that started before recording records the
// before_recording channel ahead of the attempt's unknown exposure.
func TestExposureRecordingBeginsAtSchema26(t *testing.T) {
	s := newSurface(t)
	db, err := sql.Open("pgx", s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	migrator, err := migrations.NewProvider(db, migrations.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.DownTo(s.ctx, 25); err != nil {
		t.Fatal(err)
	}
	e := prepareExposureCall(t, s, "exposure-schema-25")
	attempt := e.submission.Attempt.ID
	before := e.call(t, s, "before recording")
	if err := e.worker(t, s, worker.DefaultConfig()).Tick(s.ctx); err != nil {
		t.Fatal(err)
	}
	if recorded, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, before.Operation); err != nil || recorded.Result == nil {
		t.Fatalf("schema 25 call = %+v, %v; want its result", recorded, err)
	}
	var uses int
	if err := s.pool.QueryRow(s.ctx, `select count(*) from authority_use where tenant_id=$1 and operation_id=$2 and outcome='allowed'`, s.tenant.String(), before.Operation.String()).Scan(&uses); err != nil || uses != 1 {
		t.Fatalf("schema 25 recorded %d allowed uses, %v", uses, err)
	}
	var table *string
	if err := s.pool.QueryRow(s.ctx, `select to_regclass('attempt_exposure')::text`).Scan(&table); err != nil || table != nil {
		t.Fatalf("schema 25 has attempt_exposure: %v, %v", table, err)
	}

	if _, err := migrator.Up(s.ctx); err != nil {
		t.Fatal(err)
	}
	after := e.call(t, s, "after recording")
	rows := s.exposure(t, attempt)
	if len(rows) != 7 || rows[0].Seq != 1 || rows[0].Level != store.ExposureUnknown || rows[0].Kind != store.ExposureChannel || rows[0].Channel != store.ChannelBeforeRecording {
		t.Fatalf("exposure of an attempt that started before recording = %+v", rows)
	}
	wantStart(t, rows, 1)
	if got := s.useExposure(t, attempt, identity.UseAllowed); !slices.Equal(got, []int64{0, 7}) {
		t.Fatalf("allowed uses read exposure %v, want [0 7]", got)
	}
	if err := e.worker(t, s, worker.DefaultConfig()).Tick(s.ctx); err != nil {
		t.Fatal(err)
	}
	recorded, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, after.Operation)
	if err != nil {
		t.Fatal(err)
	}
	rows = s.exposure(t, attempt)
	if len(rows) != 8 {
		t.Fatalf("exposure after the first recorded result = %+v", rows)
	}
	wantObserved(t, rows[7], 8, after, recorded.Result)
}
