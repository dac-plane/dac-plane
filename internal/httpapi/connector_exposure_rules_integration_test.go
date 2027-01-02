//go:build integration

package httpapi_test

import (
	"database/sql"
	"encoding/json"
	"errors"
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
	"github.com/dac-plane/dac-plane/internal/worker"
)

const (
	commentAction identity.ActionClass = "connector.create_comment"
	issueAction   identity.ActionClass = "connector.get_issue"
)

func (s *surface) setExposure(t *testing.T, rules identity.ExposureRules) {
	t.Helper()
	s.seed(t, func(u *store.UnitOfWork) error {
		p, err := store.GetPolicy(s.ctx, u, s.tenant)
		if err != nil {
			return err
		}
		_, err = store.UpdatePolicyGeneration(s.ctx, u, store.PolicyUpdate{Tenant: s.tenant, ExpectedGeneration: p.Generation, NextGeneration: p.Generation + 1,
			Settings: p.Settings, Ceiling: p.Ceiling, Denies: p.Denies, Exposure: rules, At: time.Now().UTC()})
		return err
	})
}

func ruleFor(action identity.ActionClass, rule identity.ExposureRule, reads ...identity.ActionClass) identity.ExposureRules {
	return identity.ExposureRules{Actions: map[identity.ActionClass]identity.ExposureRule{action: rule}, Reads: reads}
}

func (e exposureCall) try(s *surface, tool, input string, opts ...application.CallOption) (store.ConnectorCall, error) {
	return application.CallConnector(s.ctx, s.pool, s.tenant, e.submission.Attempt.ID, e.connection.ID, tool, json.RawMessage(input), opts...)
}

func (e exposureCall) tick(t *testing.T, s *surface) {
	t.Helper()
	if err := e.worker(t, s, worker.DefaultConfig()).Tick(s.ctx); err != nil {
		t.Fatal(err)
	}
}

func (e exposureCall) openApproval(t *testing.T, s *surface) lifecycle.AttentionRequest {
	t.Helper()
	open, err := store.ListOpenAttentionByAttempt(s.ctx, s.pool, s.tenant, e.submission.Attempt.ID)
	if err != nil || len(open) != 1 {
		t.Fatalf("open approvals = %+v, %v; want one", open, err)
	}
	return open[0]
}

func (e exposureCall) proposal(t *testing.T, s *surface) (httpapi.ConnectorProposalBody, string) {
	t.Helper()
	res := s.do(t, call{method: http.MethodGet, path: "/attention/" + e.openApproval(t, s).ID.String() + "/connector-call", as: "owner"})
	return decodeInto[httpapi.ConnectorProposalBody](t, res, http.StatusOK), string(res.body)
}

func (e exposureCall) approve(t *testing.T, s *surface, key string) {
	t.Helper()
	a := e.openApproval(t, s)
	s.do(t, call{method: http.MethodPost, path: "/attention/" + a.ID.String() + "/decisions", as: "owner", key: key, ifMatch: `"1"`,
		body: httpapi.DecisionRequest{Kind: lifecycle.DecisionApproveOnce}}).want(t, http.StatusCreated)
}

// lastUse returns the attempt's latest recorded use: its outcome, its reason
// and how the exposure rules came out.
func (e exposureCall) lastUse(t *testing.T, s *surface) (outcome, reason string, decision identity.ExposureDecision) {
	t.Helper()
	var raw []byte
	if err := s.pool.QueryRow(s.ctx, `select outcome, coalesce(reason, ''), exposure_decision from authority_use where tenant_id=$1 and attempt_id=$2 order by decided_at desc limit 1`,
		s.tenant.String(), e.submission.Attempt.ID.String()).Scan(&outcome, &reason, &raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &decision); err != nil {
		t.Fatalf("exposure decision %s: %v", raw, err)
	}
	return outcome, reason, decision
}

