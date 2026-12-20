// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package tls

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
)

const (
	// Secret keys matching K8s TLS secret conventions plus dual-root rollover metadata.
	KeyCACert       = "ca.crt"
	KeyCAKey        = "ca.key"
	KeyPrevCACert   = "ca-prev.crt"
	KeyCAGeneration = "ca-generation"
	KeyTLSCert      = corev1.TLSCertKey       // "tls.crt"
	KeyTLSKey       = corev1.TLSPrivateKeyKey // "tls.key"

	// DefaultCAValidity is the validity window for the Operator's internal ECDSA P-256 CA.
	DefaultCAValidity = 10 * 365 * 24 * time.Hour
	// DefaultLeafValidity is the 90-day leaf validity mandated by Plugin v2 §3.3.
	DefaultLeafValidity = 90 * 24 * time.Hour
	// DefaultRotateBefore renews 90-day leaves at day 60 (30 days remaining).
	DefaultRotateBefore = 30 * 24 * time.Hour
)

// CABundle holds the active internal CA, optional previous CA during dual-root rollover,
// and the monotonically increasing CA generation counter.
type CABundle struct {
	CertPEM     []byte
	KeyPEM      []byte
	PrevCertPEM []byte
	Generation  int64

	Cert *x509.Certificate
	Key  *ecdsa.PrivateKey
}

// TrustBundlePEM returns the trust bundle containing the active CA and, during dual-root
// rollover, the previous CA root so old and new leaves verify concurrently.
func (ca *CABundle) TrustBundlePEM() []byte {
	if len(ca.PrevCertPEM) == 0 {
		return append([]byte(nil), ca.CertPEM...)
	}
	var buf bytes.Buffer
	buf.Write(bytes.TrimSpace(ca.CertPEM))
	buf.WriteByte('\n')
	buf.Write(bytes.TrimSpace(ca.PrevCertPEM))
	buf.WriteByte('\n')
	return buf.Bytes()
}

// DualRootActive reports whether a previous CA root is currently retained in the trust bundle.
func (ca *CABundle) DualRootActive() bool {
	return len(ca.PrevCertPEM) > 0
}

// LeafCert holds a minted mTLS leaf certificate, private key, and trust bundle.
type LeafCert struct {
	CertPEM        []byte
	KeyPEM         []byte
	TrustBundlePEM []byte
	NotAfter       time.Time
}

