package rfc3161

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"testing"
	"time"

	"github.com/digitorus/timestamp"
)

var genTime = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

type pki struct {
	root     *x509.Certificate
	rootKey  *ecdsa.PrivateKey
	anchors  Anchors
	tsa      *x509.Certificate
	tsaKey   *ecdsa.PrivateKey
	notAfter time.Time
}

func key(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func certificate(t *testing.T, tmpl, parent *x509.Certificate, pub *ecdsa.PublicKey, signer *ecdsa.PrivateKey) *x509.Certificate {
	t.Helper()
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func anchorsOf(t *testing.T, certs ...*x509.Certificate) Anchors {
	t.Helper()
	var buf bytes.Buffer
	for _, c := range certs {
		_ = pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	a, err := ParseAnchors(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func rootCA(t *testing.T, name string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	k := key(t)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: genTime.Add(-24 * time.Hour), NotAfter: genTime.Add(365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	return certificate(t, tmpl, tmpl, &k.PublicKey, k), k
}

// tsaTemplate is a conforming TSA certificate; tests mutate a copy.
func tsaTemplate() *x509.Certificate {
	ekuValue, _ := asn1.Marshal([]asn1.ObjectIdentifier{{1, 3, 6, 1, 5, 5, 7, 3, 8}})
	return &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "test tsa"},
		// The signing library stamps CMS signingTime from the wall clock and
		// refuses a signer that has expired by then, so the leaf must stay
		// valid now, not only at genTime.
		NotBefore: genTime.Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage:        x509.KeyUsageDigitalSignature,
		ExtraExtensions: []pkix.Extension{{Id: oidExtKeyUsage, Critical: true, Value: ekuValue}},
	}
}

func newPKI(t *testing.T, mutate func(*x509.Certificate)) pki {
	t.Helper()
	root, rootKey := rootCA(t, "test root")
	tmpl := tsaTemplate()
	if mutate != nil {
		mutate(tmpl)
	}
	k := key(t)
	return pki{root: root, rootKey: rootKey, anchors: anchorsOf(t, root), tsa: certificate(t, tmpl, root, &k.PublicKey, rootKey), tsaKey: k}
}

// respond answers a request as a TSA would, at genTime.
func (p pki) respond(t *testing.T, data []byte, nonce *big.Int) []byte {
	t.Helper()
	return p.respondAt(t, data, nonce, genTime)
}

func (p pki) respondAt(t *testing.T, data []byte, nonce *big.Int, at time.Time) []byte {
	t.Helper()
	sum := sha256.Sum256(data)
	ts := timestamp.Timestamp{
		HashAlgorithm: crypto.SHA256, HashedMessage: sum[:], Time: at,
		Policy: asn1.ObjectIdentifier{1, 2, 3, 4, 1},
		Nonce:  nonce, AddTSACertificate: true,
	}
	resp, err := ts.CreateResponseWithOpts(p.tsa, p.tsaKey, crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func tokenOf(t *testing.T, resp []byte) []byte {
	t.Helper()
	ts, err := timestamp.ParseResponse(resp)
	if err != nil {
		t.Fatal(err)
	}
	return ts.RawToken
}

var data = []byte(`{"grant_id":"ddee9a0a-fe65-4605-9e16-077116e8ffd9","mode":"allow_once"}`)

func TestVerifyAcceptsAConformingToken(t *testing.T) {
	p := newPKI(t, nil)
	req, err := NewRequest(data)
	if err != nil {
		t.Fatal(err)
	}
	seal, err := TokenFromResponse(p.respond(t, data, req.Nonce), req, data, p.anchors)
	if err != nil {
		t.Fatalf("TokenFromResponse: %v", err)
	}
	if !seal.GenTime.Equal(genTime) || seal.Serial == nil || !seal.Signer.Equal(p.tsa) {
		t.Fatalf("seal = %v %v %v", seal.GenTime, seal.Serial, seal.Signer.Subject)
	}
	again, err := Verify(seal.Token, data, p.anchors)
	if err != nil || !again.GenTime.Equal(genTime) {
		t.Fatalf("Verify(stored token) = %v, %v", again.GenTime, err)
	}
}

func TestVerifyRejects(t *testing.T) {
	p := newPKI(t, nil)
	token := tokenOf(t, p.respond(t, data, nil))
	lookalike, _ := rootCA(t, "test root") // same name, different key
	flipped := bytes.Clone(token)
	flipped[len(flipped)-3] ^= 0x01 // inside the signature, the last field of the token

	cases := []struct {
		name    string
		token   []byte
		data    []byte
		anchors Anchors
	}{
		{"changed body", token, append(bytes.Clone(data), ' '), p.anchors},
		{"flipped signature bit", flipped, data, p.anchors},
		{"look-alike root", token, data, anchorsOf(t, lookalike)},
		{"no anchors", token, data, Anchors{}},
		{"empty token", nil, data, p.anchors},
		{"truncated token", token[:len(token)/2], data, p.anchors},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Verify(c.token, c.data, c.anchors); !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("Verify = %v, want ErrInvalidToken", err)
			}
		})
	}
}

func TestVerifyRejectsNonConformingSigners(t *testing.T) {
	serverAuth := asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 1}
	timeStamping := asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 8}
	eku := func(critical bool, oids ...asn1.ObjectIdentifier) func(*x509.Certificate) {
		return func(c *x509.Certificate) {
			v, _ := asn1.Marshal(oids)
			c.ExtraExtensions = []pkix.Extension{{Id: oidExtKeyUsage, Critical: critical, Value: v}}
		}
	}
	cases := []struct {
		name   string
		mutate func(*x509.Certificate)
	}{
		{"extended key usage not critical", eku(false, timeStamping)},
		{"extended key usage beyond timeStamping", eku(true, timeStamping, serverAuth)},
		{"no extended key usage", func(c *x509.Certificate) { c.ExtraExtensions = nil }},
		{"certificate not yet valid at genTime", func(c *x509.Certificate) {
			c.NotBefore = genTime.Add(time.Hour)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := newPKI(t, c.mutate)
			if _, err := Verify(tokenOf(t, p.respond(t, data, nil)), data, p.anchors); !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("Verify = %v, want ErrInvalidToken", err)
			}
		})
	}
}

