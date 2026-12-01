-- +goose Up
-- Exact, bounded approval evidence is separate from the public attention record.
CREATE TABLE attention_action_proposal (
  tenant_id    uuid  NOT NULL,
  attention_id uuid  NOT NULL,
  proposal     jsonb NOT NULL CHECK (jsonb_typeof(proposal) = 'object' AND octet_length(proposal::text) <= 131072),
  PRIMARY KEY (tenant_id, attention_id),
  FOREIGN KEY (tenant_id, attention_id) REFERENCES attention_request (tenant_id, attention_id)
);

CREATE TRIGGER attention_action_proposal_immutable
  BEFORE UPDATE OR DELETE ON attention_action_proposal
  FOR EACH ROW EXECUTE FUNCTION reject_mutation();

-- +goose Down
LOCK TABLE attention_action_proposal IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT FROM attention_action_proposal) THEN
    RAISE EXCEPTION 'cannot downgrade while attention action proposals exist';
  END IF;
END $$;
-- +goose StatementEnd
DROP TABLE attention_action_proposal;
