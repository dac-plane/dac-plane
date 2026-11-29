package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

func TestExecWebSocketOverTLS(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		kind, message, err := conn.Read(r.Context())
		if err != nil {
			t.Error(err)
			return
		}
		if err := conn.Write(r.Context(), kind, message); err != nil {
			t.Error(err)
		}
	}))
	defer backend.Close()
	frontend := httptest.NewTLSServer(execTLSHandler(strings.TrimPrefix(backend.URL, "http://")))
	defer frontend.Close()
	client := frontend.Client()
	probe, err := client.Get(frontend.URL + "/ready")
	if err != nil {
		t.Fatal(err)
	}
	_ = probe.Body.Close()
	if probe.StatusCode != http.StatusOK {
		t.Fatalf("readiness answered %d", probe.StatusCode)
	}
	target := "wss://" + strings.TrimPrefix(frontend.URL, "https://")
	if conn, response, err := websocket.Dial(t.Context(), target, &websocket.DialOptions{HTTPClient: client}); err == nil {
		conn.CloseNow()
		t.Fatal("unauthenticated upgrade succeeded")
	} else if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated upgrade answered %v: %v", response, err)
	}
	conn, _, err := websocket.Dial(t.Context(), target, &websocket.DialOptions{
		HTTPClient: client, HTTPHeader: http.Header{"Authorization": {"Bearer fixture"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if err := conn.Write(t.Context(), websocket.MessageText, []byte("exec workflow")); err != nil {
		t.Fatal(err)
	}
	if _, got, err := conn.Read(t.Context()); err != nil || string(got) != "exec workflow" {
		t.Fatalf("received %q: %v", got, err)
	}
}