func TestVerifyJudgesTheChainAtGenTime(t *testing.T) {
	// The certificate is valid when the token is signed but expired at the
	// genTime the token states, so the chain is judged at genTime, not now.
	p := newPKI(t, func(c *x509.Certificate) {
		c.NotBefore, c.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	})
	late := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	if _, err := Verify(tokenOf(t, p.respondAt(t, data, nil, late)), data, p.anchors); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Verify = %v, want ErrInvalidToken", err)
	}
	ok := time.Now().UTC().Truncate(time.Second)
	if _, err := Verify(tokenOf(t, p.respondAt(t, data, nil, ok)), data, p.anchors); err != nil {
		t.Fatalf("Verify(within validity) = %v", err)
	}
}

func TestVerifyRejectsASwappedSignerCertificate(t *testing.T) {
	// A second certificate for the same key, same issuer and serial, but a
	// different subject: the CMS signature still verifies, the ESS
	// signing-certificate attribute does not.
	p := newPKI(t, nil)
	token := tokenOf(t, p.respond(t, data, nil))
	tmpl := tsaTemplate()
	tmpl.Subject = pkix.Name{CommonName: "test tsb"} // same length, so the token stays well formed
	other := certificate(t, tmpl, p.root, &p.tsaKey.PublicKey, p.rootKey)
	for len(other.Raw) != len(p.tsa.Raw) { // ECDSA signatures vary in length by a byte or two
		other = certificate(t, tmpl, p.root, &p.tsaKey.PublicKey, p.rootKey)
	}
	swapped := bytes.Replace(token, p.tsa.Raw, other.Raw, 1)
	if bytes.Equal(swapped, token) {
		t.Fatal("signer certificate not found in token")
	}
	if _, err := Verify(swapped, data, p.anchors); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Verify = %v, want ErrInvalidToken", err)
	}
}

