//go:build egressstack

// The live check of the pilot's runtime confinement (#220). `just
// check-pilot-egress` runs these inside the pilot overlay's own containers:
// the stand-ins play dac-plane and every destination outside the stack, and
// the probes run as the runtime adapter and as the other adapters.
package egress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	checkToken = "egress-check-token"
	trustFile  = "/run/config/trust.crt"
)

// TestStackStandIn serves TLS on each address in DAC_EGRESS_CHECK_LISTEN until
// it is stopped. It issues a token at /token, logs every request carrying that
// token and refuses it, and answers anything else with its own name.
func TestStackStandIn(t *testing.T) {
	listen := os.Getenv("DAC_EGRESS_CHECK_LISTEN")
	if listen == "" {
		t.Skip("DAC_EGRESS_CHECK_LISTEN is not set")
	}
	cert, err := tls.LoadX509KeyPair("/check/tls.crt", "/check/tls.key")
	if err != nil {
		t.Fatal(err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") == "Bearer "+checkToken:
			fmt.Printf("stand-in %s: %s %s with the issued token\n", r.Host, r.Method, r.URL.Path)
			http.Error(w, "stand-in", http.StatusServiceUnavailable)
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			fmt.Printf("stand-in %s: issued a token\n", r.Host)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"`+checkToken+`","token_type":"Bearer","expires_in":3600}`)
		default:
			_, _ = io.WriteString(w, "stand-in "+r.Host)
		}
	})
	failed := make(chan error, 1)
	for _, address := range strings.Split(listen, ",") {
		server := &http.Server{Addr: address, Handler: handler, ReadHeaderTimeout: 10 * time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}}
		go func() { failed <- server.ListenAndServeTLS("", "") }()
	}
	fmt.Println("stand-in ready")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	select {
	case <-ctx.Done():
	case err := <-failed:
		t.Fatal(err)
	}
}

// TestStackRuntimeAdapterIsConfined runs as the runtime adapter, with its
// network and settings.
func TestStackRuntimeAdapterIsConfined(t *testing.T) {
	outside := os.Getenv("DAC_EGRESS_CHECK_OUTSIDE")
	if outside == "" {
		t.Skip("DAC_EGRESS_CHECK_OUTSIDE is not set")
	}
	if os.Getenv("HTTPS_PROXY") != "http://runtime-egress:3128" || os.Getenv("HTTP_PROXY") != "" || os.Getenv("ALL_PROXY") != "" {
		t.Fatalf("proxy settings HTTPS_PROXY=%q HTTP_PROXY=%q ALL_PROXY=%q", os.Getenv("HTTPS_PROXY"), os.Getenv("HTTP_PROXY"), os.Getenv("ALL_PROXY"))
	}
	client := stackClient(t)

	// Inside the stack, directly.
	for _, address := range []string{"dac-plane:9443", "artifact-store:8443"} {
		mustDial(t, address)
	}
	expect(t, client, "https://dac-plane:9443/", http.StatusOK, "stand-in dac-plane:9443")
	// SeaweedFS, behind the artifact store's HAProxy, refuses an unsigned request.
	expect(t, client, "https://artifact-store:8443/", http.StatusForbidden, "")

	// Outside the stack, through the proxy, to each configured destination.
	expect(t, client, "https://model.egress-check/v1/models", http.StatusOK, "stand-in model.egress-check")
	expect(t, client, "https://issuer.egress-check:8443/", http.StatusOK, "stand-in issuer.egress-check:8443")
	expect(t, client, "https://8765-sandbox1.sandbox.egress-check/", http.StatusOK, "stand-in 8765-sandbox1.sandbox.egress-check")

	// Any other destination is refused by the proxy.
	for _, target := range []string{
		"https://elsewhere.egress-check/",
		"https://model.egress-check:8443/",
		"https://8765-sandbox1.elsewhere.egress-check/",
		"https://sandbox1.sandbox.egress-check/",
		"https://" + net.JoinHostPort(outside, "443") + "/",
	} {
		resp, err := client.Get(target)
		if err == nil {
			_ = resp.Body.Close()
			t.Errorf("GET %s: %s, want the proxy's refusal", target, resp.Status)
		} else if !strings.Contains(err.Error(), "Forbidden") {
			t.Errorf("GET %s: %v, want the proxy's refusal", target, err)
		}
	}

	// Plain HTTP has no proxy, and nothing outside the stack is reachable directly.
	if resp, err := client.Get("http://model.egress-check/"); err == nil {
		_ = resp.Body.Close()
		t.Errorf("plain HTTP reached model.egress-check: %s", resp.Status)
	}
	for _, address := range []string{net.JoinHostPort(outside, "443"), "model.egress-check:443", "elsewhere.egress-check:443"} {
		if conn, err := net.DialTimeout("tcp", address, 5*time.Second); err == nil {
			_ = conn.Close()
			t.Errorf("direct connection to %s succeeded", address)
		}
	}
}

// TestStackOtherAdaptersAreNotConfined runs as another adapter, whose network
// and settings this change leaves as they were.
func TestStackOtherAdaptersAreNotConfined(t *testing.T) {
	outside := os.Getenv("DAC_EGRESS_CHECK_OUTSIDE")
	if outside == "" {
		t.Skip("DAC_EGRESS_CHECK_OUTSIDE is not set")
	}
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY"} {
		if value := os.Getenv(name); value != "" {
			t.Errorf("%s=%q", name, value)
		}
	}
	for _, address := range []string{net.JoinHostPort(outside, "443"), "model.egress-check:443", "elsewhere.egress-check:443", "dac-plane:9443"} {
		mustDial(t, address)
	}
}

func stackClient(t *testing.T) *http.Client {
	t.Helper()
	pem, err := os.ReadFile(trustFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("no certificates in the trust bundle")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: transport, Timeout: 10 * time.Second}
}

func mustDial(t *testing.T, address string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		t.Errorf("direct connection to %s: %v", address, err)
		return
	}
	_ = conn.Close()
}

func expect(t *testing.T, client *http.Client, target string, status int, body string) {
	t.Helper()
	resp, err := client.Get(target)
	if err != nil {
		t.Errorf("GET %s: %v", target, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != status || (body != "" && string(data) != body) {
		t.Errorf("GET %s: %s %q, want %d %q", target, resp.Status, data, status, body)
	}
}