// TestExposureRulesDefaultToMonitor: a tenant with no rules sees no change,
// and its audit shows what each rule would have done.
func TestExposureRulesDefaultToMonitor(t *testing.T) {
	s := newSurface(t)
	e := prepareExposureCall(t, s, "rules-monitor")
	e.call(t, s, "first")
	if _, _, d := e.lastUse(t, s); d.OnObserved.Matched || d.OnObserved.IfAsk != identity.PermissionAlways || !d.OnUnknown.Matched || d.With != identity.PermissionAlways {
		t.Fatalf("first decision = %+v", d)
	}
	e.tick(t, s)
	e.call(t, s, "second")
	outcome, _, d := e.lastUse(t, s)
	if outcome != "allowed" || d.OnObserved.Mode != identity.ExposureMonitor || !d.OnObserved.Matched || d.OnObserved.IfAsk != identity.PermissionAsk ||
		d.OnObserved.IfDeny != identity.PermissionNever || d.Without != identity.PermissionAlways || d.With != identity.PermissionAlways {
		t.Fatalf("decision after a result = %s %+v", outcome, d)
	}
	// The query the operate guide gives counts the approvals a rule would add.
	var action string
	var calls, observed, unknown int
	if err := s.pool.QueryRow(s.ctx, `
		select action, count(*) as calls,
		       count(*) filter (where exposure_decision->'on_observed'->>'if_ask' = 'ask') as ask_on_observed,
		       count(*) filter (where exposure_decision->'on_unknown'->>'if_ask' = 'ask') as ask_on_unknown
		from authority_use
		where tenant_id = $1 and exposure_decision->>'without' = 'always'
		group by action order by action`, s.tenant.String()).Scan(&action, &calls, &observed, &unknown); err != nil ||
		action != string(commentAction) || calls != 2 || observed != 1 || unknown != 2 {
		t.Fatalf("monitor query = %s %d %d %d, %v; want 2 calls, 1 observed, 2 unknown", action, calls, observed, unknown, err)
	}
	// An existing check's refusal is unchanged, and recorded with the rules.
	if _, err := e.try(s, "get_issue", `{"number":7}`); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("ungranted tool = %v", err)
	}
	if outcome, reason, d := e.lastUse(t, s); outcome != "denied" || reason != string(identity.DenialNoGrant) || d.Without != identity.PermissionNever || d.With != identity.PermissionNever {
		t.Fatalf("refused use = %s %s %+v", outcome, reason, d)
	}
}

// TestObservedExposureAsksWithItsReasons: after a connector result, an ask
// rule turns a standing always into an approval that names the result's source
// and none of its content, and the approved call runs.
func TestObservedExposureAsksWithItsReasons(t *testing.T) {
	s := newSurface(t)
	s.setExposure(t, ruleFor(commentAction, identity.ExposureRule{OnObserved: identity.ExposureAsk}))
	e := prepareExposureCall(t, s, "rules-ask")
	first := e.call(t, s, "private text")
	e.tick(t, s)
	recorded, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, first.Operation)
	if err != nil || recorded.Result == nil {
		t.Fatalf("first call = %+v, %v", recorded, err)
	}
	second, err := e.try(s, "create_comment", `{"number":7,"body":"second"}`)
	if !errors.Is(err, application.ErrConnectorApprovalPending) {
		t.Fatalf("exposed call = %v, want an approval", err)
	}
	body, raw := e.proposal(t, s)
	want := []httpapi.ExposureReasonBody{{Level: store.ExposureObserved, Connection: e.connection.ID, Tool: "create_comment", Operation: first.Operation}}
	if !slices.Equal(body.ExposureReasons, want) {
		t.Fatalf("reasons = %+v, want %+v", body.ExposureReasons, want)
	}
	for _, content := range []string{"private text", string(recorded.Result.Output), string(recorded.Result.OutputDigest)} {
		if strings.Contains(raw, content) {
			t.Fatalf("proposal %s carries %q", raw, content)
		}
	}
	path := "/attention/" + body.Attention.String() + "/connector-call"
	for _, actor := range []string{"other", "reader"} {
		s.do(t, call{method: http.MethodGet, path: path, as: actor}).want(t, http.StatusNotFound)
	}
	e.approve(t, s, "approve-exposed")
	resumed, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, e.submission.Attempt.ID, second.Operation, second.Input)
	if err != nil || resumed.Execution == nil || resumed.Execution.Source != identity.SourceOneTimeApproval {
		t.Fatalf("approved call = %+v, %v", resumed, err)
	}
	if outcome, _, d := e.lastUse(t, s); outcome != "allowed" || d.OnObserved.Mode != identity.ExposureAsk || d.Without != identity.PermissionAlways || d.With != identity.PermissionAsk {
		t.Fatalf("approved use = %s %+v", outcome, d)
	}
	e.tick(t, s)
	if done, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, second.Operation); err != nil || done.Result == nil {
		t.Fatalf("approved call was not dispatched: %+v, %v", done, err)
	}
}

