-- +goose Up
-- ADR-0035: RFC 3161 seals over the exact bytes of a grant as issued (A) and
-- of a connector result (C). The bytes are text, not jsonb, because the token
-- covers them exactly. A row starts pending and settles once, to sealed with
-- its token or to unsealed; after that it never changes.
CREATE TABLE authority_seal (
  tenant_id    uuid        NOT NULL,
  record_kind  text        NOT NULL CHECK (record_kind IN ('grant', 'connector_result')),
  record_id    uuid        NOT NULL,
  sealed_bytes text        NOT NULL CHECK (octet_length(sealed_bytes) <= 262144),
  digest       text        NOT NULL CHECK (digest ~ '^sha256:[0-9a-f]{64}$'),
  state        text        NOT NULL CHECK (state IN ('pending', 'sealed', 'unsealed')),
  token        bytea       CHECK (token IS NULL OR octet_length(token) BETWEEN 1 AND 65536),
  gen_time     timestamptz,
  created_at   timestamptz NOT NULL,
  settled_at   timestamptz CHECK (settled_at IS NULL OR settled_at >= created_at),
  grant_id     uuid GENERATED ALWAYS AS (CASE WHEN record_kind = 'grant' THEN record_id END) STORED,
  operation_id uuid GENERATED ALWAYS AS (CASE WHEN record_kind = 'connector_result' THEN record_id END) STORED,
  PRIMARY KEY (tenant_id, record_kind, record_id),
  CHECK ((state = 'sealed') = (token IS NOT NULL) AND (token IS NULL) = (gen_time IS NULL)),
  CHECK ((state = 'pending') = (settled_at IS NULL)),
  FOREIGN KEY (tenant_id, grant_id) REFERENCES authority_grant (tenant_id, grant_id),
  FOREIGN KEY (tenant_id, operation_id) REFERENCES connector_call (tenant_id, operation_id)
);

CREATE INDEX authority_seal_pending ON authority_seal (tenant_id, created_at) WHERE state = 'pending';

-- +goose StatementBegin
CREATE FUNCTION authority_seal_settles_once() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' OR OLD.state <> 'pending' OR NEW.state = 'pending'
     OR (NEW.tenant_id, NEW.record_kind, NEW.record_id, NEW.sealed_bytes, NEW.digest, NEW.created_at)
        IS DISTINCT FROM (OLD.tenant_id, OLD.record_kind, OLD.record_id, OLD.sealed_bytes, OLD.digest, OLD.created_at) THEN
    RAISE EXCEPTION 'dac_plane_immutable: % settles once', TG_TABLE_NAME;
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER authority_seal_settles_once
  BEFORE UPDATE OR DELETE ON authority_seal
  FOR EACH ROW EXECUTE FUNCTION authority_seal_settles_once();

-- Whether a tenant seals its connector approvals: off, best_effort or
-- required (ADR-0035). A tenant without a row seals nothing. Kept apart from
-- the authority policy so turning sealing on does not advance the policy's
-- generation and leaves every grant already issued valid.
CREATE TABLE tenant_sealing (
  tenant_id  uuid        PRIMARY KEY REFERENCES tenant (id),
  mode       text        NOT NULL CHECK (mode IN ('off', 'best_effort', 'required')),
  updated_at timestamptz NOT NULL
);

-- Trusted provisioning gains setting a tenant's sealing mode, recorded like
-- every other provisioning operation.
ALTER TABLE provisioning_change DROP CONSTRAINT provisioning_change_operation;
ALTER TABLE provisioning_change
  ADD CONSTRAINT provisioning_change_operation CHECK (operation IN ('create_tenant','create_principal','bind_identity','unbind_identity','grant_reader','revoke_reader','register_provider','bind_adapter','unbind_adapter','qualify_harness','set_policy','set_sealing'));

-- +goose Down
LOCK TABLE authority_seal, provisioning_change IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$ BEGIN
  IF EXISTS (SELECT FROM authority_seal) THEN
    RAISE EXCEPTION 'cannot downgrade while authority seals exist';
  END IF;
  IF EXISTS (SELECT 1 FROM provisioning_change WHERE operation = 'set_sealing') THEN
    RAISE EXCEPTION 'cannot downgrade while sealing mode changes exist';
  END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE provisioning_change DROP CONSTRAINT provisioning_change_operation;
ALTER TABLE provisioning_change
  ADD CONSTRAINT provisioning_change_operation CHECK (operation IN ('create_tenant','create_principal','bind_identity','unbind_identity','grant_reader','revoke_reader','register_provider','bind_adapter','unbind_adapter','qualify_harness','set_policy'));
DROP TABLE tenant_sealing;
DROP TABLE authority_seal;
DROP FUNCTION authority_seal_settles_once();
