package postgres

import (
	"context"

	"github.com/dac-plane/dac-plane/internal/ids"
)

const taskMessageSchemaVersion = 21

// TaskMessage is the immutable source message and context of a submitted task.
type TaskMessage struct {
	Context ids.TaskID
	ID      string
}

func taskMessagesAvailable(ctx context.Context, q Querier) (bool, error) {
	version, err := SchemaVersion(ctx, q)
	return version >= taskMessageSchemaVersion, err
}

// InsertTaskMessage writes message metadata in the task's submission transaction.
func InsertTaskMessage(ctx context.Context, u *UnitOfWork, tenant ids.TenantID, id ids.TaskID, message TaskMessage) error {
	available, err := taskMessagesAvailable(ctx, u)
	if err != nil {
		return err
	}
	if !available {
		return ErrSchemaUnavailable
	}
	_, err = u.Exec(ctx, `
		insert into task_message (tenant_id, task_id, context_id, message_id)
		values ($1, $2, $3, $4)`, tenant.String(), id.String(), message.Context.String(), message.ID)
	return err
}

// GetTaskMessage returns the source message. Older tasks and schemas have none.
func GetTaskMessage(ctx context.Context, q Querier, tenant ids.TenantID, id ids.TaskID) (TaskMessage, error) {
	available, err := taskMessagesAvailable(ctx, q)
	if err != nil || !available {
		return TaskMessage{}, err
	}
	var message TaskMessage
	var contextID string
	err = q.QueryRow(ctx, `
		select context_id::text, message_id from task_message
		where tenant_id = $1 and task_id = $2`, tenant.String(), id.String()).Scan(&contextID, &message.ID)
	if isNoRows(err) {
		return TaskMessage{}, nil
	}
	if err != nil {
		return TaskMessage{}, err
	}
	message.Context, err = parseID[ids.Task]("task_message.context_id", contextID)
	return message, err
}