func TestObservedExposureDenies(t *testing.T) {
	s := newSurface(t)
	s.setExposure(t, ruleFor(commentAction, identity.ExposureRule{OnObserved: identity.ExposureDeny}))
	e := prepareExposureCall(t, s, "rules-deny")
	e.call(t, s, "first")
	e.tick(t, s)
	if _, err := e.try(s, "create_comment", `{"number":7,"body":"second"}`); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("exposed call = %v, want denied", err)
	}
	if outcome, reason, d := e.lastUse(t, s); outcome != "denied" || reason != string(identity.DenialExposed) || d.Without != identity.PermissionAlways || d.With != identity.PermissionNever {
		t.Fatalf("refused use = %s %s %+v", outcome, reason, d)
	}
}

// TestUnknownExposureFilterNamesOnlyItsChannels: a filtered rule asks for the
// listed channel and shows only that one, including in carried context.
func TestUnknownExposureFilterNamesOnlyItsChannels(t *testing.T) {
	s := newSurface(t)
	s.setExposure(t, ruleFor(commentAction, identity.ExposureRule{OnUnknown: identity.ExposureAsk, UnknownChannels: []identity.ExposureChannel{identity.ChannelHostEgress, identity.ChannelBrief}}))
	e := prepareExposureCall(t, s, "rules-filter")
	source := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{method: http.MethodPost, path: "/tasks", as: "owner", key: "rules-source", body: s.submitBody()}), http.StatusCreated)
	s.seed(t, func(u *store.UnitOfWork) error {
		if _, err := store.GetAttemptForUpdate(s.ctx, u, s.tenant, source.Attempt.ID); err != nil {
			return err
		}
		return application.CarryExposure(s.ctx, u, s.tenant, source.Attempt.ID, e.submission.Attempt.ID, time.Now().UTC())
	})
	if _, err := e.try(s, "create_comment", `{"number":7,"body":"x"}`); !errors.Is(err, application.ErrConnectorApprovalPending) {
		t.Fatalf("call = %v, want an approval", err)
	}
	body, _ := e.proposal(t, s)
	want := []httpapi.ExposureReasonBody{{Level: store.ExposureUnknown, Channel: identity.ChannelBrief}, {Level: store.ExposureUnknown, Channel: identity.ChannelHostEgress}}
	if !slices.Equal(body.ExposureReasons, want) {
		t.Fatalf("reasons = %+v, want %+v", body.ExposureReasons, want)
	}
}

// TestCarriedObservedExposureAsks: a result the earlier attempt received
// counts in the attempt that got its recovery context, through two restarts.
func TestCarriedObservedExposureAsks(t *testing.T) {
	s := newSurface(t)
	s.setExposure(t, ruleFor(commentAction, identity.ExposureRule{OnObserved: identity.ExposureAsk}))
	first := prepareExposureCall(t, s, "rules-carry-source")
	observed := first.call(t, s, "first")
	first.tick(t, s)
	middle := decodeInto[httpapi.SubmissionBody](t, s.do(t, call{method: http.MethodPost, path: "/tasks", as: "owner", key: "rules-carry-middle", body: s.submitBody()}), http.StatusCreated)
	last := prepareExposureCall(t, s, "rules-carry-last")
	for _, step := range [][2]ids.AttemptID{{first.submission.Attempt.ID, middle.Attempt.ID}, {middle.Attempt.ID, last.submission.Attempt.ID}} {
		s.seed(t, func(u *store.UnitOfWork) error {
			if _, err := store.GetAttemptForUpdate(s.ctx, u, s.tenant, step[0]); err != nil {
				return err
			}
			return application.CarryExposure(s.ctx, u, s.tenant, step[0], step[1], time.Now().UTC())
		})
	}
	if _, err := last.try(s, "create_comment", `{"number":7,"body":"x"}`); !errors.Is(err, application.ErrConnectorApprovalPending) {
		t.Fatalf("call = %v, want an approval", err)
	}
	body, _ := last.proposal(t, s)
	want := []httpapi.ExposureReasonBody{{Level: store.ExposureObserved, Connection: first.connection.ID, Tool: "create_comment", Operation: observed.Operation}}
	if !slices.Equal(body.ExposureReasons, want) {
		t.Fatalf("reasons = %+v, want %+v", body.ExposureReasons, want)
	}
}

