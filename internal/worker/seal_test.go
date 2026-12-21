package worker

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/rfc3161"
	"github.com/digitorus/timestamp"
)

// testTSA answers time-stamp requests with a token from a throwaway PKI.
type testTSA struct {
	anchors rfc3161.Anchors
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	// imprint, when set, replaces the hash the TSA stamps.
	imprint []byte
}

func newTestTSA(t *testing.T) *testTSA {
	t.Helper()
	now := time.Now()
	rootKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rootTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test root"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTmpl, rootTmpl, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := x509.ParseCertificate(rootDER)
	eku, _ := asn1.Marshal([]asn1.ObjectIdentifier{{1, 3, 6, 1, 5, 5, 7, 3, 8}})
	tsaKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tsaTmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "test tsa"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtraExtensions: []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 37}, Critical: true, Value: eku}}}
	tsaDER, err := x509.CreateCertificate(rand.Reader, tsaTmpl, root, &tsaKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	tsa, _ := x509.ParseCertificate(tsaDER)
	anchors, err := rfc3161.ParseAnchors(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root.Raw}))
	if err != nil {
		t.Fatal(err)
	}
	return &testTSA{anchors: anchors, cert: tsa, key: tsaKey}
}

func (s *testTSA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req, err := timestamp.ParseRequest(body)
	if err != nil || r.Header.Get("Content-Type") != "application/timestamp-query" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	hashed := req.HashedMessage
	if s.imprint != nil {
		hashed = s.imprint
	}
	ts := timestamp.Timestamp{HashAlgorithm: crypto.SHA256, HashedMessage: hashed, Time: time.Now().UTC().Truncate(time.Second),
		Policy: asn1.ObjectIdentifier{1, 2, 3, 4, 1}, Nonce: req.Nonce, AddTSACertificate: true}
	resp, err := ts.CreateResponseWithOpts(s.cert, s.key, crypto.SHA256)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/timestamp-reply")
	_, _ = w.Write(resp)
}

var sealedBytes = []byte(`{"grant_id":"01a167fd-51d9-76ba-b563-496e2bd89646","mode":"allow_once"}`)

func TestSealerFallsBackToTheNextAuthority(t *testing.T) {
	tsa := newTestTSA(t)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) }))
	defer down.Close()
	up := httptest.NewServer(tsa)
	defer up.Close()
	s, err := NewSealer([]string{down.URL, up.URL}, tsa.anchors)
	if err != nil {
		t.Fatal(err)
	}
	seal, err := s.Stamp(context.Background(), sealedBytes)
	if err != nil {
		t.Fatalf("Stamp = %v", err)
	}
	if _, err := rfc3161.Verify(seal.Token, sealedBytes, tsa.anchors); err != nil {
		t.Fatalf("stored token does not verify over the sealed bytes: %v", err)
	}
	if len(seal.Token) == 0 || seal.GenTime.IsZero() {
		t.Fatal("seal lacks token or genTime")
	}
}

func TestSealerRefusesATokenOverOtherBytes(t *testing.T) {
	tsa := newTestTSA(t)
	other := sha256.Sum256([]byte("something else"))
	tsa.imprint = other[:]
	srv := httptest.NewServer(tsa)
	defer srv.Close()
	s, _ := NewSealer([]string{srv.URL}, tsa.anchors)
	if _, err := s.Stamp(context.Background(), sealedBytes); err == nil {
		t.Fatal("Stamp accepted a token over other bytes")
	}
}

func TestSealerRefusesAnUntrustedAuthority(t *testing.T) {
	tsa := newTestTSA(t)
	stranger := newTestTSA(t)
	srv := httptest.NewServer(stranger)
	defer srv.Close()
	s, _ := NewSealer([]string{srv.URL}, tsa.anchors)
	if _, err := s.Stamp(context.Background(), sealedBytes); err == nil {
		t.Fatal("Stamp accepted a token that does not chain to the anchors")
	}
}

func TestSealerRefusesAnOversizedResponse(t *testing.T) {
	tsa := newTestTSA(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte{0x30}, maxTimestampResponse+10))
	}))
	defer srv.Close()
	s, _ := NewSealer([]string{srv.URL}, tsa.anchors)
	if _, err := s.Stamp(context.Background(), sealedBytes); err == nil {
		t.Fatal("Stamp accepted an oversized response")
	}
}

func TestNewSealerNeedsAuthoritiesAndAnchors(t *testing.T) {
	tsa := newTestTSA(t)
	if _, err := NewSealer(nil, tsa.anchors); err == nil {
		t.Fatal("NewSealer accepted no authorities")
	}
	if _, err := NewSealer([]string{"https://tsa.example/"}, rfc3161.Anchors{}); err == nil {
		t.Fatal("NewSealer accepted no anchors")
	}
}
