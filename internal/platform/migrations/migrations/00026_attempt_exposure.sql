-- +goose Up
-- ADR-0036 follow-up 1 (#240): what each attempt has been exposed to.
--
-- One row per source, appended by dac-plane alone and never changed. Observed
-- exposure is content dac-plane delivered whose author it cannot establish as
-- trusted: a connector result, recorded by its digest only, never its content.
-- Unknown exposure is a channel into the attempt dac-plane cannot see, recorded
-- per channel. Recovery context carried from an earlier attempt points at the
-- row it carries. seq numbers one attempt's rows in commit order: a writer
-- holds the attempt row lock until it commits, so a decision that read up to a
-- sequence number read exactly the rows numbered up to it.
CREATE TABLE attempt_exposure (
  tenant_id         uuid        NOT NULL,
  attempt_id        uuid        NOT NULL,
  seq               bigint      NOT NULL CHECK (seq >= 1),
  level             text        NOT NULL CHECK (level IN ('observed', 'unknown')),
  kind              text        NOT NULL CHECK (kind IN ('connector_result', 'brief', 'recovery_context', 'channel')),
  channel           text        CHECK (channel IN ('sandbox_reads', 'hosted_model_tools', 'local_execution', 'host_egress', 'environment_network', 'before_recording')),
  connection_id     uuid,
  tool              text        CHECK (tool ~ '^[a-z][a-z0-9_]{0,47}$'),
  operation_id      uuid,
  result_digest     text        CHECK (result_digest ~ '^sha256:[0-9a-f]{64}$'),
  source_attempt_id uuid,
  source_seq        bigint,
  recorded_at       timestamptz NOT NULL,
  PRIMARY KEY (tenant_id, attempt_id, seq),
  -- A connector result is observed exposure once.
  UNIQUE (tenant_id, operation_id),
  FOREIGN KEY (tenant_id, attempt_id) REFERENCES attempt (tenant_id, attempt_id),
  FOREIGN KEY (tenant_id, connection_id) REFERENCES connection (tenant_id, connection_id),
  FOREIGN KEY (tenant_id, operation_id) REFERENCES connector_call (tenant_id, operation_id),
  FOREIGN KEY (tenant_id, source_attempt_id, source_seq) REFERENCES attempt_exposure (tenant_id, attempt_id, seq),
  CHECK (CASE kind
    WHEN 'connector_result' THEN level = 'observed' AND channel IS NULL AND connection_id IS NOT NULL AND tool IS NOT NULL
      AND operation_id IS NOT NULL AND result_digest IS NOT NULL AND source_attempt_id IS NULL AND source_seq IS NULL
    WHEN 'brief' THEN channel IS NULL AND connection_id IS NULL AND tool IS NULL AND operation_id IS NULL
      AND result_digest IS NULL AND source_attempt_id IS NULL AND source_seq IS NULL
    WHEN 'recovery_context' THEN channel IS NULL AND connection_id IS NULL AND tool IS NULL AND operation_id IS NULL
      AND result_digest IS NULL AND source_attempt_id IS NOT NULL AND source_seq IS NOT NULL AND source_attempt_id <> attempt_id
    WHEN 'channel' THEN level = 'unknown' AND channel IS NOT NULL AND connection_id IS NULL AND tool IS NULL
      AND operation_id IS NULL AND result_digest IS NULL AND source_attempt_id IS NULL AND source_seq IS NULL
  END)
);

CREATE TRIGGER attempt_exposure_immutable
  BEFORE UPDATE OR DELETE ON attempt_exposure
  FOR EACH ROW EXECUTE FUNCTION reject_mutation();

-- Each connector decision records the exposure sequence it read: a use (allow
-- or deny) on its authority_use row, and the decision that opened a call on
-- the call. NULL is a decision made before recording began.
ALTER TABLE authority_use ADD COLUMN exposure_seq bigint;
ALTER TABLE authority_use ADD FOREIGN KEY (tenant_id, attempt_id, exposure_seq) REFERENCES attempt_exposure (tenant_id, attempt_id, seq);
ALTER TABLE connector_call ADD COLUMN exposure_seq bigint;
ALTER TABLE connector_call ADD FOREIGN KEY (tenant_id, attempt_id, exposure_seq) REFERENCES attempt_exposure (tenant_id, attempt_id, seq);

-- Exposure rows are announced as events that carry only their level, kind and
-- count: the event is the kind, both states are the level, and the version is
-- the row's sequence number.
ALTER TABLE audit_event DROP CONSTRAINT audit_event_record_kind_check;
ALTER TABLE durable_event DROP CONSTRAINT durable_event_record_kind_check;
ALTER TABLE outbox DROP CONSTRAINT outbox_record_kind_check;
ALTER TABLE audit_event ADD CONSTRAINT audit_event_record_kind_check CHECK (record_kind IN ('task','attempt','attention_request','provider_operation','harness_qualification','migration_pass','maintenance_claim','budget','reservation','spend_challenge','artifact','authority_use','authority_grant','agent','connection','connection_grant','attempt_exposure'));
ALTER TABLE durable_event ADD CONSTRAINT durable_event_record_kind_check CHECK (record_kind IN ('task','attempt','attention_request','provider_operation','harness_qualification','migration_pass','maintenance_claim','budget','reservation','spend_challenge','artifact','authority_use','authority_grant','agent','connection','connection_grant','attempt_exposure'));
ALTER TABLE outbox ADD CONSTRAINT outbox_record_kind_check CHECK (record_kind IN ('task','attempt','attention_request','provider_operation','harness_qualification','migration_pass','maintenance_claim','budget','reservation','spend_challenge','artifact','authority_use','authority_grant','agent','connection','connection_grant','attempt_exposure'));

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION durable_event_task(tenant uuid, kind text, record uuid) RETURNS uuid
LANGUAGE sql STABLE AS $$
  SELECT CASE kind
    WHEN 'task' THEN record
    WHEN 'attempt' THEN (SELECT task_id FROM attempt WHERE tenant_id = tenant AND attempt_id = record)
    WHEN 'attention_request' THEN (SELECT task_id FROM attention_request WHERE tenant_id = tenant AND attention_id = record)
    WHEN 'provider_operation' THEN (SELECT a.task_id FROM provider_operation o JOIN attempt a ON a.tenant_id = o.tenant_id AND a.attempt_id = o.attempt_id WHERE o.tenant_id = tenant AND o.operation_id = record)
    WHEN 'budget' THEN (SELECT task_id FROM budget WHERE tenant_id = tenant AND budget_id = record)
    WHEN 'reservation' THEN (SELECT a.task_id FROM reservation r JOIN attempt a ON a.tenant_id = r.tenant_id AND a.attempt_id = r.attempt_id WHERE r.tenant_id = tenant AND r.reservation_id = record)
    WHEN 'spend_challenge' THEN (SELECT task_id FROM spend_challenge WHERE tenant_id = tenant AND spend_id = record)
    WHEN 'artifact' THEN (SELECT task_id FROM artifact WHERE tenant_id = tenant AND artifact_id = record)
    WHEN 'authority_grant' THEN (SELECT a.task_id FROM authority_grant g JOIN attempt a ON a.tenant_id = g.tenant_id AND a.attempt_id = g.attempt_id WHERE g.tenant_id = tenant AND g.grant_id = record)
    -- An authority use is recorded against the operation it authorized.
    WHEN 'authority_use' THEN (SELECT a.task_id FROM provider_operation o JOIN attempt a ON a.tenant_id = o.tenant_id AND a.attempt_id = o.attempt_id WHERE o.tenant_id = tenant AND o.operation_id = record)
    -- An attempt's exposure is recorded against the attempt (ADR-0036).
    WHEN 'attempt_exposure' THEN (SELECT task_id FROM attempt WHERE tenant_id = tenant AND attempt_id = record)
  END
$$;
-- +goose StatementEnd

-- +goose Down
LOCK TABLE attempt_exposure, authority_use, connector_call, audit_event, durable_event, outbox IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM attempt_exposure) THEN
    RAISE EXCEPTION 'cannot downgrade while attempt exposure exists';
  END IF;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION durable_event_task(tenant uuid, kind text, record uuid) RETURNS uuid
