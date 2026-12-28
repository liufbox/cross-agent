package directory

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTeamKeyForDomainSeparation(t *testing.T) {
	if got := TeamKeyFor(""); got != "" {
		t.Fatalf("TeamKeyFor(\"\") = %q, want empty", got)
	}
	const secret = "synthetic-team-secret-0123456789abcdef"
	sum := sha256.Sum256(append([]byte("AgentLink/R7/team/v1\x00"), secret...))
	want := hex.EncodeToString(sum[:])
	if got := TeamKeyFor(secret); got != want {
		t.Fatalf("TeamKeyFor = %q, want %q", got, want)
	}
	raw := sha256.Sum256([]byte(secret))
	if got := TeamKeyFor(secret); got == hex.EncodeToString(raw[:]) {
		t.Fatal("TeamKeyFor must apply domain-separation prefix")
	}
	if got := TeamKeyFor(secret); got == KeyFor(secret) {
		t.Fatal("TeamKeyFor and KeyFor must use distinct domain-separation prefixes")
	}
}

func TestSignVerifyMachineRoundTripAndWireFields(t *testing.T) {
	priv := generateP256(t)
	teamKey := TeamKeyFor("synthetic-team-secret-value-1234567890")
	now := time.Now().Truncate(time.Millisecond)

	m, err := SignMachine(priv, teamKey, "  dev\x00box-\t01  ", "192.168.10.25", 18443, now, false, false)
	if err != nil {
		t.Fatalf("SignMachine: %v", err)
	}
	if m.MachineName != "devbox-01" {
		t.Fatalf("MachineName = %q, want %q", m.MachineName, "devbox-01")
	}
	if m.Until-m.Issued != 300_000 {
		t.Fatalf("TTL = %dms, want 300000ms", m.Until-m.Issued)
	}
	if m.MachineID != m.Pin() {
		t.Fatalf("MachineID mismatch: got %q want %q", m.MachineID, m.Pin())
	}
	if err := VerifyMachine(m, teamKey, now.Add(150*time.Second), false); err != nil {
		t.Fatalf("VerifyMachine RFC 1918: %v", err)
	}

	// Verify exact PascalCase wire fields.
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	wantFields := []string{
		"Version", "TeamKey", "MachineID", "MachineName",
		"PublicKey", "IP", "Port", "Issued", "Until", "Withdraw", "Signature",
	}
	if len(fields) != len(wantFields) {
		t.Fatalf("wire field count = %d, want %d (%v)", len(fields), len(wantFields), fields)
	}
	for _, f := range wantFields {
		if _, ok := fields[f]; !ok {
			t.Fatalf("missing wire field %q", f)
		}
	}
}

func TestSignVerifyMachineParticipantOnlyAndPolicies(t *testing.T) {
	priv := generateP256(t)
	teamKey := TeamKeyFor("synthetic-team-secret-participant-123456")
	now := time.Now().Truncate(time.Millisecond)

	// Port=0 with empty IP allowed in both office and loopback mode.
	mEmpty, err := SignMachine(priv, teamKey, "laptop", "", 0, now, false, false)
	if err != nil {
		t.Fatalf("SignMachine port=0 empty ip: %v", err)
	}
	if err := VerifyMachine(mEmpty, teamKey, now, false); err != nil {
		t.Fatalf("VerifyMachine port=0 empty ip (office): %v", err)
	}
	if err := VerifyMachine(mEmpty, teamKey, now, true); err != nil {
		t.Fatalf("VerifyMachine port=0 empty ip (loopback): %v", err)
	}

	// Port=0 with RFC 1918 IP allowed in office mode, rejected in loopback mode.
	mPrivIP, err := SignMachine(priv, teamKey, "laptop", "10.1.2.3", 0, now, false, false)
	if err != nil {
		t.Fatalf("SignMachine port=0 private ip: %v", err)
	}
	if err := VerifyMachine(mPrivIP, teamKey, now, false); err != nil {
		t.Fatalf("VerifyMachine port=0 private ip (office): %v", err)
	}
	if err := VerifyMachine(mPrivIP, teamKey, now, true); err == nil {
		t.Fatal("expected loopback policy to reject RFC 1918 IP when port=0")
	}

	// Port=0 with public IP rejected.
	if _, err := SignMachine(priv, teamKey, "laptop", "203.0.113.10", 0, now, false, false); err == nil {
		t.Fatal("expected public IP to be rejected when port=0")
	}

	// Port>0 with empty IP rejected.
	if _, err := SignMachine(priv, teamKey, "server", "", 18443, now, false, false); err == nil {
		t.Fatal("expected empty IP to be rejected when port>0")
	}

	// Port>0 with public IP rejected.
	if _, err := SignMachine(priv, teamKey, "server", "198.51.100.7", 18443, now, false, false); err == nil {
		t.Fatal("expected public IP to be rejected when port>0")
	}

	// Long machine name truncated to 64 runes.
	longName := strings.Repeat("机", 80)
	mLong, err := SignMachine(priv, teamKey, longName, "127.0.0.1", 18443, now, false, true)
	if err != nil {
		t.Fatalf("SignMachine long name: %v", err)
	}
	if len([]rune(mLong.MachineName)) != 64 {
		t.Fatalf("MachineName rune len = %d, want 64", len([]rune(mLong.MachineName)))
	}
	if err := VerifyMachine(mLong, teamKey, now, true); err != nil {
		t.Fatalf("VerifyMachine long name: %v", err)
	}
}

