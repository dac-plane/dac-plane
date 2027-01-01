//go:build integration

package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
)

// seedGrants inserts n allow-once grants for one operation and commits them.
func seedGrants(t *testing.T, ctx context.Context, f tenantFixture, uow *store.UnitOfWork, now time.Time, n int) []identity.AuthorityGrant {
	t.Helper()
	task := createTask(t, ctx, uow, f, now)
	attempt := createAttempt(t, ctx, uow, f, task, 1, now)
	operation, err := lifecycle.NewProviderOperation(mustID[ids.Operation](t), f.tenant, attempt.ID, f.provider, now)
	if err != nil {
		t.Fatalf("NewProviderOperation() error = %v", err)
	}
	if _, _, err := store.InsertOperation(ctx, uow, operation); err != nil {
		t.Fatalf("InsertOperation() error = %v", err)
	}
	policy, err := store.GetPolicy(ctx, uow, f.tenant)
	if err != nil {
		t.Fatalf("GetPolicy() error = %v", err)
	}
	var grants []identity.AuthorityGrant
	for range n {
		grant := identity.AuthorityGrant{
			ID: mustID[ids.Grant](t), Tenant: f.tenant, Attempt: attempt.ID, Provider: f.provider,
			Action: "message.send", Mode: identity.GrantAllowOnce, Operation: operation.ID,
			InputDigest: identity.DigestOf([]byte(`{"to":"ops"}`)), GrantedBy: f.principal,
			PolicyGeneration: 1, IssuedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		if err := identity.IssueGrant(grant, policy); err != nil {
			t.Fatalf("IssueGrant() error = %v", err)
		}
		if err := store.InsertGrant(ctx, uow, grant); err != nil {
			t.Fatalf("InsertGrant() error = %v", err)
		}
		grants = append(grants, grant)
	}
	return grants
}

func TestPersistenceSealSettlesOnce(t *testing.T) {
	ctx, pool := setupTestDB(t)
	f := seedTenant(t, ctx, pool)
	now := time.Now().UTC().Truncate(time.Microsecond)

	uow, _ := store.Begin(ctx, pool)
	defer func() { _ = uow.Rollback(ctx) }()
	grants := seedGrants(t, ctx, f, uow, now, 2)
	body := []byte(`{"grant_id":"` + grants[0].ID.String() + `"}`)
	pending := store.Seal{Tenant: f.tenant, Kind: store.SealGrant, Record: grants[0].ID.Untyped(), Bytes: body, CreatedAt: now}

	if err := store.InsertPendingSeal(ctx, uow, pending); err != nil {
		t.Fatalf("InsertPendingSeal() error = %v", err)
	}
	// The same bytes again are a replay; other bytes for the same grant are not.
	if err := store.InsertPendingSeal(ctx, uow, pending); err != nil {
		t.Fatalf("InsertPendingSeal(replay) error = %v", err)
	}
	other := pending
	other.Bytes = append(bytes.Clone(body), ' ')
	if err := store.InsertPendingSeal(ctx, uow, other); !errors.Is(err, store.ErrPayloadMismatch) {
		t.Fatalf("InsertPendingSeal(other bytes) error = %v, want ErrPayloadMismatch", err)
	}
	second := store.Seal{Tenant: f.tenant, Kind: store.SealGrant, Record: grants[1].ID.Untyped(), Bytes: []byte(`{}`), CreatedAt: now.Add(time.Second)}
	if err := store.InsertPendingSeal(ctx, uow, second); err != nil {
		t.Fatalf("InsertPendingSeal(second) error = %v", err)
	}
	listed, err := store.ListPendingSeals(ctx, uow, f.tenant, 10)
	if err != nil || len(listed) != 2 || listed[0].Record != pending.Record {
		t.Fatalf("ListPendingSeals() = %d seals, %v", len(listed), err)
	}

	genTime := now.Add(2 * time.Second)
	token := []byte{0x30, 0x03, 0x02, 0x01, 0x01}
	if err := store.SettleSeal(ctx, uow, f.tenant, store.SealGrant, pending.Record, store.SealSealed, token, genTime, now.Add(3*time.Second)); err != nil {
		t.Fatalf("SettleSeal(sealed) error = %v", err)
	}
	if err := store.SettleSeal(ctx, uow, f.tenant, store.SealGrant, pending.Record, store.SealUnsealed, nil, time.Time{}, now.Add(4*time.Second)); !errors.Is(err, store.ErrSealSettled) {
		t.Fatalf("SettleSeal(again) error = %v, want ErrSealSettled", err)
	}
	if err := store.SettleSeal(ctx, uow, f.tenant, store.SealGrant, second.Record, store.SealUnsealed, nil, time.Time{}, now.Add(3*time.Second)); err != nil {
		t.Fatalf("SettleSeal(unsealed) error = %v", err)
	}
	got, err := store.GetSeal(ctx, uow, f.tenant, store.SealGrant, pending.Record)
	if err != nil {
		t.Fatalf("GetSeal() error = %v", err)
	}
	if got.State != store.SealSealed || !bytes.Equal(got.Token, token) || !got.GenTime.Equal(genTime) || !bytes.Equal(got.Bytes, body) {
		t.Fatalf("GetSeal() = %+v", got)
	}
	if listed, err := store.ListPendingSeals(ctx, uow, f.tenant, 10); err != nil || len(listed) != 0 {
		t.Fatalf("ListPendingSeals(after settle) = %d seals, %v", len(listed), err)
	}
	if err := uow.Commit(ctx); err != nil {
		t.Fatalf("Commit() error = %v", err)
	}

	// The database itself refuses to rewrite or remove a settled seal.
	for name, stmt := range map[string]string{
		"rewrite the token": `update authority_seal set token = '\x00' where record_id = $1`,
		"reopen":            `update authority_seal set state = 'pending', token = null, gen_time = null, settled_at = null where record_id = $1`,
		"delete":            `delete from authority_seal where record_id = $1`,
	} {
		if _, err := pool.Exec(ctx, stmt, pending.Record.String()); err == nil {
			t.Fatalf("%s: database accepted it", name)
		}
	}
}

func TestPersistenceSealNeedsItsRecord(t *testing.T) {
	ctx, pool := setupTestDB(t)
	f := seedTenant(t, ctx, pool)
	uow, _ := store.Begin(ctx, pool)
	defer func() { _ = uow.Rollback(ctx) }()
	orphan := store.Seal{Tenant: f.tenant, Kind: store.SealGrant, Record: mustID[ids.Grant](t).Untyped(), Bytes: []byte(`{}`), CreatedAt: time.Now().UTC()}
	if err := store.InsertPendingSeal(ctx, uow, orphan); err == nil {
		t.Fatal("InsertPendingSeal() accepted a seal for a grant that does not exist")
	}
}

func TestListPendingSealsPutsApprovalsBeforeResults(t *testing.T) {
	ctx, pool := setupTestDB(t)
	f := seedConnectorTenant(t, ctx, pool)
	c := createActiveConnection(t, ctx, pool, f)
	at := time.Now().UTC().Truncate(time.Microsecond)
	task := createTaskInTx(t, ctx, pool, f.tenantFixture, at)
	var attempt lifecycle.Attempt
	inTx(t, ctx, pool, func(uow *store.UnitOfWork) { attempt = createAttempt(t, ctx, uow, f.tenantFixture, task, 1, at) })
	grant, err := lifecycle.NewConnectionGrant(mustID[ids.ConnGrant](t), c, f.principal, lifecycle.ConnectionGrantTerms{
		Task: task.ID, Tools: []string{"get_issue"}, Permission: identity.PermissionAsk, CallLimit: 1, ExpiresAt: at.Add(time.Hour),
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	input := []byte(`{"number":1}`)
	call := store.ConnectorCall{
		Tenant: f.tenant, Operation: mustID[ids.Operation](t), Attempt: attempt.ID, Task: task.ID, Connection: c.ID,
		ConnectionGrant: grant.ID, Provider: f.connector, Tool: "get_issue", Input: input, InputDigest: identity.DigestOf(input),
		State: store.CallAwaitingApproval, CreatedAt: at,
	}
	inTx(t, ctx, pool, func(uow *store.UnitOfWork) {
		if err := store.InsertConnectionGrant(ctx, uow, grant); err != nil {
			t.Fatal(err)
		}
		if err := store.InsertConnectorCall(ctx, uow, call, store.DecisionExposure{}); err != nil {
			t.Fatal(err)
		}
	})

	uow, _ := store.Begin(ctx, pool)
	defer func() { _ = uow.Rollback(ctx) }()
	approvals := seedGrants(t, ctx, f.tenantFixture, uow, at, 1)
	// The result's seal is older, but the approval is the one whose grant
	// expires while it waits.
	result := store.Seal{Tenant: f.tenant, Kind: store.SealConnectorResult, Record: call.Operation.Untyped(), Bytes: []byte(`{"result":1}`), CreatedAt: at}
	approval := store.Seal{Tenant: f.tenant, Kind: store.SealGrant, Record: approvals[0].ID.Untyped(), Bytes: []byte(`{"grant":1}`), CreatedAt: at.Add(time.Minute)}
	for _, s := range []store.Seal{result, approval} {
		if err := store.InsertPendingSeal(ctx, uow, s); err != nil {
			t.Fatalf("InsertPendingSeal(%s) error = %v", s.Kind, err)
		}
	}
	listed, err := store.ListPendingSeals(ctx, uow, f.tenant, 10)
	if err != nil || len(listed) != 2 || listed[0].Kind != store.SealGrant || listed[1].Kind != store.SealConnectorResult {
		t.Fatalf("ListPendingSeals() = %+v, %v; want the approval first", listed, err)
	}
}