LANGUAGE sql STABLE AS $$
  SELECT CASE kind
    WHEN 'task' THEN record
    WHEN 'attempt' THEN (SELECT task_id FROM attempt WHERE tenant_id = tenant AND attempt_id = record)
    WHEN 'attention_request' THEN (SELECT task_id FROM attention_request WHERE tenant_id = tenant AND attention_id = record)
    WHEN 'provider_operation' THEN (SELECT a.task_id FROM provider_operation o JOIN attempt a ON a.tenant_id = o.tenant_id AND a.attempt_id = o.attempt_id WHERE o.tenant_id = tenant AND o.operation_id = record)
    WHEN 'budget' THEN (SELECT task_id FROM budget WHERE tenant_id = tenant AND budget_id = record)
    WHEN 'reservation' THEN (SELECT a.task_id FROM reservation r JOIN attempt a ON a.tenant_id = r.tenant_id AND a.attempt_id = r.attempt_id WHERE r.tenant_id = tenant AND r.reservation_id = record)
    WHEN 'spend_challenge' THEN (SELECT task_id FROM spend_challenge WHERE tenant_id = tenant AND spend_id = record)
    WHEN 'artifact' THEN (SELECT task_id FROM artifact WHERE tenant_id = tenant AND artifact_id = record)
    WHEN 'authority_grant' THEN (SELECT a.task_id FROM authority_grant g JOIN attempt a ON a.tenant_id = g.tenant_id AND a.attempt_id = g.attempt_id WHERE g.tenant_id = tenant AND g.grant_id = record)
    -- An authority use is recorded against the operation it authorized.
    WHEN 'authority_use' THEN (SELECT a.task_id FROM provider_operation o JOIN attempt a ON a.tenant_id = o.tenant_id AND a.attempt_id = o.attempt_id WHERE o.tenant_id = tenant AND o.operation_id = record)
  END