func TestSignVerifyMachineRejections(t *testing.T) {
	priv := generateP256(t)
	other := generateP256(t)
	teamKey := TeamKeyFor("synthetic-team-a-secret-1234567890")
	otherTeam := TeamKeyFor("synthetic-team-b-secret-1234567890")
	now := time.Now().Truncate(time.Millisecond)

	m, err := SignMachine(priv, teamKey, "node-1", "172.16.0.10", 9443, now, false, false)
	if err != nil {
		t.Fatalf("SignMachine: %v", err)
	}

	// Wrong team key.
	if err := VerifyMachine(m, otherTeam, now, false); err == nil {
		t.Fatal("expected team key mismatch")
	}
	// Wrong MachineID (does not match PublicKey pin).
	badID := m
	badID.MachineID = strings.Repeat("0", 64)
	if err := VerifyMachine(badID, teamKey, now, false); err == nil {
		t.Fatal("expected machine id pin mismatch")
	}
	// Swapped public key.
	otherM, _ := SignMachine(other, teamKey, "node-1", "172.16.0.10", 9443, now, false, false)
	swapped := m
	swapped.PublicKey = otherM.PublicKey
	swapped.MachineID = otherM.MachineID
	if err := VerifyMachine(swapped, teamKey, now, false); err == nil {
		t.Fatal("expected signature failure on swapped key")
	}
	// Tampered signature.
	badSig := m
	badSig.Signature = append([]byte(nil), m.Signature...)
	badSig.Signature[0] ^= 0xff
	if err := VerifyMachine(badSig, teamKey, now, false); err == nil {
		t.Fatal("expected invalid signature error")
	}
	// Tampered machine name (control char).
	badName := m
	badName.MachineName = "node\n1"
	if err := VerifyMachine(badName, teamKey, now, false); err == nil {
		t.Fatal("expected control char machine name error")
	}
	// Expired at exact Until.
	if err := VerifyMachine(m, teamKey, time.UnixMilli(m.Until), false); err == nil {
		t.Fatal("expected expired error")
	}
	// Issued too far in future.
	if err := VerifyMachine(m, teamKey, now.Add(-31*time.Second), false); err == nil {
		t.Fatal("expected future issued error")
	}
	// Wrong TTL.
	badTTL := m
	badTTL.Until = m.Issued + 180_000
	if err := VerifyMachine(badTTL, teamKey, now, false); err == nil {
		t.Fatal("expected TTL mismatch error")
	}
	// Withdraw forces IP="" and Port=0.
	wd, err := SignMachine(priv, teamKey, "node-1", "172.16.0.10", 9443, now.Add(time.Second), true, false)
	if err != nil {
		t.Fatalf("SignMachine withdraw: %v", err)
	}
	if wd.IP != "" || wd.Port != 0 || !wd.Withdraw {
		t.Fatalf("withdraw did not clear address: %+v", wd)
	}
	if err := VerifyMachine(wd, teamKey, now.Add(time.Second), false); err != nil {
		t.Fatalf("VerifyMachine withdraw: %v", err)
	}
	// Non-P256 key rejected.
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey P384: %v", err)
	}
	if _, err := SignMachine(p384, teamKey, "node", "10.0.0.1", 8443, now, false, false); err == nil {
		t.Fatal("expected P-384 key to be rejected")
	}
}

func TestInviteHashAndSignVerifyRotateInvite(t *testing.T) {
	teamKey := TeamKeyFor("synthetic-team-rotate-secret-1234567890")
	if got := InviteHashFor("", "token"); got != "" {
		t.Fatalf("expected empty hash for empty teamKey, got %q", got)
	}
	if got := InviteHashFor(teamKey, ""); got != "" {
		t.Fatalf("expected empty hash for empty token, got %q", got)
	}
	h1 := InviteHashFor(teamKey, "tok-1")
	h2 := InviteHashFor(teamKey, "tok-2")
	if len(h1) != 64 || h1 == h2 {
		t.Fatalf("unexpected invite hashes: h1=%q h2=%q", h1, h2)
	}

	priv := generateP256(t)
	now := time.Now().Truncate(time.Millisecond)
	m1 := strings.Repeat("a", 64)
	m2 := strings.Repeat("b", 64)
	req, err := SignRotateInvite(priv, teamKey, h1, 1, []string{m2, m1, strings.ToUpper(m1), ""}, now)
	if err != nil {
		t.Fatalf("SignRotateInvite: %v", err)
	}
	if len(req.KeepMembers) != 2 || req.KeepMembers[0] != m1 || req.KeepMembers[1] != m2 {
		t.Fatalf("unexpected normalized KeepMembers: %v", req.KeepMembers)
	}
	if err := VerifyRotateInvite(req, now.Add(time.Second)); err != nil {
		t.Fatalf("VerifyRotateInvite valid: %v", err)
	}

	// Tampered epoch rejected.
	badEpoch := req
	badEpoch.InviteEpoch = 2
	if err := VerifyRotateInvite(badEpoch, now); err == nil {
		t.Fatal("expected signature failure on tampered epoch")
	}
	// Expired rejected.
	if err := VerifyRotateInvite(req, now.Add(301*time.Second)); err == nil {
		t.Fatal("expected expired rotate invite error")
	}
	// Future rejected.
	if err := VerifyRotateInvite(req, now.Add(-31*time.Second)); err == nil {
		t.Fatal("expected future rotate invite error")
	}
	// >64 keepMembers rejected.
	tooMany := make([]string, maxKeepMembers+1)
	for i := range tooMany {
		tooMany[i] = sha256Hex([]byte{byte(i), byte(i >> 8)})
	}
	if _, err := SignRotateInvite(priv, teamKey, h1, 1, tooMany, now); err == nil {
		t.Fatal("expected error for >64 keepMembers")
	}
	// Non-P256 key rejected.
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if _, err := SignRotateInvite(p384, teamKey, h1, 1, nil, now); err == nil {
		t.Fatal("expected P-384 key to be rejected")
	}
}
