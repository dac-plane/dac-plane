-- +goose Up
-- 00022: agents can be suspended, and can name a billing account (ADR-0030, #191).
--
-- Additive: version 21 keeps serving. A suspended agent keeps its name, so the
-- name index now covers every agent that is not retired. The billing account
-- is fixed when the agent is created.

ALTER TABLE agent ADD COLUMN billing_account text
  CONSTRAINT agent_billing_account_check CHECK (billing_account ~ '^[A-Za-z0-9._:/-]{1,128}$');

CREATE TRIGGER agent_billing_account_immutable
  BEFORE UPDATE ON agent
  FOR EACH ROW WHEN (OLD.billing_account IS DISTINCT FROM NEW.billing_account)
  EXECUTE FUNCTION reject_mutation();

ALTER TABLE agent DROP CONSTRAINT agent_state_check;
ALTER TABLE agent ADD CONSTRAINT agent_state_check CHECK (state IN ('active', 'suspended', 'retired'));

DROP INDEX agent_active_name;
CREATE UNIQUE INDEX agent_active_name ON agent (tenant_id, name) WHERE state <> 'retired';

-- +goose Down
LOCK TABLE agent IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM agent WHERE state = 'suspended' OR billing_account IS NOT NULL) THEN
  RAISE EXCEPTION 'cannot downgrade while suspended agents or billing accounts exist';
 END IF;
END $$;
-- +goose StatementEnd
DROP INDEX agent_active_name;
CREATE UNIQUE INDEX agent_active_name ON agent (tenant_id, name) WHERE state = 'active';
ALTER TABLE agent DROP CONSTRAINT agent_state_check;
ALTER TABLE agent ADD CONSTRAINT agent_state_check CHECK (state IN ('active', 'retired'));
DROP TRIGGER agent_billing_account_immutable ON agent;
ALTER TABLE agent DROP COLUMN billing_account;
