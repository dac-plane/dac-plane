package kubeenvironment

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit"
	"github.com/dac-plane/dac-plane/adapterkit/conformance"
	journal "github.com/dac-plane/dac-plane/adapterkit/environmentjournal"
	"github.com/dac-plane/dac-plane/adapterkit/wire"
)

const (
	tenantID    = "01a18301-0000-7000-8000-000000000011"
	attemptID   = "01a18301-0000-7000-8000-000000000012"
	provisionID = "01a18301-0000-7000-8000-000000000013"
	stopID      = "01a18301-0000-7000-8000-000000000014"
	deliveryID  = "01a18301-0000-7000-8000-000000000015"
)

type fakeCluster struct {
	mu                   sync.Mutex
	t                    *testing.T
	policy, pod, service object
	creates              int
	ready, terminating   bool
	loseCreateReply      bool
}

func (f *fakeCluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer kubernetes-test-token" {
		f.t.Error("cluster request omitted its scoped credential")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	parts := strings.Split(r.URL.Path, "/")
	if strings.HasSuffix(r.URL.Path, "/networkpolicies/default-deny") {
		_, _ = w.Write([]byte(`{"spec":{"podSelector":{},"policyTypes":["Ingress","Egress"]}}`))
		return
	}
	var target *object
	switch {
	case strings.Contains(r.URL.Path, "/networkpolicies"):
		target = &f.policy
	case strings.Contains(r.URL.Path, "/pods"):
		target = &f.pod
	case strings.Contains(r.URL.Path, "/services"):
		target = &f.service
	default:
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		if *target == nil {
			http.NotFound(w, r)
			return
		}
		if target == &f.pod && f.ready {
			f.pod["status"] = object{"phase": "Running", "conditions": []object{{"type": "Ready", "status": "True"}}}
		}
		if target == &f.pod && f.terminating {
			f.pod["metadata"].(map[string]any)["deletionTimestamp"] = time.Now().UTC()
		}
	case http.MethodPost:
		if *target != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if target == &f.pod && f.policy == nil {
			f.t.Error("pod was created before its network policy")
		}
		if err := json.NewDecoder(r.Body).Decode(target); err != nil {
			f.t.Error(err)
			w.WriteHeader(400)
			return
		}
		(*target)["metadata"].(map[string]any)["uid"] = parts[len(parts)-1] + "-uid"
		if target == &f.pod {
			f.creates++
			f.terminating = false
			if f.loseCreateReply {
				f.loseCreateReply = false
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusCreated)
	case http.MethodDelete:
		if *target == nil {
			http.NotFound(w, r)
			return
		}
		var deleteOptions struct {
			Preconditions struct{ UID string } `json:"preconditions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&deleteOptions); err != nil || deleteOptions.Preconditions.UID != (*target)["metadata"].(map[string]any)["uid"] {
			f.t.Errorf("delete lacked its UID precondition: %+v %v", deleteOptions, err)
		}
		if target == &f.pod {
			f.terminating = true
		} else {
			*target = nil
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	_ = json.NewEncoder(w).Encode(*target)
}

func kubernetesFixture(t *testing.T) (*fakeCluster, func() (*Adapter, *journal.Store)) {
	t.Helper()
	cluster := &fakeCluster{t: t}
	server := httptest.NewTLSServer(cluster)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("kubernetes-test-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() (*Adapter, *journal.Store) {
		t.Helper()
		store, err := journal.Open(filepath.Join(dir, "state"))
		if err != nil {
			t.Fatal(err)
		}
		adapter, err := New(Config{
			Origin: server.URL, HTTPClient: server.Client(), TokenFile: tokenFile, Store: store,
			Namespace: "attempts", RuntimeNamespace: "runtime", RuntimeClass: "sandboxed",
			Image:          "registry.example/codex@sha256:" + strings.Repeat("a", 64),
			ExecProxyImage: "registry.example/adapter@sha256:" + strings.Repeat("b", 64), ExecTLSSecret: "exec-cert",
			Proxy: netip.MustParseAddrPort("192.0.2.12:3128"), AttachKey: []byte(strings.Repeat("x", 32)),
		})
		if err != nil {
			t.Fatal(err)
		}
		return adapter, store
	}
	return cluster, open
}

func TestAttemptPodLifecycleAndReplay(t *testing.T) {
	cluster, open := kubernetesFixture(t)
	adapter, state := open()
	ctx := t.Context()
	provision := wire.Request{Role: wire.RoleEnvironment, Operation: provisionID, Attempt: attemptID, Tenant: tenantID,
		Delivery: deliveryID, Method: "provision", Arguments: json.RawMessage("{}"), Deadline: time.Now().Add(time.Hour)}
	send := func(req wire.Request) wire.Reply {
		t.Helper()
		reply, err := adapter.Send(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	if reply := send(provision); reply.Outcome != wire.OutcomeOK || !strings.Contains(string(reply.Result), resourceRef(attemptID)) {
		t.Fatalf("provision = %+v", reply)
	}
	if events, err := state.EventsAfter(provisionID, 0); err != nil || len(events) != 0 {
		t.Fatalf("reported a pod ready before its probe: %+v %v", events, err)
	}

	cluster.mu.Lock()
	spec := cluster.pod["spec"].(map[string]any)
	containers := spec["containers"].([]any)
	container := containers[0].(map[string]any)
	if spec["automountServiceAccountToken"] != false || spec["runtimeClassName"] != "sandboxed" ||
		spec["restartPolicy"] != "Never" || container["workingDir"] != "/workspace" ||
		!strings.Contains(mustJSON(t, container["args"]), ExecBackendAddress) ||
		strings.Contains(mustJSON(t, container), strings.Repeat("x", 32)) || strings.Contains(mustJSON(t, container), "exec-tls") {
		t.Fatalf("unsafe or missing pod settings: %s", mustJSON(t, spec))
	}
	if len(containers) != 2 || !strings.Contains(mustJSON(t, containers[1]), `"scheme":"HTTPS"`) ||
		!strings.Contains(mustJSON(t, containers[1]), `"mountPath":"/exec-tls"`) {
		t.Fatalf("TLS sidecar settings = %s", mustJSON(t, containers))
	}
	policy := mustJSON(t, cluster.policy)
	if !strings.Contains(policy, "192.0.2.12/32") || !strings.Contains(policy, `"port":3128`) ||
		!strings.Contains(policy, `"dac-plane.dev/exec-client":"true"`) || strings.Contains(policy, "0.0.0.0/0") {
		t.Fatalf("network policy = %s", policy)
	}
	if cluster.service == nil {
		t.Fatal("the exec server has no service")
	}

	cluster.ready = true
	cluster.mu.Unlock()
	if err := adapter.reconcileOperation(ctx, provisionID); err != nil {
		t.Fatal(err)
	}
	stream, err := adapter.Subscribe(ctx, wire.Cursor{Tenant: tenantID, Attempt: attemptID, Operation: provisionID})
	if err != nil {
		t.Fatal(err)
	}
	if frame, err := stream.Next(ctx); err != nil || frame.Kind != wire.StreamConnected {
		t.Fatalf("stream starts with %+v %v", frame, err)
	}
	if frame, err := stream.Next(ctx); err != nil || frame.Rows == nil || len(frame.Rows.Entries) != 1 ||
		!strings.Contains(string(frame.Rows.Entries[0].Payload), `"state":"running"`) {
		t.Fatalf("readiness frame = %+v %v", frame, err)
	}
	_ = stream.Close()
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	adapter, state = open()
	defer state.Close()
	checkCluster := func() (int, bool, bool) {
		cluster.mu.Lock()
		defer cluster.mu.Unlock()
		return cluster.creates, cluster.terminating, cluster.service != nil
	}
	replied := send(provision)
	if creates, _, _ := checkCluster(); replied.Outcome != wire.OutcomeOK || creates != 1 {
		t.Fatalf("provision replay = %+v, pod creates = %d", replied, creates)
	}
	stop := provision
	stop.Method, stop.Operation = "stop", stopID
	stop.Arguments = json.RawMessage(`{"provision_operation_id":"` + provisionID + `"}`)
	replied = send(stop)
	if _, terminating, _ := checkCluster(); replied.Outcome != wire.OutcomeOK || !terminating {
		t.Fatalf("stop = %+v, terminating = %v", replied, terminating)
	}
	if events, err := state.EventsAfter(stopID, 0); err != nil || len(events) != 0 {
		t.Fatalf("reported termination before Kubernetes confirmed it: %+v %v", events, err)
	}
	cluster.mu.Lock()
	cluster.pod = nil
	cluster.mu.Unlock()
	if err := adapter.reconcileOperation(ctx, stopID); err != nil {
		t.Fatal(err)
	}
	if events, err := state.EventsAfter(stopID, 0); err != nil || len(events) != 0 {
		t.Fatalf("reported termination inside uncertain create window: %+v %v", events, err)
	}
	observe := provision
	observe.Method, observe.Operation = "observe", "01a18301-0000-7000-8000-000000000019"
	observe.Arguments = json.RawMessage(`{"environment_ref":"` + resourceRef(attemptID) + `"}`)
	if got := send(observe); got.Outcome != wire.OutcomeOK || !strings.Contains(string(got.Result), `"state":"unknown"`) {
		t.Fatalf("observation inside uncertain create window = %+v", got)
	}
	if err := state.Update(provisionID, func(op *journal.Operation) error { op.CreateExpires = time.Now().Add(-time.Second); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := adapter.reconcileOperation(ctx, stopID); err != nil {
		t.Fatal(err)
	}
	replied = send(stop)
	if _, _, service := checkCluster(); replied.Outcome != wire.OutcomeOK || !strings.Contains(string(replied.Result), `"state":"absent"`) || service {
		t.Fatalf("confirmed stop = %+v", replied)
	}
	replied = send(provision)
	if creates, _, _ := checkCluster(); replied.Outcome != wire.OutcomeFailed || replied.Failure.Code != wire.FailureCancelled || creates != 1 {
		t.Fatalf("cancelled provision replay = %+v", replied)
	}

	lost := provision
	lost.Attempt = "01a18301-0000-7000-8000-000000000016"
	lost.Operation = "01a18301-0000-7000-8000-000000000017"
	cluster.mu.Lock()
	cluster.loseCreateReply = true
	cluster.mu.Unlock()
	if _, err := adapter.Send(ctx, lost); !hasStatus(err, http.StatusServiceUnavailable) {
		t.Fatalf("lost create reply = %v", err)
	}
	if err := adapter.reconcileOperation(ctx, lost.Operation); err != nil {
		t.Fatal(err)
	}
	replied = send(lost)
	if creates, _, service := checkCluster(); replied.Outcome != wire.OutcomeOK || creates != 2 || !service {
		t.Fatalf("lost reply recovery = %+v, pod creates = %d", replied, creates)
	}
	wrongAttempt := lost
	wrongAttempt.Attempt = attemptID
	if got := send(wrongAttempt); got.Outcome != wire.OutcomeFailed || got.Failure.Code != wire.FailureInvalidArguments {
		t.Fatalf("changed operation identity = %+v", got)
	}
}

func TestFailedPodReportsFailedAndCleansUp(t *testing.T) {
	cluster, open := kubernetesFixture(t)
	adapter, state := open()
	defer state.Close()
	ctx := t.Context()
	provision := wire.Request{Role: wire.RoleEnvironment, Operation: provisionID, Attempt: attemptID, Tenant: tenantID,
		Delivery: deliveryID, Method: "provision", Arguments: json.RawMessage("{}"), Deadline: time.Now().Add(time.Hour)}
	reply, err := adapter.Send(ctx, provision)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Outcome != wire.OutcomeOK {
		t.Fatalf("provision = %+v", reply)
	}
	if events, err := state.EventsAfter(provisionID, 0); err != nil || len(events) != 0 {
		t.Fatalf("reported readiness before the pod failed: %+v %v", events, err)
	}
	// The pod was created but its container died before readiness (image
	// startup failure, exec-server exit, or an expired activeDeadlineSeconds),
	// so Kubernetes places it in the Failed phase and it never becomes Ready.
	cluster.mu.Lock()
	cluster.pod["status"] = object{"phase": "Failed"}
	cluster.mu.Unlock()
	if err := adapter.reconcileOperation(ctx, provisionID); err != nil {
		t.Fatal(err)
	}
	events, err := state.EventsAfter(provisionID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || !strings.Contains(string(events[0].Payload), `"state":"failed"`) {
		t.Fatalf("failed-provisioning observations = %s", mustJSON(t, events))
	}
	cluster.mu.Lock()
	terminating, serviceGone := cluster.terminating, cluster.service == nil
	cluster.mu.Unlock()
	if !terminating || !serviceGone {
		t.Fatalf("failed pod was not cleaned up: terminating = %v, service gone = %v", terminating, serviceGone)
	}
}

func TestKubernetesControlFrameConformance(t *testing.T) {
	_, open := kubernetesFixture(t)
	provider := "01a18301-0000-7000-8000-000000000018"
	request := wire.Request{Role: wire.RoleEnvironment, Operation: provisionID, Attempt: attemptID, Tenant: tenantID,
		Delivery: deliveryID, Method: "provision", Arguments: json.RawMessage("{}"), Demand: "background"}
	fixture := conformance.Fixture{
		Provider: provider, Role: wire.RoleEnvironment, Request: request,
		Cursor: &wire.Cursor{Tenant: tenantID, Attempt: attemptID, Operation: provisionID, Stream: "environment", Generation: 1},
	}
	conformance.Run(t, conformance.Target{Fixture: fixture, Start: func(ctx context.Context, endpoint conformance.Endpoint) (func(), error) {
		handler, state := open()
		ctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		token := func(context.Context) (adapterkit.Token, error) {
			return adapterkit.Token{Value: "conformance-token", Expiry: time.Now().Add(time.Hour)}, nil
		}
		go func() {
			defer close(done)
			_ = adapterkit.Run(ctx, adapterkit.Config{URL: endpoint.URL, Token: token, Provider: provider,
				Role: wire.RoleEnvironment, Handler: handler, Offered: []string{wire.CapabilityOperationReplay},
				TLS: &tls.Config{RootCAs: endpoint.RootCAs, MinVersion: tls.VersionTLS12}})
		}()
		return func() { cancel(); <-done; _ = state.Close() }, nil
	}})
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
