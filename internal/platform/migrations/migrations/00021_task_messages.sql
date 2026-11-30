-- +goose Up
-- A Surface submission can retain the originating message and conversation.
CREATE TABLE task_message (
  tenant_id  uuid NOT NULL,
  task_id    uuid NOT NULL,
  context_id uuid NOT NULL,
  message_id text NOT NULL CHECK (octet_length(message_id) BETWEEN 1 AND 256),
  PRIMARY KEY (tenant_id, task_id),
  FOREIGN KEY (tenant_id, task_id) REFERENCES task (tenant_id, task_id),
  FOREIGN KEY (tenant_id, context_id) REFERENCES task (tenant_id, task_id)
);

CREATE INDEX task_message_context ON task_message (tenant_id, context_id, task_id);

CREATE TRIGGER task_message_immutable
  BEFORE UPDATE OR DELETE ON task_message
  FOR EACH ROW EXECUTE FUNCTION reject_mutation();

-- +goose Down
LOCK TABLE task_message IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM task_message) THEN
  RAISE EXCEPTION 'cannot downgrade while task messages exist';
 END IF;
END $$;
-- +goose StatementEnd
DROP TABLE task_message;
