package application

import (
	"bytes"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
)

func TestGrantSealBytesCoverTheGrantAsIssued(t *testing.T) {
	grantID, _ := ids.New[ids.Grant]()
	tenant, _ := ids.New[ids.Tenant]()
	attempt, _ := ids.New[ids.Attempt]()
	provider, _ := ids.New[ids.Provider]()
	principal, _ := ids.New[ids.Principal]()
	operation, _ := ids.New[ids.Operation]()
	issued := identity.AuthorityGrant{
		ID: grantID, Tenant: tenant, Attempt: attempt, Provider: provider, GrantedBy: principal, Operation: operation, Mode: identity.GrantAllowOnce, Action: "connector.call",
		PolicyGeneration: 3, IssuedAt: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
		ExpiresAt: time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC),
	}
	before, err := GrantSealBytes(issued)
	if err != nil {
		t.Fatal(err)
	}
	used := issued
	used.RetiredAt = issued.IssuedAt.Add(time.Minute)
	used.RevokedAt = issued.IssuedAt.Add(2 * time.Minute)
	after, err := GrantSealBytes(used)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("retiring or revoking a grant changed its sealed bytes:\n%s\n%s", before, after)
	}
	if bytes.Contains(after, []byte("retired_at")) || bytes.Contains(after, []byte("revoked_at")) {
		t.Fatalf("sealed bytes carry later state: %s", after)
	}
	if !bytes.Contains(before, []byte(grantID.String())) {
		t.Fatalf("sealed bytes do not name the grant: %s", before)
	}
}
