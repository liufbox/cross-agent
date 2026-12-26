package directory

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"time"
)

// Announcement is the minimal registry record used for LAN discovery.
// It carries no project number, original locator, machine name, native id,
// certificate body, message content or tokens. Timestamps are Unix
// milliseconds. Field names intentionally have no JSON tags to match the
// deployed agentlink-registry.service wire format exactly.
type Announcement struct {
	Version   int
	Key       string
	PublicKey []byte
	IP        string
	Port      int
	Issued    int64
	Until     int64
	Withdraw  bool
	Signature []byte
}

const (
	announcementVersion = 1
	locatorContext      = "AgentLink/R7/locator/v1\x00"
	signatureContext    = "AgentLink/R7/announcement/v1\x00"
	announcementTTLMs   = int64(180 * time.Second / time.Millisecond)
	clockSkewMs         = int64(30 * time.Second / time.Millisecond)
)

// announcementFields mirrors Announcement without Signature, in fixed order,
// and is the only encoding covered by the signature.
type announcementFields struct {
	Version   int
	Key       string
	PublicKey []byte
	IP        string
	Port      int
	Issued    int64
	Until     int64
	Withdraw  bool
}

// KeyFor maps a project locator to the registry Key: lowercase hex SHA-256
// over a fixed domain-separation prefix and the raw locator bytes. An empty
// locator yields an empty string.
func KeyFor(locator string) string {
	if locator == "" {
		return ""
	}
	sum := sha256.Sum256(append([]byte(locatorContext), locator...))
	return hex.EncodeToString(sum[:])
}

// Pin returns the publisher pin: lowercase hex SHA-256 of the SPKI DER in
// PublicKey.
func (a Announcement) Pin() string {
	sum := sha256.Sum256(a.PublicKey)
	return hex.EncodeToString(sum[:])
}

// Sign builds and signs an Announcement. key must be the KeyFor result for
// the project locator. priv must be an ECDSA P-256 key. A withdrawal record
// carries no address or port. Non-withdrawal records must satisfy the
// address policy for the node kind: loopback nodes publish only 127.0.0.1,
// office nodes publish only canonical RFC 1918 IPv4 addresses.
func Sign(priv *ecdsa.PrivateKey, key, ip string, port int, issued time.Time, withdraw bool, loopback bool) (Announcement, error) {
	if priv == nil || priv.Curve != elliptic.P256() || priv.PublicKey.Curve != elliptic.P256() {
		return Announcement{}, errors.New("directory: signing key must be ECDSA P-256")
	}
	if !isHex64(key) {
		return Announcement{}, errors.New("directory: key must be 64 lowercase hex characters")
	}
	if withdraw {
		ip, port = "", 0
	} else if err := checkAddress(ip, port, loopback); err != nil {
		return Announcement{}, err
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return Announcement{}, errors.New("directory: public key not encodable")
	}
	issuedMs := issued.UnixMilli()
	if issuedMs <= 0 {
		return Announcement{}, errors.New("directory: issued time out of range")
	}
	a := Announcement{
		Version:   announcementVersion,
		Key:       key,
		PublicKey: der,
		IP:        ip,
		Port:      port,
		Issued:    issuedMs,
		Until:     issuedMs + announcementTTLMs,
		Withdraw:  withdraw,
	}
	digest := signatureDigest(a)
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		return Announcement{}, err
	}
	a.Signature = sig
	return a, nil
}

// Verify checks an announcement against the expected Key and publisher Pin at
// time now, using the address policy for the node kind. It never stores or
// logs anything it inspects.
func Verify(a Announcement, key, pin string, now time.Time, loopback bool) error {
	if a.Version != announcementVersion {
		return errors.New("directory: unsupported announcement version")
	}
	if !isHex64(key) || !isHex64(pin) {
		return errors.New("directory: key and pin must be 64 lowercase hex characters")
	}
	if a.Key != key {
		return errors.New("directory: announcement key mismatch")
	}
	if a.Pin() != pin {
		return errors.New("directory: publisher pin mismatch")
	}
	pub, err := parseP256SPKI(a.PublicKey)
	if err != nil {
		return err
	}
	if a.Issued <= 0 {
		return errors.New("directory: issued must be positive")
	}
	if a.Until-a.Issued != announcementTTLMs {
		return errors.New("directory: validity period must be exactly 180 seconds")
	}
	nowMs := now.UnixMilli()
	if a.Until <= nowMs {
		return errors.New("directory: announcement expired")
	}
	if a.Issued > nowMs+clockSkewMs {
		return errors.New("directory: announcement issued too far in the future")
	}
	if a.Withdraw {
		if a.IP != "" || a.Port != 0 {
			return errors.New("directory: withdrawal must not carry an address")
		}
	} else if err := checkAddress(a.IP, a.Port, loopback); err != nil {
		return err
	}
	if len(a.Signature) == 0 {
		return errors.New("directory: missing signature")
	}
	digest := signatureDigest(a)
	if !ecdsa.VerifyASN1(pub, digest[:], a.Signature) {
		return errors.New("directory: invalid signature")
	}
	return nil
}

func signatureDigest(a Announcement) [sha256.Size]byte {
	body, _ := json.Marshal(announcementFields{
		Version:   a.Version,
		Key:       a.Key,
		PublicKey: a.PublicKey,
		IP:        a.IP,
		Port:      a.Port,
		Issued:    a.Issued,
		Until:     a.Until,
		Withdraw:  a.Withdraw,
	})
	return sha256.Sum256(append([]byte(signatureContext), body...))
}

func parseP256SPKI(der []byte) (*ecdsa.PublicKey, error) {
	if len(der) == 0 {
		return nil, errors.New("directory: missing public key")
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, errors.New("directory: public key is not SPKI DER")
	}
	key, ok := pub.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("directory: public key must be ECDSA P-256")
	}
	// The pin covers the raw bytes, so they must equal the canonical encoding
	// of the key actually used to verify.
	remarshaled, err := x509.MarshalPKIXPublicKey(key)
	if err != nil || !bytes.Equal(remarshaled, der) {
		return nil, errors.New("directory: public key is not canonical SPKI DER")
	}
	return key, nil
}

func checkAddress(ip string, port int, loopback bool) error {
	if !canonicalIPv4(ip) {
		return errors.New("directory: address must be canonical dotted IPv4")
	}
	if port < 1 || port > 65535 {
		return errors.New("directory: port out of range")
	}
	if loopback {
		if ip != "127.0.0.1" {
			return errors.New("directory: loopback nodes may publish only 127.0.0.1")
		}
		return nil
	}
	if !isRFC1918(ip) {
		return errors.New("directory: address must be an RFC 1918 IPv4 address")
	}
	return nil
}

func canonicalIPv4(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, part := range parts {
		if part == "" || len(part) > 3 {
			return false
		}
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
		if len(part) > 1 && part[0] == '0' {
			return false
		}
	}
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && ip.String() == s
}

func isRFC1918(s string) bool {
	ip := net.ParseIP(s).To4()
	if ip == nil {
		return false
	}
	return ip[0] == 10 ||
		(ip[0] == 172 && ip[1] >= 16 && ip[1] <= 31) ||
		(ip[0] == 192 && ip[1] == 168)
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
