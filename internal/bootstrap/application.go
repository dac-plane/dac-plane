// Package bootstrap composes and owns the initial dac-plane process.
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dac-plane/dac-plane/internal/adapterwire"
	"github.com/dac-plane/dac-plane/internal/application"
	"github.com/dac-plane/dac-plane/internal/config"
	"github.com/dac-plane/dac-plane/internal/connectorgateway"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/ids"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/rfc3161"
	"github.com/dac-plane/dac-plane/internal/worker"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Application owns process-scoped resources for the modular monolith.
type Application struct {
	logger        *slog.Logger
	pool          *pgxpool.Pool
	adapters      *adapterwire.Registry
	worker        *worker.Worker
	gatewayTokens *connectorgateway.Tokens
	sealAnchors   rfc3161.Anchors
	owner         string
	// running is true while Run drives the process loop; liveness reports it.
	running   atomic.Bool
	closeOnce sync.Once
}

// New validates PostgreSQL connectivity and constructs the application. The
// worker resolves provider ports through the adapter registry: a provider's
// rows wait until its adapter connects to this replica (ADR-0008); the reaper
// and reconciler run from the start.
func New(ctx context.Context, cfg config.Config, logger *slog.Logger) (*Application, error) {
	if logger == nil {
		return nil, errors.New("logger is required")
	}

	connectContext, cancelConnect := context.WithTimeout(ctx, cfg.DatabaseConnectTimeout)
	defer cancelConnect()

	pool, err := store.Open(connectContext, cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}

	ownerID, err := ids.New[ids.Any]()
	if err != nil {
		pool.Close()
		return nil, err
	}
	adapters, err := adapterwire.NewRegistry(adapterwire.StoreResolver(pool), adapterwire.Options{
		Negotiated: func(ctx context.Context, registration contracts.ProviderRegistration, selected []contracts.Capability) error {
			return application.ReopenChannels(ctx, pool, registration, selected, time.Now().UTC())
		},
	})
	if err != nil {
		pool.Close()
		return nil, err
	}
	options := []func(*worker.Worker){worker.WithPorts(adapters), worker.WithClosedChannels(cfg.ClosedChannels)}
	var gatewayTokens *connectorgateway.Tokens
	if cfg.ConnectorGatewayURL != "" {
		gatewayTokens, err = connectorgateway.NewTokens([]byte(cfg.ConnectorGatewayKey))
		if err != nil {
			adapters.Close()
			pool.Close()
			return nil, err
		}
		options = append(options, worker.WithConnectorGateway(func(tenant ids.TenantID, attempt ids.AttemptID) *contracts.GatewayAccess {
			return gatewayTokens.Access(cfg.ConnectorGatewayURL, tenant, attempt)
		}))
	}
	var sealAnchors rfc3161.Anchors
	if len(cfg.SealingTSAURLs) == 0 {
		// A tenant that seals would never have a seal settle here: refuse to
		// serve rather than leave its approvals pending (ADR-0035).
		if err := refuseUnconfiguredSealing(connectContext, pool); err != nil {
			adapters.Close()
			pool.Close()
			return nil, err
		}
	} else {
		sealAnchors, err = readSealAnchors(cfg)
		if err != nil {
			adapters.Close()
			pool.Close()
			return nil, err
		}
		sealer, err := worker.NewSealer(cfg.SealingTSAURLs, sealAnchors)
		if err != nil {
			adapters.Close()
			pool.Close()
			return nil, err
		}
		options = append(options, worker.WithSealer(sealer))
	}
	dispatchWorker, err := worker.New(pool, logger.With("component", "worker"), nil, worker.DefaultConfig(), "dac-plane-"+ownerID.String(), options...)
	if err != nil {
		adapters.Close()
		pool.Close()
		return nil, err
	}

	return &Application{logger: logger, pool: pool, adapters: adapters, worker: dispatchWorker, gatewayTokens: gatewayTokens, sealAnchors: sealAnchors, owner: "dac-plane-" + ownerID.String()}, nil
}

// Adapters is the registry the adapter endpoint registers connections in.
func (application *Application) Adapters() *adapterwire.Registry {
	return application.adapters
}

// Run keeps the application alive until cancellation, driving fenced
// dispatch, reconciliation and claim takeover behind this composition root.
// It waits for in-flight work before returning so Close never races a query.
// A nil worker runs nothing; tests and future surfaces use that to skip
// dispatch without a pool.
func (application *Application) Run(ctx context.Context) error {
	application.logger.Info("dac-plane initialized", "worker_owner", application.owner)
	application.running.Store(true)
	defer application.running.Store(false)
	if application.worker != nil {
		workerDone := make(chan error, 1)
		go func() {
			workerDone <- application.worker.Run(ctx)
		}()
		<-ctx.Done()
		if err := <-workerDone; err != nil {
			application.logger.Error("worker stopped with an error", "error", err)
			return err
		}
	} else {
		<-ctx.Done()
	}
	application.logger.Info("dac-plane stopping")
	return nil
}

// Close releases process-scoped resources. It is safe to call more than once.
func (application *Application) Close() {
	application.closeOnce.Do(func() {
		if application.adapters != nil {
			application.adapters.Close()
		}
		application.pool.Close()
	})
}

// readSealAnchors reads the roots seals must chain to (ADR-0035).
func readSealAnchors(cfg config.Config) (rfc3161.Anchors, error) {
	data, err := os.ReadFile(cfg.SealingTrustAnchorsFile)
	if err != nil {
		return rfc3161.Anchors{}, errors.New("cannot read DAC_SEALING_TRUST_ANCHORS_FILE")
	}
	anchors, err := rfc3161.ParseAnchors(data)
	if err != nil {
		return rfc3161.Anchors{}, fmt.Errorf("DAC_SEALING_TRUST_ANCHORS_FILE: %w", err)
	}
	return anchors, nil
}

func refuseUnconfiguredSealing(ctx context.Context, pool *pgxpool.Pool) error {
	tenants, err := store.SealingTenants(ctx, pool)
	if err != nil || len(tenants) == 0 {
		return err
	}
	names := make([]string, len(tenants))
	for i, tenant := range tenants {
		names[i] = tenant.String()
	}
	return fmt.Errorf("tenants %s seal their connector approvals, but DAC_SEALING_TSA_URLS and DAC_SEALING_TRUST_ANCHORS_FILE are not configured", strings.Join(names, ", "))
}
