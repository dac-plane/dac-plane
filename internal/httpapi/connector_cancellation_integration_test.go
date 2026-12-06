//go:build integration

package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/application"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/httpapi"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/simulator"
	"github.com/dac-plane/dac-plane/internal/worker"
)

func TestConnectorRevocationDuringDispatch(t *testing.T) {
	for _, tc := range []struct {
		boundary simulator.Boundary
		effects  int
	}{
		{simulator.BeforeEffect, 0},
		{simulator.AfterEffect, 1},
	} {
		t.Run(string(tc.boundary), func(t *testing.T) {
			s := newSurface(t)
			submission := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{
				method: http.MethodPost, path: "/tasks", as: "owner", key: "connector-task", body: s.submitBody(),
			}), http.StatusCreated)
			connection, wire, connector := prepareConnectorReview(t, s, submission)
			grant, err := lifecycle.NewConnectionGrant(mustID[ids.ConnGrant](t), connection, s.owner, lifecycle.ConnectionGrantTerms{
				Task: submission.Task.ID, Tools: []string{"create_comment"},
				Permission: identity.PermissionAlways, CallLimit: 3,
				ExpiresAt: time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond),
			}, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			s.seed(t, func(u *store.UnitOfWork) error { return store.InsertConnectionGrant(s.ctx, u, grant) })

			ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
			defer cancel()
			input := json.RawMessage(`{"number":7,"body":"first comment"}`)
			queued, err := application.CallConnector(ctx, s.pool, s.tenant, submission.Attempt.ID, connection.ID, "create_comment", input)
			if err != nil {
				t.Fatal(err)
			}
			pause := connector.Control().Pause(queued.Operation, tc.boundary)
			defer pause.Release()
			w, err := worker.New(s.pool, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, worker.DefaultConfig(), "connector-revocation", worker.WithPorts(wire.Registry))
			if err != nil {
				t.Fatal(err)
			}
			dispatch := make(chan error, 1)
			go func() { dispatch <- w.Tick(ctx) }()
			select {
			case <-pause.Reached():
			case err := <-dispatch:
				t.Fatalf("dispatch ended before the simulator paused: %v", err)
			case <-ctx.Done():
				t.Fatal("connector call did not reach the simulator")
			}

			s.do(t, call{
				method: http.MethodPost, path: "/connection-grants/" + grant.ID.String() + "/revoke",
				as: "owner", key: "revoke", ifMatch: strconv.Quote(strconv.FormatUint(grant.Version, 10)), body: struct{}{},
			}).want(t, http.StatusOK)
			anotherComment := json.RawMessage(`{"number":7,"body":"second comment"}`)
			if _, err := application.CallConnector(ctx, s.pool, s.tenant, submission.Attempt.ID, connection.ID, "create_comment", anotherComment); !errors.Is(err, application.ErrConnectorDenied) {
				t.Fatalf("new call after revocation = %v", err)
			}
			select {
			case err := <-dispatch:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("in-flight dispatch did not stop after revocation")
			}

			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			ledger := connector.Ledger()
			for ledger.Cancels(queued.Operation) == 0 {
				select {
				case <-ticker.C:
				case <-ctx.Done():
					t.Fatal("dispatch did not send a cancel frame")
				}
			}

			// The cancel frame and original reply can race. If the worker missed
			// that reply, it must recover the recorded result through read_call.
			var recorded store.ConnectorCall
			for {
				if err := w.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
				recorded, err = store.GetConnectorCall(ctx, s.pool, s.tenant, queued.Operation)
				if err != nil {
					t.Fatal(err)
				}
				if recorded.Result != nil {
					break
				}
				select {
				case <-ticker.C:
				case <-ctx.Done():
					t.Fatal("worker did not record the connector's outcome")
				}
			}
			want := `{"cancelled":true,"external_request_sent":false}`
			if tc.boundary == simulator.AfterEffect {
				want = `{"ok":true}`
			}
			if string(recorded.Result.Output) != want || recorded.Result.IsError != (tc.effects == 0) {
				t.Fatalf("recorded outcome = %s (is_error %t), want %s", recorded.Result.Output, recorded.Result.IsError, want)
			}
			if effects := ledger.Effects(queued.Operation); effects != tc.effects {
				t.Fatalf("operation applied %d effects, want %d", effects, tc.effects)
			}
			var calls, reads int
			for _, request := range ledger.Sent() {
				if request.Operation != queued.Operation {
					continue
				}
				switch request.Method {
				case contracts.MethodCallTool:
					calls++
				case contracts.MethodReadCall:
					reads++
				}
			}
			if calls != 1 {
				t.Fatalf("call_tool sent %d times, want 1", calls)
			}
			if tc.boundary == simulator.AfterEffect && reads == 0 {
				t.Fatal("worker did not recover the lost reply with read_call")
			}
		})
	}
}