// TestReadExemptionAsksTheConnector: a listed read skips on_unknown only when
// the connector declares the tool read_only, and a connector that cannot be
// asked has declared nothing. on_observed still covers reads.
func TestReadExemptionAsksTheConnector(t *testing.T) {
	s := newSurface(t)
	e := prepareExposureCall(t, s, "rules-read")
	reviewGrant(t, s, e.submission.Task.ID, e.connection, identity.PermissionAlways)
	ports := application.WithConnectors(e.wire.Registry)

	rule := identity.ExposureRule{OnObserved: identity.ExposureDeny, OnUnknown: identity.ExposureDeny}
	s.setExposure(t, ruleFor(issueAction, rule))
	if _, err := e.try(s, "get_issue", `{"number":1}`, ports); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("unlisted read = %v, want denied", err)
	}
	s.setExposure(t, ruleFor(issueAction, rule, issueAction))
	if _, err := e.try(s, "get_issue", `{"number":2}`); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("read with no connector to ask = %v, want denied", err)
	}
	if _, err := e.try(s, "get_issue", `{"number":3}`, ports); err != nil {
		t.Fatalf("listed read_only tool = %v, want allowed", err)
	}
	if _, err := e.try(s, "get_issue", `{"number":5}`, ports); err != nil {
		t.Fatal(err)
	}
	asked := 0
	for _, r := range e.connector.Ledger().Sent() {
		if r.Method == contracts.MethodListTools {
			asked++
		}
	}
	if asked != 1 {
		t.Fatalf("connector was asked for its tools %d times, want once", asked)
	}
	if _, _, d := e.lastUse(t, s); !d.ReadOnly || !d.ListedRead || d.OnUnknown.Matched {
		t.Fatalf("read decision = %+v", d)
	}
	e.tick(t, s)
	if _, err := e.try(s, "get_issue", `{"number":4}`, ports); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("read after a result = %v, want denied by on_observed", err)
	}
	// create_comment is not read_only, whatever the policy lists.
	s.setExposure(t, ruleFor(commentAction, identity.ExposureRule{OnUnknown: identity.ExposureDeny}, commentAction))
	if _, err := e.try(s, "create_comment", `{"number":7,"body":"x"}`, ports); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("listed write = %v, want denied", err)
	}
}

