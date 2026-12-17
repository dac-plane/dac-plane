package postgres

import (
	"context"
	"encoding/json"

	"github.com/dac-plane/dac-plane/adapterkit/wire"
	"github.com/dac-plane/dac-plane/internal/ids"
)

const actionProposalSchemaVersion = 24

// InsertActionProposal stores the bound display evidence once. Its digest is
// checked by ingestion against the durable attention before this write.
func InsertActionProposal(ctx context.Context, u *UnitOfWork, tenant ids.TenantID, attention ids.AttentionID, proposal wire.ActionProposal) error {
	version, err := SchemaVersion(ctx, u)
	if err != nil {
		return err
	}
	if version < actionProposalSchemaVersion {
		return ErrSchemaUnavailable
	}
	body, err := json.Marshal(proposal)
	if err != nil {
		return err
	}
	inserted, err := insertReturning(ctx, u, `
		insert into attention_action_proposal (tenant_id, attention_id, proposal)
		values ($1, $2, $3::jsonb)`, tenant.String(), attention.String(), string(body))
	if err != nil || inserted {
		return err
	}
	stored, err := GetActionProposal(ctx, u, tenant, attention)
	if err != nil {
		return err
	}
	return sameJSON(stored, proposal)
}

// GetActionProposal returns the proposal when the schema and row exist.
func GetActionProposal(ctx context.Context, q Querier, tenant ids.TenantID, attention ids.AttentionID) (wire.ActionProposal, error) {
	var proposal wire.ActionProposal
	version, err := SchemaVersion(ctx, q)
	if err != nil {
		return proposal, err
	}
	if version < actionProposalSchemaVersion {
		return proposal, ErrNotFound
	}
	var content []byte
	err = q.QueryRow(ctx, `select proposal from attention_action_proposal where tenant_id=$1 and attention_id=$2`,
		tenant.String(), attention.String()).Scan(&content)
	if isNoRows(err) {
		return proposal, ErrNotFound
	}
	if err != nil {
		return proposal, err
	}
	if err := json.Unmarshal(content, &proposal); err != nil {
		return proposal, err
	}
	return proposal, proposal.Validate()
}

// ActionProposalsMigrated reports whether the schema stores action proposals.
// Before it does, no request can have one (ADR-0011).
func ActionProposalsMigrated(ctx context.Context, q Querier) (bool, error) {
	version, err := SchemaVersion(ctx, q)
	if err != nil {
		return false, err
	}
	return version >= actionProposalSchemaVersion, nil
}
