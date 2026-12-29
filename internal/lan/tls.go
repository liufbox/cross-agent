package lan

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"time"
)

// ServerTLSConfig returns a TLS 1.3 mTLS server config that requires every
// client to present a single ECDSA P-256 certificate with canonical SPKI DER.
// System CAs are intentionally ignored; peer identity is verified by SPKI pin
// at the application layer using PeerMachineID.
func ServerTLSConfig(id *Identity) *tls.Config {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAnyClientCert,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) != 1 {
				return errors.New("lan: peer must present exactly one certificate")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return errors.New("lan: invalid peer certificate")
			}
			if _, err := parseCertP256SPKI(cert); err != nil {
				return err
			}
			return nil
		},
	}
	if id != nil {
		cfg.Certificates = []tls.Certificate{id.Cert}
	}
	return cfg
}

// ClientTLSConfig returns a TLS 1.3 mTLS client config that skips system CA
// verification and strictly pins the server to expectedCenterPin (64 lowercase
// hex SHA-256 of canonical ECDSA P-256 SPKI DER). An empty or invalid pin
// causes every handshake to fail.
func ClientTLSConfig(id *Identity, expectedCenterPin string) *tls.Config {
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if !isHex64(expectedCenterPin) {
				return errors.New("lan: expected center pin must be 64 lowercase hex characters")
			}
			if len(rawCerts) != 1 {
				return errors.New("lan: server must present exactly one certificate")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return errors.New("lan: invalid server certificate")
			}
			spkiDER, err := parseCertP256SPKI(cert)
			if err != nil {
				return err
			}
			gotPin := sha256Hex(spkiDER)
			if subtle.ConstantTimeCompare([]byte(gotPin), []byte(expectedCenterPin)) != 1 {
				return errors.New("lan: server pin mismatch")
			}
			return nil
		},
	}
	if id != nil {
		cfg.Certificates = []tls.Certificate{id.Cert}
	}
	return cfg
}

// PeerMachineID extracts the authenticated peer's MachineID (lowercase hex
// SHA-256 of canonical SPKI DER) and a copy of its SPKI DER from r.TLS.
func PeerMachineID(r *http.Request) (string, []byte, bool) {
	if r == nil || r.TLS == nil || len(r.TLS.PeerCertificates) != 1 {
		return "", nil, false
	}
	spkiDER, err := parseCertP256SPKI(r.TLS.PeerCertificates[0])
	if err != nil {
		return "", nil, false
	}
	out := make([]byte, len(spkiDER))
	copy(out, spkiDER)
	return sha256Hex(out), out, true
}

// NewTransport returns a bounded TLS 1.3 mTLS transport pinned to
// expectedCenterPin suitable for reuse across requests.
func NewTransport(id *Identity, expectedCenterPin string) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 8
	transport.MaxIdleConnsPerHost = 4
	transport.IdleConnTimeout = 150 * time.Second
	transport.TLSClientConfig = ClientTLSConfig(id, expectedCenterPin)
	return transport
}

// NewHTTPClient returns an HTTP client configured for TLS 1.3 mTLS pinned to
// expectedCenterPin, with HTTP redirects disabled.
func NewHTTPClient(id *Identity, expectedCenterPin string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: NewTransport(id, expectedCenterPin),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func parseCertP256SPKI(cert *x509.Certificate) ([]byte, error) {
	if cert == nil {
		return nil, errors.New("lan: missing certificate")
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, errors.New("lan: certificate public key must be ECDSA P-256")
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, errors.New("lan: certificate public key is not encodable")
	}
	if len(cert.RawSubjectPublicKeyInfo) == 0 || !bytes.Equal(der, cert.RawSubjectPublicKeyInfo) {
		return nil, errors.New("lan: certificate SPKI DER is not canonical")
	}
	return der, nil
}
