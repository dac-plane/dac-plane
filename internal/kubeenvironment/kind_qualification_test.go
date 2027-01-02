//go:build kubernetesqualification

package kubeenvironment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	journal "github.com/dac-plane/dac-plane/adapterkit/environmentjournal"
	"github.com/dac-plane/dac-plane/adapterkit/wire"
)

const qualificationNamespace = "dac-plane-environments"

func TestKindEnvironment(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	kubectl := func(input []byte, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "kubectl", args...)
		cmd.Stdin = bytes.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("kubectl %s: %v\n%s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	caData := kubectl(nil, "config", "view", "--minify", "--raw", "-o", "jsonpath={.clusters[0].cluster.certificate-authority-data}")
	apiCA, err := base64.StdEncoding.DecodeString(caData)
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(t.TempDir(), "token")
	token := kubectl(nil, "-n", "dac-plane", "create", "token", "dac-kubernetes-adapter", "--duration=15m")
	if err := os.WriteFile(tokenPath, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	state, err := journal.Open(filepath.Join(t.TempDir(), "journal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	key := []byte("dac-plane disposable qualification key")
	image := os.Getenv("KUBE_QUALIFICATION_WORKLOAD")
	proxy, err := netip.ParseAddrPort(os.Getenv("KUBE_QUALIFICATION_PROXY"))
	if err != nil {
		t.Fatalf("qualification proxy address: %v", err)
	}
	handler, err := New(Config{
		Origin:    kubectl(nil, "config", "view", "--minify", "-o", "jsonpath={.clusters[0].cluster.server}"),
		TokenFile: tokenPath, Namespace: qualificationNamespace, RuntimeNamespace: "dac-plane", RuntimeClass: "qualification",
		Image: image, ExecProxyImage: os.Getenv("KUBE_QUALIFICATION_SIDECAR"), ExecTLSSecret: "qualification-tls",
		Proxy: proxy, AttachKey: key, Store: state, HTTPClient: qualificationHTTPClient(t, apiCA),
	})
	if err != nil {
		t.Fatal(err)
	}
	req := wire.Request{Role: wire.RoleEnvironment, Operation: provisionID, Attempt: attemptID, Tenant: tenantID,
		Delivery: deliveryID, Method: "provision", Arguments: json.RawMessage("{}"), Deadline: time.Now().Add(5 * time.Minute)}
	for range 2 {
		reply, err := handler.Send(ctx, req)
		if err != nil || reply.Outcome != wire.OutcomeOK {
			t.Fatalf("provision: %+v %v", reply, err)
		}
	}
	name := podName(attemptID)
	kubectl(nil, "-n", qualificationNamespace, "wait", "--for=condition=Ready", "pod/"+name, "--timeout=120s")
	if got := kubectl(nil, "-n", qualificationNamespace, "get", "pods", "-l", labelAttempt+"="+name, "-o", "name"); got != "pod/"+name {
		t.Fatalf("attempt pods = %q", got)
	}
	if got := kubectl(nil, "-n", qualificationNamespace, "get", "pod", name, "-o", "jsonpath={.spec.runtimeClassName}/{.spec.automountServiceAccountToken}"); got != "qualification/false" {
		t.Fatalf("selected RuntimeClass and token mount = %q", got)
	}
	if err := handler.reconcileOperation(ctx, provisionID); err != nil {
		t.Fatal(err)
	}
	if events, err := state.EventsAfter(provisionID, 0); err != nil || len(events) != 1 || !strings.Contains(string(events[0].Payload), `"state":"running"`) {
		t.Fatalf("running observation: %+v %v", events, err)
	}

	kubectl(nil, "-n", "dac-plane", "run", "qualification-runtime", "--image="+image, "--restart=Never",
		"--labels="+labelRuntime+"=true", "--command", "--", "sleep", "300")
	kubectl(nil, "-n", "dac-plane", "wait", "--for=condition=Ready", "pod/qualification-runtime", "--timeout=90s")
	cert, err := os.ReadFile(os.Getenv("KUBE_QUALIFICATION_CERTIFICATE"))
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("dac-exec-server-v1\x00" + resourceRef(attemptID)))
	params, err := json.Marshal(qualificationExec{
		URL:   "wss://" + name + "." + qualificationNamespace + ".svc:8080",
		Token: hex.EncodeToString(mac.Sum(nil)), CA: cert,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitServiceRouted(ctx, t, kubectl, name)
	kubectl(params, "-n", "dac-plane", "exec", "-i", "qualification-runtime", "--",
		"env", "KUBE_QUALIFICATION_IN_POD=1", "/usr/local/bin/qualification.test", "-test.run=^TestKindExecClient$")
	t.Log("authenticated WSS exec completed in the attempt pod")

	blocked := netip.AddrPortFrom(proxy.Addr(), 3129).String()
	// Confirm both proxy listeners exist from outside the workload namespace.
	for _, target := range []string{proxy.String(), blocked} {
		kubectl(nil, "-n", "dac-plane", "exec", "qualification-runtime", "--", "curl", "--noproxy", "*", "-fsS", "--max-time", "5", "http://"+target+"/")
	}
	kubectl(nil, "-n", qualificationNamespace, "exec", name, "-c", "exec", "--", "sh", "-ec",
		`test ! -e /var/run/secrets/kubernetes.io/serviceaccount/token
test -f /workspace/qualification-marker
test ! -e /exec-tls/tls.key
curl --noproxy '*' -fsS --max-time 5 "$1" >/dev/null
if curl --noproxy '*' -fsS --max-time 3 "$2" >/dev/null 2>&1; then exit 1; fi`,
		"qualification", "http://"+proxy.String()+"/", "http://"+blocked+"/")
	t.Log("proxy TCP port allowed, a second live port denied, and workload token and TLS key absent")

	req.Method, req.Operation, req.Arguments = "stop", stopID, json.RawMessage(`{"provision_operation_id":"`+provisionID+`"}`)
	if reply, err := handler.Send(ctx, req); err != nil || reply.Outcome != wire.OutcomeOK {
		t.Fatalf("stop: %+v %v", reply, err)
	}
	for {
		if err := handler.reconcileOperation(ctx, stopID); err != nil {
			t.Fatal(err)
		}
		op, err := state.Operation(stopID)
		if err != nil {
			t.Fatal(err)
		}
		if op.State == "observed" {
			if !strings.Contains(string(op.Receipt), `"state":"absent"`) {
				t.Fatalf("stop observation: %s", op.Receipt)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Second):
		}
	}
	for _, kind := range []string{"pod", "service"} {
		if got := kubectl(nil, "-n", qualificationNamespace, "get", kind, name, "--ignore-not-found", "-o", "name"); got != "" {
			t.Fatalf("stop left %s", got)
		}
	}
	t.Log("stop confirmed that the pod and service were deleted")
}

// waitServiceRouted waits until kube-proxy translates the exec Service's address
// to the pod. The pod's readiness does not show that: until kube-proxy catches
// up, it rejects connections to a Service without endpoints, and it lifts the
// reject and adds the translation in two commits. A connection opened between
// them is neither refused nor translated, and connection tracking then sends
// each of its retransmissions the same way, so it hangs until its deadline (#248).
func waitServiceRouted(ctx context.Context, t *testing.T, kubectl func([]byte, ...string) string, service string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	comment := `"` + qualificationNamespace + "/" + service + `:exec"`
	for {
		for rule := range strings.Lines(kubectl(nil, "-n", "kube-system", "exec", "daemonset/kube-proxy", "--", "iptables-save", "-t", "nat")) {
			if strings.Contains(rule, comment) && strings.Contains(rule, "-j DNAT") {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("kube-proxy did not route the exec Service: %v", ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}
}

type qualificationExec struct {
	URL, Token string
	CA         []byte
}

func qualificationHTTPClient(t *testing.T, pem []byte) *http.Client {
	t.Helper()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("invalid qualification CA")
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
}

// dialTrace records how far the exec dial got, so a failure shows
// whether it stalled in DNS, TCP connect, TLS or the upgrade response. It
// records addresses and errors only: no headers, token or payload.
type dialTrace struct {
	start  time.Time
	mu     sync.Mutex
	events []string
}

func traceDial(ctx context.Context) (context.Context, *dialTrace) {
	d := &dialTrace{start: time.Now()}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSStart: func(info httptrace.DNSStartInfo) { d.add("DNS lookup started for %s", info.Host) },
		DNSDone: func(info httptrace.DNSDoneInfo) {
			addrs := make([]string, 0, len(info.Addrs))
			for _, addr := range info.Addrs {
				addrs = append(addrs, addr.String())
			}
			d.add("DNS lookup done: %s, error %v", strings.Join(addrs, " "), info.Err)
		},
		ConnectStart: func(network, addr string) { d.add("%s connect to %s started", network, addr) },
		ConnectDone: func(network, addr string, err error) {
			d.add("%s connect to %s done, error %v", network, addr, err)
		},
		TLSHandshakeStart: func() { d.add("TLS handshake started") },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			d.add("TLS handshake done, error %v", err)
		},
		WroteRequest:         func(info httptrace.WroteRequestInfo) { d.add("upgrade request written, error %v", info.Err) },
		GotFirstResponseByte: func() { d.add("upgrade response started") },
	}), d
}

func (d *dialTrace) add(format string, args ...any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.events = append(d.events, fmt.Sprintf("%7.3fs ", time.Since(d.start).Seconds())+fmt.Sprintf(format, args...))
}

func (d *dialTrace) String() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.Join(d.events, "\n")
}

func TestKindExecClient(t *testing.T) {
	if os.Getenv("KUBE_QUALIFICATION_IN_POD") != "1" {
		t.Skip("run inside the qualification runtime pod")
	}
	var config qualificationExec
	if err := json.NewDecoder(os.Stdin).Decode(&config); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	ctx, trace := traceDial(ctx)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("exec dial trace:\n%s", trace)
		}
	})
	options := &websocket.DialOptions{
		HTTPClient: qualificationHTTPClient(t, config.CA),
		HTTPHeader: http.Header{"Authorization": {"Bearer " + config.Token}},
	}
	// One dial: kube-proxy already routes the Service, so a refusal or a hang
	// here is a failure to report, not a start to wait out.
	conn, _, err := websocket.Dial(ctx, config.URL, options)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	write := func(message string) {
		t.Helper()
		if err := conn.Write(ctx, websocket.MessageText, []byte(message)); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (uint64, string, int) {
		t.Helper()
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var message struct {
			ID     uint64
			Method string
			Error  json.RawMessage
			Params struct{ ExitCode int }
		}
		if err := json.Unmarshal(data, &message); err != nil || message.Error != nil {
			t.Fatalf("exec RPC error: %s (%v)", data, err)
		}
		return message.ID, message.Method, message.Params.ExitCode
	}
	write(`{"id":1,"method":"initialize","params":{"clientName":"dac-kubernetes-qualification"}}`)
	for id, _, _ := read(); id != 1; id, _, _ = read() {
	}
	write(`{"method":"initialized","params":{}}`)
	write(`{"id":2,"method":"process/start","params":{"processId":"marker","argv":["/bin/sh","-ec","printf verified >/workspace/qualification-marker"],"cwd":"file:///workspace","env":{"PATH":"/usr/bin:/bin"},"tty":false,"pipeStdin":false}}`)
	for {
		_, method, code := read()
		if method == "process/exited" {
			if code != 0 {
				t.Fatalf("workload command exited %d", code)
			}
			return
		}
	}
}
