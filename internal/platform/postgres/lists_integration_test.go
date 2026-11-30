//go:build integration

package postgres_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/ids"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
)

func TestProviderNameSurvivesRegisteringAgainWithoutOne(t *testing.T) {
	ctx, pool := setupTestDB(t)
	f := seedTenant(t, ctx, pool)
	at := time.Now().UTC().Truncate(time.Microsecond)
	provider := mustID[ids.Provider](t)
	put := func(name string) {
		t.Helper()
		inTx(t, ctx, pool, func(uow *store.UnitOfWork) {
			if err := store.PutProviderRegistration(ctx, uow, contracts.ProviderRegistration{Tenant: f.tenant, Provider: provider, Role: contracts.RoleRuntime, Name: name, UpdatedAt: at}); err != nil {
				t.Fatalf("PutProviderRegistration(%q) error = %v", name, err)
			}
		})
	}
	nameOf := func() string {
		t.Helper()
		listings, err := store.ListProviderListings(ctx, pool, f.tenant, []contracts.Role{contracts.RoleRuntime})
		if err != nil || len(listings) != 1 {
			t.Fatalf("ListProviderListings() = %v, %v", listings, err)
		}
		return listings[0].Name
	}
	put("Codex")
	put("")
	if got := nameOf(); got != "Codex" {
		t.Fatalf("name after registering again without one = %q, want Codex", got)
	}
	put("Codex on Camer")
	if got := nameOf(); got != "Codex on Camer" {
		t.Fatalf("name after renaming = %q", got)
	}
}

// A conversation is its first task and the tasks that joined it. The first task
// belongs to it whether or not it recorded a message of its own.
func TestTaskListingByContext(t *testing.T) {
	ctx, pool := setupTestDB(t)
	f := seedTenant(t, ctx, pool)
	at := time.Now().UTC().Truncate(time.Microsecond)
	var recorded, recordedReply, unrecorded, unrecordedReply, alone ids.TaskID
	inTx(t, ctx, pool, func(uow *store.UnitOfWork) {
		add := func(second int) ids.TaskID {
			return createTask(t, ctx, uow, f, at.Add(time.Duration(second)*time.Second)).ID
		}
		record := func(task, conversation ids.TaskID) {
			if err := store.InsertTaskMessage(ctx, uow, f.tenant, task, store.TaskMessage{Context: conversation, ID: task.String()}); err != nil {
				t.Fatalf("InsertTaskMessage() error = %v", err)
			}
		}
		recorded, recordedReply, unrecorded, unrecordedReply, alone = add(1), add(2), add(3), add(4), add(5)
		record(recorded, recorded)
		record(recordedReply, recorded)
		record(unrecordedReply, unrecorded)
	})
	check := func(name string, conversation ids.TaskID, want ...ids.TaskID) {
		t.Helper()
		filter := store.TaskFilter{Context: conversation, IncludeContexts: true}
		positions, err := store.ListTaskPositions(ctx, pool, f.tenant, filter, nil, 10)
		if err != nil {
			t.Fatalf("%s: ListTaskPositions() error = %v", name, err)
		}
		var got []ids.TaskID
		for _, p := range positions {
			got = append(got, p.Task)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: tasks = %v, want %v", name, got, want)
		}
		total, err := store.CountTasks(ctx, pool, f.tenant, filter)
		if err != nil || total != int64(len(want)) {
			t.Fatalf("%s: CountTasks() = %d, %v, want %d", name, total, err, len(want))
		}
	}
	check("first task with a message", recorded, recordedReply, recorded)
	check("first task without a message", unrecorded, unrecordedReply, unrecorded)
	check("task on its own", alone, alone)
	check("later task is not a conversation", recordedReply)
	check("unknown conversation", mustID[ids.Task](t))

	// The next page of a conversation starts after the cursor.
	page, err := store.ListTaskPositions(ctx, pool, f.tenant, store.TaskFilter{Context: recorded}, nil, 1)
	if err != nil || len(page) != 1 || page[0].Task != recordedReply {
		t.Fatalf("first page = %v, %v", page, err)
	}
	page, err = store.ListTaskPositions(ctx, pool, f.tenant, store.TaskFilter{Context: recorded}, &page[0], 1)
	if err != nil || len(page) != 1 || page[0].Task != recorded {
		t.Fatalf("second page = %v, %v", page, err)
	}

	// Before the message schema every task is its own conversation (ADR-0011).
	if _, err := pool.Exec(ctx, `update goose_db_version set is_applied = false where version_id >= 21`); err != nil {
		t.Fatal(err)
	}
	check("before the message schema", recordedReply, recordedReply)
}

// A binary serving schema 19 during a rollout lists providers without names and
// refuses to write one (ADR-0011).
func TestProviderNamesBeforeTheListSchema(t *testing.T) {
	ctx, pool := setupTestDB(t)
	f := seedTenant(t, ctx, pool)
	at := time.Now().UTC().Truncate(time.Microsecond)
	provider := mustID[ids.Provider](t)
	inTx(t, ctx, pool, func(uow *store.UnitOfWork) {
		if err := store.PutProviderRegistration(ctx, uow, contracts.ProviderRegistration{Tenant: f.tenant, Provider: provider, Role: contracts.RoleEnvironment, Name: "Box", UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := pool.Exec(ctx, `update goose_db_version set is_applied = false where version_id >= 20`); err != nil {
		t.Fatal(err)
	}
	uow, _ := store.Begin(ctx, pool)
	defer func() { _ = uow.Rollback(ctx) }()
	err := store.PutProviderRegistration(ctx, uow, contracts.ProviderRegistration{Tenant: f.tenant, Provider: mustID[ids.Provider](t), Role: contracts.RoleEnvironment, Name: "Other", UpdatedAt: at})
	if !errors.Is(err, store.ErrSchemaUnavailable) {
		t.Fatalf("a name before the list schema error = %v, want ErrSchemaUnavailable", err)
	}
	if err := store.PutProviderRegistration(ctx, uow, contracts.ProviderRegistration{Tenant: f.tenant, Provider: mustID[ids.Provider](t), Role: contracts.RoleEnvironment, UpdatedAt: at}); err != nil {
		t.Fatalf("an unnamed registration before the list schema error = %v", err)
	}
	listings, err := store.ListProviderListings(ctx, uow, f.tenant, []contracts.Role{contracts.RoleEnvironment})
	if err != nil || len(listings) != 2 {
		t.Fatalf("ListProviderListings() = %v, %v, want both registrations", listings, err)
	}
	for _, l := range listings {
		if l.Name != "" {
			t.Fatalf("listing %+v carries a name before the list schema", l)
		}
	}
}
