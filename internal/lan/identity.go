package lan

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

const (
	keyFileName  = "machine-id.key"
	certFileName = "machine-id.pem"
)

// Identity holds the durable ECDSA P-256 machine identity used for LAN mTLS.
// MachineID is the lowercase hex SHA-256 of the canonical SPKI DER, matching
// directory.Announcement.Pin().
type Identity struct {
	MachineID string
	Cert      tls.Certificate
	PrivKey   *ecdsa.PrivateKey
	SPKIDER   []byte
}

// LoadOrCreateIdentity loads an existing machine identity from dir, or
// generates and atomically persists a new ECDSA P-256 keypair and self-signed
// TLS 1.3 certificate in <dir>/machine-id.key (0600) and <dir>/machine-id.pem (0644).
func LoadOrCreateIdentity(dir string) (*Identity, error) {
	if dir == "" {
		return nil, errors.New("lan: identity directory is required")
	}
	if err := ensureSafeDir(dir); err != nil {
		return nil, err
	}

	keyPath := filepath.Join(dir, keyFileName)
	certPath := filepath.Join(dir, certFileName)

	keyExists, err := checkRegularNoSymlink(keyPath)
	if err != nil {
		return nil, err
	}
	certExists, err := checkRegularNoSymlink(certPath)
	if err != nil {
		return nil, err
	}

	switch {
	case keyExists && certExists:
		return loadIdentity(keyPath, certPath)
	case keyExists != certExists:
		return nil, errors.New("lan: incomplete machine identity files; refusing to overwrite")
	default:
		return createAndSaveIdentity(dir, keyPath, certPath)
	}
}

func ensureSafeDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("lan: identity directory must not be a symlink")
	}
	if !info.IsDir() {
		return errors.New("lan: identity path is not a directory")
	}
	return nil
}

func checkRegularNoSymlink(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, errors.New("lan: identity file must not be a symlink")
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("lan: identity path must be a regular file")
	}
	return true, nil
}

func loadIdentity(keyPath, certPath string) (*Identity, error) {
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, err
	}

	priv, err := parseP256PrivateKeyPEM(keyPEM)
	if err != nil {
		return nil, err
	}
	cert, err := parseSingleCertificatePEM(certPEM)
	if err != nil {
		return nil, err
	}

	spkiDER, err := parseCertP256SPKI(cert)
	if err != nil {
		return nil, err
	}
	if !priv.PublicKey.Equal(cert.PublicKey) {
		return nil, errors.New("lan: identity certificate does not match private key")
	}
	privSPKI, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil || !bytes.Equal(privSPKI, spkiDER) {
		return nil, errors.New("lan: identity private key SPKI mismatch")
	}

	machineID := sha256Hex(spkiDER)
	tlsCert := tls.Certificate{
		Certificate: [][]byte{cert.Raw},
		PrivateKey:  priv,
		Leaf:        cert,
	}
	return &Identity{
		MachineID: machineID,
		Cert:      tlsCert,
		PrivKey:   priv,
		SPKIDER:   spkiDER,
	}, nil
}

func createAndSaveIdentity(dir, keyPath, certPath string) (*Identity, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	spkiDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, err
	}
	machineID := sha256Hex(spkiDER)

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: machineID},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, err
	}
	// Ensure canonical SPKI bytes in parsed cert match our marshaled SPKI.
	if !bytes.Equal(cert.RawSubjectPublicKeyInfo, spkiDER) {
		return nil, errors.New("lan: generated certificate SPKI is not canonical")
	}

	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})

	keyTmp, err := writeTempFile(dir, ".machine-id.key.*", keyPEM, 0o600)
	if err != nil {
		return nil, err
	}
	certTmp, err := writeTempFile(dir, ".machine-id.pem.*", certPEM, 0o644)
	if err != nil {
		_ = os.Remove(keyTmp)
		return nil, err
	}

	// Re-verify targets are not symlinks immediately before renaming.
	if _, err := checkRegularNoSymlink(keyPath); err != nil {
		_ = os.Remove(keyTmp)
		_ = os.Remove(certTmp)
		return nil, err
	}
	if _, err := checkRegularNoSymlink(certPath); err != nil {
		_ = os.Remove(keyTmp)
		_ = os.Remove(certTmp)
		return nil, err
	}

	if err := os.Rename(keyTmp, keyPath); err != nil {
		_ = os.Remove(keyTmp)
		_ = os.Remove(certTmp)
		return nil, err
	}
	if err := os.Rename(certTmp, certPath); err != nil {
		_ = os.Remove(certTmp)
		_ = os.Remove(keyPath)
		return nil, err
	}

	tlsCert := tls.Certificate{
		Certificate: [][]byte{cert.Raw},
		PrivateKey:  priv,
		Leaf:        cert,
	}
	return &Identity{
		MachineID: machineID,
		Cert:      tlsCert,
		PrivKey:   priv,
		SPKIDER:   spkiDER,
	}, nil
}

func writeTempFile(dir, pattern string, data []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	tmpPath := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}
	if err := f.Chmod(mode); err != nil {
		cleanup()
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return "", err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return tmpPath, nil
}

func parseP256PrivateKeyPEM(data []byte) (*ecdsa.PrivateKey, error) {
	block, rest := pem.Decode(data)
	if block == nil {
		return nil, errors.New("lan: invalid private key PEM")
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("lan: unexpected trailing data in private key PEM")
	}
	var parsed any
	var err error
	switch block.Type {
	case "PRIVATE KEY":
		parsed, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		parsed, err = x509.ParseECPrivateKey(block.Bytes)
	default:
		return nil, errors.New("lan: unsupported private key PEM type")
	}
	if err != nil {
		return nil, errors.New("lan: failed to parse private key")
	}
	priv, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || priv.Curve != elliptic.P256() {
		return nil, errors.New("lan: private key must be ECDSA P-256")
	}
	return priv, nil
}

func parseSingleCertificatePEM(data []byte) (*x509.Certificate, error) {
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("lan: invalid certificate PEM")
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("lan: certificate PEM must contain exactly one certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errors.New("lan: failed to parse certificate")
	}
	return cert, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
