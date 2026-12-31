package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestStartRefusesWithoutAConfiguredProvider(t *testing.T) {
	t.Setenv("DAC_WEBSEARCH_URL", "")
	for kind, want := range map[string]string{"": "there is no default", "unknown": "not supported", "searxng": "must use HTTPS"} {
		t.Setenv("DAC_WEBSEARCH_PROVIDER", kind)
		if err := run(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("provider %q: %v, want %q", kind, err, want)
		}
	}
}

func TestConfirmationPageNeedsTLSOffLoopback(t *testing.T) {
	t.Setenv("DAC_WEBSEARCH_TLS_CERT_FILE", "")
	t.Setenv("DAC_WEBSEARCH_TLS_KEY_FILE", "")
	for addr, ok := range map[string]bool{"": true, "127.0.0.1:0": true, "[::1]:0": true, "localhost:0": true, "0.0.0.0:9081": false, ":9081": false, "bad": false} {
		t.Setenv("DAC_WEBSEARCH_CONFIRM_ADDR", addr)
		if _, _, err := confirmServer("https://connector.example/confirm", http.NotFound); (err == nil) != ok {
			t.Errorf("address %q: %v", addr, err)
		}
	}
}
