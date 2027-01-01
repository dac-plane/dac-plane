-- +goose Up
-- ADR-0041 (#242): a channel the operator's configuration and the serving
-- adapter both state is closed.
--
-- A closed row takes the channel's earlier row off the unknown list, and a later
-- row puts it back. Only a channel an adapter capability covers can be closed:
-- never the brief, sandbox reads, or the runtime host's egress, which keeps the
-- operator's statement as evidence while it stays unknown.
ALTER TABLE attempt_exposure ADD COLUMN evidence text CHECK (evidence IN ('declared', 'probed'));
ALTER TABLE attempt_exposure DROP CONSTRAINT attempt_exposure_level_check;
ALTER TABLE attempt_exposure ADD CONSTRAINT attempt_exposure_level_check CHECK (level IN ('observed', 'unknown', 'closed'));
ALTER TABLE attempt_exposure DROP CONSTRAINT attempt_exposure_check;
ALTER TABLE attempt_exposure ADD CONSTRAINT attempt_exposure_check CHECK (CASE kind
    WHEN 'connector_result' THEN level = 'observed' AND channel IS NULL AND connection_id IS NOT NULL AND tool IS NOT NULL
      AND operation_id IS NOT NULL AND result_digest IS NOT NULL AND source_attempt_id IS NULL AND source_seq IS NULL
    WHEN 'brief' THEN level <> 'closed' AND channel IS NULL AND connection_id IS NULL AND tool IS NULL AND operation_id IS NULL
      AND result_digest IS NULL AND source_attempt_id IS NULL AND source_seq IS NULL
    WHEN 'recovery_context' THEN level <> 'closed' AND channel IS NULL AND connection_id IS NULL AND tool IS NULL AND operation_id IS NULL
      AND result_digest IS NULL AND source_attempt_id IS NOT NULL AND source_seq IS NOT NULL AND source_attempt_id <> attempt_id
    WHEN 'channel' THEN level <> 'observed' AND channel IS NOT NULL AND connection_id IS NULL AND tool IS NULL
      AND operation_id IS NULL AND result_digest IS NULL AND source_attempt_id IS NULL AND source_seq IS NULL
  END);
ALTER TABLE attempt_exposure ADD CONSTRAINT attempt_exposure_closed_check CHECK (CASE
    WHEN level = 'closed' THEN evidence IS NOT NULL AND channel IN ('hosted_model_tools', 'local_execution', 'environment_network')
    ELSE evidence IS NULL OR channel IS NOT DISTINCT FROM 'host_egress'
  END);

-- +goose Down
LOCK TABLE attempt_exposure IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM attempt_exposure WHERE level = 'closed' OR evidence IS NOT NULL) THEN
    RAISE EXCEPTION 'cannot downgrade while closed channels or their evidence exist';
  END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE attempt_exposure DROP CONSTRAINT attempt_exposure_closed_check;
ALTER TABLE attempt_exposure DROP CONSTRAINT attempt_exposure_check;
ALTER TABLE attempt_exposure ADD CONSTRAINT attempt_exposure_check CHECK (CASE kind
    WHEN 'connector_result' THEN level = 'observed' AND channel IS NULL AND connection_id IS NOT NULL AND tool IS NOT NULL
      AND operation_id IS NOT NULL AND result_digest IS NOT NULL AND source_attempt_id IS NULL AND source_seq IS NULL
    WHEN 'brief' THEN channel IS NULL AND connection_id IS NULL AND tool IS NULL AND operation_id IS NULL
      AND result_digest IS NULL AND source_attempt_id IS NULL AND source_seq IS NULL
    WHEN 'recovery_context' THEN channel IS NULL AND connection_id IS NULL AND tool IS NULL AND operation_id IS NULL
      AND result_digest IS NULL AND source_attempt_id IS NOT NULL AND source_seq IS NOT NULL AND source_attempt_id <> attempt_id
    WHEN 'channel' THEN level = 'unknown' AND channel IS NOT NULL AND connection_id IS NULL AND tool IS NULL
      AND operation_id IS NULL AND result_digest IS NULL AND source_attempt_id IS NULL AND source_seq IS NULL
  END);
ALTER TABLE attempt_exposure DROP CONSTRAINT attempt_exposure_level_check;
ALTER TABLE attempt_exposure ADD CONSTRAINT attempt_exposure_level_check CHECK (level IN ('observed', 'unknown'));
ALTER TABLE attempt_exposure DROP COLUMN evidence;
