//go:build integration

package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/application"
	"github.com/dac-plane/dac-plane/internal/connectorgateway"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/httpapi"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/simulator"
	"github.com/dac-plane/dac-plane/internal/worker"
)

func TestConnectorGatewayResultDisclosure(t *testing.T) {
	for _, tc := range []struct {
		name, tool                                                   string
		revoke, replace, expire, remove, revokeAuthority, denyPolicy bool
	}{
		{name: "valid_last_call", tool: "get_issue"},
		{name: "revoked_write", tool: "create_comment", revoke: true},
		{name: "revoked_read", tool: "get_issue", revoke: true},
		{name: "revoked_with_replacement", tool: "get_issue", revoke: true, replace: true},
		{name: "expired", tool: "get_issue", expire: true},
		{name: "removed", tool: "get_issue", remove: true},
		{name: "authority_revoked", tool: "get_issue", revokeAuthority: true},
		{name: "policy_denied", tool: "get_issue", denyPolicy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSurface(t)
			sub := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{
				method: "POST", path: "/tasks", as: "owner", key: "task", body: s.submitBody(),
			}), http.StatusCreated)
			connection, wire, connector := prepareConnectorReview(t, s, sub)
			terms := lifecycle.ConnectionGrantTerms{
				Task: sub.Task.ID, Tools: []string{tc.tool}, Permission: identity.PermissionAlways,
				CallLimit: 1, ExpiresAt: time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond),
			}
			insertGrant := func() lifecycle.ConnectionGrant {
				grant, err := lifecycle.NewConnectionGrant(mustID[ids.ConnGrant](t), connection, s.owner, terms, time.Now().UTC())
				if err != nil {
					t.Fatal(err)
				}
				s.seed(t, func(u *store.UnitOfWork) error { return store.InsertConnectionGrant(s.ctx, u, grant) })
				return grant
			}
			grant := insertGrant()
			input := json.RawMessage(`{"number":7}`)
			if tc.tool == "create_comment" {
				input = json.RawMessage(`{"body":"fixture","number":7}`)
			}
			canonical, err := contracts.CanonicalJSON(input)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
			defer cancel()
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			w, err := worker.New(s.pool, logger, nil, worker.DefaultConfig(), "result-disclosure", worker.WithPorts(wire.Registry))
			if err != nil {
				t.Fatal(err)
			}
			tokens, err := connectorgateway.NewTokens(bytes.Repeat([]byte("r"), 32))
			if err != nil {
				t.Fatal(err)
			}
			var op ids.OperationID
			var recorded store.ConnectorCall
			wake := func() {
				queued, err := store.FindConnectorCall(ctx, s.pool, s.tenant, sub.Attempt.ID, connection.ID, tc.tool, identity.DigestOf(canonical))
				if err != nil {
					t.Fatal(err)
				}
				op = queued.Operation
				if tc.revoke {
					// External effect has happened, but the runtime hasn't
					// received it. Revoke while the provider response is lost.
					pause := connector.Control().Pause(op, simulator.AfterEffect)
					defer pause.Release()
					dispatched := make(chan error, 1)
					go func() { dispatched <- w.Tick(ctx) }()
					select {
					case <-pause.Reached():
					case err := <-dispatched:
						t.Fatalf("dispatch ended early: %v", err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
					s.do(t, call{
						method: "POST", path: "/connection-grants/" + grant.ID.String() + "/revoke", as: "owner", key: "revoke",
						ifMatch: strconv.Quote(strconv.FormatUint(grant.Version, 10)), body: struct{}{},
					}).want(t, http.StatusOK)
					select {
					case err := <-dispatched:
						if err != nil {
							t.Fatal(err)
						}
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
					ticker := time.NewTicker(20 * time.Millisecond)
					defer ticker.Stop()
					for {
						if err := w.Reconcile(ctx); err != nil {
							t.Fatal(err)
						}
						recorded, err = store.GetConnectorCall(ctx, s.pool, s.tenant, op)
						if err != nil {
							t.Fatal(err)
						}
						if recorded.Result != nil {
							break
						}
						select {
						case <-ticker.C:
						case <-ctx.Done():
							t.Fatal("no recovered result")
						}
					}
					if tc.replace {
						insertGrant()
					}
				} else {
					if err := w.Tick(ctx); err != nil {
						t.Fatal(err)
					}
					// Shorten the test fixture's expiry after the effect is
					// recorded rather than relying on a wall-clock sleep.
					if tc.expire {
						if _, err := s.pool.Exec(ctx, `update connection_grant set expires_at=$3 where tenant_id=$1 and grant_id=$2`, s.tenant.String(), grant.ID.String(), grant.CreatedAt.Truncate(time.Microsecond).Add(time.Microsecond)); err != nil {
							t.Fatal(err)
						}
					}
					if tc.revokeAuthority {
						s.do(t, call{
							method: "POST", path: "/authority-grants/" + queued.Execution.Grant.String() + "/revoke",
							as: "owner", key: "authority-revoke", body: httpapi.EmptyCommandRequest{},
						}).want(t, http.StatusNoContent)
					}
					if tc.denyPolicy {
						s.seed(t, func(u *store.UnitOfWork) error {
							policy, err := store.GetPolicy(ctx, u, s.tenant)
							if err != nil {
								return err
							}
							_, err = store.UpdatePolicyGeneration(ctx, u, store.PolicyUpdate{
								Tenant: s.tenant, ExpectedGeneration: policy.Generation, NextGeneration: policy.Generation + 1,
								Settings: map[identity.ActionClass]identity.Permission{lifecycle.ConnectorAction(tc.tool): identity.PermissionNever},
								Ceiling:  map[identity.ActionClass]identity.Permission{lifecycle.ConnectorAction(tc.tool): identity.PermissionNever},
								At:       time.Now().UTC(),
							})
							return err
						})
					}
					if tc.remove {
						s.seed(t, func(u *store.UnitOfWork) error {
							_, err := store.RemoveConnection(ctx, u, s.tenant, connection.ID, store.Transition{
								ExpectedVersion: connection.Version, At: time.Now().UTC(), Actor: lifecycle.Actor{Kind: lifecycle.ActorPrincipal, Principal: s.owner}, AuditID: mustID[ids.Audit](t),
							})
							return err
						})
					}
				}
			}
			gateway, err := connectorgateway.New(s.pool, wire.Registry, tokens, wake, logger)
			if err != nil {
				t.Fatal(err)
			}
			body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + connection.ID.String() + "__" + tc.tool + `","arguments":` + string(input) + `}}`
			req := httptest.NewRequest("POST", "http://fixture/", strings.NewReader(body)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Authorization", "Bearer "+tokens.Issue(s.tenant, sub.Attempt.ID))
			response := httptest.NewRecorder()
			gateway.ServeHTTP(response, req)
			var rpc struct {
				Result struct {
					IsError bool `json:"isError"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &rpc); err != nil {
				t.Fatal(err)
			}
			recorded, err = application.ConnectorCallResult(ctx, s.pool, s.tenant, op)
			if err != nil || recorded.Result == nil || recorded.Result.IsError {
				t.Fatalf("missing successful internal outcome: %+v %v", recorded.Result, err)
			}
			// The attempt's exposure counts the result even when it is withheld.
			rows := s.exposure(t, sub.Attempt.ID)
			wantObserved(t, rows[len(rows)-1], 7, recorded, recorded.Result)
			if response.Code != http.StatusOK || len(rpc.Result.Content) != 1 {
				t.Fatalf("unexpected response status %d", response.Code)
			}
			withheld := tc.revoke || tc.expire || tc.remove || tc.revokeAuthority || tc.denyPolicy
			if withheld {
				if !rpc.Result.IsError || rpc.Result.Content[0].Text != "Connector result access is no longer authorized; do not repeat the operation; contact the task owner" {
					t.Fatal("runtime did not receive the safe refusal")
				}
			} else if rpc.Result.IsError || rpc.Result.Content[0].Text != string(recorded.Result.Output) {
				t.Fatal("valid grant did not receive the original result after using its final call")
			}
			if _, err := application.ConnectorResultForAttempt(ctx, s.pool, s.tenant, mustID[ids.Attempt](t), op); !errors.Is(err, application.ErrConnectorResultWithheld) {
				t.Fatalf("cross-attempt read: %v", err)
			}
			var calls, reads int
			for _, r := range connector.Ledger().Sent() {
				if r.Operation != op {
					continue
				}
				switch r.Method {
				case contracts.MethodCallTool:
					calls++
				case contracts.MethodReadCall:
					reads++
				}
			}
			if calls != 1 || connector.Ledger().Effects(op) != 1 || (tc.revoke && reads == 0) {
				t.Fatalf("calls=%d reads=%d effects=%d", calls, reads, connector.Ledger().Effects(op))
			}
		})
	}
}
