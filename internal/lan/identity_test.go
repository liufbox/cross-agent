package lan

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"agentlink/internal/directory"
)

func TestLoadOrCreateIdentityPersistenceAndPinMatch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "identity")
	id1, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatalf("LoadOrCreateIdentity create: %v", err)
	}
	if !isHex64(id1.MachineID) {
		t.Fatalf("invalid MachineID %q", id1.MachineID)
	}
	sum := sha256.Sum256(id1.SPKIDER)
	if id1.MachineID != hex.EncodeToString(sum[:]) {
		t.Fatal("MachineID does not match sha256(SPKIDER)")
	}

	// Verify MachineID matches directory.Announcement.Pin() when signing with id1.PrivKey.
	ann, err := directory.Sign(id1.PrivKey, directory.KeyFor("pin-check"), "10.0.0.1", 8443, time.Now(), false, false)
	if err != nil {
		t.Fatalf("directory.Sign: %v", err)
	}
	if ann.Pin() != id1.MachineID {
		t.Fatalf("directory Pin %q != MachineID %q", ann.Pin(), id1.MachineID)
	}

	keyPath := filepath.Join(dir, keyFileName)
	certPath := filepath.Join(dir, certFileName)
	keyInfo, err := os.Lstat(keyPath)
	if err != nil {
		t.Fatalf("stat key: %v", err)
	}
	certInfo, err := os.Lstat(certPath)
	if err != nil {
		t.Fatalf("stat cert: %v", err)
	}
	if runtime.GOOS != "windows" {
		if keyInfo.Mode().Perm() != 0o600 {
			t.Fatalf("key perm = %o, want 0600", keyInfo.Mode().Perm())
		}
		if certInfo.Mode().Perm() != 0o644 {
			t.Fatalf("cert perm = %o, want 0644", certInfo.Mode().Perm())
		}
	}

	// Reload returns exact same identity.
	id2, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatalf("LoadOrCreateIdentity load: %v", err)
	}
	if id2.MachineID != id1.MachineID || !bytes.Equal(id2.SPKIDER, id1.SPKIDER) {
		t.Fatal("reloaded identity does not match created identity")
	}
	if !id2.PrivKey.Equal(id1.PrivKey) {
		t.Fatal("reloaded private key does not match created key")
	}
}

func TestLoadOrCreateIdentityRejectsPartialAndMismatch(t *testing.T) {
	t.Run("missing cert", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := LoadOrCreateIdentity(dir); err != nil {
			t.Fatalf("create: %v", err)
		}
		if err := os.Remove(filepath.Join(dir, certFileName)); err != nil {
			t.Fatalf("remove cert: %v", err)
		}
		if _, err := LoadOrCreateIdentity(dir); err == nil {
			t.Fatal("expected error when cert is missing")
		}
	})

	t.Run("mismatched cert and key", func(t *testing.T) {
		dirA := t.TempDir()
		dirB := t.TempDir()
		if _, err := LoadOrCreateIdentity(dirA); err != nil {
			t.Fatalf("create A: %v", err)
		}
		if _, err := LoadOrCreateIdentity(dirB); err != nil {
			t.Fatalf("create B: %v", err)
		}
		certB, err := os.ReadFile(filepath.Join(dirB, certFileName))
		if err != nil {
			t.Fatalf("read cert B: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dirA, certFileName), certB, 0o644); err != nil {
			t.Fatalf("overwrite cert A: %v", err)
		}
		if _, err := LoadOrCreateIdentity(dirA); err == nil {
			t.Fatal("expected error on mismatched key/cert")
		}
	})

	t.Run("symlink rejected", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "real.key")
		if err := os.WriteFile(target, []byte("not-a-key"), 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		link := filepath.Join(dir, keyFileName)
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable in this environment: %v", err)
		}
		if _, err := LoadOrCreateIdentity(dir); err == nil {
			t.Fatal("expected symlink key file to be rejected")
		}
	})
}