// GenerateCA mints a new ECDSA P-256 internal CA certificate.
func GenerateCA(organization string, now time.Time, validity time.Duration) (*CABundle, error) {
	if validity <= 0 {
		validity = DefaultCAValidity
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{organization},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("create CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse CA certificate: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("marshal CA key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	return &CABundle{
		CertPEM:    certPEM,
		KeyPEM:     keyPEM,
		Generation: 1,
		Cert:       cert,
		Key:        priv,
	}, nil
}

// BeginRollover generates a new active CA while preserving the existing active CA in PrevCertPEM
// for zero-downtime dual-root CA rollover.
func BeginRollover(current *CABundle, organization string, now time.Time, validity time.Duration) (*CABundle, error) {
	next, err := GenerateCA(organization, now, validity)
	if err != nil {
		return nil, err
	}
	next.PrevCertPEM = append([]byte(nil), current.CertPEM...)
	next.Generation = current.Generation + 1
	return next, nil
}

// CompleteRollover drops the previous CA root after all leaves have been re-signed by the new CA.
func CompleteRollover(current *CABundle) *CABundle {
	out := *current
	out.PrevCertPEM = nil
	return &out
}

// ParseCABundle parses a CABundle from a Kubernetes Secret's Data map.
func ParseCABundle(data map[string][]byte) (*CABundle, error) {
	certPEM := data[KeyCACert]
	keyPEM := data[KeyCAKey]
	if len(certPEM) == 0 || len(keyPEM) == 0 {
		return nil, fmt.Errorf("missing %s or %s in CA secret", KeyCACert, KeyCAKey)
	}
	cert, err := parseCertPEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("parse CA cert: %w", err)
	}
	key, err := parseECKeyPEM(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("parse CA key: %w", err)
	}

	var gen int64 = 1
	if rawGen := bytes.TrimSpace(data[KeyCAGeneration]); len(rawGen) > 0 {
		parsed, err := strconv.ParseInt(string(rawGen), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", KeyCAGeneration, err)
		}
		gen = parsed
	}

	return &CABundle{
		CertPEM:     append([]byte(nil), certPEM...),
		KeyPEM:      append([]byte(nil), keyPEM...),
		PrevCertPEM: append([]byte(nil), data[KeyPrevCACert]...),
		Generation:  gen,
		Cert:        cert,
		Key:         key,
	}, nil
}

// SecretData serializes a CABundle into a Kubernetes Secret Data map.
func (ca *CABundle) SecretData() map[string][]byte {
	data := map[string][]byte{
		KeyCACert:       append([]byte(nil), ca.CertPEM...),
		KeyCAKey:        append([]byte(nil), ca.KeyPEM...),
		KeyCAGeneration: []byte(strconv.FormatInt(ca.Generation, 10)),
	}
	if len(ca.PrevCertPEM) > 0 {
		data[KeyPrevCACert] = append([]byte(nil), ca.PrevCertPEM...)
	}
	return data
}

// MintLeaf mints an ECDSA P-256 mTLS leaf certificate with an EMPTY X.509 Common Name
// and the exact DNS SAN required by Plugin v2 §3.1 & §3.3.
func MintLeaf(ca *CABundle, dnsSAN string, now time.Time, validity time.Duration) (*LeafCert, error) {
	if dnsSAN == "" {
		return nil, fmt.Errorf("dnsSAN must not be empty")
	}
	if validity <= 0 {
		validity = DefaultLeafValidity
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate leaf key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}

	// X.509 Common Name is intentionally left empty per §3.1/§3.3 (74-char SaaS SAN exceeds 64-char CN).
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{},
		DNSNames:              []string{dnsSAN},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &priv.PublicKey, ca.Key)
	if err != nil {
		return nil, fmt.Errorf("sign leaf certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse leaf certificate: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("marshal leaf key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	return &LeafCert{
		CertPEM:        certPEM,
		KeyPEM:         keyPEM,
		TrustBundlePEM: ca.TrustBundlePEM(),
		NotAfter:       cert.NotAfter,
	}, nil
}

// NeedsRenewal returns true if the existing leaf Secret data is missing, invalid, mismatched
// in SAN or CN, not signed by the active CA, within rotateBefore of expiry, or has a stale CA bundle.
func NeedsRenewal(data map[string][]byte, ca *CABundle, expectedSAN string, now time.Time, rotateBefore time.Duration) (bool, *x509.Certificate) {
	if rotateBefore <= 0 {
		rotateBefore = DefaultRotateBefore
	}
	certPEM := data[KeyTLSCert]
	keyPEM := data[KeyTLSKey]
	if len(certPEM) == 0 || len(keyPEM) == 0 {
		return true, nil
	}
	cert, err := parseCertPEM(certPEM)
	if err != nil {
		return true, nil
	}
	if _, err := parseECKeyPEM(keyPEM); err != nil {
		return true, nil
	}

	// Enforce empty CN and exact single DNS SAN.
	if cert.Subject.CommonName != "" {
		return true, cert
	}
	if len(cert.DNSNames) != 1 || cert.DNSNames[0] != expectedSAN {
		return true, cert
	}

	// Must verify specifically against the active CA (triggers re-sign during CA rollover).
	activePool := x509.NewCertPool()
	activePool.AddCert(ca.Cert)
	if _, err := cert.Verify(x509.VerifyOptions{
		DNSName:     expectedSAN,
		Roots:       activePool,
		CurrentTime: now,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}); err != nil {
		return true, cert
	}

	// Renew when remaining validity is below rotateBefore (e.g. <30d left on a 90d leaf).
	if cert.NotAfter.Sub(now) <= rotateBefore {
		return true, cert
	}

	// Trust bundle must match current CA bundle (handles dual-root add/drop).
	if !bytes.Equal(bytes.TrimSpace(data[KeyCACert]), bytes.TrimSpace(ca.TrustBundlePEM())) {
		return true, cert
	}

	return false, cert
}

// SecretData serializes a LeafCert into a Kubernetes Secret Data map.
func (l *LeafCert) SecretData() map[string][]byte {
	return map[string][]byte{
		KeyTLSCert: append([]byte(nil), l.CertPEM...),
		KeyTLSKey:  append([]byte(nil), l.KeyPEM...),
		KeyCACert:  append([]byte(nil), l.TrustBundlePEM...),
	}
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate serial: %w", err)
	}
	return n, nil
}

func parseCertPEM(pemBytes []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("failed to decode certificate PEM")
	}
	return x509.ParseCertificate(block.Bytes)
}

func parseECKeyPEM(pemBytes []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("failed to decode private key PEM")
	}
	return x509.ParseECPrivateKey(block.Bytes)
}
