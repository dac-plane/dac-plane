// Package rfc3161 requests and verifies RFC 3161 time-stamp tokens over
// exact byte strings (ADR-0035).
//
// A token proves that the bytes existed no later than its genTime, judged
// against trust anchors the operator configures. The package names no
// time-stamping authority: callers pass the URLs and anchors from
// configuration. Revocation is not checked; a token is judged by its chain as
// it stood at genTime, and a TSA whose key is later compromised is handled by
// removing or replacing its anchor.
package rfc3161

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // ESSCertID (RFC 2634) is defined over SHA-1; it identifies, it does not protect.
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"time"

	"github.com/digitorus/pkcs7"
	"github.com/digitorus/timestamp"
)

// ErrInvalidToken reports a token that does not prove the bytes existed at
// its genTime under the configured anchors. Its wrapped message says which
// check failed; callers should not branch on the text.
var ErrInvalidToken = errors.New("invalid time-stamp token")

var (
	oidTSTInfo              = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 16, 1, 4}
	oidSigningCertificate   = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 16, 2, 12}
	oidSigningCertificateV2 = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 16, 2, 47}
	oidExtKeyUsage          = asn1.ObjectIdentifier{2, 5, 29, 37}
	oidSHA256               = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 1}
	oidSHA384               = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 2}
	oidSHA512               = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 3}
)

// Anchors are the trust anchors a token's signer must chain to.
type Anchors struct {
	pool  *x509.CertPool
	count int
}

