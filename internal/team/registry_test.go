package team

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegistryCreateJoinVerifyAndDirectory(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	created, err := s.Do(Request{Op: "create", Project: "Orders", Platform: "codex", Native: "native-master", Secret: "master-secret", Alias: "master", Role: "coordinate"})
	if err != nil {
		t.Fatal(err)
	}
	if created.Project == "" || created.Project == "Orders" || created.Self.State != "PENDING" || created.Challenge == "" || !created.Self.Main {
		t.Fatalf("unexpected create response: %#v", created)
	}
	if created.Self.Alias != "master" {
		t.Fatalf("create alias = %q, want master", created.Self.Alias)
	}
	if _, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "codex", Native: "native-master", Secret: "master-secret", Challenge: created.Challenge}); err != nil {
		t.Fatalf("verify master: %v", err)
	}
	if _, err := s.Do(Request{Op: "create", Project: "Orders", Platform: "codex", Native: "native-master", Secret: "master-secret", Alias: "changed"}); err != nil {
		t.Fatalf("idempotent create: %v", err)
	}

	joined, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "claude", Native: "native-worker", Secret: "worker-secret", Alias: "Order API", Role: "orders"})
	if err != nil {
		t.Fatal(err)
	}
	if joined.Self.State != "PENDING" || joined.Challenge == "" || joined.Self.Main {
		t.Fatalf("unexpected join response: %#v", joined)
	}
	if joined.Self.Alias != "order-api" {
		t.Fatalf("alias was not normalized: %q", joined.Self.Alias)
	}

	ready, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "claude", Native: "native-worker", Secret: "worker-secret", Challenge: joined.Challenge})
	if err != nil {
		t.Fatal(err)
	}
	if ready.Self.State != "READY" {
		t.Fatalf("verify state = %q, want READY", ready.Self.State)
	}

	master, err := s.Do(Request{Op: "whoami", Project: created.Project, Platform: "codex", Native: "native-master", Secret: "master-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if master.Self.State != "READY" || !master.Self.Main {
		t.Fatalf("unexpected whoami: %#v", master.Self)
	}
	ids, err := s.ReadyCodex()
	if err != nil || len(ids) != 1 || ids[0] != "native-master" {
		t.Fatalf("ReadyCodex() = %#v, %v", ids, err)
	}
	directory, err := s.Do(Request{Op: "members", Project: created.Project, Platform: "codex", Native: "native-master", Secret: "master-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if len(directory.Members) != 2 || directory.Members[0].Peer != "" {
		t.Fatalf("directory must contain only READY members without peer: %#v", directory.Members)
	}
	if _, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "claude", Native: "native-worker", Secret: "wrong", Challenge: joined.Challenge}); err == nil {
		t.Fatal("verify accepted an incorrect secret")
	}
}

func TestRegistryMasterAndAliasAreProtected(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	created, err := s.Do(Request{Op: "create", Project: "P", Platform: "codex", Native: "m", Secret: "s", Alias: "master"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "codex", Native: "m", Secret: "s", Challenge: created.Challenge}); err != nil {
		t.Fatalf("verify master: %v", err)
	}
	joined, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "claude", Native: "w", Secret: "s2", Alias: "MASTER"})
	if err != nil {
		t.Fatal(err)
	}
	if joined.Self.Alias == "master" {
		t.Fatal("joined member received reserved master alias")
	}
	for _, c := range joined.Challenge {
		if strings.TrimSpace(string(c)) == "" {
			t.Fatal("challenge contains whitespace-only characters")
		}
	}
	master, err := s.target(created.Project, "@master")
	if err != nil {
		t.Fatal(err)
	}
	if master.ID != created.Self.ID {
		t.Fatalf("@master resolved to %q, want %q", master.ID, created.Self.ID)
	}
}

func TestRegistryReopenInvalidatesChallengeAndStoresSecretDigest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlink.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	created, err := s.Do(Request{Op: "create", Project: "P", Platform: "codex", Native: "m", Secret: "secret", Alias: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "codex", Native: "m", Secret: "secret", Challenge: created.Challenge}); err == nil {
		t.Fatal("challenge survived process restart")
	}
	if _, err := s.Do(Request{Op: "whoami", Project: created.Project, Platform: "codex", Native: "m", Secret: "secret"}); err != nil {
		t.Fatalf("secret digest did not authenticate after reopen: %v", err)
	}
	digest, err := existingSecret(s.db, created.Self.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte("secret"))
	if digest == "secret" || digest != hex.EncodeToString(want[:]) {
		t.Fatalf("stored secret = %q, want SHA-256 digest", digest)
	}
	ids, err := s.ReadyCodex()
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("PENDING member returned by ReadyCodex: %#v", ids)
	}
}