// TestExposureWhileAnApprovalWaitsClosesIt: a result that arrives while
// another call waits makes its deny rule match. The approval is cancelled, the
// attempt continues and the call is refused, so nobody approves it in vain.
func TestExposureWhileAnApprovalWaitsClosesIt(t *testing.T) {
	s := newSurface(t)
	s.setExposure(t, ruleFor(commentAction, identity.ExposureRule{OnObserved: identity.ExposureDeny, OnUnknown: identity.ExposureAsk}))
	e := prepareExposureCall(t, s, "rules-wait")
	attempt := e.submission.Attempt.ID
	resume := func(c store.ConnectorCall) (store.ConnectorCall, error) {
		return application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, attempt, c.Operation, c.Input)
	}
	var calls []store.ConnectorCall
	for _, text := range []string{"one", "two", "three"} {
		c, err := e.try(s, "create_comment", `{"number":7,"body":"`+text+`"}`)
		if !errors.Is(err, application.ErrConnectorApprovalPending) {
			t.Fatalf("call %s = %v, want an approval", text, err)
		}
		calls = append(calls, c)
		if text == "three" {
			break
		}
		e.approve(t, s, "approve-"+text)
	}
	// The first is authorized, the second approved but not used, the third
	// still waiting when the first one's result arrives.
	if _, err := resume(calls[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := resume(calls[2]); !errors.Is(err, application.ErrConnectorApprovalPending) {
		t.Fatalf("waiting call = %v, want still pending", err)
	}
	waiting := e.openApproval(t, s)
	e.tick(t, s)
	for i, c := range calls[1:] {
		if _, err := resume(c); !errors.Is(err, application.ErrConnectorDenied) {
			t.Fatalf("call %d after the result = %v, want denied", i+2, err)
		}
		if outcome, reason, _ := e.lastUse(t, s); outcome != "denied" || reason != string(identity.DenialExposed) {
			t.Fatalf("call %d use = %s %s", i+2, outcome, reason)
		}
		if settled, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, c.Operation); err != nil || settled.State != store.CallDenied {
			t.Fatalf("call %d = %+v, %v; want settled denied", i+2, settled, err)
		}
	}
	if a, err := store.GetAttention(s.ctx, s.pool, s.tenant, waiting.ID); err != nil || a.State != lifecycle.AttentionCancelled {
		t.Fatalf("waiting approval = %+v, %v; want cancelled", a, err)
	}
	if a, err := store.GetAttempt(s.ctx, s.pool, s.tenant, attempt); err != nil || a.State != lifecycle.AttemptExecuting {
		t.Fatalf("attempt = %+v, %v; want executing", a, err)
	}
}

// TestExposureRulesNeedSchema27 covers ADR-0011: on schema 26 calls are
// decided as before and no rule can be stored, and the schema does not go back
// once a decision has recorded the rules.
func TestExposureRulesNeedSchema27(t *testing.T) {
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
	if _, err := migrator.DownTo(s.ctx, 26); err != nil {
		t.Fatal(err)
	}
	e := prepareExposureCall(t, s, "rules-schema-26")
	e.call(t, s, "before the rules")
	if got := s.useExposure(t, e.submission.Attempt.ID, identity.UseAllowed); !slices.Equal(got, []int64{6}) {
		t.Fatalf("schema 26 use read exposure %v, want [6]", got)
	}
	u, err := store.Begin(s.ctx, s.pool)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpdatePolicyGeneration(s.ctx, u, store.PolicyUpdate{Tenant: s.tenant, ExpectedGeneration: 1, NextGeneration: 2, At: s.at,
		Exposure: ruleFor(commentAction, identity.ExposureRule{OnObserved: identity.ExposureAsk})})
	_ = u.Rollback(s.ctx)
	if !errors.Is(err, store.ErrSchemaUnavailable) {
		t.Fatalf("rules on schema 26 = %v, want ErrSchemaUnavailable", err)
	}
	if _, err := migrator.Up(s.ctx); err != nil {
		t.Fatal(err)
	}
	e.call(t, s, "after the rules")
	if _, err := migrator.DownTo(s.ctx, 26); err == nil || !strings.Contains(err.Error(), "cannot downgrade while exposure rules") {
		t.Fatalf("DownTo(26) = %v, want the refusal", err)
	}
}

