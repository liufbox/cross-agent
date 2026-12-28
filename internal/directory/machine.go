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
	"sort"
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
	InviteTokenHeader          = "X-AgentLink-Invite"
	machineAnnouncementVersion = 1
	rotateInviteVersion        = 1
	teamContext                = "AgentLink/R7/team/v1\x00"
	inviteHashContext          = "AgentLink/R7/invite/v1\x00"
	rotateInviteContext        = "AgentLink/R7/invite-rotate/v1\x00"
	machineSignatureContext    = "AgentLink/R7/machine/v1\x00"
	machineTTLMs               = int64(300 * time.Second / time.Millisecond)
	maxMachineNameRunes        = 64
	maxKeepMembers             = 64
)

// RotateInviteRequest is the signed payload used by a team admin machine to
// rotate the team's invite token hash while preserving existing members.
type RotateInviteRequest struct {
	Version     int
	TeamKey     string
	MachineID   string
	PublicKey   []byte
	InviteHash  string
	InviteEpoch int64
	KeepMembers []string
	Issued      int64
	Signature   []byte
}

type rotateInviteFields struct {
	Version     int
	TeamKey     string
	MachineID   string
	PublicKey   []byte
	InviteHash  string
	InviteEpoch int64
	KeepMembers []string
	Issued      int64
}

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

// InviteHashFor computes the domain-separated lowercase hex SHA-256 hash of
// an invite token bound to teamKey. Returns "" if teamKey is invalid or
// inviteToken is empty.
func InviteHashFor(teamKey, inviteToken string) string {
	if !isHex64(teamKey) || inviteToken == "" {
		return ""
	}
	buf := make([]byte, 0, len(inviteHashContext)+len(teamKey)+1+len(inviteToken))
	buf = append(buf, inviteHashContext...)
	buf = append(buf, teamKey...)
	buf = append(buf, 0)
	buf = append(buf, inviteToken...)
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:])
}

// SignRotateInvite builds and signs a RotateInviteRequest using priv.
func SignRotateInvite(priv *ecdsa.PrivateKey, teamKey, inviteHash string, inviteEpoch int64, keepMembers []string, issued time.Time) (RotateInviteRequest, error) {
	if priv == nil || priv.Curve != elliptic.P256() || priv.PublicKey.Curve != elliptic.P256() {
		return RotateInviteRequest{}, errors.New("directory: signing key must be ECDSA P-256")
	}
	if !isHex64(teamKey) {
		return RotateInviteRequest{}, errors.New("directory: team key must be 64 lowercase hex characters")
	}
	if !isHex64(inviteHash) {
		return RotateInviteRequest{}, errors.New("directory: invite hash must be 64 lowercase hex characters")
	}
	if inviteEpoch < 1 {
		return RotateInviteRequest{}, errors.New("directory: invite epoch must be at least 1")
	}
	issuedMs := issued.UnixMilli()
	if issuedMs <= 0 {
		return RotateInviteRequest{}, errors.New("directory: issued time out of range")
	}
	seen := make(map[string]struct{}, len(keepMembers))
	cleanKeep := make([]string, 0, len(keepMembers))
	for _, raw := range keepMembers {
		mid := strings.ToLower(strings.TrimSpace(raw))
		if mid == "" {
			continue
		}
		if !isHex64(mid) {
			return RotateInviteRequest{}, errors.New("directory: keep_members entry must be 64 lowercase hex characters")
		}
		if _, dup := seen[mid]; dup {
			continue
		}
		seen[mid] = struct{}{}
		cleanKeep = append(cleanKeep, mid)
	}
	if len(cleanKeep) > maxKeepMembers {
		return RotateInviteRequest{}, errors.New("directory: keep_members exceeds maximum allowed count")
	}
	sort.Strings(cleanKeep)

	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return RotateInviteRequest{}, errors.New("directory: public key not encodable")
	}
	req := RotateInviteRequest{
		Version:     rotateInviteVersion,
		TeamKey:     teamKey,
		MachineID:   sha256Hex(der),
		PublicKey:   der,
		InviteHash:  inviteHash,
		InviteEpoch: inviteEpoch,
		KeepMembers: cleanKeep,
		Issued:      issuedMs,
	}
	digest := rotateInviteSignatureDigest(req)
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		return RotateInviteRequest{}, err
	}
	req.Signature = sig
	return req, nil
}

// VerifyRotateInvite validates a RotateInviteRequest at time now.
func VerifyRotateInvite(req RotateInviteRequest, now time.Time) error {
	if req.Version != rotateInviteVersion {
		return errors.New("directory: unsupported rotate invite version")
	}
	if !isHex64(req.TeamKey) {
		return errors.New("directory: team key must be 64 lowercase hex characters")
	}
	if !isHex64(req.MachineID) {
		return errors.New("directory: machine id must be 64 lowercase hex characters")
	}
	if !isHex64(req.InviteHash) {
		return errors.New("directory: invite hash must be 64 lowercase hex characters")
	}
	if req.InviteEpoch < 1 {
		return errors.New("directory: invite epoch must be at least 1")
	}
	if len(req.KeepMembers) > maxKeepMembers {
		return errors.New("directory: keep_members exceeds maximum allowed count")
	}
	for _, mid := range req.KeepMembers {
		if !isHex64(mid) {
			return errors.New("directory: keep_members entry must be 64 lowercase hex characters")
		}
	}
	pub, err := parseP256SPKI(req.PublicKey)
	if err != nil {
		return err
	}
	if sha256Hex(req.PublicKey) != req.MachineID {
		return errors.New("directory: machine id does not match public key pin")
	}
	if req.Issued <= 0 {
		return errors.New("directory: issued must be positive")
	}
	nowMs := now.UnixMilli()
	if req.Issued > nowMs+clockSkewMs {
		return errors.New("directory: rotate invite issued too far in the future")
	}
	if nowMs-req.Issued >= machineTTLMs {
		return errors.New("directory: rotate invite expired")
	}
	if len(req.Signature) == 0 {
		return errors.New("directory: missing signature")
	}
	digest := rotateInviteSignatureDigest(req)
	if !ecdsa.VerifyASN1(pub, digest[:], req.Signature) {
		return errors.New("directory: invalid signature")
	}
	return nil
}

func rotateInviteSignatureDigest(req RotateInviteRequest) [sha256.Size]byte {
	body, _ := json.Marshal(rotateInviteFields{
		Version:     req.Version,
		TeamKey:     req.TeamKey,
		MachineID:   req.MachineID,
		PublicKey:   req.PublicKey,
		InviteHash:  req.InviteHash,
		InviteEpoch: req.InviteEpoch,
		KeepMembers: req.KeepMembers,
		Issued:      req.Issued,
	})
	return sha256.Sum256(append([]byte(rotateInviteContext), body...))
}
