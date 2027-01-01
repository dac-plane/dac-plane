-- +goose Up
-- ADR-0036 follow-up 2 (#241): tenant rules on what an attempt has been
-- exposed to. NULL is a tenant with no rules, whose decisions do not change.
ALTER TABLE policy ADD COLUMN exposure jsonb CHECK (jsonb_typeof(exposure) = 'object');

-- Each connector decision records how the rules came out, beside the exposure
-- sequence number it read: the policy generation, each rule's mode, and the
-- permission with and without the rules. It names no source and holds no
-- content. NULL is a decision made before this migration.
ALTER TABLE authority_use ADD COLUMN exposure_decision jsonb CHECK (jsonb_typeof(exposure_decision) = 'object');
ALTER TABLE connector_call ADD COLUMN exposure_decision jsonb CHECK (jsonb_typeof(exposure_decision) = 'object');

ALTER TABLE authority_use DROP CONSTRAINT authority_use_reason_check;
ALTER TABLE authority_use ADD CONSTRAINT authority_use_reason_check CHECK (reason IS NULL OR reason IN ('no_grant', 'cross_tenant', 'wrong_attempt', 'wrong_audience', 'wrong_action', 'wrong_operation', 'input_mismatch', 'scope_mismatch', 'revoked', 'retired', 'not_yet_valid', 'expired', 'stale_generation', 'above_ceiling', 'denied_by_policy', 'hook_rejected', 'exposed'));

-- +goose Down
LOCK TABLE policy, authority_use, connector_call IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM policy WHERE exposure IS NOT NULL)
    OR EXISTS (SELECT 1 FROM authority_use WHERE exposure_decision IS NOT NULL OR reason = 'exposed')
    OR EXISTS (SELECT 1 FROM connector_call WHERE exposure_decision IS NOT NULL) THEN
    RAISE EXCEPTION 'cannot downgrade while exposure rules or their decisions exist';
  END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE authority_use DROP CONSTRAINT authority_use_reason_check;
ALTER TABLE authority_use ADD CONSTRAINT authority_use_reason_check CHECK (reason IS NULL OR reason IN ('no_grant', 'cross_tenant', 'wrong_attempt', 'wrong_audience', 'wrong_action', 'wrong_operation', 'input_mismatch', 'scope_mismatch', 'revoked', 'retired', 'not_yet_valid', 'expired', 'stale_generation', 'above_ceiling', 'denied_by_policy', 'hook_rejected'));
ALTER TABLE connector_call DROP COLUMN exposure_decision;
ALTER TABLE authority_use DROP COLUMN exposure_decision;
ALTER TABLE policy DROP COLUMN exposure;