func TestVerifyRejectsBER(t *testing.T) {
	p := newPKI(t, nil)
	token := tokenOf(t, p.respond(t, data, nil))
	// Re-encode the outer length in the long form with a leading zero, which
	// BER accepts and DER forbids. The content is unchanged.
	if token[1]&0x80 == 0 || token[1]&0x7f > 3 {
		t.Fatalf("unexpected outer length octet %#x", token[1])
	}
	n := int(token[1] & 0x7f)
	ber := append([]byte{token[0], byte(0x80 | (n + 1)), 0}, token[2:]...)
	if _, err := Verify(ber, data, p.anchors); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Verify = %v, want ErrInvalidToken", err)
	}
}

func TestTokenFromResponseRejectsAnotherNonce(t *testing.T) {
	p := newPKI(t, nil)
	req, err := NewRequest(data)
	if err != nil {
		t.Fatal(err)
	}
	resp := p.respond(t, data, new(big.Int).Add(req.Nonce, big.NewInt(1)))
	if _, err := TokenFromResponse(resp, req, data, p.anchors); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("TokenFromResponse = %v, want ErrInvalidToken", err)
	}
}

// TestVerifyARealToken checks a token a public TSA issued on 16 December 2026
// over the grant in #209's sample, against that TSA's published root.
func TestVerifyARealToken(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	anchors, err := ParseAnchors(read("digicert-trusted-root-g4.pem"))
	if err != nil {
		t.Fatal(err)
	}
	grant := read("grant.json")
	token := tokenOf(t, read("grant.tsr"))
	seal, err := Verify(token, grant, anchors)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if seal.GenTime.Year() != 2026 || seal.GenTime.Month() != time.December {
		t.Fatalf("genTime = %v", seal.GenTime)
	}
	if _, err := Verify(token, append(bytes.Clone(grant), '\n'), anchors); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Verify(changed grant) = %v, want ErrInvalidToken", err)
	}
}

func TestParseAnchorsRefusesNonCertificates(t *testing.T) {
	for name, in := range map[string]string{
		"empty":     "",
		"not pem":   "hello",
		"a key":     "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n",
		"truncated": "-----BEGIN CERTIFICATE-----\nAAAA",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseAnchors([]byte(in)); err == nil {
				t.Fatal("ParseAnchors accepted it")
			}
		})
	}
}

// withStatus re-encodes a granted response with another PKIStatus.
func withStatus(t *testing.T, resp []byte, status int) []byte {
	t.Helper()
	var r struct {
		Status struct{ Status int }
		Token  asn1.RawValue `asn1:"optional"`
	}
	if _, err := asn1.Unmarshal(resp, &r); err != nil {
		t.Fatal(err)
	}
	r.Status.Status = status
	out, err := asn1.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTokenFromResponseAcceptsOnlyGrantedStatuses(t *testing.T) {
	p := newPKI(t, nil)
	req, err := NewRequest(data)
	if err != nil {
		t.Fatal(err)
	}
	resp := p.respond(t, data, req.Nonce)
	for status, accept := range map[int]bool{0: true, 1: true, 2: false, 3: false, 5: false} {
		_, err := TokenFromResponse(withStatus(t, resp, status), req, data, p.anchors)
		if accept && err != nil {
			t.Errorf("status %d: TokenFromResponse = %v, want the token", status, err)
		}
		if !accept && !errors.Is(err, ErrInvalidToken) {
			t.Errorf("status %d: TokenFromResponse = %v, want ErrInvalidToken", status, err)
		}
	}
}

func TestParseAnchorsRefusesAnythingBeforeAValidCertificate(t *testing.T) {
	root, _ := rootCA(t, "test root")
	valid := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root.Raw})
	if _, err := ParseAnchors(valid); err != nil {
		t.Fatalf("ParseAnchors(valid) = %v", err)
	}
	for name, prefix := range map[string]string{
		"text":      "garbage\n",
		"truncated": "-----BEGIN CERTIFICATE-----\nAAAA\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseAnchors(append([]byte(prefix), valid...)); err == nil {
				t.Fatal("ParseAnchors accepted a corrupted prefix")
			}
		})
	}
}