// ParseAnchors reads one or more PEM CERTIFICATE blocks. Anything else in the
// input is an error, so a misplaced key or a truncated file is not silently
// ignored.
func ParseAnchors(data []byte) (Anchors, error) {
	a := Anchors{pool: x509.NewCertPool()}
	rest := bytes.TrimSpace(data)
	for len(rest) > 0 {
		// pem.Decode skips text before a block and, past a malformed block,
		// returns the next good one, so a corrupted or truncated block ahead
		// of a valid one would pass unseen. Each block must start where the
		// last one ended, and what it consumed must hold only that block.
		if !bytes.HasPrefix(rest, []byte("-----BEGIN ")) {
			return Anchors{}, errors.New("rfc3161: trust anchors: input is not PEM")
		}
		before := rest
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil || bytes.Count(before[:len(before)-len(rest)], []byte("-----BEGIN ")) != 1 {
			return Anchors{}, errors.New("rfc3161: trust anchors: input is not PEM")
		}
		if block.Type != "CERTIFICATE" {
			return Anchors{}, fmt.Errorf("rfc3161: trust anchors: unexpected PEM block %q", block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return Anchors{}, fmt.Errorf("rfc3161: trust anchors: %w", err)
		}
		a.pool.AddCert(cert)
		a.count++
		rest = bytes.TrimSpace(rest)
	}
	if a.count == 0 {
		return Anchors{}, errors.New("rfc3161: trust anchors: no certificate")
	}
	return a, nil
}

// Empty reports whether no anchor is configured.
func (a Anchors) Empty() bool { return a.count == 0 }

// Request is a DER time-stamp request over SHA-256 of the sealed bytes, with
// a fresh nonce and a request for the TSA's certificate.
type Request struct {
	DER   []byte
	Nonce *big.Int
}

// NewRequest builds the request for data.
func NewRequest(data []byte) (Request, error) {
	nonce, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	if err != nil {
		return Request{}, err
	}
	der, err := timestamp.CreateRequest(bytes.NewReader(data), &timestamp.RequestOptions{Hash: crypto.SHA256, Certificates: true, Nonce: nonce})
	if err != nil {
		return Request{}, err
	}
	return Request{DER: der, Nonce: nonce}, nil
}

// Seal is a verified token.
type Seal struct {
	// Token is the DER TimeStampToken, the part a customer verifies.
	Token   []byte
	GenTime time.Time
	Serial  *big.Int
	Signer  *x509.Certificate
}

// TokenFromResponse extracts the TimeStampToken from a granted TSA response
// and checks that it answers req: the same nonce and an imprint over data.
// It then verifies the token in full.
func TokenFromResponse(resp []byte, req Request, data []byte, anchors Anchors) (Seal, error) {
	var raw struct {
		Status struct {
			Status       int
			StatusString []asn1.RawValue `asn1:"optional"`
			FailInfo     asn1.BitString  `asn1:"optional"`
		}
		TimeStampToken asn1.RawValue `asn1:"optional"`
	}
	rest, err := asn1.Unmarshal(resp, &raw)
	if err != nil {
		return Seal{}, fmt.Errorf("%w: response: %v", ErrInvalidToken, err)
	}
	if len(rest) > 0 {
		return Seal{}, fmt.Errorf("%w: response: trailing data", ErrInvalidToken)
	}
	// RFC 3161 section 2.4.2: granted (0) and grantedWithMods (1) both carry
	// a token. Anything else is a refusal, whatever else the response holds.
	if status := raw.Status.Status; status != int(timestamp.Granted) && status != int(timestamp.GrantedWithMods) {
		return Seal{}, fmt.Errorf("%w: response: status %d, not granted", ErrInvalidToken, status)
	}
	if len(raw.TimeStampToken.FullBytes) == 0 {
		return Seal{}, fmt.Errorf("%w: response: no token", ErrInvalidToken)
	}
	seal, info, err := verify(raw.TimeStampToken.FullBytes, data, anchors)
	if err != nil {
		return Seal{}, err
	}
	if req.Nonce == nil || info.Nonce == nil || info.Nonce.Cmp(req.Nonce) != 0 {
		return Seal{}, fmt.Errorf("%w: nonce does not match the request", ErrInvalidToken)
	}
	return seal, nil
}

// Verify checks that token proves data existed no later than its genTime:
// the message imprint over data, the CMS messageDigest and signature over the
// signed attributes, a signing-certificate attribute (ESSCertIDv2 or
// ESSCertID) that names the signer, the signer's single critical
// timeStamping extended key usage, and a chain to anchors valid at genTime.
func Verify(token, data []byte, anchors Anchors) (Seal, error) {
	seal, _, err := verify(token, data, anchors)
	return seal, err
}

func verify(token, data []byte, anchors Anchors) (Seal, *timestamp.Timestamp, error) {
	fail := func(format string, args ...any) (Seal, *timestamp.Timestamp, error) {
		return Seal{}, nil, fmt.Errorf("%w: %s", ErrInvalidToken, fmt.Sprintf(format, args...))
	}
	if anchors.Empty() {
		return fail("no trust anchors configured")
	}
	if len(token) == 0 {
		return fail("empty token")
	}
	if err := checkDER(token, 0); err != nil {
		return fail("not DER: %v", err)
	}
	p7, err := pkcs7.Parse(token)
	if err != nil {
		return fail("parse: %v", err)
	}
	if len(p7.Signers) != 1 {
		return fail("%d signers, want 1", len(p7.Signers))
	}
	if len(p7.Signers[0].AuthenticatedAttributes) == 0 {
		return fail("no signed attributes")
	}
	var contentType asn1.ObjectIdentifier
	if err := p7.UnmarshalSignedAttribute(pkcs7.OIDAttributeContentType, &contentType); err != nil || !contentType.Equal(oidTSTInfo) {
		return fail("content type is not TSTInfo")
	}
	ts, err := timestamp.Parse(token)
	if err != nil {
		return fail("TSTInfo: %v", err)
	}
	if err := checkImprint(ts, data); err != nil {
		return fail("%v", err)
	}
	signer := signerCertificate(p7)
	if signer == nil {
		return fail("signer certificate not in token")
	}
	if err := checkSigningCertificate(p7, signer); err != nil {
		return fail("%v", err)
	}
	if err := checkTimeStampingEKU(signer); err != nil {
		return fail("%v", err)
	}
	intermediates := x509.NewCertPool()
	for _, c := range p7.Certificates {
		if c != signer {
			intermediates.AddCert(c)
		}
	}
	err = p7.VerifyWithOpts(x509.VerifyOptions{
		Roots:         anchors.pool,
		Intermediates: intermediates,
		CurrentTime:   ts.Time,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageTimeStamping},
	})
	if err != nil {
		return fail("signature or chain: %v", err)
	}
	return Seal{Token: token, GenTime: ts.Time, Serial: ts.SerialNumber, Signer: signer}, ts, nil
}

// checkDER walks every TLV and refuses what BER allows and DER forbids in
// lengths: the indefinite form, the long form for a length under 128, and
// leading zero length octets. The CMS parser underneath converts BER to DER
// before parsing, so without this a token whose bytes differ from what the
// TSA signed could still verify.
func checkDER(b []byte, depth int) error {
	if depth > 32 {
		return errors.New("nested too deeply")
	}
	for len(b) > 0 {
		if len(b) < 2 {
			return errors.New("truncated")
		}
		tag, i := b[0], 1
		if tag&0x1f == 0x1f {
			for ; i < len(b) && b[i]&0x80 != 0; i++ {
			}
			i++
			if i >= len(b) {
				return errors.New("truncated tag")
			}
		}
		l := int(b[i])
		i++
		if l == 0x80 {
			return errors.New("indefinite length")
		}
		if l > 0x80 {
			n := l & 0x7f
			if n > 4 || i+n > len(b) {
				return errors.New("bad length")
			}
			if b[i] == 0 {
				return errors.New("length has a leading zero")
			}
			l = 0
			for _, c := range b[i : i+n] {
				l = l<<8 | int(c)
			}
			if l < 0x80 {
				return errors.New("long-form length under 128")
			}
			i += n
		}
		if l > len(b)-i {
			return errors.New("length beyond data")
		}
		if tag&0x20 != 0 {
			if err := checkDER(b[i:i+l], depth+1); err != nil {
				return err
			}
		}
		b = b[i+l:]
	}
	return nil
}

