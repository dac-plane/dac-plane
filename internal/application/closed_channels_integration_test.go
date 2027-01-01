//go:build integration

package application_test

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/adapterwire"
	"github.com/dac-plane/dac-plane/internal/application"
	"github.com/dac-plane/dac-plane/internal/contracts"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
	store "github.com/dac-plane/dac-plane/internal/platform/postgres"
	"github.com/dac-plane/dac-plane/internal/simulator"
	"github.com/dac-plane/dac-plane/internal/testsupport/wiretest"
	"github.com/dac-plane/dac-plane/internal/worker"
)

var (
	mediated  = []contracts.Capability{contracts.CapabilitySourcesMediated}
	noNetwork = []contracts.Capability{contracts.CapabilityNetworkNone}
	allStated = identity.ClosedChannels{
		identity.ChannelHostedModelTools: identity.EvidenceProbed, identity.ChannelLocalExecution: identity.EvidenceDeclared,
		identity.ChannelHostEgress: identity.EvidenceProbed, identity.ChannelEnvironmentNetwork: identity.EvidenceProbed,
	}
)

func offering(capabilities []contracts.Capability) contracts.Lifecycle {
	return contracts.Lifecycle{Phase: contracts.PhaseHello, Versions: []uint32{1}, Offered: capabilities}
}

