package egress

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var pilotSettings = Settings{
	BaseURL:       "https://API.Model.test/v1",
	TokenURL:      "https://issuer.test:8443/realms/dac/protocol/openid-connect/token",
	ExecServerURL: "wss://8765-{resource}.e2b.test",
}

func TestAllowlistDerivesDestinationsFromTheAdapterSettings(t *testing.T) {
	allow, err := NewAllowlist(pilotSettings)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := allow.Entries(), []string{"api.model.test:443", "issuer.test:8443", "8765-{resource}.e2b.test:443"}; !slices.Equal(got, want) {
		t.Fatalf("entries = %q, want %q", got, want)
	}
	for authority, want := range map[string]bool{
		"api.model.test:443":                                true,
		"API.MODEL.TEST.:443":                               true,
		"api.model.test:0443":                               true,
		"api.model.test:8443":                               false,
		"model.test:443":                                    false,
		"issuer.test:8443":                                  true,
		"issuer.test:443":                                   false,
		"8765-abc123.e2b.test:443":                          true,
		"8765-ABC-123.e2b.test:443":                         true,
		"8765-" + strings.Repeat("a", 64) + ".e2b.test:443": true,
		"8765-" + strings.Repeat("a", 65) + ".e2b.test:443": false,
		"8765-.e2b.test:443":                                false,
		"8765-a.b.e2b.test:443":                             false,
		"8765-abc_def.e2b.test:443":                         false,
		"8765-abc.e2b.test:8765":                            false,
		"9000-abc.e2b.test:443":                             false,
		"api.e2b.test:443":                                  false,
		"8765-abc.e2b.test.elsewhere.test:443":              false,
		"elsewhere.test:443":                                false,
		"127.0.0.1:443":                                     false,
		"[::1]:443":                                         false,
		"api.model.test":                                    false,
		"api.model.test:+443":                               false,
		"api.model.test:65536":                              false,
		":443":                                              false,
		"":                                                  false,
	} {
		if got := allow.Allows(authority); got != want {
			t.Errorf("Allows(%q) = %v, want %v", authority, got, want)
		}
	}
}

func TestAllowlistTakesAnExecServerHostWithoutThePlaceholderExactly(t *testing.T) {
	allow, err := NewAllowlist(Settings{BaseURL: "https://api.model.test", ExecServerURL: "wss://exec.test:9443/{resource}"})
	if err != nil {
		t.Fatal(err)
	}
	if !allow.Allows("exec.test:9443") || allow.Allows("abc.exec.test:9443") || allow.Allows("exec.test:443") {
		t.Fatalf("entries = %q", allow.Entries())
	}
}

func TestAllowlistRefusesSettingsItCannotReadExactly(t *testing.T) {
	const model = "https://api.model.test/v1"
	for name, settings := range map[string]Settings{
		"no model provider":                  {TokenURL: "https://issuer.test/token"},
		"a plain HTTP model provider":        {BaseURL: "http://api.model.test/v1"},
		"user information":                   {BaseURL: "https://someone@api.model.test/v1"},
		"no host":                            {BaseURL: "https:///v1"},
		"port zero":                          {BaseURL: "https://api.model.test:0/v1"},
		"a placeholder in the model":         {BaseURL: "https://{resource}.model.test/v1"},
		"a reserved name":                    {BaseURL: "https://" + marker + ".test/v1"},
		"a plain HTTP issuer":                {BaseURL: model, TokenURL: "http://issuer.test/token"},
		"an exec-server over ws":             {BaseURL: model, ExecServerURL: "ws://8765-{resource}.e2b.test"},
		"the placeholder twice":              {BaseURL: model, ExecServerURL: "wss://{resource}-{resource}.e2b.test"},
		"the placeholder below the first":    {BaseURL: model, ExecServerURL: "wss://sandbox.{resource}.e2b.test"},
		"the placeholder over one label":     {BaseURL: model, ExecServerURL: "wss://8765-{resource}.test"},
		"the placeholder as the whole host":  {BaseURL: model, ExecServerURL: "wss://{resource}"},
		"the placeholder as a whole label":   {BaseURL: model, ExecServerURL: "wss://{resource}.e2b.test"},
		"the placeholder as the port":        {BaseURL: model, ExecServerURL: "wss://8765.e2b.test:{resource}"},
		"an empty label":                     {BaseURL: model, ExecServerURL: "wss://8765-{resource}..test"},
		"an exec-server with no host at all": {BaseURL: model, ExecServerURL: "wss:///{resource}"},
	} {
		if allow, err := NewAllowlist(settings); err == nil {
			t.Errorf("%s: allowed %q", name, allow.Entries())
		}
	}
}

