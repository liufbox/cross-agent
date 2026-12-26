package directory

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"
)

func generateP256(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return priv
}

func TestKeyForDomainSeparation(t *testing.T) {
	if got := KeyFor(""); got != "" {
		t.Fatalf("KeyFor(\"\") = %q, want empty", got)
	}
	const locator = "proj-locator-example"
	sum := sha256.Sum256(append([]byte("AgentLink/R7/locator/v1\x00"), locator...))
	want := hex.EncodeToString(sum[:])
	if got := KeyFor(locator); got != want {
		t.Fatalf("KeyFor = %q, want %q", got, want)
	}
	// Must differ from unprefixed hash.
	raw := sha256.Sum256([]byte(locator))
	if got := KeyFor(locator); got == hex.EncodeToString(raw[:]) {
		t.Fatal("KeyFor must apply domain-separation prefix")
	}
}

func TestSignVerifyRoundTripAndWireFields(t *testing.T) {
	priv := generateP256(t)
	key := KeyFor("office-locator-1")
	now := time.Now().Truncate(time.Millisecond)

	a, err := Sign(priv, key, "192.168.10.25", 8443, now, false, false)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if a.Until-a.Issued != 180_000 {
		t.Fatalf("TTL = %dms, want 180000ms", a.Until-a.Issued)
	}
	if err := Verify(a, key, a.Pin(), now.Add(90*time.Second), false); err != nil {
		t.Fatalf("Verify RFC 1918: %v", err)
	}

	// Verify exact JSON field names match regserver's struct (PascalCase).
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("Unmarshal map: %v", err)
	}
	wantFields := []string{"Version", "Key", "PublicKey", "IP", "Port", "Issued", "Until", "Withdraw", "Signature"}
	if len(m) != len(wantFields) {
		t.Fatalf("wire field count = %d, want %d (%v)", len(m), len(wantFields), m)
	}
	for _, f := range wantFields {
		if _, ok := m[f]; !ok {
			t.Fatalf("missing expected wire field %q", f)
		}
	}

	// Verify SPKI pin matches SHA-256 of canonical DER.
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	wantPin := sha256.Sum256(der)
	if a.Pin() != hex.EncodeToString(wantPin[:]) {
		t.Fatalf("Pin mismatch")
	}
}

func TestSignVerifyRejections(t *testing.T) {
	priv := generateP256(t)
	other := generateP256(t)
	key := KeyFor("locator-reject")
	otherKey := KeyFor("locator-other")
	now := time.Now().Truncate(time.Millisecond)

	a, err := Sign(priv, key, "10.0.0.5", 9000, now, false, false)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	// Loopback node rejects RFC 1918.
	if err := Verify(a, key, a.Pin(), now, true); err == nil {
		t.Fatal("expected loopback policy to reject RFC 1918 address")
	}
	// Expired at exact Until timestamp.
	if err := Verify(a, key, a.Pin(), time.UnixMilli(a.Until), false); err == nil {
		t.Fatal("expected expired announcement to fail")
	}
	// Too far in future.
	if err := Verify(a, key, a.Pin(), now.Add(-31*time.Second), false); err == nil {
		t.Fatal("expected future announcement to fail")
	}
	// Key mismatch.
	if err := Verify(a, otherKey, a.Pin(), now, false); err == nil {
		t.Fatal("expected key mismatch to fail")
	}
	// Pin mismatch.
	otherDER, _ := x509.MarshalPKIXPublicKey(&other.PublicKey)
	otherPin := sha256.Sum256(otherDER)
	if err := Verify(a, key, hex.EncodeToString(otherPin[:]), now, false); err == nil {
		t.Fatal("expected pin mismatch to fail")
	}
	// Tampered signature.
	badSig := a
	badSig.Signature = append([]byte(nil), a.Signature...)
	badSig.Signature[len(badSig.Signature)-1] ^= 0xff
	if err := Verify(badSig, key, a.Pin(), now, false); err == nil {
		t.Fatal("expected bad signature to fail")
	}
	// Tampered port.
	badPort := a
	badPort.Port = 9001
	if err := Verify(badPort, key, a.Pin(), now, false); err == nil {
		t.Fatal("expected tampered port to fail")
	}

	// Public IP must be rejected on Sign.
	if _, err := Sign(priv, key, "203.0.113.10", 8443, now, false, false); err == nil {
		t.Fatal("expected public IP to be rejected")
	}
	// Loopback Sign/Verify succeeds with 127.0.0.1 only.
	lb, err := Sign(priv, key, "127.0.0.1", 8443, now, false, true)
	if err != nil {
		t.Fatalf("Sign loopback: %v", err)
	}
	if err := Verify(lb, key, lb.Pin(), now, true); err != nil {
		t.Fatalf("Verify loopback: %v", err)
	}
	// Withdrawal clears address/port and verifies cleanly.
	wd, err := Sign(priv, key, "10.0.0.5", 9000, now.Add(time.Second), true, false)
	if err != nil {
		t.Fatalf("Sign withdraw: %v", err)
	}
	if wd.IP != "" || wd.Port != 0 || !wd.Withdraw {
		t.Fatalf("withdraw record not cleared: %+v", wd)
	}
	if err := Verify(wd, key, wd.Pin(), now.Add(time.Second), false); err != nil {
		t.Fatalf("Verify withdraw: %v", err)
	}
	// Non-P256 key rejected.
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey P384: %v", err)
	}
	if _, err := Sign(p384, key, "10.0.0.5", 8443, now, false, false); err == nil {
		t.Fatal("expected P-384 key to be rejected")
	}
}
