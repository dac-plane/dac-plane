// Command dac-websearch-adapter serves the web search connector.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit"
	"github.com/dac-plane/dac-plane/adapterkit/wire"
	websearchadapter "github.com/dac-plane/dac-plane/adapters/websearch"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "dac-websearch-adapter:", err)
		os.Exit(1)
	}
}

func env(name string) string { return strings.TrimSpace(os.Getenv(name)) }

func run(ctx context.Context) error {
	searcher, err := searchProvider(env("DAC_WEBSEARCH_PROVIDER"), env("DAC_WEBSEARCH_URL"))
	if err != nil {
		return err
	}
	stateFile := env("DAC_WEBSEARCH_STATE_FILE")
	if stateFile == "" {
		return errors.New("DAC_WEBSEARCH_STATE_FILE is required")
	}
	store, err := websearchadapter.OpenStore(stateFile)
	if err != nil {
		return err
	}
	defer store.Close()
	provider, confirmURL := env("DAC_PROVIDER_ID"), env("DAC_WEBSEARCH_CONFIRM_URL")
	adapter, err := websearchadapter.New(websearchadapter.Config{Store: store, TenantID: env("DAC_TENANT_ID"), ProviderID: provider,
		ConfirmURL: confirmURL, ReturnURL: env("DAC_WEBSEARCH_RETURN_URL"), Searcher: searcher})
	if err != nil {
		return err
	}
	tlsConfig, err := endpointTLS(env("DAC_ADAPTER_CA_FILE"))
	if err != nil {
		return err
	}
	token, err := tokenSource(tlsConfig)
	if err != nil {
		return err
	}
	listen, server, err := confirmServer(confirmURL, adapter.Confirm)
	if err != nil {
		return err
	}
	// An owner whose confirmation is being answered still gets the proof: the
	// link that produced it is already used up. The store closes after this.
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if server.Shutdown(ctx) != nil {
			_ = server.Close()
		}
	}()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := make(chan error, 2)
	go func() { stopped <- listen() }()
	go func() {
		stopped <- adapterkit.Run(ctx, adapterkit.Config{URL: env("DAC_ADAPTER_URL"), Provider: provider, Role: wire.RoleConnector,
			Token: token, Handler: adapter, TLS: tlsConfig, Logger: slog.New(slog.NewJSONHandler(os.Stderr, nil))})
	}()
	err = <-stopped
	if ctx.Err() != nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func searchProvider(kind, base string) (websearchadapter.Searcher, error) {
	switch kind {
	case "searxng":
		return websearchadapter.NewSearXNG(base, nil)
	case "":
		return nil, errors.New("DAC_WEBSEARCH_PROVIDER is required; there is no default search provider")
	}
	return nil, fmt.Errorf("DAC_WEBSEARCH_PROVIDER %q is not supported; use searxng", kind)
}

func endpointTLS(caFile string) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile == "" {
		return config, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, errors.New("cannot read DAC_ADAPTER_CA_FILE")
	}
	config.RootCAs = x509.NewCertPool()
	if !config.RootCAs.AppendCertsFromPEM(pem) {
		return nil, errors.New("DAC_ADAPTER_CA_FILE has no certificates")
	}
	return config, nil
}

func tokenSource(tlsConfig *tls.Config) (adapterkit.TokenSource, error) {
	if file := env("DAC_ADAPTER_TOKEN_FILE"); file != "" {
		return adapterkit.FileToken(file), nil
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig.Clone()
	return adapterkit.ClientCredentials(adapterkit.ClientCredentialsConfig{
		TokenURL: env("DAC_ADAPTER_TOKEN_URL"), ClientID: env("DAC_ADAPTER_CLIENT_ID"), SecretFile: env("DAC_ADAPTER_CLIENT_SECRET_FILE"),
		Scopes: []string{env("DAC_ADAPTER_SCOPE")}, HTTPClient: &http.Client{Transport: transport, Timeout: 30 * time.Second},
	})
}

// confirmServer serves the confirmation page at the public URL's path. Off
// loopback it must serve TLS itself.
func confirmServer(confirmURL string, handler http.HandlerFunc) (func() error, *http.Server, error) {
	addr, cert, key := env("DAC_WEBSEARCH_CONFIRM_ADDR"), env("DAC_WEBSEARCH_TLS_CERT_FILE"), env("DAC_WEBSEARCH_TLS_KEY_FILE")
	if addr == "" {
		addr = "127.0.0.1:9081"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, nil, errors.New("DAC_WEBSEARCH_CONFIRM_ADDR must be host:port")
	}
	if (cert == "") != (key == "") {
		return nil, nil, errors.New("set both DAC_WEBSEARCH_TLS_CERT_FILE and DAC_WEBSEARCH_TLS_KEY_FILE, or neither")
	}
	if ip := net.ParseIP(host); cert == "" && host != "localhost" && !ip.IsLoopback() {
		return nil, nil, errors.New("the confirmation page needs a TLS certificate and key off loopback")
	}
	public, err := url.Parse(confirmURL)
	if err != nil || public.Path == "" {
		return nil, nil, errors.New("DAC_WEBSEARCH_CONFIRM_URL needs a path")
	}
	mux := http.NewServeMux()
	mux.HandleFunc(public.Path, handler)
	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	if cert == "" {
		return server.ListenAndServe, server, nil
	}
	return func() error { return server.ListenAndServeTLS(cert, key) }, server, nil
}
