package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/dac-plane/dac-plane/internal/kubeenvironment"
)

// The exec server supports clear-text WebSocket only. It listens on pod
// loopback and the Kubernetes Service exposes this TLS listener instead.
func serveExecTLS(ctx context.Context) error {
	server := &http.Server{
		Addr: ":8080", Handler: execTLSHandler(kubeenvironment.ExecBackendAddress),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	err := server.ListenAndServeTLS("/exec-tls/tls.crt", "/exec-tls/tls.key")
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func execTLSHandler(backend string) http.Handler {
	target := &url.URL{Scheme: "http", Host: backend}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		dialer := net.Dialer{Timeout: time.Second}
		conn, err := dialer.DialContext(r.Context(), "tcp", backend)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = conn.Close()
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/", proxy)
	return mux
}