func TestRunStopsBeforeListeningWithoutTheModelProvider(t *testing.T) {
	settings := map[string]string{"DAC_ADAPTER_TOKEN_URL": "https://issuer.test/token", "DAC_CODEX_EXEC_SERVER_URL": "wss://8765-{resource}.e2b.test"}
	err := Run(context.Background(), func(name string) string { return settings[name] }, discard())
	if err == nil || !strings.Contains(err.Error(), "DAC_CODEX_BASE_URL") {
		t.Fatalf("Run = %v, want an error naming DAC_CODEX_BASE_URL", err)
	}
}

func TestProxyTunnelsOnlyToAllowedDestinations(t *testing.T) {
	echo := newEcho(t)
	proxy, dialed := newProxy(t, pilotSettings, echo, nil)

	for _, authority := range []string{"api.model.test:443", "8765-q220sandbox.e2b.test:443", "issuer.test:8443"} {
		conn, reader, status := connect(t, proxy, authority)
		if status != http.StatusOK {
			t.Fatalf("CONNECT %s: status %d, want 200", authority, status)
		}
		if _, err := io.WriteString(conn, "ping\n"); err != nil {
			t.Fatal(err)
		}
		if line, err := reader.ReadString('\n'); err != nil || line != "ping\n" {
			t.Fatalf("CONNECT %s: tunnel read %q, %v", authority, line, err)
		}
		_ = conn.Close()
	}
	for _, authority := range []string{"elsewhere.test:443", "api.model.test:8443", "127.0.0.1:443", "8765-abc.elsewhere.test:443"} {
		conn, _, status := connect(t, proxy, authority)
		_ = conn.Close()
		if status != http.StatusForbidden {
			t.Errorf("CONNECT %s: status %d, want 403", authority, status)
		}
	}
	// A plain proxied request is refused, even to an allowed host.
	conn, err := net.Dial("tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET http://api.model.test/v1/models HTTP/1.1\r\nHost: api.model.test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("plain GET: status %d, want 405", resp.StatusCode)
	}
	if got, want := dialed(), []string{"api.model.test:443", "8765-q220sandbox.e2b.test:443", "issuer.test:8443"}; !slices.Equal(got, want) {
		t.Errorf("dialed %q, want only %q", got, want)
	}
}

func TestProxyReportsAnUnreachableDestination(t *testing.T) {
	proxy, _ := newProxy(t, pilotSettings, "", errors.New("connection refused"))
	conn, _, status := connect(t, proxy, "api.model.test:443")
	_ = conn.Close()
	if status != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", status)
	}
}

// TestProxyServesGoHTTPSClients drives the proxy the way the adapter's token,
// upload and exec-server clients do: through HTTPS_PROXY, with end-to-end TLS.
func TestProxyServesGoHTTPSClients(t *testing.T) {
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "model reached")
	}))
	t.Cleanup(model.Close)
	proxy, _ := newProxy(t, pilotSettings, model.Listener.Addr().String(), nil)
	transport := model.Client().Transport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: proxy})
	// The test server's certificate names example.com.
	transport.TLSClientConfig.ServerName = "example.com"
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}

	resp, err := client.Get("https://api.model.test/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "model reached" {
		t.Fatalf("body %q", body)
	}
	if _, err := client.Get("https://elsewhere.test/"); err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Fatalf("GET elsewhere.test: %v, want the proxy's refusal", err)
	}
}

// newProxy serves a proxy whose dial reaches target for every allowed name,
// standing in for DNS, and records each address it dials.
func newProxy(t *testing.T, settings Settings, target string, dialErr error) (string, func() []string) {
	t.Helper()
	allow, err := NewAllowlist(settings)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var dialed []string
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, address)
		mu.Unlock()
		if dialErr != nil {
			return nil, dialErr
		}
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, listener, &Proxy{Allowlist: allow, Dial: dial, Logger: discard()}) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return listener.Addr().String(), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(dialed)
	}
}

// newEcho is a synthetic destination that echoes each line it reads.
func newEcho(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}

func connect(t *testing.T, proxy, authority string) (net.Conn, *bufio.Reader, int) {
	t.Helper()
	conn, err := net.Dial("tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "CONNECT "+authority+" HTTP/1.1\r\nHost: "+authority+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
	}
	return conn, reader, resp.StatusCode
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
