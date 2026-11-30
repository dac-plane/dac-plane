package postgres

import (
	"context"
	"time"

	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
)

// listSchemaVersion is the first schema with provider names and the task
// listing index (ADR-0028). A binary serving an earlier schema during a
// rollout lists tasks without the index, lists providers without names and
// refuses to write a name (ADR-0011).
const listSchemaVersion = 20

// TaskPosition is where a page of tasks starts after: the creation time and
// identifier of the last task of the page before. A creation time never
// changes, so a position names the same place however the data moves.
type TaskPosition struct {
	CreatedAt time.Time
	Task      ids.TaskID
	Context   ids.TaskID
}

// TaskFilter narrows a task listing. A zero field does not filter.
type TaskFilter struct {
	Owner           ids.PrincipalID
	States          []lifecycle.TaskState
	Agent           ids.AgentID
	UpdatedAfter    time.Time
	Context         ids.TaskID
	IncludeContexts bool
}

func taskListingSource(ctx context.Context, q Querier, filter TaskFilter) (string, string, error) {
	source := " from task t"
	contextID := "t.task_id"
	// $6 stays in the query without a context filter so the numbering holds.
	inContext := "$6::uuid is null"
	if !filter.Context.IsZero() {
		inContext = "t.task_id = $6::uuid"
	}
	if !filter.Context.IsZero() || filter.IncludeContexts {
		available, err := taskMessagesAvailable(ctx, q)
		if err != nil {
			return "", "", err
		}
		if available && !filter.Context.IsZero() {
			// Selecting the members by identifier uses the context index. The
			// first task belongs to its conversation without a message too.
			inContext = `t.task_id in (
				select task_id from task_message where tenant_id = $1 and context_id = $6::uuid
				union all
				select $6::uuid where not exists (
					select 1 from task_message where tenant_id = $1 and task_id = $6::uuid))`
		}
		if available && filter.IncludeContexts {
			source += " left join task_message m using (tenant_id, task_id)"
			contextID = "coalesce(m.context_id, t.task_id)"
		}
	}
	return source + `
		where t.tenant_id = $1
		  and ($2::uuid is null or t.owner_id = $2::uuid)
		  and ($3::text[] is null or t.state = any($3::text[]))
		  and ($4::text is null or to_jsonb(t)->>'agent_id' = $4::text)
		  and ($5::timestamptz is null or t.updated_at >= $5::timestamptz)
		  and ` + inContext, contextID, nil
}

func (filter TaskFilter) args(tenant ids.TenantID) []any {
	var owner, agent, updated, contextID any
	var states []string
	if !filter.Owner.IsZero() {
		owner = filter.Owner.String()
	}
	for _, state := range filter.States {
		states = append(states, string(state))
	}
	if !filter.Agent.IsZero() {
		agent = filter.Agent.String()
	}
	if !filter.UpdatedAfter.IsZero() {
		updated = filter.UpdatedAfter
	}
	if !filter.Context.IsZero() {
		contextID = filter.Context.String()
	}
	return []any{tenant.String(), owner, states, agent, updated, contextID}
}

// CountTasks counts matches before cursor pagination.
func CountTasks(ctx context.Context, q Querier, tenant ids.TenantID, filter TaskFilter) (int64, error) {
	var total int64
	source, _, err := taskListingSource(ctx, q, filter)
	if err != nil {
		return 0, err
	}
	err = q.QueryRow(ctx, `select count(*)`+source, filter.args(tenant)...).Scan(&total)
	return total, err
}

// ListTaskPositions returns up to limit tasks of the tenant, newest first by
// creation, that come after position when it is set. The caller reads each task.
func ListTaskPositions(ctx context.Context, q Querier, tenant ids.TenantID, filter TaskFilter, after *TaskPosition, limit int) ([]TaskPosition, error) {
	var createdAt, taskID any
	if after != nil {
		createdAt, taskID = after.CreatedAt, after.Task.String()
	}
	source, contextID, err := taskListingSource(ctx, q, filter)
	if err != nil {
		return nil, err
	}
	contextColumn := "null::text"
	if filter.IncludeContexts {
		contextColumn = contextID + "::text"
	}
	rows, err := q.Query(ctx, `select t.task_id::text, t.created_at, `+contextColumn+source+`
		  and ($7::timestamptz is null or (t.created_at, t.task_id) < ($7::timestamptz, $8::uuid))
		order by t.created_at desc, t.task_id desc
		limit $9`, append(filter.args(tenant), createdAt, taskID, limit)...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var positions []TaskPosition
	for rows.Next() {
		var text string
		var group *string
		var position TaskPosition
		if err := rows.Scan(&text, &position.CreatedAt, &group); err != nil {
			return nil, err
		}
		if position.Task, err = parseID[ids.Task](`task.task_id`, text); err != nil {
			return nil, err
		}
		if group != nil {
			if position.Context, err = parseID[ids.Task](`task_message.context_id`, *group); err != nil {
				return nil, err
			}
		}
		positions = append(positions, position)
	}
	return positions, rows.Err()
}

// ProviderListing is a registration as a surface sees it: what a person needs
// to choose a provider and nothing operator-only (ADR-0028).
type ProviderListing struct {
	Provider    ids.ProviderID
	Role        contracts.Role
	Name        string
	HarnessMode lifecycle.HarnessMode
}

// ListProviderListings returns the tenant's registrations in the given roles,
// by role, then name, then identifier. A runtime carries its harness mode. A
// database before the list schema has no names.
func ListProviderListings(ctx context.Context, q Querier, tenant ids.TenantID, roles []contracts.Role) ([]ProviderListing, error) {
	version, err := SchemaVersion(ctx, q)
	if err != nil {
		return nil, err
	}
	nameColumn := `null::text`
	if version >= listSchemaVersion {
		nameColumn = `r.display_name`
	}
	names := make([]string, len(roles))
	for i, role := range roles {
		names[i] = string(role)
	}
	rows, err := q.Query(ctx, `
		select r.provider_id::text, r.role, `+nameColumn+`, coalesce(h.mode, '')
		from provider_registration r
		left join harness_qualification h on h.tenant_id = r.tenant_id and h.provider_id = r.provider_id and r.role = 'runtime'
		where r.tenant_id = $1 and r.role = any($2)
		order by r.role, `+nameColumn+` nulls last, r.provider_id`,
		tenant.String(), names,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	listings := []ProviderListing{}
	for rows.Next() {
		var id, role, mode string
		var name *string
		if err := rows.Scan(&id, &role, &name, &mode); err != nil {
			return nil, err
		}
		listing := ProviderListing{Role: contracts.Role(role), HarnessMode: lifecycle.HarnessMode(mode)}
		if listing.Provider, err = parseID[ids.Provider](`provider_registration.provider_id`, id); err != nil {
			return nil, err
		}
		if name != nil {
			listing.Name = *name
		}
		listings = append(listings, listing)
	}
	return listings, rows.Err()
}
