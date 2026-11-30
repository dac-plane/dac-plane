// Command dac-a2a-surface serves A2A discovery and delegated work through the dac-plane Surface API.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/dac-plane/dac-plane/internal/a2asurface"
)

func main() {
	if err := serve(); err != nil {
		slog.Error("A2A surface stopped", "error", err)
		os.Exit(1)
	}
}

func serve() error {
	listen := flag.String("listen", "127.0.0.1:8444", "HTTPS listen address")
	public := flag.String("public-origin", "", "HTTPS origin advertised in agent cards")
	upstream := flag.String("surface-origin", "", "dac-plane Surface API HTTPS origin")
	upstreamCA := flag.String("surface-ca-file", "", "optional additional CA certificate PEM for the Surface API")
	cert := flag.String("tls-cert-file", "", "HTTPS server certificate PEM")
	key := flag.String("tls-key-file", "", "HTTPS server key PEM")
	flag.Parse()
	if flag.NArg() != 0 || *cert == "" || *key == "" {
		return errors.New("a TLS certificate and key are required; see -help for usage")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if *upstreamCA != "" {
		roots, err := x509.SystemCertPool()
		if err != nil {
			return err
		}
		pem, err := os.ReadFile(*upstreamCA)
		if err != nil {
			return err
		}
		if !roots.AppendCertsFromPEM(pem) {
			return errors.New("Surface API CA file contains no certificates")
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	handler, err := a2asurface.New(*public, *upstream, transport)
	if err != nil {
		return err
	}
	server := &http.Server{
		Addr: *listen, Handler: handler, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	err = server.ListenAndServeTLS(*cert, *key)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