// startWith provisions and starts a submitted attempt through adapters that
// offer the given capabilities, with the operator's stated closed channels.
func (f *fixture) startWith(t *testing.T, s application.Submission, stated identity.ClosedChannels, environmentOffers, runtimeOffers []contracts.Capability) *simulator.Runtime {
	t.Helper()
	runtime, err := simulator.NewRuntime(simulator.Config{Tenant: f.tenant, Provider: f.provider, Hello: offering(runtimeOffers)}, simulator.RuntimeScenario{
		Operations: map[ids.OperationID]simulator.RuntimeOp{s.Operation.ID: {Reply: simulator.Accepted(nil), Effect: simulator.TurnStarted}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.OutboxReadyDispatch(f.ctx, f.pool, f.tenant, time.Now().UTC().Add(time.Second), 0)
	if err != nil {
		t.Fatal(err)
	}
	operations := map[ids.OperationID]simulator.EnvironmentOp{}
	for _, row := range rows {
		if body, err := worker.ParseDispatchBody(row.Payload); err == nil && body.Method == contracts.MethodProvision {
			operations[body.Operation] = simulator.EnvironmentOp{Reply: simulator.Accepted(nil), Effect: simulator.EnvironmentProvisioned}
		}
	}
	environment, err := simulator.NewEnvironment(simulator.Config{Tenant: f.tenant, Provider: f.environmentProvider, Hello: offering(environmentOffers)}, simulator.EnvironmentScenario{Operations: operations})
	if err != nil {
		t.Fatal(err)
	}
	w, err := worker.New(f.pool, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, worker.DefaultConfig(), "closed-channels",
		wiretest.Ports(t, f.pool, f.tenant, map[ids.ProviderID]contracts.Port{f.environmentProvider: environment, f.provider: runtime}), worker.WithClosedChannels(stated))
	if err != nil {
		t.Fatal(err)
	}
	for _, pass := range []func(context.Context) error{w.Tick, w.Observe, w.Tick} {
		if err := pass(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.Ledger().Deliveries(s.Operation.ID) != 1 {
		t.Fatalf("the start was delivered %d times, want once", runtime.Ledger().Deliveries(s.Operation.ID))
	}
	return runtime
}

// unknownChannels lists the channels still on the attempt's unknown list.
func unknownChannels(rows []store.Exposure) []store.ExposureChannelName {
	var out []store.ExposureChannelName
	for _, r := range store.CurrentExposure(rows) {
		if r.Kind == store.ExposureChannel {
			out = append(out, r.Channel)
		}
	}
	slices.Sort(out)
	return out
}

func evidenceOf(rows []store.Exposure) map[store.ExposureChannelName]identity.ChannelEvidence {
	out := map[store.ExposureChannelName]identity.ChannelEvidence{}
	for _, r := range rows {
		if r.Evidence != "" {
			out[r.Channel] = r.Evidence
		}
	}
	return out
}

// TestChannelClosesOnlyWithConfigurationAndCapability covers #242: neither the
// operator's configuration nor the adapter's capability closes a channel
// alone, and the brief, sandbox reads and host egress never close.
func TestChannelClosesOnlyWithConfigurationAndCapability(t *testing.T) {
	t.Parallel()
	every := []store.ExposureChannelName{store.ChannelEnvironmentNetwork, store.ChannelHostEgress, store.ChannelHostedModelTools, store.ChannelLocalExecution, store.ChannelSandboxReads}
	for name, tc := range map[string]struct {
		stated               identity.ClosedChannels
		environment, runtime []contracts.Capability
		unknown              []store.ExposureChannelName
		evidence             int
	}{
		"capabilities alone":                  {nil, noNetwork, mediated, every, 0},
		"configuration alone, an earlier kit": {allStated, nil, nil, every, 1},
		"both":                                {allStated, noNetwork, mediated, []store.ExposureChannelName{store.ChannelHostEgress, store.ChannelSandboxReads}, 4},
		"one channel stated": {identity.ClosedChannels{identity.ChannelHostedModelTools: identity.EvidenceDeclared}, noNetwork, mediated,
			[]store.ExposureChannelName{store.ChannelEnvironmentNetwork, store.ChannelHostEgress, store.ChannelLocalExecution, store.ChannelSandboxReads}, 1},
		"runtime covers only its own channels": {allStated, nil, mediated, []store.ExposureChannelName{store.ChannelEnvironmentNetwork, store.ChannelHostEgress, store.ChannelSandboxReads}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, lifecycle.HarnessLive)
			s := f.submit(t, f.submitCommand("closed"))
			f.startWith(t, s, tc.stated, tc.environment, tc.runtime)
			rows := listExposure(t, f, s.Attempt.ID)
			wantStartExposure(t, rows)
			if got := unknownChannels(rows); !slices.Equal(got, tc.unknown) {
				t.Fatalf("unknown channels = %v, want %v", got, tc.unknown)
			}
			evidence := evidenceOf(rows)
			if len(evidence) != tc.evidence {
				t.Fatalf("recorded evidence = %v, want %d channels", evidence, tc.evidence)
			}
			for channel, e := range evidence {
				if e != tc.stated[identity.ExposureChannel(channel)] {
					t.Errorf("%s evidence = %s, want %s", channel, e, tc.stated[identity.ExposureChannel(channel)])
				}
			}
			if !slices.ContainsFunc(store.CurrentExposure(rows), func(r store.Exposure) bool { return r.Kind == store.ExposureBrief }) {
				t.Fatal("the brief left the unknown list")
			}
		})
	}
}

// TestConnectionWithoutTheCapabilityReopensChannels: an adapter that connects
// without the capability may serve the attempt from now on, so its channels
// are unknown again, for good.
func TestConnectionWithoutTheCapabilityReopensChannels(t *testing.T) {
	t.Parallel()
	f := newFixture(t, lifecycle.HarnessLive)
	s := f.submit(t, f.submitCommand("reopen"))
	f.startWith(t, s, allStated, noNetwork, mediated)
	before := len(listExposure(t, f, s.Attempt.ID))
	registration := contracts.ProviderRegistration{Tenant: f.tenant, Provider: f.provider, Role: contracts.RoleRuntime}
	reopen := func(registration contracts.ProviderRegistration, selected []contracts.Capability) []store.Exposure {
		t.Helper()
		if err := application.ReopenChannels(f.ctx, f.pool, registration, selected, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		return listExposure(t, f, s.Attempt.ID)
	}
	if rows := reopen(registration, mediated); len(rows) != before {
		t.Fatalf("a capable connection reopened channels: %+v", rows[before:])
	}
	other := registration
	other.Provider = mustID[ids.Provider](t)
	if rows := reopen(other, nil); len(rows) != before {
		t.Fatalf("another provider's connection reopened channels: %+v", rows[before:])
	}
	// The environment keeps its own closed channel.
	want := []store.ExposureChannelName{store.ChannelHostEgress, store.ChannelHostedModelTools, store.ChannelLocalExecution, store.ChannelSandboxReads}
	for range 2 {
		if rows := reopen(registration, nil); len(rows) != before+2 || !slices.Equal(unknownChannels(rows), want) {
			t.Fatalf("after an incapable connection = %+v, want %v unknown once", rows[before:], want)
		}
	}
	// Even a send that counts as the first again does not close them.
	u, err := store.Begin(f.ctx, f.pool)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = u.Rollback(f.ctx) }()
	if _, err := store.GetAttemptForUpdate(f.ctx, u, f.tenant, s.Attempt.ID); err != nil {
		t.Fatal(err)
	}
	port := wiretest.For(t, f.pool).Registry.Port(f.tenant, f.provider, contracts.RoleRuntime)
	if required, err := application.CloseChannels(f.ctx, u, f.tenant, s.Attempt.ID, contracts.RoleRuntime, port, allStated, true, time.Now().UTC()); err != nil || required != "" {
		t.Fatalf("CloseChannels() after reopening = %q, %v", required, err)
	}
	if rows, err := store.ListExposure(f.ctx, u, f.tenant, s.Attempt.ID); err != nil || len(rows) != before+2 {
		t.Fatalf("a retried send recorded %+v, %v", rows[before:], err)
	}
}

// TestEndpointReopensChannelsBeforeReady joins the two: the adapter is ready
// only once the reopened channels are committed.
func TestEndpointReopensChannelsBeforeReady(t *testing.T) {
	t.Parallel()
	f := newFixture(t, lifecycle.HarnessLive)
	s := f.submit(t, f.submitCommand("reopen-endpoint"))
	f.startWith(t, s, allStated, noNetwork, mediated)
	replacement := wiretest.Start(t, f.pool, adapterwire.Options{
		Negotiated: func(ctx context.Context, registration contracts.ProviderRegistration, selected []contracts.Capability) error {
			return application.ReopenChannels(ctx, f.pool, registration, selected, time.Now().UTC())
		},
	})
	earlier := f.runtime(t, s.Operation.ID)
	replacement.Serve(t, f.tenant, f.provider, earlier)
	if got := unknownChannels(listExposure(t, f, s.Attempt.ID)); !slices.Contains(got, store.ChannelHostedModelTools) || !slices.Contains(got, store.ChannelLocalExecution) || slices.Contains(got, store.ChannelEnvironmentNetwork) {
		t.Fatalf("unknown channels once the earlier adapter is connected = %v", got)
	}
}

// TestSchema27KeepsEveryChannelUnknown: a binary rolled before its migration
// serves the start and closes nothing.
func TestSchema27KeepsEveryChannelUnknown(t *testing.T) {
	t.Parallel()
	f := newFixtureAtVersion(t, lifecycle.HarnessLive, 27)
	s := f.submit(t, f.submitCommand("closed-schema-27"))
	f.startWith(t, s, allStated, noNetwork, mediated)
	if rows := listExposure(t, f, s.Attempt.ID); len(rows) != 6 {
		t.Fatalf("exposure on schema 27 = %+v, want only the start rows", rows)
	}
	if err := application.ReopenChannels(f.ctx, f.pool, contracts.ProviderRegistration{Tenant: f.tenant, Provider: f.provider, Role: contracts.RoleRuntime}, nil, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

// TestAnswersGoOnlyWhereTheChannelStaysClosed: an adapter without the
// capability may already be connected when the channel closes, which the
// endpoint's check cannot see. An answer then goes to a connection with the
// capability, or reopens the channel when none is left.
func TestAnswersGoOnlyWhereTheChannelStaysClosed(t *testing.T) {
	t.Parallel()
	for name, capableLeft := range map[string]bool{"a capable connection is left": true, "only an incapable one is left": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, lifecycle.HarnessLive)
			s := f.submit(t, f.submitCommand("closed-answer"))
			started := f.startWith(t, s, allStated, noNetwork, mediated)
			if got := f.ingest(t, f.event(started, s, 1, simulator.RowsFrame(false, row(1, contracts.EntryRuntimeStarted, contracts.RuntimeStarted{NativeRef: "closed-answer"})))); got.Applied != 1 {
				t.Fatalf("start ingestion = %+v", got)
			}
			f.raise(t, started, s, 2, approval("a-1", f.at.Add(time.Hour)))
			f.propose(t, "a-1", approvalInput)
			f.decide(t, f.decideCommand("d-1", f.attention(t, s), lifecycle.DecisionDeny))

			steerable := func(offers []contracts.Capability) *simulator.Runtime {
				rt, err := simulator.NewRuntime(simulator.Config{Tenant: f.tenant, Provider: f.provider, Hello: offering(offers)}, simulator.RuntimeScenario{
					Operations: map[ids.OperationID]simulator.RuntimeOp{s.Operation.ID: {Reply: simulator.Accepted(nil), Effect: simulator.TurnSteered}},
				})
				if err != nil {
					t.Fatal(err)
				}
				return rt
			}
			incapable, capable := steerable(nil), steerable(mediated)
			wire := wiretest.For(t, f.pool)
			wire.Serve(t, f.tenant, f.provider, incapable)
			if capableLeft {
				wire.Connect(t, wire.Bind(t, f.tenant, f.provider, contracts.RoleRuntime, nil), f.provider, capable)
				for deadline := time.Now().Add(10 * time.Second); wire.Registry.Connections(f.tenant, f.provider, contracts.RoleRuntime) != 2; time.Sleep(5 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal("the second adapter never connected")
					}
				}
			}
			w, err := worker.New(f.pool, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, worker.DefaultConfig(), "closed-answer", worker.WithPorts(wire.Registry), worker.WithClosedChannels(allStated))
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Tick(f.ctx); err != nil {
				t.Fatal(err)
			}
			if delivered := f.attention(t, s); delivered.State != lifecycle.AttentionDelivered {
				t.Fatalf("the answer is %s, want delivered", delivered.State)
			}
			toCapable, toIncapable := len(capable.Ledger().Sent()), len(incapable.Ledger().Sent())
			closed := !slices.Contains(unknownChannels(listExposure(t, f, s.Attempt.ID)), store.ChannelHostedModelTools)
			if capableLeft && (toCapable != 1 || toIncapable != 0 || !closed) || !capableLeft && (toIncapable != 1 || closed) {
				t.Fatalf("capable got %d sends, incapable %d, channel closed %v", toCapable, toIncapable, closed)
			}
		})
	}
}

// lostPort is a connection that closes between the send marker and the send.
type lostPort struct{ contracts.Port }

func (p lostPort) Requiring(capability contracts.Capability) contracts.Port {
	if scoped, ok := p.Port.(contracts.CapabilityScoped); !ok || scoped.Requiring(capability) == nil {
		return nil
	}
	return p
}

func (lostPort) Send(context.Context, contracts.Request) (contracts.Reply, error) {
	return contracts.Reply{}, contracts.ErrNotDelivered
}

// TestUndeliveredStartReachesAReplacementWithoutTheCapability: the adapter that
// closed the channels is gone before the start reached it, and its replacement
// connected before that closure was committed, so the endpoint's check missed
// it. The retry reopens the channels and starts the attempt.
func TestUndeliveredStartReachesAReplacementWithoutTheCapability(t *testing.T) {
	t.Parallel()
	f := newFixture(t, lifecycle.HarnessLive)
	s := f.submit(t, f.submitCommand("closed-start-retry"))
	f.dispatchPendingEnvironments(t)
	tick := func(ports func(*worker.Worker)) {
		t.Helper()
		w, err := worker.New(f.pool, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, worker.DefaultConfig(), "closed-start-retry", ports, worker.WithClosedChannels(allStated))
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Tick(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	hostedToolsClosed := func() bool {
		return !slices.Contains(unknownChannels(listExposure(t, f, s.Attempt.ID)), store.ChannelHostedModelTools)
	}
	runtime := func(offers []contracts.Capability) *simulator.Runtime {
		rt, err := simulator.NewRuntime(simulator.Config{Tenant: f.tenant, Provider: f.provider, Hello: offering(offers)}, simulator.RuntimeScenario{
			Operations: map[ids.OperationID]simulator.RuntimeOp{s.Operation.ID: {Reply: simulator.Accepted(nil), Effect: simulator.TurnStarted}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return rt
	}

	tick(wiretest.Wrap(t, f.pool, f.tenant, f.provider, runtime(mediated), func(port contracts.Port) contracts.Port { return lostPort{port} }))
	if !hostedToolsClosed() {
		t.Fatal("the undelivered start did not close the channel")
	}
	replacement := runtime(nil)
	tick(wiretest.Ports(t, f.pool, f.tenant, map[ids.ProviderID]contracts.Port{f.provider: replacement}))
	if got := replacement.Ledger().Deliveries(s.Operation.ID); got != 1 || hostedToolsClosed() {
		t.Fatalf("the replacement got %d starts, channel closed %v; want one start and the channel unknown", got, hostedToolsClosed())
	}
}
