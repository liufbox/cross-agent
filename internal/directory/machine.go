package directory

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MachineAnnouncement is the signed registry record for a team machine.
// Field names intentionally have no JSON tags to match the registry wire
// format exactly (PascalCase). Timestamps are Unix milliseconds.
type MachineAnnouncement struct {
	Version     int
	TeamKey     string
	MachineID   string
	MachineName string
	PublicKey   []byte
	IP          string
	Port        int
	Issued      int64
	Until       int64
	Withdraw    bool
	Signature   []byte
}

const (
	machineAnnouncementVersion = 1
	teamContext                = "AgentLink/R7/team/v1\x00"
	machineSignatureContext    = "AgentLink/R7/machine/v1\x00"
	machineTTLMs               = int64(300 * time.Second / time.Millisecond)
	maxMachineNameRunes        = 64
)

// machineAnnouncementFields mirrors MachineAnnouncement without Signature, in
// fixed order, and is the only encoding covered by the signature.
type machineAnnouncementFields struct {
	Version     int
	TeamKey     string
	MachineID   string
	MachineName string
	PublicKey   []byte
	IP          string
	Port        int
	Issued      int64
	Until       int64
	Withdraw    bool
}

// TeamKeyFor maps a team secret to the registry TeamKey: lowercase hex
// SHA-256 over a fixed domain-separation prefix and the raw secret bytes.
// An empty secret yields an empty string.
func TeamKeyFor(teamSecret string) string {
	if teamSecret == "" {
		return ""
	}
	sum := sha256.Sum256(append([]byte(teamContext), teamSecret...))
	return hex.EncodeToString(sum[:])
}

// Pin returns the lowercase hex SHA-256 of the SPKI DER in PublicKey.
func (a MachineAnnouncement) Pin() string {
	return sha256Hex(a.PublicKey)
}

// SignMachine builds and signs a MachineAnnouncement for the given ECDSA P-256
// private key. MachineID is set to the SHA-256 pin of PublicKey. Withdraw
// records force IP="" and Port=0. Non-withdraw records with Port==0 represent
// participant-only nodes and may carry an empty IP or a valid IP per policy.
// Non-withdraw records with Port>0 must satisfy the address policy (RFC 1918
// IPv4, or 127.0.0.1 in loopback mode).
func SignMachine(priv *ecdsa.PrivateKey, teamKey, machineName, ip string, port int, issued time.Time, withdraw, loopback bool) (MachineAnnouncement, error) {
	if priv == nil || priv.Curve != elliptic.P256() || priv.PublicKey.Curve != elliptic.P256() {
		return MachineAnnouncement{}, errors.New("directory: signing key must be ECDSA P-256")
	}
	if !isHex64(teamKey) {
		return MachineAnnouncement{}, errors.New("directory: team key must be 64 lowercase hex characters")
	}
	cleanName := sanitizeMachineName(machineName)
	if withdraw {
		ip, port = "", 0
	} else if err := checkMachineAddress(ip, port, loopback); err != nil {
		return MachineAnnouncement{}, err
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return MachineAnnouncement{}, errors.New("directory: public key not encodable")
	}
	issuedMs := issued.UnixMilli()
	if issuedMs <= 0 {
		return MachineAnnouncement{}, errors.New("directory: issued time out of range")
	}
	a := MachineAnnouncement{
		Version:     machineAnnouncementVersion,
		TeamKey:     teamKey,
		MachineID:   sha256Hex(der),
		MachineName: cleanName,
		PublicKey:   der,
		IP:          ip,
		Port:        port,
		Issued:      issuedMs,
		Until:       issuedMs + machineTTLMs,
		Withdraw:    withdraw,
	}
	digest := machineSignatureDigest(a)
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		return MachineAnnouncement{}, err
	}
	a.Signature = sig
	return a, nil
}

// VerifyMachine validates a MachineAnnouncement against teamKey at time now
// under the specified address policy (RFC 1918 IPv4, or 127.0.0.1 in loopback
// mode).
func VerifyMachine(a MachineAnnouncement, teamKey string, now time.Time, loopback bool) error {
	if a.Version != machineAnnouncementVersion {
		return errors.New("directory: unsupported machine announcement version")
	}
	if !isHex64(teamKey) {
		return errors.New("directory: team key must be 64 lowercase hex characters")
	}
	if a.TeamKey != teamKey {
		return errors.New("directory: machine team key mismatch")
	}
	if !isHex64(a.MachineID) {
		return errors.New("directory: machine id must be 64 lowercase hex characters")
	}
	pub, err := parseP256SPKI(a.PublicKey)
	if err != nil {
		return err
	}
	if a.Pin() != a.MachineID {
		return errors.New("directory: machine id does not match public key pin")
	}
	if !isValidMachineName(a.MachineName) {
		return errors.New("directory: invalid machine name")
	}
	if a.Issued <= 0 {
		return errors.New("directory: issued must be positive")
	}
	if a.Until-a.Issued != machineTTLMs {
		return errors.New("directory: machine validity period must be exactly 300 seconds")
	}
	nowMs := now.UnixMilli()
	if a.Until <= nowMs {
		return errors.New("directory: machine announcement expired")
	}
	if a.Issued > nowMs+clockSkewMs {
		return errors.New("directory: machine announcement issued too far in the future")
	}
	if a.Withdraw {
		if a.IP != "" || a.Port != 0 {
			return errors.New("directory: machine withdrawal must not carry an address")
		}
	} else if err := checkMachineAddress(a.IP, a.Port, loopback); err != nil {
		return err
	}
	if len(a.Signature) == 0 {
		return errors.New("directory: missing signature")
	}
	digest := machineSignatureDigest(a)
	if !ecdsa.VerifyASN1(pub, digest[:], a.Signature) {
		return errors.New("directory: invalid signature")
	}
	return nil
}

func checkMachineAddress(ip string, port int, loopback bool) error {
	if port < 0 || port > 65535 {
		return errors.New("directory: port out of range")
	}
	if port == 0 {
		if ip == "" {
			return nil
		}
		return checkIPPolicy(ip, loopback)
	}
	return checkAddress(ip, port, loopback)
}

func checkIPPolicy(ip string, loopback bool) error {
	if !canonicalIPv4(ip) {
		return errors.New("directory: address must be canonical dotted IPv4")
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

func sanitizeMachineName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsControl(r) || r == utf8.RuneError {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(cleaned) > maxMachineNameRunes {
		runes := []rune(cleaned)
		cleaned = strings.TrimSpace(string(runes[:maxMachineNameRunes]))
	}
	return cleaned
}

func isValidMachineName(name string) bool {
	if !utf8.ValidString(name) {
		return false
	}
	if strings.TrimSpace(name) != name {
		return false
	}
	if utf8.RuneCountInString(name) > maxMachineNameRunes {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func machineSignatureDigest(a MachineAnnouncement) [sha256.Size]byte {
	body, _ := json.Marshal(machineAnnouncementFields{
		Version:     a.Version,
		TeamKey:     a.TeamKey,
		MachineID:   a.MachineID,
		MachineName: a.MachineName,
		PublicKey:   a.PublicKey,
		IP:          a.IP,
		Port:        a.Port,
		Issued:      a.Issued,
		Until:       a.Until,
		Withdraw:    a.Withdraw,
	})
	return sha256.Sum256(append([]byte(machineSignatureContext), body...))
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
