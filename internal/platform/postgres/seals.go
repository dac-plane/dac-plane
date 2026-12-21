package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/dac-plane/dac-plane/internal/ids"
)

// sealSchemaVersion is the migration that adds authority_seal (ADR-0035).
const sealSchemaVersion = 25

// SealKind names the record a seal covers.
type SealKind string

const (
	SealGrant           SealKind = "grant"
	SealConnectorResult SealKind = "connector_result"
)

// SealState is where a seal stands. A seal starts pending and settles once.
type SealState string

const (
	SealPending  SealState = "pending"
	SealSealed   SealState = "sealed"
	SealUnsealed SealState = "unsealed"
)

// maxSealedBytes matches the column's limit.
const maxSealedBytes = 262144

// ErrSealSettled reports an attempt to settle a seal that already settled.
var ErrSealSettled = errors.New("seal already settled")

// Seal is one row of authority_seal: the exact bytes of a grant as issued or
// of a connector result, and, once sealed, the RFC 3161 token over them.
type Seal struct {
	Tenant    ids.TenantID
	Kind      SealKind
	Record    ids.AnyID
	Bytes     []byte
	State     SealState
	Token     []byte
	GenTime   time.Time
	CreatedAt time.Time
	SettledAt time.Time
}

// Digest is the sha256 digest of the sealed bytes in the schema's format.
func (s Seal) Digest() string {
	sum := sha256.Sum256(s.Bytes)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (s Seal) validate() error {
	switch {
	case s.Tenant.IsZero(), s.Record.IsZero():
		return errors.New("seal: tenant and record are required")
	case s.Kind != SealGrant && s.Kind != SealConnectorResult:
		return errors.New("seal: unknown record kind")
	case len(s.Bytes) == 0:
		return errors.New("seal: no bytes to seal")
	case len(s.Bytes) > maxSealedBytes:
		return errors.New("seal: sealed bytes exceed the stored limit")
	case !utf8.Valid(s.Bytes) || bytes.IndexByte(s.Bytes, 0) >= 0:
		// Stored as text so the bytes come back exactly; canonical JSON is
		// always valid UTF-8 without NUL.
		return errors.New("seal: sealed bytes must be UTF-8 text without NUL")
	case s.CreatedAt.IsZero():
		return errors.New("seal: created_at is required")
	}
	return nil
}

// SealsMigrated reports whether the schema stores seals. Before it does,
// sealing cannot be on (ADR-0011).
func SealsMigrated(ctx context.Context, q Querier) (bool, error) {
	version, err := SchemaVersion(ctx, q)
	if err != nil {
		return false, err
	}
	return version >= sealSchemaVersion, nil
}

// InsertPendingSeal records the bytes to seal in the caller's transaction,
// the one that writes the record itself. Repeating the same insert is a no-op;
// different bytes for the same record are ErrPayloadMismatch.
func InsertPendingSeal(ctx context.Context, u *UnitOfWork, s Seal) error {
	if err := s.validate(); err != nil {
		return err
	}
	ok, err := SealsMigrated(ctx, u)
	if err != nil {
		return err
	}
	if !ok {
		return ErrSchemaUnavailable
	}
	inserted, err := insertReturning(ctx, u, `
		insert into authority_seal (tenant_id, record_kind, record_id, sealed_bytes, digest, state, created_at)
		values ($1, $2, $3, $4, $5, 'pending', $6)`,
		s.Tenant.String(), string(s.Kind), s.Record.String(), string(s.Bytes), s.Digest(), s.CreatedAt)
	if err != nil || inserted {
		return err
	}
	stored, err := GetSeal(ctx, u, s.Tenant, s.Kind, s.Record)
	if err != nil {
		return err
	}
	if !bytes.Equal(stored.Bytes, s.Bytes) {
		return ErrPayloadMismatch
	}
	return nil
}

// SettleSeal moves a pending seal to sealed, with its token and genTime, or to
// unsealed, with neither. The caller verifies the token first. A seal that
// already settled returns ErrSealSettled and is left as it was.
func SettleSeal(ctx context.Context, u *UnitOfWork, tenant ids.TenantID, kind SealKind, record ids.AnyID, state SealState, token []byte, genTime, at time.Time) error {
	switch {
	case state == SealSealed && (len(token) == 0 || genTime.IsZero()):
		return errors.New("seal: sealed needs a token and its genTime")
	case state == SealUnsealed && (len(token) != 0 || !genTime.IsZero()):
		return errors.New("seal: unsealed carries no token")
	case state != SealSealed && state != SealUnsealed:
		return errors.New("seal: settle to sealed or unsealed")
	}
	var tok any
	var gen any
	if state == SealSealed {
		tok, gen = token, genTime
	}
	res, err := u.Exec(ctx, `
		update authority_seal set state = $4, token = $5, gen_time = $6, settled_at = $7
		where tenant_id = $1 and record_kind = $2 and record_id = $3 and state = 'pending'`,
		tenant.String(), string(kind), record.String(), string(state), tok, gen, at)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 1 {
		return nil
	}
	if _, err := GetSeal(ctx, u, tenant, kind, record); err != nil {
		return err
	}
	return ErrSealSettled
}

// GetSealForUpdate loads a seal and locks it until the transaction ends, so
// the gateway's check and a best-effort settle cannot interleave.
func GetSealForUpdate(ctx context.Context, u *UnitOfWork, tenant ids.TenantID, kind SealKind, record ids.AnyID) (Seal, error) {
	return getSeal(ctx, u, tenant, kind, record, " for update")
}

// GetSeal loads a seal. Before the migration there are none.
func GetSeal(ctx context.Context, q Querier, tenant ids.TenantID, kind SealKind, record ids.AnyID) (Seal, error) {
	return getSeal(ctx, q, tenant, kind, record, "")
}

func getSeal(ctx context.Context, q Querier, tenant ids.TenantID, kind SealKind, record ids.AnyID, suffix string) (Seal, error) {
	s := Seal{Tenant: tenant, Kind: kind, Record: record}
	ok, err := SealsMigrated(ctx, q)
	if err != nil {
		return s, err
	}
	if !ok {
		return s, ErrNotFound
	}
	var body, state string
	var genTime, settledAt *time.Time
	err = q.QueryRow(ctx, `
		select sealed_bytes, state, token, gen_time, created_at, settled_at from authority_seal
		where tenant_id = $1 and record_kind = $2 and record_id = $3`+suffix,
		tenant.String(), string(kind), record.String()).Scan(&body, &state, &s.Token, &genTime, &s.CreatedAt, &settledAt)
	if isNoRows(err) {
		return s, ErrNotFound
	}
	if err != nil {
		return s, err
	}
	s.Bytes, s.State = []byte(body), SealState(state)
	if genTime != nil {
		s.GenTime = genTime.UTC()
	}
	if settledAt != nil {
		s.SettledAt = settledAt.UTC()
	}
	s.CreatedAt = s.CreatedAt.UTC()
	return s, nil
}

// ListPendingSeals returns up to limit pending seals, oldest first, for the
// worker that requests their tokens after commit.
func ListPendingSeals(ctx context.Context, q Querier, tenant ids.TenantID, limit int) ([]Seal, error) {
	ok, err := SealsMigrated(ctx, q)
	if err != nil || !ok {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		select record_kind, record_id, sealed_bytes, created_at from authority_seal
		where tenant_id = $1 and state = 'pending' order by record_kind = 'grant' desc, created_at limit $2`, tenant.String(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Seal
	for rows.Next() {
		var kind, record, body string
		s := Seal{Tenant: tenant, State: SealPending}
		if err := rows.Scan(&kind, &record, &body, &s.CreatedAt); err != nil {
			return nil, err
		}
		id, err := ids.Parse[ids.Any](record)
		if err != nil {
			return nil, err
		}
		s.Kind, s.Record, s.Bytes, s.CreatedAt = SealKind(kind), id, []byte(body), s.CreatedAt.UTC()
		out = append(out, s)
	}
	return out, rows.Err()
}

// SealingMode is whether a tenant seals its connector approvals (ADR-0035).
type SealingMode string

const (
	SealingOff        SealingMode = "off"
	SealingBestEffort SealingMode = "best_effort"
	SealingRequired   SealingMode = "required"
)

// SealingModes lists the modes a tenant may choose.
func SealingModes() []SealingMode {
	return []SealingMode{SealingOff, SealingBestEffort, SealingRequired}
}

// Valid reports whether m is one of SealingModes.
func (m SealingMode) Valid() bool {
	return m == SealingOff || m == SealingBestEffort || m == SealingRequired
}

// GetSealingMode returns the tenant's sealing mode. A tenant with no setting,
// or a schema that does not store seals yet, seals nothing.
func GetSealingMode(ctx context.Context, q Querier, tenant ids.TenantID) (SealingMode, error) {
	ok, err := SealsMigrated(ctx, q)
	if err != nil || !ok {
		return SealingOff, err
	}
	var mode string
	err = q.QueryRow(ctx, `select mode from tenant_sealing where tenant_id = $1`, tenant.String()).Scan(&mode)
	if isNoRows(err) {
		return SealingOff, nil
	}
	if err != nil {
		return SealingOff, err
	}
	return SealingMode(mode), nil
}

// SealingTenants lists the tenants whose sealing mode is not off. Before the
// schema stores sealing modes, there are none.
func SealingTenants(ctx context.Context, q Querier) ([]ids.TenantID, error) {
	ok, err := SealsMigrated(ctx, q)
	if err != nil || !ok {
		return nil, err
	}
	rows, err := q.Query(ctx, `select tenant_id::text from tenant_sealing where mode <> 'off' order by tenant_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tenants []ids.TenantID
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		tenant, err := ids.Parse[ids.Tenant](text)
		if err != nil {
			return nil, err
		}
		tenants = append(tenants, tenant)
	}
	return tenants, rows.Err()
}

// ProvisionSetSealing records trusted provisioning changing a tenant's
// sealing mode.
const ProvisionSetSealing ProvisioningOperation = "set_sealing"

// SetSealingMode records the tenant's sealing mode and reports whether it
// changed. It does not touch the authority policy, so grants already issued
// stay valid.
func SetSealingMode(ctx context.Context, u *UnitOfWork, tenant ids.TenantID, mode SealingMode, at time.Time) (bool, error) {
	if tenant.IsZero() || !mode.Valid() {
		return false, errors.New("sealing: a tenant and a mode of off, best_effort or required are required")
	}
	ok, err := SealsMigrated(ctx, u)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, ErrSchemaUnavailable
	}
	// A tenant without a row is already off, so off only changes a row
	// that says otherwise.
	tag, err := u.Exec(ctx, `
		insert into tenant_sealing (tenant_id, mode, updated_at)
		select $1, $2, $3 where $2 <> 'off'
		on conflict (tenant_id) do update set mode = excluded.mode, updated_at = excluded.updated_at
		where tenant_sealing.mode is distinct from excluded.mode`,
		tenant.String(), string(mode), at)
	if err == nil && mode == SealingOff {
		tag, err = u.Exec(ctx, `
			update tenant_sealing set mode = 'off', updated_at = $2
			where tenant_id = $1 and mode <> 'off'`,
			tenant.String(), at)
	}
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
