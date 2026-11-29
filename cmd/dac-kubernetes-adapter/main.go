// Command dac-kubernetes-adapter runs attempt environments on Kubernetes.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/dac-plane/dac-plane/adapterkit"
	journal "github.com/dac-plane/dac-plane/adapterkit/environmentjournal"
	"github.com/dac-plane/dac-plane/adapterkit/wire"
	"github.com/dac-plane/dac-plane/internal/kubeenvironment"
)

const serviceAccount = "/var/run/secrets/kubernetes.io/serviceaccount/"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	var err error
	if len(os.Args) == 2 && os.Args[1] == "exec-tls" {
		err = serveExecTLS(ctx)
	} else {
		err = run(ctx, logger)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("Kubernetes environment adapter stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	proxy, err := netip.ParseAddrPort(os.Getenv("DAC_KUBE_PROXY"))
	if err != nil {
		return errors.New("DAC_KUBE_PROXY must be a proxy IP and port")
	}
	attachKey, err := os.ReadFile(os.Getenv("DAC_ENVIRONMENT_ATTACH_KEY_FILE"))
	if err != nil || len(attachKey) > 64<<10 {
		return errors.New("cannot read the environment attach key")
	}
	kubeTLS, err := tlsConfig(serviceAccount + "ca.crt")
	if err != nil {
		return err
	}
	adapterTLS, err := tlsConfig(os.Getenv("DAC_ADAPTER_CA_FILE"))
	if err != nil {
		return err
	}
	token, err := tokenSource(adapterTLS)
	if err != nil {
		return err
	}
	store, err := journal.Open(os.Getenv("DAC_KUBE_STATE"))
	if err != nil {
		return err
	}
	defer store.Close()
	handler, err := kubeenvironment.New(kubeenvironment.Config{
		Origin: "https://kubernetes.default.svc", TokenFile: serviceAccount + "token",
		Namespace: os.Getenv("DAC_KUBE_NAMESPACE"), RuntimeNamespace: os.Getenv("DAC_KUBE_RUNTIME_NAMESPACE"),
		RuntimeClass: os.Getenv("DAC_KUBE_RUNTIME_CLASS"), Image: os.Getenv("DAC_KUBE_IMAGE"),
		ExecProxyImage: os.Getenv("DAC_KUBE_EXEC_PROXY_IMAGE"), ExecTLSSecret: os.Getenv("DAC_KUBE_EXEC_TLS_SECRET"),
		Proxy: proxy, AttachKey: []byte(strings.TrimSpace(string(attachKey))), Store: store,
		HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: kubeTLS}},
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.Reconcile(ctx, logger)
	}()
	defer func() {
		cancel()
		<-done
	}()
	return adapterkit.Run(ctx, adapterkit.Config{
		URL: os.Getenv("DAC_ADAPTER_URL"), Provider: os.Getenv("DAC_PROVIDER_ID"),
		Role: wire.RoleEnvironment, Handler: handler, Token: token, TLS: adapterTLS, Logger: logger,
		Offered: []string{wire.CapabilityOperationReplay},
	})
}

func tlsConfig(file string) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if file != "" {
		pem, err := os.ReadFile(file)
		if err != nil {
			return nil, errors.New("cannot read the TLS CA file")
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("TLS CA file has no certificates")
		}
		config.RootCAs = roots
	}
	return config, nil
}

func tokenSource(config *tls.Config) (adapterkit.TokenSource, error) {
	if file := os.Getenv("DAC_ADAPTER_TOKEN_FILE"); file != "" {
		return adapterkit.FileToken(file), nil
	}
	return adapterkit.ClientCredentials(adapterkit.ClientCredentialsConfig{
		TokenURL: os.Getenv("DAC_ADAPTER_TOKEN_URL"), ClientID: os.Getenv("DAC_ADAPTER_CLIENT_ID"),
		SecretFile: os.Getenv("DAC_ADAPTER_CLIENT_SECRET_FILE"), Scopes: strings.Fields(os.Getenv("DAC_ADAPTER_SCOPE")),
		HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: config}},
	})
}
