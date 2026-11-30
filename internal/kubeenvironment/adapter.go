// Package kubeenvironment implements the attempt environment role on Kubernetes.
package kubeenvironment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit"
	journal "github.com/dac-plane/dac-plane/adapterkit/environmentjournal"
	"github.com/dac-plane/dac-plane/adapterkit/wire"
	"github.com/google/uuid"
)

const lateCreateWindow = 30 * time.Second

var dnsLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
var imageDigest = regexp.MustCompile(`^.+@sha256:[a-f0-9]{64}$`)

type Config struct {
	Origin, TokenFile, Namespace, RuntimeNamespace, RuntimeClass, Image string
	ExecProxyImage, ExecTLSSecret                                       string
	Proxy                                                               netip.AddrPort
	AttachKey                                                           []byte
	Store                                                               *journal.Store
	HTTPClient                                                          *http.Client
}

type Adapter struct {
	config Config
	origin url.URL
	client http.Client
	mu     sync.Mutex
}

func New(config Config) (*Adapter, error) {
	origin, err := url.Parse(config.Origin)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
		origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
		return nil, errors.New("Kubernetes API must be a plain HTTPS origin")
	}
	if !dnsLabel.MatchString(config.Namespace) || !dnsLabel.MatchString(config.RuntimeNamespace) || !dnsLabel.MatchString(config.RuntimeClass) ||
		!imageDigest.MatchString(config.Image) || !imageDigest.MatchString(config.ExecProxyImage) || !dnsLabel.MatchString(config.ExecTLSSecret) ||
		!config.Proxy.IsValid() || config.Proxy.Port() == 0 ||
		!config.Proxy.Addr().IsGlobalUnicast() || config.Proxy.Addr().Is4In6() || config.Proxy.Addr().Zone() != "" ||
		len(config.AttachKey) < 32 || config.TokenFile == "" || config.Store == nil {
		return nil, errors.New("Kubernetes environment configuration requires namespaces, RuntimeClass, digest-pinned images, exec TLS secret, egress proxy, attach key, token file and journal")
	}
	client := http.Client{Timeout: 5 * time.Second}
	if config.HTTPClient != nil {
		client = *config.HTTPClient
		client.Timeout = 5 * time.Second
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	config.AttachKey = bytes.Clone(config.AttachKey)
	return &Adapter{config: config, origin: *origin, client: client}, nil
}

func validID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.Version() == 7 && id.String() == value
}

