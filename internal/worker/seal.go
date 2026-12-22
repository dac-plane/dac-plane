package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/rfc3161"
)

const (
	maxTimestampResponse = 64 << 10
	sealBatchLimit       = 50
)

// Sealer requests RFC 3161 tokens for pending seals (ADR-0035). The
// authorities are tried in order; the first verified token wins.
type Sealer struct {
	URLs    []string
	Anchors rfc3161.Anchors
	Client  *http.Client
}

// NewSealer builds a sealer for urls whose tokens must chain to anchors.
func NewSealer(urls []string, anchors rfc3161.Anchors) (*Sealer, error) {
	if len(urls) == 0 || anchors.Empty() {
		return nil, fmt.Errorf("sealer needs time-stamping authorities and trust anchors: %w", errInvalidConfig)
	}
	return &Sealer{URLs: urls, Anchors: anchors, Client: &http.Client{Timeout: 10 * time.Second}}, nil
}

// WithSealer makes the worker seal pending grants and connector results.
func WithSealer(s *Sealer) func(*Worker) {
	return func(w *Worker) { w.sealer = s }
}

// Stamp asks each authority in turn for a token over data and returns the
// first that verifies against the request and the anchors.
func (s *Sealer) Stamp(ctx context.Context, data []byte) (rfc3161.Seal, error) {
	return s.stamp(ctx, data, nil)
}

// errNoAuthority is a pass in which every authority has already failed.
var errNoAuthority = errors.New("every time-stamping authority failed in this pass")

// stamp is Stamp skipping the authorities in failed and adding to it each
// one that fails, so a pass pays for a slow or failing authority once rather
// than once per seal. A nil failed skips nothing and remembers nothing.
func (s *Sealer) stamp(ctx context.Context, data []byte, failed map[string]bool) (rfc3161.Seal, error) {
	var errs []error
	for _, url := range s.URLs {
		if failed[url] {
			continue
		}
		seal, err := s.stampOnce(ctx, url, data)
		if err == nil {
			return seal, nil
		}
		if failed != nil {
			failed[url] = true
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return rfc3161.Seal{}, errNoAuthority
	}
	return rfc3161.Seal{}, errors.Join(errs...)
}

func (s *Sealer) stampOnce(ctx context.Context, url string, data []byte) (rfc3161.Seal, error) {
	req, err := rfc3161.NewRequest(data)
	if err != nil {
		return rfc3161.Seal{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(req.DER))
	if err != nil {
		return rfc3161.Seal{}, err
	}
	httpReq.Header.Set("Content-Type", "application/timestamp-query")
	resp, err := s.Client.Do(httpReq)
	if err != nil {
		return rfc3161.Seal{}, fmt.Errorf("time-stamping authority unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return rfc3161.Seal{}, fmt.Errorf("time-stamping authority answered HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTimestampResponse+1))
	if err != nil {
		return rfc3161.Seal{}, err
	}
	if len(body) > maxTimestampResponse {
		return rfc3161.Seal{}, errors.New("time-stamping authority response too large")
	}
	return rfc3161.TokenFromResponse(body, req, data, s.Anchors)
}

// Seal runs one sealing pass over every tenant. Approvals are stamped
// before connector results, across all tenants, because an approval's grant
// expires while it waits and a result's seal only moves its upper bound. An
// authority that fails is not asked again in the same pass, and the pass ends
// once every authority has failed. A token is requested outside any
// transaction; the seal settles in its own short one. A seal another worker
// settled first, or that a best-effort call settled unsealed, is left as it
// is. A seal that cannot be stamped stays pending for the next pass.
func (w *Worker) Seal(ctx context.Context) error {
	if w.sealer == nil {
		return nil
	}
	tenants, err := store.ListTenants(ctx, w.pool)
	if err != nil {
		return err
	}
	var grants, results []store.Seal
	for _, tenant := range tenants {
		pending, err := store.ListPendingSeals(ctx, w.pool, tenant, sealBatchLimit)
		if err != nil {
			return err
		}
		for _, p := range pending {
			if p.Kind == store.SealGrant {
				grants = append(grants, p)
			} else {
				results = append(results, p)
			}
		}
	}
	failed := map[string]bool{}
	for _, p := range append(grants, results...) {
		if err := ctx.Err(); err != nil {
			return err
		}
		seal, err := w.sealer.stamp(ctx, p.Bytes, failed)
		if errors.Is(err, errNoAuthority) {
			w.logger.Warn("sealing pass stopped: every time-stamping authority failed")
			return nil
		}
		if err != nil {
			w.logger.Warn("seal not stamped yet", "tenant", p.Tenant.String(), "kind", string(p.Kind), "record", p.Record.String(), "error", err)
			continue
		}
		u, err := store.Begin(ctx, w.pool)
		if err != nil {
			return err
		}
		err = store.SettleSeal(ctx, u, p.Tenant, p.Kind, p.Record, store.SealSealed, seal.Token, seal.GenTime, time.Now().UTC())
		if errors.Is(err, store.ErrSealSettled) {
			_ = u.Rollback(ctx)
			continue
		}
		if err != nil {
			_ = u.Rollback(ctx)
			return err
		}
		if err := u.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}