// TestRelaxedRuleEndsTheApprovalWait: a rule relaxed while its approval waits
// lets the call run, so the approval is cancelled and the attempt and task
// continue in the same transaction. The approval cannot be decided any more.
func TestRelaxedRuleEndsTheApprovalWait(t *testing.T) {
	s := newSurface(t)
	s.setExposure(t, ruleFor(commentAction, identity.ExposureRule{OnUnknown: identity.ExposureAsk}))
	e := prepareExposureCall(t, s, "rules-relaxed")
	waiting, err := e.try(s, "create_comment", `{"number":7,"body":"x"}`)
	if !errors.Is(err, application.ErrConnectorApprovalPending) {
		t.Fatalf("call = %v, want an approval", err)
	}
	approval := e.openApproval(t, s)
	s.setExposure(t, ruleFor(commentAction, identity.ExposureRule{OnUnknown: identity.ExposureMonitor}))
	resumed, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, e.submission.Attempt.ID, waiting.Operation, waiting.Input)
	if err != nil || resumed.State != store.CallAuthorized || resumed.Execution == nil || resumed.Execution.Source != identity.SourceStandingGrant {
		t.Fatalf("relaxed call = %+v, %v; want authorized by a standing grant", resumed, err)
	}
	if a, err := store.GetAttention(s.ctx, s.pool, s.tenant, approval.ID); err != nil || a.State != lifecycle.AttentionCancelled {
		t.Fatalf("approval = %+v, %v; want cancelled", a, err)
	}
	if a, err := store.GetAttempt(s.ctx, s.pool, s.tenant, e.submission.Attempt.ID); err != nil || a.State != lifecycle.AttemptExecuting {
		t.Fatalf("attempt = %+v, %v; want executing", a, err)
	}
	if task, err := store.GetTask(s.ctx, s.pool, s.tenant, e.submission.Task.ID); err != nil || task.State == lifecycle.TaskWaitingInput {
		t.Fatalf("task = %+v, %v; want no longer waiting", task, err)
	}
	e.tick(t, s)
	if done, err := store.GetConnectorCall(s.ctx, s.pool, s.tenant, waiting.Operation); err != nil || done.Result == nil {
		t.Fatalf("relaxed call was not dispatched: %+v, %v", done, err)
	}
}

// TestRefusedApprovalRecordsNever: an approval made stale by a policy change
// is refused by an existing check, so the evidence says never, not the ask
// that was evaluated before that check ran.
func TestRefusedApprovalRecordsNever(t *testing.T) {
	s := newSurface(t)
	rules := ruleFor(commentAction, identity.ExposureRule{OnUnknown: identity.ExposureAsk})
	s.setExposure(t, rules)
	e := prepareExposureCall(t, s, "rules-stale")
	waiting, err := e.try(s, "create_comment", `{"number":7,"body":"x"}`)
	if !errors.Is(err, application.ErrConnectorApprovalPending) {
		t.Fatalf("call = %v, want an approval", err)
	}
	e.approve(t, s, "approve-stale")
	s.setExposure(t, rules)
	if _, err := application.ResumeConnectorCall(s.ctx, s.pool, s.tenant, e.submission.Attempt.ID, waiting.Operation, waiting.Input); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("stale approval = %v, want denied", err)
	}
	if outcome, _, d := e.lastUse(t, s); outcome != "denied" || d.Without != identity.PermissionNever || d.With != identity.PermissionNever || d.OnUnknown.Mode != identity.ExposureAsk {
		t.Fatalf("refused use = %s %+v, want never with and without the rules", outcome, d)
	}
}

// TestDeclaredBriefOnlyTightens covers #243: a declaration makes an
// observed-exposure rule ask from the first call and names the brief, and a
// rule on the brief's unknown authorship still applies.
func TestDeclaredBriefOnlyTightens(t *testing.T) {
	s := newSurface(t)
	declared := s.submitBody()
	declared.ExternalContent = true

	s.setExposure(t, ruleFor(commentAction, identity.ExposureRule{OnObserved: identity.ExposureAsk}))
	prepareExposureCall(t, s, "undeclared").call(t, s, "first")
	e := prepareExposureCallFor(t, s, "declared-ask", declared)
	if _, err := e.try(s, "create_comment", `{"number":7,"body":"x"}`); !errors.Is(err, application.ErrConnectorApprovalPending) {
		t.Fatalf("first call of a declared brief = %v, want an approval", err)
	}
	body, _ := e.proposal(t, s)
	if want := []httpapi.ExposureReasonBody{{Level: store.ExposureObserved, Channel: identity.ChannelBrief}}; !slices.Equal(body.ExposureReasons, want) {
		t.Fatalf("reasons = %+v, want %+v", body.ExposureReasons, want)
	}

	s.setExposure(t, ruleFor(commentAction, identity.ExposureRule{OnUnknown: identity.ExposureDeny, UnknownChannels: []identity.ExposureChannel{identity.ChannelBrief}}))
	e = prepareExposureCallFor(t, s, "declared-unknown", declared)
	if _, err := e.try(s, "create_comment", `{"number":7,"body":"x"}`); !errors.Is(err, application.ErrConnectorDenied) {
		t.Fatalf("a declared brief escaped the rule on its unknown authorship: %v", err)
	}
}