func (a *Adapter) Send(ctx context.Context, req wire.Request) (wire.Reply, error) {
	if req.Role != wire.RoleEnvironment {
		return reject(req, wire.FailureUnauthorized, "wrong adapter role"), nil
	}
	if !validID(req.Operation) || !validID(req.Tenant) || !validID(req.Attempt) {
		return reject(req, wire.FailureInvalidArguments, "invalid operation identity"), nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch req.Method {
	case "provision":
		if !decode(req.Arguments, &struct{}{}) {
			return reject(req, wire.FailureInvalidArguments, "invalid environment provisioning request"), nil
		}
		return a.provision(ctx, req)
	case "stop":
		var input struct {
			Provision string `json:"provision_operation_id"`
		}
		if !decode(req.Arguments, &input) || !validID(input.Provision) || input.Provision == req.Operation {
			return reject(req, wire.FailureInvalidArguments, "invalid environment stop request"), nil
		}
		return a.stop(ctx, req, input.Provision)
	case "observe":
		var input struct {
			Ref string `json:"environment_ref"`
		}
		if !decode(req.Arguments, &input) || input.Ref != resourceRef(req.Attempt) {
			return reject(req, wire.FailureInvalidArguments, "invalid environment observation request"), nil
		}
		return a.observe(ctx, req)
	default:
		return reject(req, wire.FailureUnknownOperation, "unsupported environment method"), nil
	}
}

func decode(raw []byte, value any) bool {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(value) == nil && d.Decode(&struct{}{}) == io.EOF
}

func podName(attempt string) string     { return "dac-" + attempt }
func resourceRef(attempt string) string { return "pod:" + podName(attempt) }

func (a *Adapter) begin(req wire.Request, stopOf string) (journal.Operation, error) {
	hash := sha256.Sum256(req.Arguments)
	op, _, err := a.config.Store.Begin(journal.Operation{ID: req.Operation, Tenant: req.Tenant, Attempt: req.Attempt, Method: req.Method,
		Hash: hex.EncodeToString(hash[:]), ResourceRef: resourceRef(req.Attempt), StopOf: stopOf})
	return op, err
}

func (a *Adapter) provision(ctx context.Context, req wire.Request) (wire.Reply, error) {
	op, err := a.begin(req, "")
	if err != nil {
		return journalError(req, err)
	}
	cancelled, err := a.config.Store.WasCancelledBeforeStart(op.ID)
	if err != nil {
		return wire.Reply{}, err
	}
	if cancelled || op.State == "cancelled" {
		return reject(req, wire.FailureCancelled, "provision was cancelled"), nil
	}
	if op.State == "observed" {
		return accept(req, provisionResult(op.ResourceRef)), nil
	}

	name := podName(op.Attempt)
	p, err := a.getPod(ctx, name)
	if hasStatus(err, http.StatusNotFound) {
		if op.State == "provisioned" {
			return wire.Reply{}, errors.New("previously provisioned pod is no longer present")
		}
		left := time.Until(req.Deadline)
		if left < time.Second {
			return reject(req, wire.FailureCancelled, "attempt deadline has passed"), nil
		}
		if err := a.ensurePolicy(ctx); err != nil {
			return wire.Reply{}, err
		}
		if err := a.config.Store.Update(op.ID, func(o *journal.Operation) error {
			o.State, o.CreateExpires = "create_sent", time.Now().UTC().Add(lateCreateWindow)
			return nil
		}); err != nil {
			return wire.Reply{}, err
		}
		token := hmac.New(sha256.New, a.config.AttachKey)
		_, _ = token.Write([]byte("dac-exec-server-v1\x00" + op.ResourceRef))
		sum := sha256.Sum256([]byte(hex.EncodeToString(token.Sum(nil))))
		left = min(time.Until(req.Deadline), time.Hour)
		if left < time.Second {
			return reject(req, wire.FailureCancelled, "attempt deadline has passed"), nil
		}
		manifest := a.podManifest(name, op.Tenant, op.ID, hex.EncodeToString(sum[:]), int64(left/time.Second))
		err = a.call(ctx, http.MethodPost, a.collection("pods"), manifest, &p)
		if hasStatus(err, http.StatusConflict) {
			p, err = a.getPod(ctx, name)
		}
	}
	if err != nil {
		return wire.Reply{}, err
	}
	if err := checkPod(p, op, op.ID); err != nil {
		return wire.Reply{}, err
	}
	if err := a.ensureService(ctx, p); err != nil {
		return wire.Reply{}, err
	}
	if err := a.config.Store.Update(op.ID, func(o *journal.Operation) error {
		o.State = "provisioned"
		return nil
	}); err != nil {
		return wire.Reply{}, err
	}
	if p.ready() {
		if _, err := a.record(op, "running"); err != nil {
			return wire.Reply{}, err
		}
	}
	return accept(req, provisionResult(op.ResourceRef)), nil
}

func checkPod(p pod, op journal.Operation, provisionID string) error {
	if p.Metadata.Name != podName(op.Attempt) || p.Metadata.UID == "" ||
		p.Metadata.Annotations[annTenant] != op.Tenant || (provisionID != "" && p.Metadata.Annotations[annOperation] != provisionID) {
		return errors.New("Kubernetes pod belongs to another environment")
	}
	return nil
}

func (a *Adapter) stop(ctx context.Context, req wire.Request, provisionID string) (wire.Reply, error) {
	if err := a.checkProvisionOwner(req.Tenant, req.Attempt, provisionID); err != nil {
		return wire.Reply{}, err
	}
	op, err := a.begin(req, provisionID)
	if err != nil {
		return journalError(req, err)
	}
	raw, err := a.finishStop(ctx, op)
	if err != nil {
		return wire.Reply{}, err
	}
	if raw == nil {
		raw = json.RawMessage("{}")
	}
	return accept(req, raw), nil
}

func (a *Adapter) checkProvisionOwner(tenant, attempt, opID string) error {
	found, err := a.config.Store.Operation(opID)
	if err == nil {
		if found.Tenant != tenant || found.Attempt != attempt || found.Method != "provision" {
			return errors.New("environment provision operation belongs to another attempt")
		}
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (a *Adapter) finishStop(ctx context.Context, op journal.Operation) (json.RawMessage, error) {
	if op.State == "observed" {
		return op.Receipt, nil
	}
	if err := a.config.Store.CancelBeforeStart(op.StopOf); err != nil {
		return nil, err
	}
	gone, err := a.deletePod(ctx, op, op.StopOf)
	if err != nil || !gone {
		return nil, err
	}
	provision, err := a.config.Store.Operation(op.StopOf)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if time.Now().Before(provision.CreateExpires) {
		return nil, nil
	}
	if gone, err := a.deleteService(ctx, op.Tenant, op.StopOf, podName(op.Attempt)); err != nil || !gone {
		return nil, err
	}
	return a.record(op, "absent")
}

func (a *Adapter) deletePod(ctx context.Context, op journal.Operation, provisionID string) (bool, error) {
	name := podName(op.Attempt)
	p, err := a.getPod(ctx, name)
	if hasStatus(err, http.StatusNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if err := checkPod(p, op, provisionID); err != nil {
		return false, err
	}
	if p.Metadata.DeletionTimestamp != nil {
		return false, nil
	}
	err = a.call(ctx, http.MethodDelete, a.collection("pods")+"/"+name, object{
		"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Foreground",
		"preconditions": object{"uid": p.Metadata.UID},
	}, nil)
	if hasStatus(err, http.StatusNotFound) {
		return true, nil
	}
	return false, err
}

func (a *Adapter) observe(ctx context.Context, req wire.Request) (wire.Reply, error) {
	op, err := a.begin(req, "")
	if err != nil {
		return journalError(req, err)
	}
	if op.State == "observed" {
		return accept(req, op.Receipt), nil
	}
	p, err := a.getPod(ctx, podName(op.Attempt))
	state := "unknown"
	switch {
	case hasStatus(err, http.StatusNotFound):
		state = "absent"
		ops, err := a.config.Store.Operations()
		if err != nil {
			return wire.Reply{}, err
		}
		for _, candidate := range ops {
			if candidate.Method == "provision" && candidate.Tenant == op.Tenant && candidate.Attempt == op.Attempt && time.Now().Before(candidate.CreateExpires) {
				state = "unknown"
				break
			}
		}
	case err != nil:
		return wire.Reply{}, err
	default:
		if err := checkPod(p, op, ""); err != nil {
			return wire.Reply{}, err
		}
		if p.Status.Phase == "Failed" {
			state = "failed"
		} else if p.ready() {
			state = "running"
		}
	}
	raw, err := a.record(op, state)
	if err != nil {
		return wire.Reply{}, err
	}
	return accept(req, raw), nil
}

func (a *Adapter) Cancel(ctx context.Context, msg wire.Cancel) error {
	if !validID(msg.Operation) {
		return errors.New("invalid environment operation")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.config.Store.CancelBeforeStart(msg.Operation); err != nil {
		return err
	}
	op, err := a.config.Store.Operation(msg.Operation)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || op.Method != "provision" {
		return err
	}
	_, err = a.deletePod(ctx, op, op.ID)
	return err
}

func (a *Adapter) Subscribe(_ context.Context, cursor wire.Cursor) (adapterkit.Stream, error) {
	op, err := a.config.Store.Operation(cursor.Operation)
	if err == nil && (op.Tenant != cursor.Tenant || op.Attempt != cursor.Attempt) {
		return nil, errors.New("environment observation stream belongs to another attempt")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return a.config.Store.Subscribe(cursor), nil
}

func (a *Adapter) Reconcile(ctx context.Context, logger *slog.Logger) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.reconcile(ctx, logger)
		}
	}
}

func (a *Adapter) reconcile(ctx context.Context, logger *slog.Logger) {
	ops, err := a.config.Store.Operations()
	if err != nil {
		logger.Error("read environment journal", "error", err)
		return
	}
	for _, op := range ops {
		if ctx.Err() != nil {
			return
		}
		if err := a.reconcileOperation(ctx, op.ID); err != nil {
			logger.Warn("reconcile environment", "operation", op.ID, "error", err)
		}
	}
}

func (a *Adapter) reconcileOperation(ctx context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	op, err := a.config.Store.Operation(id)
	if err != nil {
		return err
	}
	if op.Method == "stop" && op.State != "observed" {
		_, err := a.finishStop(ctx, op)
		return err
	}
	if op.Method != "provision" || op.State == "cancelled" {
		return nil
	}
	cancelled, err := a.config.Store.WasCancelledBeforeStart(id)
	if err != nil {
		return err
	}
	if cancelled {
		gone, err := a.deletePod(ctx, op, id)
		if err != nil || !gone || time.Now().Before(op.CreateExpires) {
			return err
		}
		if gone, err := a.deleteService(ctx, op.Tenant, id, podName(op.Attempt)); err != nil || !gone {
			return err
		}
		return a.config.Store.Update(id, func(o *journal.Operation) error { o.State = "cancelled"; return nil })
	}
	if op.State != "provisioned" && op.State != "create_sent" {
		return nil
	}
	p, err := a.getPod(ctx, podName(op.Attempt))
	if hasStatus(err, http.StatusNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := checkPod(p, op, id); err != nil {
		return err
	}
	if p.Status.Phase == "Failed" {
		// Provisioning failed before readiness (image startup failure,
		// exec-server exit, or expired activeDeadlineSeconds). Report the
		// failure and remove the pod and Service so the attempt can fail and
		// the task finish instead of waiting forever.
		if _, err := a.record(op, "failed"); err != nil {
			return err
		}
		if _, err := a.deletePod(ctx, op, id); err != nil {
			return err
		}
		if _, err := a.deleteService(ctx, op.Tenant, id, podName(op.Attempt)); err != nil {
			return err
		}
		return nil
	}
	if err := a.ensureService(ctx, p); err != nil {
		return err
	}
	if p.ready() {
		_, err = a.record(op, "running")
	}
	return err
}

func (a *Adapter) record(op journal.Operation, state string) (json.RawMessage, error) {
	raw, _, err := a.config.Store.RecordObservation(op.ID, op.ResourceRef, func(seq uint64) (json.RawMessage, error) {
		return json.Marshal(object{"resource_ref": op.ResourceRef, "state": state, "sequence": seq, "observed_at": time.Now().UTC()})
	})
	return raw, err
}

func provisionResult(ref string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"resource_ref": ref})
	return raw
}

func accept(req wire.Request, raw json.RawMessage) wire.Reply {
	return wire.Reply{Operation: req.Operation, Delivery: req.Delivery, Outcome: wire.OutcomeOK, Durability: wire.DurabilityAccepted, Result: raw}
}

func reject(req wire.Request, code, message string) wire.Reply {
	return wire.Reply{Operation: req.Operation, Delivery: req.Delivery, Outcome: wire.OutcomeFailed, Durability: wire.DurabilityRejected, Failure: &wire.Failure{Code: code, Message: message}}
}

func journalError(req wire.Request, err error) (wire.Reply, error) {
	if errors.Is(err, journal.ErrPayloadMismatch) {
		return reject(req, wire.FailureInvalidArguments, "operation identity or payload mismatch"), nil
	}
	return wire.Reply{}, err
}
