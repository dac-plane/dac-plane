package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net/http"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/dac-plane/dac-plane/internal/rfc3161"
	"github.com/dac-plane/dac-plane/internal/testsupport/tsatest"
)

var sealedBytes = []byte(`{"grant_id":"01a167fd-51d9-76ba-b563-496e2bd89646","mode":"allow_once"}`)

func TestSealerFallsBackToTheNextAuthority(t *testing.T) {
	tsa := tsatest.New(t)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) }))
	defer down.Close()
	up := httptest.NewServer(tsa)
	defer up.Close()
	s, err := NewSealer([]string{down.URL, up.URL}, tsa.Anchors)
	if err != nil {
		t.Fatal(err)
	}
	seal, err := s.Stamp(context.Background(), sealedBytes)
	if err != nil {
		t.Fatalf("Stamp = %v", err)
	}
	if _, err := rfc3161.Verify(seal.Token, sealedBytes, tsa.Anchors); err != nil {
		t.Fatalf("stored token does not verify over the sealed bytes: %v", err)
	}
	if len(seal.Token) == 0 || seal.GenTime.IsZero() {
		t.Fatal("seal lacks token or genTime")
	}
}

func TestSealerRefusesATokenOverOtherBytes(t *testing.T) {
	tsa := tsatest.New(t)
	other := sha256.Sum256([]byte("something else"))
	tsa.Imprint = other[:]
	srv := httptest.NewServer(tsa)
	defer srv.Close()
	s, _ := NewSealer([]string{srv.URL}, tsa.Anchors)
	if _, err := s.Stamp(context.Background(), sealedBytes); err == nil {
		t.Fatal("Stamp accepted a token over other bytes")
	}
}

func TestSealerRefusesAnUntrustedAuthority(t *testing.T) {
	tsa := tsatest.New(t)
	stranger := tsatest.New(t)
	srv := httptest.NewServer(stranger)
	defer srv.Close()
	s, _ := NewSealer([]string{srv.URL}, tsa.Anchors)
	if _, err := s.Stamp(context.Background(), sealedBytes); err == nil {
		t.Fatal("Stamp accepted a token that does not chain to the anchors")
	}
}

func TestSealerRefusesAnOversizedResponse(t *testing.T) {
	tsa := tsatest.New(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte{0x30}, maxTimestampResponse+10))
	}))
	defer srv.Close()
	s, _ := NewSealer([]string{srv.URL}, tsa.Anchors)
	if _, err := s.Stamp(context.Background(), sealedBytes); err == nil {
		t.Fatal("Stamp accepted an oversized response")
	}
}

func TestNewSealerNeedsAuthoritiesAndAnchors(t *testing.T) {
	tsa := tsatest.New(t)
	if _, err := NewSealer(nil, tsa.Anchors); err == nil {
		t.Fatal("NewSealer accepted no authorities")
	}
	if _, err := NewSealer([]string{"https://tsa.example/"}, rfc3161.Anchors{}); err == nil {
		t.Fatal("NewSealer accepted no anchors")
	}
}

func TestSealerAsksAFailedAuthorityOncePerPass(t *testing.T) {
	tsa := tsatest.New(t)
	var downCalls atomic.Int32
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downCalls.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer down.Close()
	up := httptest.NewServer(tsa)
	defer up.Close()
	s, err := NewSealer([]string{down.URL, up.URL}, tsa.Anchors)
	if err != nil {
		t.Fatal(err)
	}
	failed := map[string]bool{}
	for range 3 {
		if _, err := s.stamp(context.Background(), sealedBytes, failed); err != nil {
			t.Fatalf("stamp = %v", err)
		}
	}
	if n := downCalls.Load(); n != 1 {
		t.Fatalf("the failed authority was asked %d times in one pass, want 1", n)
	}

	up.Close()
	if _, err := s.stamp(context.Background(), sealedBytes, failed); err == nil {
		t.Fatal("stamp succeeded with every authority down")
	}
	if _, err := s.stamp(context.Background(), sealedBytes, failed); !errors.Is(err, errNoAuthority) {
		t.Fatalf("stamp after every authority failed = %v, want errNoAuthority", err)
	}
}