$$;
-- +goose StatementEnd
ALTER TABLE audit_event DROP CONSTRAINT audit_event_record_kind_check;
ALTER TABLE durable_event DROP CONSTRAINT durable_event_record_kind_check;
ALTER TABLE outbox DROP CONSTRAINT outbox_record_kind_check;
ALTER TABLE audit_event ADD CONSTRAINT audit_event_record_kind_check CHECK (record_kind IN ('task','attempt','attention_request','provider_operation','harness_qualification','migration_pass','maintenance_claim','budget','reservation','spend_challenge','artifact','authority_use','authority_grant','agent','connection','connection_grant'));
ALTER TABLE durable_event ADD CONSTRAINT durable_event_record_kind_check CHECK (record_kind IN ('task','attempt','attention_request','provider_operation','harness_qualification','migration_pass','maintenance_claim','budget','reservation','spend_challenge','artifact','authority_use','authority_grant','agent','connection','connection_grant'));
ALTER TABLE outbox ADD CONSTRAINT outbox_record_kind_check CHECK (record_kind IN ('task','attempt','attention_request','provider_operation','harness_qualification','migration_pass','maintenance_claim','budget','reservation','spend_challenge','artifact','authority_use','authority_grant','agent','connection','connection_grant'));
ALTER TABLE connector_call DROP COLUMN exposure_seq;
ALTER TABLE authority_use DROP COLUMN exposure_seq;
DROP TABLE attempt_exposure;
