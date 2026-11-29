package kubeenvironment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"strings"
	"time"
)

const (
	labelKind    = "dac-plane.dev/environment"
	labelAttempt = "dac-plane.dev/attempt"
	annTenant    = "dac-plane.dev/tenant"
	annOperation = "dac-plane.dev/operation"
	labelRuntime = "dac-plane.dev/exec-client"
	policyName   = "dac-plane-environment"
	execPort     = 8080
	// ExecBackendAddress is reachable only from containers in the same pod.
	ExecBackendAddress = "127.0.0.1:8081"
)

type object map[string]any

type metadata struct {
	Name              string            `json:"name"`
	UID               string            `json:"uid"`
	Annotations       map[string]string `json:"annotations"`
	DeletionTimestamp *time.Time        `json:"deletionTimestamp"`
	OwnerReferences   []struct {
		UID string `json:"uid"`
	} `json:"ownerReferences"`
}

type pod struct {
	Metadata metadata `json:"metadata"`
	Status   struct {
		Phase      string `json:"phase"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

func (p pod) ready() bool {
	if p.Metadata.DeletionTimestamp != nil || p.Status.Phase != "Running" {
		return false
	}
	for _, condition := range p.Status.Conditions {
		if condition.Type == "Ready" && condition.Status == "True" {
			return true
		}
	}
	return false
}

type statusError int

func (e statusError) Error() string { return fmt.Sprintf("Kubernetes API returned HTTP %d", e) }

func hasStatus(err error, status int) bool {
	var upstream statusError
	return errors.As(err, &upstream) && int(upstream) == status
}

func (a *Adapter) call(ctx context.Context, method, path string, body any, result any) error {
	var encoded []byte
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	u := a.origin
	u.Path = path
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	token, err := os.ReadFile(a.config.TokenFile)
	if err != nil || len(token) > 64<<10 || strings.TrimSpace(string(token)) == "" {
		return errors.New("cannot read Kubernetes API credential")
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return statusError(res.StatusCode)
	}
	if result == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(result)
}

func (a *Adapter) collection(kind string) string {
	return "/api/v1/namespaces/" + a.config.Namespace + "/" + kind
}

func (a *Adapter) getPod(ctx context.Context, name string) (pod, error) {
	var got pod
	err := a.call(ctx, http.MethodGet, a.collection("pods")+"/"+name, nil, &got)
	return got, err
}

func (a *Adapter) ensurePolicy(ctx context.Context) error {
	proxy := a.config.Proxy
	prefix := netip.PrefixFrom(proxy.Addr(), proxy.Addr().BitLen())
	tcp := func(port uint16) []object { return []object{{"protocol": "TCP", "port": port}} }
	spec := object{
		"podSelector": object{"matchLabels": object{labelKind: "kubernetes"}},
		"policyTypes": []string{"Ingress", "Egress"},
		"ingress": []object{{
			"from": []object{{
				"namespaceSelector": object{"matchLabels": object{"kubernetes.io/metadata.name": a.config.RuntimeNamespace}},
				"podSelector":       object{"matchLabels": object{labelRuntime: "true"}},
			}},
			"ports": tcp(execPort),
		}},
		"egress": []object{{
			"to":    []object{{"ipBlock": object{"cidr": prefix.String()}}},
			"ports": tcp(proxy.Port()),
		}},
	}
	policies := "/apis/networking.k8s.io/v1/namespaces/" + a.config.Namespace + "/networkpolicies"
	var existing struct {
		Spec object `json:"spec"`
	}
	var baseline struct {
		Spec struct {
			PodSelector object            `json:"podSelector"`
			PolicyTypes []string          `json:"policyTypes"`
			Ingress     []json.RawMessage `json:"ingress"`
			Egress      []json.RawMessage `json:"egress"`
		} `json:"spec"`
	}
	if err := a.call(ctx, http.MethodGet, policies+"/default-deny", nil, &baseline); err != nil {
		return err
	}
	if baseline.Spec.PodSelector == nil || len(baseline.Spec.PodSelector) != 0 || len(baseline.Spec.Ingress)+len(baseline.Spec.Egress) != 0 ||
		len(baseline.Spec.PolicyTypes) != 2 || baseline.Spec.PolicyTypes[0] != "Ingress" || baseline.Spec.PolicyTypes[1] != "Egress" {
		return errors.New("Kubernetes environment namespace does not have the expected default-deny policy")
	}
	err := a.call(ctx, http.MethodGet, policies+"/"+policyName, nil, &existing)
	if hasStatus(err, http.StatusNotFound) {
		err = a.call(ctx, http.MethodPost, policies, object{
			"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
			"metadata": object{"name": policyName}, "spec": spec,
		}, nil)
		if !hasStatus(err, http.StatusConflict) {
			return err
		}
		err = a.call(ctx, http.MethodGet, policies+"/"+policyName, nil, &existing)
	}
	if err != nil {
		return err
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	var expected object
	if err := json.Unmarshal(data, &expected); err != nil {
		return err
	}
	if !reflect.DeepEqual(existing.Spec, expected) {
		return errors.New("Kubernetes environment NetworkPolicy differs from adapter configuration")
	}
	return nil
}

func (a *Adapter) ensureService(ctx context.Context, p pod) error {
	name := p.Metadata.Name
	var service struct {
		Metadata metadata `json:"metadata"`
		Spec     struct {
			Selector map[string]string `json:"selector"`
		} `json:"spec"`
	}
	selector := map[string]string{labelKind: "kubernetes", labelAttempt: name}
	path := a.collection("services")
	err := a.call(ctx, http.MethodGet, path+"/"+name, nil, &service)
	if hasStatus(err, http.StatusNotFound) {
		err = a.call(ctx, http.MethodPost, path, object{
			"apiVersion": "v1", "kind": "Service",
			"metadata": object{"name": name, "annotations": p.Metadata.Annotations, "ownerReferences": []object{{
				"apiVersion": "v1", "kind": "Pod", "name": name, "uid": p.Metadata.UID,
			}}},
			"spec": object{"selector": selector,
				"ports": []object{{"name": "exec", "port": execPort, "targetPort": execPort}}},
		}, nil)
		if !hasStatus(err, http.StatusConflict) {
			return err
		}
		err = a.call(ctx, http.MethodGet, path+"/"+name, nil, &service)
	}
	if err != nil {
		return err
	}
	if len(service.Metadata.OwnerReferences) != 1 || service.Metadata.OwnerReferences[0].UID != p.Metadata.UID ||
		!reflect.DeepEqual(service.Spec.Selector, selector) {
		return errors.New("Kubernetes service belongs to another pod")
	}
	return nil
}

func (a *Adapter) deleteService(ctx context.Context, opTenant, provisionID, podName string) (bool, error) {
	path := a.collection("services") + "/" + podName
	var service struct {
		Metadata metadata `json:"metadata"`
	}
	err := a.call(ctx, http.MethodGet, path, nil, &service)
	if hasStatus(err, http.StatusNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if service.Metadata.UID == "" || service.Metadata.Annotations[annTenant] != opTenant || service.Metadata.Annotations[annOperation] != provisionID {
		return false, errors.New("Kubernetes service belongs to another environment")
	}
	if service.Metadata.DeletionTimestamp != nil {
		return false, nil
	}
	err = a.call(ctx, http.MethodDelete, path, object{"apiVersion": "v1", "kind": "DeleteOptions",
		"preconditions": object{"uid": service.Metadata.UID}}, nil)
	if hasStatus(err, http.StatusNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	err = a.call(ctx, http.MethodGet, path, nil, &service)
	if hasStatus(err, http.StatusNotFound) {
		return true, nil
	}
	return false, err
}

func (a *Adapter) podManifest(name, tenant, operation, tokenHash string, lifetime int64) object {
	proxy := (&url.URL{Scheme: "http", Host: a.config.Proxy.String()}).String()
	// Codex listens on pod loopback. The service reaches only the TLS proxy.
	backend := (&url.URL{Scheme: "ws", Host: ExecBackendAddress}).String()
	containerSecurity := object{"allowPrivilegeEscalation": false, "capabilities": object{"drop": []string{"ALL"}}}
	return object{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": object{"name": name, "labels": object{labelKind: "kubernetes", labelAttempt: name},
			"annotations": object{annTenant: tenant, annOperation: operation}},
		"spec": object{
			"runtimeClassName": a.config.RuntimeClass, "automountServiceAccountToken": false,
			"enableServiceLinks": false, "restartPolicy": "Never", "activeDeadlineSeconds": lifetime,
			"terminationGracePeriodSeconds": 5,
			"securityContext": object{"runAsNonRoot": true, "runAsUser": 1000, "runAsGroup": 1000, "fsGroup": 1000,
				"seccompProfile": object{"type": "RuntimeDefault"}},
			"volumes": []object{
				{"name": "workspace", "emptyDir": object{"sizeLimit": "2Gi"}},
				{"name": "tmp", "emptyDir": object{"sizeLimit": "1Gi"}},
				{"name": "exec-tls", "secret": object{"secretName": a.config.ExecTLSSecret, "defaultMode": 0440}},
			},
			"containers": []object{{
				"name": "exec", "image": a.config.Image, "command": []string{"codex", "exec-server"},
				"args":            []string{"--listen", backend, "--ws-auth", "capability-token", "--ws-token-sha256", tokenHash},
				"workingDir":      "/workspace",
				"securityContext": containerSecurity,
				"resources": object{"limits": object{"cpu": "2", "memory": "2Gi", "ephemeral-storage": "3Gi"},
					"requests": object{"cpu": "100m", "memory": "128Mi"}},
				"volumeMounts": []object{{"name": "workspace", "mountPath": "/workspace"}, {"name": "tmp", "mountPath": "/tmp"}},
				"env":          []object{{"name": "HOME", "value": "/workspace"}, {"name": "CODEX_HOME", "value": "/tmp/codex"}, {"name": "HTTP_PROXY", "value": proxy}, {"name": "HTTPS_PROXY", "value": proxy}},
			}, {
				"name": "exec-tls", "image": a.config.ExecProxyImage, "args": []string{"exec-tls"},
				"readinessProbe":  object{"httpGet": object{"scheme": "HTTPS", "path": "/ready", "port": execPort}, "periodSeconds": 1},
				"securityContext": containerSecurity,
				"resources":       object{"limits": object{"cpu": "250m", "memory": "128Mi"}, "requests": object{"cpu": "25m", "memory": "16Mi"}},
				"volumeMounts":    []object{{"name": "exec-tls", "mountPath": "/exec-tls", "readOnly": true}},
			}},
		},
	}
}