func checkImprint(ts *timestamp.Timestamp, data []byte) error {
	switch ts.HashAlgorithm {
	case crypto.SHA256, crypto.SHA384, crypto.SHA512:
	default:
		return fmt.Errorf("imprint uses %v, want SHA-256 or stronger", ts.HashAlgorithm)
	}
	h := ts.HashAlgorithm.New()
	h.Write(data)
	if !bytes.Equal(h.Sum(nil), ts.HashedMessage) {
		return errors.New("message imprint does not match the sealed bytes")
	}
	return nil
}

func signerCertificate(p7 *pkcs7.PKCS7) *x509.Certificate {
	ias := p7.Signers[0].IssuerAndSerialNumber
	for _, c := range p7.Certificates {
		if c.SerialNumber.Cmp(ias.SerialNumber) == 0 && bytes.Equal(c.RawIssuer, ias.IssuerName.FullBytes) {
			return c
		}
	}
	return nil
}

type essCertIDv2 struct {
	HashAlgorithm pkix.AlgorithmIdentifier `asn1:"optional"`
	CertHash      []byte
	IssuerSerial  asn1.RawValue `asn1:"optional"`
}

type signingCertificateV2 struct {
	Certs    []essCertIDv2
	Policies asn1.RawValue `asn1:"optional"`
}

type essCertID struct {
	CertHash     []byte
	IssuerSerial asn1.RawValue `asn1:"optional"`
}

type signingCertificate struct {
	Certs    []essCertID
	Policies asn1.RawValue `asn1:"optional"`
}

// checkSigningCertificate requires ESSCertIDv2 or ESSCertID and that its
// first entry, which RFC 5035 and RFC 2634 reserve for the signer, hashes to
// the signer's certificate. Without it a TSA certificate could be swapped for
// another with the same key.
func checkSigningCertificate(p7 *pkcs7.PKCS7, signer *x509.Certificate) error {
	var v2 signingCertificateV2
	if err := p7.UnmarshalSignedAttribute(oidSigningCertificateV2, &v2); err == nil {
		if len(v2.Certs) == 0 {
			return errors.New("ESSCertIDv2 attribute names no certificate")
		}
		id := v2.Certs[0]
		var h crypto.Hash
		switch alg := id.HashAlgorithm.Algorithm; {
		case len(alg) == 0, alg.Equal(oidSHA256):
			h = crypto.SHA256
		case alg.Equal(oidSHA384):
			h = crypto.SHA384
		case alg.Equal(oidSHA512):
			h = crypto.SHA512
		default:
			return fmt.Errorf("ESSCertIDv2 uses unsupported hash %v", alg)
		}
		d := h.New()
		d.Write(signer.Raw)
		if !bytes.Equal(d.Sum(nil), id.CertHash) {
			return errors.New("ESSCertIDv2 does not match the signer certificate")
		}
		return nil
	}
	var v1 signingCertificate
	if err := p7.UnmarshalSignedAttribute(oidSigningCertificate, &v1); err == nil {
		if len(v1.Certs) == 0 {
			return errors.New("ESSCertID attribute names no certificate")
		}
		sum := sha1.Sum(signer.Raw) //nolint:gosec // see import
		if !bytes.Equal(sum[:], v1.Certs[0].CertHash) {
			return errors.New("ESSCertID does not match the signer certificate")
		}
		return nil
	}
	return errors.New("no signing-certificate attribute (ESSCertIDv2 or ESSCertID)")
}

// checkTimeStampingEKU applies RFC 3161 section 2.3: the TSA certificate has
// exactly one extended key usage, id-kp-timeStamping, marked critical.
func checkTimeStampingEKU(c *x509.Certificate) error {
	i := slices.IndexFunc(c.Extensions, func(e pkix.Extension) bool { return e.Id.Equal(oidExtKeyUsage) })
	if i < 0 || !c.Extensions[i].Critical {
		return errors.New("signer extended key usage is missing or not critical")
	}
	if len(c.UnknownExtKeyUsage) > 0 || !slices.Equal(c.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageTimeStamping}) {
		return errors.New("signer extended key usage is not exactly timeStamping")
	}
	return nil
}
