package postgres

import (
	"context"
	"encoding/json"

	"github.com/dac-plane/dac-plane/internal/ids"
)

// TaskInteraction is a projection of an existing durable record.
type TaskInteraction struct {
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Content json.RawMessage `json:"content"`
}

// ListTaskInteractions returns recent interactions in reverse chronological
// order. The caller must first authorize the task owner.
func ListTaskInteractions(ctx context.Context, q Querier, tenant ids.TenantID, task ids.TaskID, limit int) ([]TaskInteraction, error) {
	available, err := ContentSchemaAvailable(ctx, q)
	if err != nil || !available {
		return nil, err
	}
	const query = `
		with requests as (
			select a.tenant_id, a.attention_id, a.kind, a.decision_id
			from attempt t
			join attention_request a using (tenant_id, attempt_id)
			where t.tenant_id = $1 and t.task_id = $2 and a.task_id = t.task_id
		)
		select id::text, kind, content from (
			select r.attention_id as id, 'question' as kind, q.created_at as at, 1 as position,
			       jsonb_build_object('question', q.content) as content
			from requests r join attention_question q using (tenant_id, attention_id)
			where r.kind = 'question'
			union all
			select d.decision_id, 'answer', d.decided_at, 2,
			       jsonb_build_object('attentionId', r.attention_id, 'answers', a.content)
			from requests r join decision d using (tenant_id, decision_id)
			join decision_answer a using (tenant_id, decision_id)
			where r.kind = 'question'
			union all
			select d.decision_id, 'approval', d.decided_at, 2,
			       jsonb_build_object('attentionId', r.attention_id, 'decision', d.kind)
			from requests r join decision d using (tenant_id, decision_id)
			where r.kind = 'action_approval'
			union all
			select review_id, 'review', reviewed_at, 3,
			       jsonb_build_object('revisionId', revision_id, 'decision', disposition)
			from result_review where tenant_id = $1 and task_id = $2
		) interactions order by at desc, position desc, id desc limit $3`
	rows, err := q.Query(ctx, query, tenant.String(), task.String(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []TaskInteraction
	for rows.Next() {
		var item TaskInteraction
		if err := rows.Scan(&item.ID, &item.Kind, &item.Content); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
