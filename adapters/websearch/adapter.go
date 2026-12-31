// Package websearchadapter implements the connector role with one read-only
// tool, web_search, answered by the search provider the operator configures.
// The provider needs no user account, so an owner's consent is a confirmation
// page this adapter serves (ADR-0040), and there is no credential to hold.
package websearchadapter

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit"
	"github.com/dac-plane/dac-plane/adapterkit/wire"
)

var (
	uuid  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	proof = regexp.MustCompile(`^[A-Za-z0-9_-]{32,128}$`)
)

// Config is what one adapter process serves: a tenant's registration of this
// provider, the page its owners confirm on, and the search provider.
type Config struct {
	Store                *Store
	TenantID, ProviderID string
	// ConfirmURL is the public URL of the page Confirm serves. ReturnURL is
	// the surface page the owner goes back to; without it the page answers
	// with the proof as JSON.
	ConfirmURL, ReturnURL string
	Searcher              Searcher
}

// Adapter answers connector requests for one tenant.
type Adapter struct {
	cfg Config
	// mu guards active and orders each call's durable record against its
	// cancellation, so a query is sent at most once per operation.
	mu     sync.Mutex
	active map[string]context.CancelFunc
}

// New checks cfg and returns an adapter for it.
func New(cfg Config) (*Adapter, error) {
	if cfg.Store == nil || cfg.Searcher == nil {
		return nil, errors.New("a state store and a search provider are required")
	}
	if !uuid.MatchString(cfg.TenantID) || !uuid.MatchString(cfg.ProviderID) {
		return nil, errors.New("tenant and provider must be UUIDv7 identities")
	}
	if !safeURL(cfg.ConfirmURL) {
		return nil, errors.New("the confirmation URL must use HTTPS, or HTTP on loopback, without credentials, query or fragment")
	}
	if cfg.ReturnURL != "" && !safeURL(cfg.ReturnURL) {
		return nil, errors.New("the return URL must use HTTPS, or HTTP on loopback, without credentials, query or fragment")
	}
	return &Adapter{cfg: cfg, active: map[string]context.CancelFunc{}}, nil
}

// safeURL accepts an absolute HTTPS URL, or HTTP on a loopback host. Paths and
// parameters are appended to it, so even an empty query or fragment is refused.
func safeURL(raw string) bool {
	if strings.ContainsAny(raw, "?#") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	host := u.Hostname()
	return u.Scheme == "https" || (u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1"))
}

func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func random() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // never fails (crypto/rand)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// strict decodes exactly one JSON value with no unknown fields.
func strict(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

func accepted(r wire.Request, value any) (wire.Reply, error) {
	raw, err := json.Marshal(value)
	return wire.Reply{Operation: r.Operation, Delivery: r.Delivery, Outcome: wire.OutcomeOK, Durability: wire.DurabilityAccepted, Result: raw}, err
}

// refused is a request this adapter did not act on.
func refused(r wire.Request, code string) (wire.Reply, error) {
	return failure(r, wire.DurabilityRejected, code), nil
}

// unknown is a request whose outcome this adapter cannot state now.
func unknown(r wire.Request, code string) (wire.Reply, error) {
	return failure(r, wire.DurabilityUnknown, code), nil
}

func failure(r wire.Request, durability, code string) wire.Reply {
	return wire.Reply{Operation: r.Operation, Delivery: r.Delivery, Outcome: wire.OutcomeFailed, Durability: durability,
		Failure: &wire.Failure{Code: code, Message: "connector request could not be completed"}}
}

// Send answers one connector request.
func (a *Adapter) Send(ctx context.Context, r wire.Request) (wire.Reply, error) {
	if r.Tenant != a.cfg.TenantID {
		return refused(r, wire.FailureUnauthorized)
	}
	if r.Role != wire.RoleConnector {
		return refused(r, wire.FailureUnknownOperation)
	}
	if ctx.Err() != nil {
		return unknown(r, wire.FailureCancelled)
	}
	switch r.Method {
	case "list_tools":
		return accepted(r, catalogue)
	case "call_tool":
		return a.call(ctx, r)
	case "read_call":
		return a.readCall(r)
	case "begin_authorization":
		return a.begin(r)
	case "complete_authorization":
		return a.complete(r)
	case "revoke_connection":
		return a.revoke(r)
	}
	return refused(r, wire.FailureUnknownOperation)
}

// Subscribe returns a stream with no events: every outcome is a reply.
func (a *Adapter) Subscribe(context.Context, wire.Cursor) (adapterkit.Stream, error) {
	return emptyStream{}, nil
}

type emptyStream struct{}

func (emptyStream) Next(ctx context.Context) (wire.StreamFrame, error) {
	<-ctx.Done()
	return wire.StreamFrame{}, ctx.Err()
}

func (emptyStream) Close() error { return nil }

func sameDigest(stored, value string) bool {
	return stored != "" && subtle.ConstantTimeCompare([]byte(stored), []byte(digest([]byte(value)))) == 1
}

func trimSlash(raw string) string { return strings.TrimRight(raw, "/") }

func expired(at time.Time) bool { return !time.Now().Before(at) }
