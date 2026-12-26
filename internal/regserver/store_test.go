package regserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"agentlink/internal/directory"
)

func testStoreKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal("generate synthetic key")
	}
	return key
}

func testAnnouncement(t *testing.T, priv *ecdsa.PrivateKey, locator, ip string, port int, issued time.Time, withdraw bool) directory.Announcement {
	t.Helper()
	a, err := directory.Sign(priv, directory.KeyFor(locator), ip, port, issued, withdraw, true)
	if err != nil {
		t.Fatal("sign synthetic announcement")
	}
	return a
}

func openTestStore(t *testing.T, path string, loopback bool) *Store {
	t.Helper()
	s, err := Open(path, loopback)
	if err != nil {
		t.Fatal("open synthetic store")
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestDirectoryStorePublishLookupAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "directory.db")
	now := time.Now().UTC().Truncate(time.Millisecond)
	priv := testStoreKey(t)
	a := testAnnouncement(t, priv, "synthetic-project", "127.0.0.1", 23145, now, false)
	s := openTestStore(t, path, true)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("db mode = %o, want 0600", info.Mode().Perm())
		}
	}
	if err := s.Publish(a, now); err != nil {
		t.Fatalf("publish: %v", err)
	}
	got, err := s.Lookup(a.Key, a.Pin(), now.Add(time.Second))
	if err != nil || got.Key != a.Key || got.IP != a.IP || got.Port != a.Port {
		t.Fatalf("lookup returned unexpected announcement: err=%v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal("close before restart")
	}
	s = openTestStore(t, path, true)
	got, err = s.Lookup(a.Key, a.Pin(), now.Add(2*time.Second))
	if err != nil || got.Issued != a.Issued {
		t.Fatalf("lookup after restart: err=%v", err)
	}
}

func TestDirectoryStoreSequenceExpiryWithdrawalAndIsolation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	privA, privB := testStoreKey(t), testStoreKey(t)
	s := openTestStore(t, filepath.Join(t.TempDir(), "directory.db"), true)

	a := testAnnouncement(t, privA, "sequence", "127.0.0.1", 23145, now, false)
	if err := s.Publish(a, now); err != nil {
		t.Fatalf("publish: %v", err)
	}
	retry := testAnnouncement(t, privA, "sequence", "127.0.0.1", 23145, now, false)
	if err := s.Publish(retry, now); err != nil {
		t.Fatalf("idempotent publish: %v", err)
	}
	conflict := testAnnouncement(t, privA, "sequence", "127.0.0.1", 23146, now, false)
	if err := s.Publish(conflict, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("same sequence conflict: got %v", err)
	}
	older := testAnnouncement(t, privA, "sequence", "127.0.0.1", 23145, now.Add(-time.Millisecond), false)
	if err := s.Publish(older, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("older sequence: got %v", err)
	}
	b := testAnnouncement(t, privB, "sequence", "127.0.0.1", 23147, now, false)
	if err := s.Publish(b, now); err != nil {
		t.Fatalf("isolated publisher B: %v", err)
	}
	// Withdrawal tombstone retained until expiry.
	wd := testAnnouncement(t, privA, "sequence", "", 0, now.Add(time.Second), true)
	if err := s.Publish(wd, now.Add(time.Second)); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	if _, err := s.Lookup(a.Key, a.Pin(), now.Add(2*time.Second)); !errors.Is(err, ErrMissing) {
		t.Fatalf("withdrawn lookup: got %v", err)
	}
	if err := s.Publish(a, now.Add(2*time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("replayed pre-withdraw: got %v", err)
	}
	// Expired lookup returns ErrMissing.
	if _, err := s.Lookup(b.Key, b.Pin(), now.Add(181*time.Second)); !errors.Is(err, ErrMissing) {
		t.Fatalf("expired lookup: got %v", err)
	}
}

func TestDirectoryStoreRejectsDamagedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "damaged.db")
	if err := os.WriteFile(path, []byte("not a sqlite database"), 0600); err != nil {
		t.Fatal("create damaged synthetic database")
	}
	if s, err := Open(path, true); err == nil {
		_ = s.Close()
		t.Fatal("damaged database was accepted")
	}
}

