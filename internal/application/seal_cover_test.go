package application

import (
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/rfc3161"
	"github.com/dac-plane/dac-plane/internal/testsupport/tsatest"
)

func issuedGrant(t *testing.T) identity.AuthorityGrant {
	t.Helper()
	grant, _ := ids.New[ids.Grant]()
	tenant, _ := ids.New[ids.Tenant]()
	attempt, _ := ids.New[ids.Attempt]()
	provider, _ := ids.New[ids.Provider]()
	principal, _ := ids.New[ids.Principal]()
	operation, _ := ids.New[ids.Operation]()
	decision, _ := ids.New[ids.Decision]()
	now := time.Now().UTC().Truncate(time.Microsecond)
	return identity.AuthorityGrant{ID: grant, Tenant: tenant, Attempt: attempt, Provider: provider, GrantedBy: principal,
		Operation: operation, Decision: decision, Mode: identity.GrantAllowOnce, Action: "connector.create_comment",
		InputDigest: identity.DigestOf([]byte(`{"body":"hi"}`)), PolicyGeneration: 1, IssuedAt: now, ExpiresAt: now.Add(10 * time.Minute)}
}

func TestSealCoversOnlyTheGrantItWasIssuedFor(t *testing.T) {
	tsa := tsatest.New(t)
	grant := issuedGrant(t)
	body, err := GrantSealBytes(grant)
	if err != nil {
		t.Fatal(err)
	}
	seal := store.Seal{Bytes: body, Token: tsa.Token(t, body), State: store.SealSealed}

	if !sealCoversGrant(seal, grant, tsa.Anchors) {
		t.Fatal("a verified seal over the grant as issued was refused")
	}
	retired := grant
	retired.RetiredAt = grant.IssuedAt.Add(time.Minute)
	if !sealCoversGrant(seal, retired, tsa.Anchors) {
		t.Fatal("retiring the grant broke its seal")
	}
	if sealCoversGrant(seal, grant, rfc3161.Anchors{}) {
		t.Fatal("a seal was accepted without trust anchors")
	}
	if sealCoversGrant(seal, grant, tsatest.New(t).Anchors) {
		t.Fatal("a seal was accepted from an untrusted authority")
	}
	other := grant
	other.InputDigest = identity.DigestOf([]byte(`{"body":"something else"}`))
	if sealCoversGrant(seal, other, tsa.Anchors) {
		t.Fatal("a seal was accepted for a grant with another input")
	}
	another := grant
	another.ID, _ = ids.New[ids.Grant]()
	if sealCoversGrant(seal, another, tsa.Anchors) {
		t.Fatal("a seal was accepted for another grant")
	}
	moved := seal
	moved.Bytes = append(append([]byte(nil), seal.Bytes...), ' ')
	if sealCoversGrant(moved, grant, tsa.Anchors) {
		t.Fatal("a seal was accepted over bytes its token does not cover")
	}
}