func TestStoreMachinesRegisterRebootReplayWithdrawAndExpiry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "machines.db")
	s := openTestStore(t, path, false)
	now := time.Now().UTC().Truncate(time.Millisecond)
	teamA := directory.TeamKeyFor("synthetic-team-a-secret-1234567890")
	teamB := directory.TeamKeyFor("synthetic-team-b-secret-1234567890")
	priv1, priv2 := testStoreKey(t), testStoreKey(t)

	m1, err := directory.SignMachine(priv1, teamA, "office-pc", "192.168.1.10", 18443, now, false, false)
	if err != nil {
		t.Fatalf("SignMachine m1: %v", err)
	}
	if err := s.RegisterMachine(m1, now); err != nil {
		t.Fatalf("RegisterMachine m1: %v", err)
	}

	// Verbatim replay at EQUAL issued timestamp is idempotent.
	if err := s.RegisterMachine(m1, now); err != nil {
		t.Fatalf("idempotent equal issued replay failed: %v", err)
	}

	// Conflicting announcement with new IP/port at EQUAL issued timestamp is rejected.
	m1SameIssued, err := directory.SignMachine(priv1, teamA, "office-pc", "192.168.1.20", 18444, now, false, false)
	if err != nil {
		t.Fatalf("SignMachine m1SameIssued: %v", err)
	}
	if m1SameIssued.MachineID != m1.MachineID {
		t.Fatal("same key must produce same machine_id")
	}
	if err := s.RegisterMachine(m1SameIssued, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting equal issued update got %v, want ErrConflict", err)
	}

	// Reboot with new IP at NEWER issued timestamp updates same machine_id.
	m1Reboot, err := directory.SignMachine(priv1, teamA, "office-pc-renamed", "10.0.0.55", 18445, now.Add(2*time.Second), false, false)
	if err != nil {
		t.Fatalf("SignMachine m1Reboot: %v", err)
	}
	if err := s.RegisterMachine(m1Reboot, now.Add(2*time.Second)); err != nil {
		t.Fatalf("newer issued reboot update failed: %v", err)
	}

	// Strictly older issued timestamp is rejected (anti-replay).
	if err := s.RegisterMachine(m1, now.Add(3*time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale machine replay got %v, want ErrConflict", err)
	}

	// Participant-only node (Port=0, empty IP) registers cleanly.
	m2, err := directory.SignMachine(priv2, teamA, "laptop", "", 0, now.Add(2*time.Second), false, false)
	if err != nil {
		t.Fatalf("SignMachine m2: %v", err)
	}
	if err := s.RegisterMachine(m2, now.Add(2*time.Second)); err != nil {
		t.Fatalf("RegisterMachine m2: %v", err)
	}

	// Team B cannot see Team A machines.
	bList, err := s.ListMachines(teamB, now.Add(3*time.Second))
	if err != nil {
		t.Fatalf("ListMachines teamB: %v", err)
	}
	if bList == nil || len(bList) != 0 {
		t.Fatalf("teamB saw %v, want non-nil empty slice", bList)
	}

	// Team A sees both machines with updated IP/port/name.
	aList, err := s.ListMachines(teamA, now.Add(3*time.Second))
	if err != nil {
		t.Fatalf("ListMachines teamA: %v", err)
	}
	if len(aList) != 2 {
		t.Fatalf("teamA got %d machines, want 2", len(aList))
	}
	foundUpdated := false
	for _, m := range aList {
		if m.MachineID == m1.MachineID {
			if m.IP != "10.0.0.55" || m.Port != 18445 || m.MachineName != "office-pc-renamed" {
				t.Fatalf("m1 not updated: %+v", m)
			}
			foundUpdated = true
		}
	}
	if !foundUpdated {
		t.Fatal("m1 missing from list")
	}

	// Withdraw hides m1 from list and survives restart.
	wd, err := directory.SignMachine(priv1, teamA, "office-pc-renamed", "", 0, now.Add(4*time.Second), true, false)
	if err != nil {
		t.Fatalf("SignMachine wd: %v", err)
	}
	if err := s.RegisterMachine(wd, now.Add(4*time.Second)); err != nil {
		t.Fatalf("RegisterMachine wd: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path, false)
	aList, err = s.ListMachines(teamA, now.Add(5*time.Second))
	if err != nil {
		t.Fatalf("ListMachines after restart: %v", err)
	}
	if len(aList) != 1 || aList[0].MachineID != m2.MachineID {
		t.Fatalf("expected only m2 after m1 withdraw, got %+v", aList)
	}

	// Bad signature rejected.
	bad := m2
	bad.Signature = append([]byte(nil), m2.Signature...)
	bad.Signature[0] ^= 1
	if err := s.RegisterMachine(bad, now.Add(5*time.Second)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad signature got %v, want ErrInvalid", err)
	}

	// Expiry hides remaining machine and prunes it on next write.
	expiredList, err := s.ListMachines(teamA, now.Add(305*time.Second))
	if err != nil {
		t.Fatalf("ListMachines after expiry: %v", err)
	}
	if len(expiredList) != 0 {
		t.Fatalf("expected 0 machines after expiry, got %d", len(expiredList))
	}
	// Register a fresh machine after expiry -> triggers pruning of expired rows.
	m3, err := directory.SignMachine(priv1, teamA, "reborn", "192.168.1.99", 18443, now.Add(310*time.Second), false, false)
	if err != nil {
		t.Fatalf("SignMachine m3: %v", err)
	}
	if err := s.RegisterMachine(m3, now.Add(310*time.Second)); err != nil {
		t.Fatalf("RegisterMachine m3 after expiry: %v", err)
	}
	var rowCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM machines`).Scan(&rowCount); err != nil {
		t.Fatal(err)
	}
	if rowCount != 1 {
		t.Fatalf("expected expired rows to be pruned, rowCount=%d", rowCount)
	}
}

func TestStoreMachinesTeamCapacityLimit(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "cap.db"), true)
	now := time.Now().UTC().Truncate(time.Millisecond)
	teamA := directory.TeamKeyFor("synthetic-team-capacity-a-123456789")
	teamB := directory.TeamKeyFor("synthetic-team-capacity-b-123456789")

	for i := 0; i < maxMachinesPerTeam; i++ {
		priv := testStoreKey(t)
		m, err := directory.SignMachine(priv, teamA, "node", "127.0.0.1", 10000+i, now, false, true)
		if err != nil {
			t.Fatalf("SignMachine %d: %v", i, err)
		}
		if err := s.RegisterMachine(m, now); err != nil {
			t.Fatalf("RegisterMachine %d: %v", i, err)
		}
	}

	// 65th active machine in teamA rejected with ErrFull.
	extraPriv := testStoreKey(t)
	extra, err := directory.SignMachine(extraPriv, teamA, "overflow", "127.0.0.1", 20000, now, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterMachine(extra, now); !errors.Is(err, ErrFull) {
		t.Fatalf("65th machine in teamA got %v, want ErrFull", err)
	}

	// Another team is unaffected.
	other, err := directory.SignMachine(extraPriv, teamB, "team-b-node", "127.0.0.1", 20001, now, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterMachine(other, now); err != nil {
		t.Fatalf("teamB machine failed while teamA full: %v", err)
	}
}
