package team

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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
	if created.Self.Alias != "creator" {
		t.Fatalf("create alias = %q, want creator", created.Self.Alias)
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
	joined, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "claude", Native: "w", Secret: "s2", Alias: "@master"})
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

func TestRegistryJoinResolvesExactUUIDOrUniqueName(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	p1 := registryCreate(t, s, "  Shared\tProject ", "codex", "master-one", "secret-one")
	p2 := registryCreate(t, s, "Shared Project", "codex", "master-two", "secret-two")
	if p1.Name != "Shared Project" || p2.Name != p1.Name || p1.Project == p2.Project {
		t.Fatalf("project names or IDs not normalized/independent: %#v %#v", p1, p2)
	}
	byID, err := s.Do(Request{Op: "join", Project: p1.Project, Platform: "claude", Native: "claude-by-id", Secret: "join-id"})
	if err != nil || byID.Project != p1.Project {
		t.Fatalf("join by UUID: %#v, %v", byID, err)
	}
	byName, err := s.Do(Request{Op: "join", Project: p2.Name, Platform: "claude", Native: "claude-by-name", Secret: "join-name"})
	if err == nil || byName.Project != "" {
		t.Fatalf("ambiguous display-name join should fail: %#v, %v", byName, err)
	}
	if _, err := s.Do(Request{Op: "join", Project: "Shared Project typo", Platform: "claude", Native: "claude-typo", Secret: "join-typo"}); err == nil {
		t.Fatal("join accepted a misspelled project name")
	}
	if _, err := s.Do(Request{Op: "join", Project: "", Platform: "claude", Native: "claude-empty", Secret: "join-empty"}); err == nil {
		t.Fatal("join accepted a missing project")
	}
}

func TestRegistryClaudePeerFillIsOwnedAndImmutable(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	project := registryCreate(t, s, "Peer", "codex", "master-peer", "master-secret").Project
	native := "11111111-2222-4333-8444-abcdef123456"
	joined, err := s.Do(Request{Op: "join", Project: project, Platform: "claude", Native: native, Secret: "claude-secret", Alias: "worker"})
	if err != nil || joined.Self.State != "PENDING" {
		t.Fatalf("initial Claude join: %#v, %v", joined, err)
	}
	peer := "al-111111112222"
	if _, err := s.Do(Request{Op: "join", Project: project, Platform: "claude", Native: "22222222-2222-4333-8444-abcdef123456", Secret: "attacker", Peer: peer}); err == nil {
		t.Fatal("different native identity claimed the deterministic peer before its owner")
	}
	filled, err := s.Do(Request{Op: "join", Project: project, Platform: "claude", Native: native, Secret: "claude-secret", Peer: peer})
	if err != nil || filled.Self.ID != joined.Self.ID || filled.Challenge != joined.Challenge {
		t.Fatalf("fill Claude peer: %#v, %v", filled, err)
	}
	if got := registryPeer(t, s, joined.Self.ID); got != peer {
		t.Fatalf("stored peer = %q, want %q", got, peer)
	}
	if _, err := s.Do(Request{Op: "join", Project: project, Platform: "claude", Native: native, Secret: "claude-secret", Peer: "al-999999999999"}); err == nil {
		t.Fatal("same native identity changed its established peer")
	}
	if _, err := s.Do(Request{Op: "join", Project: project, Platform: "claude", Native: "22222222-2222-4333-8444-abcdef123456", Secret: "attacker", Peer: peer}); err == nil {
		t.Fatal("different native identity claimed another member's peer")
	}
	for _, bad := range []string{"../bad", "@master", "contains space", strings.Repeat("a", 100)} {
		if _, err := s.Do(Request{Op: "join", Project: project, Platform: "claude", Native: "claude-" + uid(), Secret: "bad-peer", Peer: bad}); err == nil {
			t.Errorf("unsafe peer %q was accepted", bad)
		}
	}
}

func TestRegistryRejectsUnsupportedPlatformsAndBoundsProfiles(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Do(Request{Op: "create", Project: "Bad", Platform: "antigravity", Native: "x", Secret: "secret"}); err == nil {
		t.Fatal("unsupported platform was accepted")
	}
	project := registryCreate(t, s, "  Team\nName ", "codex", "master-profile", "secret").Project
	worker, err := s.Do(Request{Op: "join", Project: project, Platform: "claude", Native: "claude-profile", Secret: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "join", Project: project, Platform: "antigravity", Native: "other", Secret: "secret"}); err == nil {
		t.Fatal("join accepted an unsupported platform")
	}
	if _, err := s.Do(Request{Op: "verify", Project: project, Platform: "claude", Native: "claude-profile", Secret: "worker", Challenge: worker.Challenge}); err != nil {
		t.Fatal(err)
	}
	profile := Request{Op: "profile", Project: project, Alias: "member", Platform: "claude", Native: "claude-profile", Secret: "worker", Role: "  Lead\tEngineer\x00  "}
	updated, err := s.Do(profile)
	if err != nil || updated.Self.Role != "Lead Engineer" {
		t.Fatalf("profile cleanup: %#v, %v", updated.Self, err)
	}
	profile.Role = strings.Repeat("r", 257)
	if _, err := s.Do(profile); err == nil {
		t.Fatal("oversized profile was accepted")
	}
	if _, err := s.Do(Request{Op: "create", Project: strings.Repeat("n", 129), Platform: "codex", Native: "master-long", Secret: "secret"}); err == nil {
		t.Fatal("oversized project name was accepted")
	}
}

func TestRegistryRoleProjectionAndBoundProfileIdempotency(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	created := registryCreate(t, s, "Roles", "codex", "role-master", "master-secret")
	if got := created.Self.RoleSource; got != "main_default" || created.Self.Role != mainDefaultRole || created.Self.RoleUpdatedAt != 0 {
		t.Fatalf("main role projection = %#v", created.Self)
	}
	var masterRoleAt int64
	if err := s.db.QueryRow(`SELECT role_updated_at FROM members WHERE id=?`, created.Self.ID).Scan(&masterRoleAt); err != nil || masterRoleAt == 0 {
		t.Fatalf("main verification did not store role timer: %d, %v", masterRoleAt, err)
	}
	joined, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "claude", Native: "role-worker", Secret: "worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	ready, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "claude", Native: "role-worker", Secret: "worker-secret", Challenge: joined.Challenge})
	if err != nil {
		t.Fatal(err)
	}
	if ready.Self.Role != unassignedRole || ready.Self.RoleSource != "unassigned" || ready.Self.RoleUpdatedAt == 0 {
		t.Fatalf("verified unassigned role = %#v", ready.Self)
	}
	base := Request{Op: "profile-bound", Project: created.Project, Alias: "worker", Platform: "claude", Native: "role-worker", Secret: "worker-secret", Role: "Lead Engineer"}
	base.Role = unassignedRole
	beforeBlankRetry, err := s.Do(base)
	if err != nil || beforeBlankRetry.Version != ready.Version || beforeBlankRetry.Self.RoleUpdatedAt != ready.Self.RoleUpdatedAt {
		t.Fatalf("blank to待分配 retry changed metadata: %#v, %v", beforeBlankRetry, err)
	}
	base.Role = "Lead Engineer"
	updated, err := s.Do(base)
	if err != nil || updated.Self.Role != "Lead Engineer" || updated.Self.RoleSource != "explicit" {
		t.Fatalf("bound profile: %#v, %v", updated.Self, err)
	}
	firstAt := updated.Self.RoleUpdatedAt
	firstVersion := updated.Version
	updated, err = s.Do(base)
	if err != nil || updated.Version != firstVersion || updated.Self.RoleUpdatedAt != firstAt {
		t.Fatalf("duplicate profile changed version/time: %#v, %v", updated, err)
	}
	for _, tc := range []Request{
		{Op: "profile-bound", Project: created.Project, Alias: "@worker", Role: "Other"},
		{Op: "profile-bound", Project: created.Project, Alias: "wrong", Role: "Other"},
		{Op: "profile-bound", Project: "wrong-project", Alias: "worker", Role: "Other"},
		{Op: "profile-bound", Project: created.Project, Alias: " ", Role: "Other"},
		{Op: "profile-bound", Project: created.Project, Role: "Other"},
	} {
		tc.Platform, tc.Native, tc.Secret = "claude", "role-worker", "worker-secret"
		if _, err := s.Do(tc); err == nil {
			t.Errorf("invalid bound profile accepted: %#v", tc)
		}
	}
	base.Role = unassignedRole
	reset, err := s.Do(base)
	if err != nil || reset.Self.RoleSource != "unassigned" || reset.Self.RoleUpdatedAt == 0 {
		t.Fatalf("reset to unassigned: %#v, %v", reset, err)
	}
	resetAt, resetVersion := reset.Self.RoleUpdatedAt, reset.Version
	reset, err = s.Do(base)
	if err != nil || reset.Self.RoleUpdatedAt != resetAt || reset.Version != resetVersion {
		t.Fatalf("repeated unassigned reset changed metadata: %#v, %v", reset, err)
	}
	mainChanged, err := s.SetMain(created.Project, "@worker", reset.Version)
	if err != nil || mainChanged.Self.RoleSource != "main_default" || mainChanged.Self.RoleUpdatedAt != 0 {
		t.Fatalf("transfer to new default main projection: %#v, %v", mainChanged.Self, err)
	}
	oldMain, err := s.Do(Request{Op: "whoami", Project: created.Project, Platform: "codex", Native: "role-master", Secret: "master-secret"})
	if err != nil || oldMain.Self.RoleSource != "unassigned" || oldMain.Self.RoleUpdatedAt != masterRoleAt {
		t.Fatalf("former main lost its original role timestamp: %#v, %v", oldMain.Self, err)
	}
}

func TestProfileMemberMasterRoleUpdateAndCAS(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	p1 := registryCreate(t, s, "ProfileMaster", "codex", "pm-master", "master-secret")
	p2 := registryCreate(t, s, "OtherProj", "codex", "p2-master", "p2-secret")

	joinReady := func(proj, platform, native, secret, alias string) Response {
		j, err := s.Do(Request{Op: "join", Project: proj, Platform: platform, Native: native, Secret: secret, Alias: alias})
		if err != nil {
			t.Fatal(err)
		}
		v, err := s.Do(Request{Op: "verify", Project: proj, Platform: platform, Native: native, Secret: secret, Challenge: j.Challenge})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	w1 := joinReady(p1.Project, "claude", "pm-worker-1", "w1-secret", "member-43")
	w2 := joinReady(p1.Project, "claude", "pm-worker-2", "w2-secret", "worker-2")
	_ = joinReady(p2.Project, "claude", "p2-worker", "p2w-secret", "other-member")

	// Pending member in p1.
	pending, err := s.Do(Request{Op: "join", Project: p1.Project, Platform: "claude", Native: "pm-pending", Secret: "pend-secret", Alias: "pend-1"})
	if err != nil {
		t.Fatal(err)
	}

	// Non-master with own alias -> must require --self-only.
	if _, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: "member-43", Role: "New Role", Platform: "claude", Native: "pm-worker-1", Secret: "w1-secret"}); err == nil || err.Error() != "scoped self profile update requires --self-only" {
		t.Fatalf("expected self-only required error, got %v", err)
	}
	// Non-master with another member's alias -> master only.
	if _, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: "worker-2", Role: "New Role", Platform: "claude", Native: "pm-worker-1", Secret: "w1-secret"}); err == nil || err.Error() != "only the current project master may update another member's role" {
		t.Fatalf("expected master-only error, got %v", err)
	}
	// Self profile-bound CAS rejects stale version.
	if _, err := s.Do(Request{Op: "profile-bound", Project: p1.Project, Alias: "member-43", Role: "Self Role", Limit: int(pending.Version - 1), Platform: "claude", Native: "pm-worker-1", Secret: "w1-secret"}); err == nil || err.Error() != "stale project version" {
		t.Fatalf("expected stale version on profile-bound, got %v", err)
	}
	// Self profile-bound succeeds with matching version.
	selfUpdated, err := s.Do(Request{Op: "profile-bound", Project: p1.Project, Alias: "member-43", Role: "Self Role", Limit: int(pending.Version), Platform: "claude", Native: "pm-worker-1", Secret: "w1-secret"})
	if err != nil || selfUpdated.Self.Role != "Self Role" || selfUpdated.Version != pending.Version+1 {
		t.Fatalf("profile-bound with CAS failed: %#v err=%v", selfUpdated, err)
	}

	// Master updates member-43 with stale version -> rejected.
	if _, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: "member-43", Role: "Frontend Owner", Limit: int(selfUpdated.Version - 1), Platform: "codex", Native: "pm-master", Secret: "master-secret"}); err == nil || err.Error() != "stale project version" {
		t.Fatalf("expected stale version on profile-member, got %v", err)
	}
	// Master updates member-43 with matching version -> succeeds and logs ROLE_UPDATED.
	updated, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: "member-43", Role: "Frontend Owner", Limit: int(selfUpdated.Version), Platform: "codex", Native: "pm-master", Secret: "master-secret"})
	if err != nil {
		t.Fatalf("profile-member failed: %v", err)
	}
	if updated.Version != selfUpdated.Version+1 || updated.Target != "@member-43" || updated.Self.Alias != p1.Self.Alias || len(updated.Members) != 1 || updated.Members[0].Role != "Frontend Owner" || updated.Members[0].RoleSource != "explicit" || updated.Members[0].RoleUpdatedAt == 0 {
		t.Fatalf("unexpected profile-member response: %#v", updated)
	}
	if updated.MainEpoch != 1 || updated.PendingEvents == 0 {
		t.Fatalf("expected master hint epoch/events populated: %#v", updated)
	}
	var evCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM member_events WHERE project=? AND member_id=? AND kind='ROLE_UPDATED' AND alias='member-43' AND version=?`, p1.Project, w1.Self.ID, updated.Version).Scan(&evCount); err != nil || evCount != 1 {
		t.Fatalf("expected 1 ROLE_UPDATED event, got %d err=%v", evCount, err)
	}

	// Duplicate/equivalent role submission is a no-op (no version bump, no duplicate event).
	dup, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: "member-43", Role: "Frontend   Owner", Platform: "codex", Native: "pm-master", Secret: "master-secret"})
	if err != nil || dup.Version != updated.Version || dup.Members[0].RoleUpdatedAt != updated.Members[0].RoleUpdatedAt {
		t.Fatalf("duplicate profile-member changed metadata: %#v err=%v", dup, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM member_events WHERE project=? AND kind='ROLE_UPDATED'`, p1.Project).Scan(&evCount); err != nil || evCount != 1 {
		t.Fatalf("duplicate profile-member emitted extra ROLE_UPDATED event: %d err=%v", evCount, err)
	}

	// Dynamic aliases, oversized role, empty role, pending target, cross-project target.
	for _, tc := range []struct {
		alias string
		role  string
		want  string
	}{
		{"master", "Role", "profile target alias must be an exact personal alias"},
		{"@member-43", "Role", "profile target alias must be an exact personal alias"},
		{"member-43", strings.Repeat("a", 257), "profile role exceeds 256 characters"},
		{"member-43", "   ", "profile role cannot be empty"},
		{"pend-1", "Role", "target not found or not READY"},
		{"other-member", "Role", "target member not found"},
	} {
		_, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: tc.alias, Role: tc.role, Platform: "codex", Native: "pm-master", Secret: "master-secret"})
		if err == nil || err.Error() != tc.want {
			t.Errorf("profile-member alias=%q len=%d: got %v, want %q", tc.alias, len(tc.role), err, tc.want)
		}
	}

	// Target in HANDOFF is rejected.
	if _, err := s.Do(Request{Op: "leave", State: "begin", Project: p1.Project, ID: w2.Self.ID, Limit: int(updated.Version), Platform: "claude", Native: "pm-worker-2", Secret: "w2-secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: "worker-2", Role: "New", Platform: "codex", Native: "pm-master", Secret: "master-secret"}); err == nil || err.Error() != "target member is in handoff" {
		t.Fatalf("expected target member is in handoff, got %v", err)
	}
	// Finish leaving -> target not found.
	curVer, _ := s.version(p1.Project)
	if _, err := s.Do(Request{Op: "leave", State: "finish", Project: p1.Project, ID: w2.Self.ID, Limit: int(curVer), Platform: "claude", Native: "pm-worker-2", Secret: "w2-secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: "worker-2", Role: "New", Platform: "codex", Native: "pm-master", Secret: "master-secret"}); err == nil || err.Error() != "target member not found" {
		t.Fatalf("expected target member not found after leave, got %v", err)
	}

	// Transfer main to member-43 -> former master is rejected, new master can update former master.
	curVer, _ = s.version(p1.Project)
	if _, err := s.SetMain(p1.Project, "@member-43", curVer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: "member-43", Role: "Blocked", Platform: "codex", Native: "pm-master", Secret: "master-secret"}); err == nil || err.Error() != "only the current project master may update another member's role" {
		t.Fatalf("former master must be rejected: %v", err)
	}
	if _, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: p1.Self.Alias, Role: "Advisor", Platform: "claude", Native: "pm-worker-1", Secret: "w1-secret"}); err != nil {
		t.Fatalf("new master failed to update former master: %v", err)
	}
	// Master in HANDOFF is rejected (simulated via member_exits since leave begin requires main transfer first).
	if _, err := s.db.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at,version,exit_kind) VALUES(?,?,'HANDOFF',unixepoch(),0,1,'SELF')`, w1.Self.ID, p1.Project); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "profile-member", Project: p1.Project, Alias: p1.Self.Alias, Role: "Blocked", Platform: "claude", Native: "pm-worker-1", Secret: "w1-secret"}); err == nil || err.Error() != "member is not READY" {
		t.Fatalf("HANDOFF master must be rejected: %v", err)
	}
}

func TestRegistryConcurrentCreateAndJoinReuseChallenges(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const attempts = 8
	createResults := make([]Response, attempts)
	createErrors := make([]error, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			createResults[i], createErrors[i] = s.Do(Request{Op: "create", Project: "Concurrent", Platform: "codex", Native: "same-native", Secret: "same-secret", Alias: "master"})
		}(i)
	}
	wg.Wait()
	for i := range createResults {
		if createErrors[i] != nil || createResults[i].Project != createResults[0].Project || createResults[i].Self.ID != createResults[0].Self.ID || createResults[i].Challenge != createResults[0].Challenge {
			t.Fatalf("create result %d differs: %#v, %v", i, createResults[i], createErrors[i])
		}
	}
	var projects, members int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM members`).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if projects != 1 || members != 1 {
		t.Fatalf("concurrent create produced projects=%d members=%d", projects, members)
	}

	project := createResults[0].Project
	joinResults := make([]Response, attempts)
	joinErrors := make([]error, attempts)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			joinResults[i], joinErrors[i] = s.Do(Request{Op: "join", Project: project, Platform: "claude", Native: "same-join-native", Secret: "join-secret", Alias: "worker"})
		}(i)
	}
	wg.Wait()
	for i := range joinResults {
		if joinErrors[i] != nil || joinResults[i].Self.ID != joinResults[0].Self.ID || joinResults[i].Challenge != joinResults[0].Challenge {
			t.Fatalf("join result %d differs: %#v, %v", i, joinResults[i], joinErrors[i])
		}
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM members`).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if members != 2 {
		t.Fatalf("concurrent join produced %d members, want 2", members)
	}
}

func TestRegistrySetMainUsesExpectedVersionAndReadyMember(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	created := registryCreate(t, s, "Leadership", "codex", "leader-native", "leader-secret")
	worker := registryReadyJoin(t, s, created.Project, "claude", "worker-native", "worker-secret", "worker")
	currentVersion, err := s.version(created.Project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetMain(created.Project, "@worker", currentVersion); err != nil {
		t.Fatal(err)
	}
	main, err := s.target(created.Project, "@master")
	if err != nil || main.ID != worker.Self.ID {
		t.Fatalf("main after switch = %#v, %v", main, err)
	}
	if _, err := s.SetMain(created.Project, "@leader", currentVersion); err == nil {
		t.Fatal("SetMain accepted a stale version")
	}
	if _, err := s.SetMain(created.Project, "@missing", currentVersion+1); err == nil {
		t.Fatal("SetMain accepted an unknown alias")
	}
	pending, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "codex", Native: "pending", Secret: "pending", Alias: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	current, err := s.version(created.Project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetMain(created.Project, "@pending", current); err == nil {
		t.Fatal("SetMain accepted a PENDING member")
	}
	if pending.Self.Main {
		t.Fatal("new PENDING member became main")
	}
}

func TestRegistryMasterAddressStaysDynamicWhileCreatorKeepsPersonalAlias(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	creator := registryCreate(t, s, "Dynamic master", "codex", "creator-native", "creator-secret")
	if creator.Self.Alias != "creator" {
		t.Fatalf("creator's personal alias = %q, want creator", creator.Self.Alias)
	}
	worker := registryReadyJoin(t, s, creator.Project, "claude", "worker-dynamic", "worker-secret", "worker")
	version, err := s.version(creator.Project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetMain(creator.Project, "@worker", version); err != nil {
		t.Fatal(err)
	}
	main, err := s.target(creator.Project, "@master")
	if err != nil || main.ID != worker.Self.ID {
		t.Fatalf("@master did not resolve to new master: %#v %v", main, err)
	}
	personal, err := s.target(creator.Project, "@creator")
	if err != nil || personal.ID != creator.Self.ID {
		t.Fatalf("@creator no longer resolves to original creator: %#v %v", personal, err)
	}
	owner, err := s.Do(Request{Op: "resolve", Project: creator.Project, Platform: "codex", Native: "creator-native", Secret: "creator-secret", Target: "@creator"})
	if err == nil || !strings.Contains(err.Error(), "self-send is not allowed") {
		t.Fatalf("self resolve = %#v %v, want self-send refusal", owner, err)
	}
	dynamic, err := s.Do(Request{Op: "resolve", Project: creator.Project, Platform: "codex", Native: "creator-native", Secret: "creator-secret", Target: "@master"})
	if err != nil || dynamic.Target != worker.Self.ID || dynamic.Route != "center" {
		t.Fatalf("dynamic cross-platform route did not reach new master: %#v %v", dynamic, err)
	}
}

func TestRegistryMigratesLegacyMasterAliasOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agentlink.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	creator := registryCreate(t, s, "Legacy master", "codex", "legacy-native", "legacy-secret")
	if _, err := s.db.Exec(`UPDATE members SET alias='master' WHERE id=?`, creator.Self.ID); err != nil {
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
	var alias string
	if err := s.db.QueryRow(`SELECT alias FROM members WHERE id=?`, creator.Self.ID).Scan(&alias); err != nil {
		t.Fatal(err)
	}
	if alias != "creator" {
		t.Fatalf("legacy creator alias = %q, want migrated personal alias creator", alias)
	}
	main, err := s.target(creator.Project, "@master")
	if err != nil || main.ID != creator.Self.ID {
		t.Fatalf("legacy project's dynamic master changed: %#v %v", main, err)
	}
}

func TestRegistryCreateReconnectCanFillClaudePeer(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	native := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	created, err := s.Do(Request{Op: "create", Project: "Claude master", Platform: "claude", Native: native, Secret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "claude", Native: native, Secret: "secret", Challenge: created.Challenge}); err != nil {
		t.Fatal(err)
	}
	peer := "al-aaaaaaaabbbb"
	if _, err := s.Do(Request{Op: "create", Project: "Claude master", Platform: "claude", Native: native, Secret: "secret", Peer: peer}); err != nil {
		t.Fatalf("repeated create could not fill peer: %v", err)
	}
	if got := registryPeer(t, s, created.Self.ID); got != peer {
		t.Fatalf("repeated create peer = %q, want %q", got, peer)
	}
}

func TestRegistryVerifyCanFillClaudePeer(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	native := "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"
	joined, err := s.Do(Request{Op: "join", Project: registryCreate(t, s, "Verify peer", "codex", "verify-master", "master-secret").Project, Platform: "claude", Native: native, Secret: "claude-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	peer := "al-bbbbbbbbcccc"
	ready, err := s.Do(Request{Op: "verify", Project: joined.Project, Platform: "claude", Native: native, Secret: "claude-secret", Challenge: joined.Challenge, Peer: peer})
	if err != nil || ready.Self.State != "READY" {
		t.Fatalf("verify with local peer: %#v, %v", ready, err)
	}
	if got := registryPeer(t, s, joined.Self.ID); got != peer {
		t.Fatalf("verify did not persist local peer: got %q want %q", got, peer)
	}
}

func TestRegistrySetMainRejectsSanitizedAliases(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agentlink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	created := registryCreate(t, s, "Strict alias", "codex", "strict-master", "master-secret")
	worker := registryReadyJoin(t, s, created.Project, "claude", "strict-worker", "worker-secret", "member")
	version, err := s.version(created.Project)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"@张三", "@!!!", "@ member", "@MASTER"} {
		if _, err := s.SetMain(created.Project, target, version); err == nil {
			t.Errorf("SetMain sanitized %q to another address", target)
		}
	}
	main, err := s.target(created.Project, "@master")
	if err != nil || main.ID != created.Self.ID || worker.Self.Main {
		t.Fatalf("invalid target changed master: %#v %v", main, err)
	}
}

func TestRegistryMainEpochMigrationHandoffSummaryAndIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-epoch.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	projA := registryCreate(t, s, "ProjA", "codex", "a-master", "a-secret")
	workerA := registryReadyJoin(t, s, projA.Project, "claude", "a-worker", "aw-secret", "worker-a")
	projB := registryCreate(t, s, "ProjB", "codex", "b-master", "b-secret")

	// PENDING creator must NOT get MainEpoch.
	pendingProj, err := s.Do(Request{Op: "create", Project: "PendingProj", Platform: "codex", Native: "p-master", Secret: "p-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if pendingProj.MainEpoch != 0 {
		t.Fatalf("PENDING creator unexpectedly received MainEpoch=%d", pendingProj.MainEpoch)
	}

	// Simulate legacy DB missing main_epoch column.
	if _, err := s.db.Exec(`ALTER TABLE projects DROP COLUMN main_epoch`); err != nil {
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

	// Migrated READY master reports MainEpoch=1; worker reports MainEpoch=0.
	whoMaster, err := s.Do(Request{Op: "whoami", Project: projA.Project, Platform: "codex", Native: "a-master", Secret: "a-secret"})
	if err != nil || whoMaster.MainEpoch != 1 {
		t.Fatalf("migrated READY master whoami MainEpoch=%d err=%v", whoMaster.MainEpoch, err)
	}
	whoWorker, err := s.Do(Request{Op: "whoami", Project: projA.Project, Platform: "claude", Native: "a-worker", Secret: "aw-secret"})
	if err != nil || whoWorker.MainEpoch != 0 {
		t.Fatalf("non-master whoami MainEpoch=%d err=%v", whoWorker.MainEpoch, err)
	}

	// Record one unconfirmed event and one UNKNOWN message in Project A.
	if _, err := s.db.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,'JOINED','worker-a',unixepoch(),1)`, projA.Project, workerA.Self.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at)
		VALUES('unk-a',?,1,?,?,'req-unk-a','@worker-a','center','','hidden','UNKNOWN',unixepoch(),unixepoch())`, projA.Project, projA.Self.ID, workerA.Self.ID); err != nil {
		t.Fatal(err)
	}

	verA, err := s.version(projA.Project)
	if err != nil {
		t.Fatal(err)
	}
	switched, err := s.SetMain(projA.Project, "@worker-a", verA)
	if err != nil {
		t.Fatal(err)
	}
	if switched.State != "MAIN_SET" || switched.MainEpoch != 2 || switched.PreviousMain != projA.Self.Alias ||
		switched.PendingEvents < 1 || switched.Counts["unknown"] != 1 || switched.Counts["pending"] != 1 {
		t.Fatalf("SetMain handoff summary=%+v, want epoch=2 prev=%q pending_events>=1 unknown=1", switched, projA.Self.Alias)
	}
	// Idempotent SetMain for current master preserves epoch and version.
	idem, err := s.SetMain(projA.Project, "@worker-a", switched.Version)
	if err != nil || idem.MainEpoch != 2 || idem.Version != switched.Version || idem.State != "MAIN_SET" {
		t.Fatalf("idempotent SetMain=%+v err=%v", idem, err)
	}
	// Project B must remain completely isolated.
	whoB, err := s.Do(Request{Op: "whoami", Project: projB.Project, Platform: "codex", Native: "b-master", Secret: "b-secret"})
	if err != nil || whoB.MainEpoch != 1 || whoB.Self.ID != projB.Self.ID || !whoB.Self.Main {
		t.Fatalf("Project B affected by Project A handoff: %+v err=%v", whoB, err)
	}
	// Verify ack/send/consume also report MainEpoch for the new READY master only.
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at)
		VALUES('msg-to-new-main',?,2,?,?,'req-to-main','@worker-a','center','','hi','CLAIMED',unixepoch(),unixepoch())`, projA.Project, projA.Self.ID, workerA.Self.ID); err != nil {
		t.Fatal(err)
	}
	ackRes, err := s.Do(Request{Op: "ack", Project: projA.Project, Platform: "claude", Native: "a-worker", Secret: "aw-secret", ID: "msg-to-new-main"})
	if err != nil || ackRes.MainEpoch != 2 || ackRes.PendingEvents < 1 {
		t.Fatalf("new master ack missing MainEpoch/PendingEvents: %+v err=%v", ackRes, err)
	}
}

func TestJoinAndVerifySurviveSQLiteConnectionRecycle(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "recycle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	created := registryCreate(t, s, "Recycle", "codex", "recycle-master", "master-secret")

	// Force database/sql to discard the initial pooled connection and open a fresh one.
	s.db.SetConnMaxLifetime(time.Nanosecond)
	time.Sleep(5 * time.Millisecond)
	var fk int
	if err := s.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatalf("query PRAGMA foreign_keys after recycle: %v", err)
	}
	if fk != 1 {
		t.Fatalf("PRAGMA foreign_keys after connection recycle = %d, want 1", fk)
	}
	s.db.SetConnMaxLifetime(0)

	// Claude join + verify must succeed without TEMP TABLE join_challenges.
	claudeNative := "aaaaaaaa-bbbb-4ccc-8ddd-111111111111"
	joinedClaude, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-secret", Alias: "claude-worker"})
	if err != nil || joinedClaude.Self.State != "PENDING" || joinedClaude.Challenge == "" {
		t.Fatalf("claude join after recycle = %+v, err=%v", joinedClaude, err)
	}
	verifiedClaude, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-secret", Challenge: joinedClaude.Challenge})
	if err != nil || verifiedClaude.Self.State != "READY" {
		t.Fatalf("claude verify after recycle = %+v, err=%v", verifiedClaude, err)
	}

	// Antigravity join + BeginAGYChallenge + AGYGrantCurrent + inbox + verify after recycle.
	agyNative := "22222222-3333-4444-8555-666666666666"
	joinedAGY, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "antigravity", Native: agyNative, Secret: "agy-secret", Alias: "agy-worker"})
	if err != nil || joinedAGY.Self.State != "PENDING" || joinedAGY.Challenge != "" {
		t.Fatalf("agy join after recycle = %+v, err=%v", joinedAGY, err)
	}
	pointer, err := s.BeginAGYChallenge(joinedAGY.Self.ID)
	if err != nil || pointer == "" {
		t.Fatalf("BeginAGYChallenge after recycle = %q, err=%v", pointer, err)
	}
	current, err := s.AGYGrantCurrent(joinedAGY.Self.ID, agyNative, pointer, "", true)
	if err != nil || !current {
		t.Fatalf("AGYGrantCurrent(control) = %v, err=%v", current, err)
	}
	// Cancel and reissue once to verify cancellation path cleanly clears state.
	if err := s.CancelAGYChallenge(joinedAGY.Self.ID, agyNative, pointer); err != nil {
		t.Fatalf("CancelAGYChallenge after recycle: %v", err)
	}
	pointer, err = s.BeginAGYChallenge(joinedAGY.Self.ID)
	if err != nil || pointer == "" {
		t.Fatalf("reissue BeginAGYChallenge = %q, err=%v", pointer, err)
	}
	inboxResp, err := s.Do(Request{Op: "inbox", Project: created.Project, Platform: "antigravity", Native: agyNative, Secret: "agy-secret", ID: pointer})
	if err != nil || inboxResp.Challenge == "" {
		t.Fatalf("agy challenge inbox = %+v, err=%v", inboxResp, err)
	}
	verifiedAGY, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "antigravity", Native: agyNative, Secret: "agy-secret", Challenge: inboxResp.Challenge})
	if err != nil || verifiedAGY.Self.State != "READY" {
		t.Fatalf("agy verify after recycle = %+v, err=%v", verifiedAGY, err)
	}

	// Withdraw a pending member and ensure its in-memory challenge is deleted.
	withdrawNative := "33333333-4444-4555-8666-777777777777"
	pendingWithdraw, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "claude", Native: withdrawNative, Secret: "withdraw-secret", Alias: "withdraw-worker"})
	if err != nil {
		t.Fatalf("join pending withdraw member: %v", err)
	}
	if _, err := s.Do(Request{Op: "leave", Project: created.Project, ID: pendingWithdraw.Self.ID, Limit: int(pendingWithdraw.Version), Platform: "claude", Native: withdrawNative, Secret: "withdraw-secret", State: "withdraw"}); err != nil {
		t.Fatalf("withdraw pending member: %v", err)
	}
	s.mu.Lock()
	_, stillPresent := s.challenges[pendingWithdraw.Self.ID]
	s.mu.Unlock()
	if stillPresent {
		t.Fatal("withdrawn member challenge remained in memory")
	}

	// AdminRemove a pending member and ensure its in-memory challenge is deleted.
	removeNative := "44444444-5555-4666-8777-888888888888"
	pendingRemove, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "claude", Native: removeNative, Secret: "remove-secret", Alias: "remove-worker"})
	if err != nil {
		t.Fatalf("join pending remove member: %v", err)
	}
	ver, err := s.version(created.Project)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := s.AdminRemove(created.Project, pendingRemove.Self.ID, ver, false); err != nil || res.State != "WITHDRAWN" {
		t.Fatalf("AdminRemove pending member = %+v, err=%v", res, err)
	}
	s.mu.Lock()
	_, stillPresent = s.challenges[pendingRemove.Self.ID]
	s.mu.Unlock()
	if stillPresent {
		t.Fatal("admin-removed pending member challenge remained in memory")
	}
}

func TestAGYReadQueriesHonorCanceledContextWithoutBreakingStore(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "cancel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	created := registryCreate(t, s, "Cancel", "codex", "cancel-master", "master-secret")
	agyNative := "55555555-6666-4777-8888-999999999999"
	joinedAGY, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "antigravity", Native: agyNative, Secret: "agy-secret", Alias: "agy-c"})
	if err != nil {
		t.Fatal(err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.AGYQueuedCount(canceled, joinedAGY.Self.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("AGYQueuedCount err = %v, want context.Canceled", err)
	}
	if _, _, err := s.AGYQueueHead(canceled, joinedAGY.Self.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("AGYQueueHead err = %v, want context.Canceled", err)
	}
	if _, _, _, err := s.AGYQueueHeadWithAge(canceled, joinedAGY.Self.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("AGYQueueHeadWithAge err = %v, want context.Canceled", err)
	}
	if _, err := s.AGYBackgroundHead(canceled, joinedAGY.Self.ID, agyNative, "66666666-7777-4888-8999-aaaaaaaaaaaa"); !errors.Is(err, context.Canceled) {
		t.Fatalf("AGYBackgroundHead err = %v, want context.Canceled", err)
	}
	if _, _, _, err := s.AGYUnknownHeadInfo(canceled, joinedAGY.Self.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("AGYUnknownHeadInfo err = %v, want context.Canceled", err)
	}
	if _, err := s.AGYUnknownHeadWithQueue(canceled, joinedAGY.Self.ID, agyNative, "66666666-7777-4888-8999-aaaaaaaaaaaa"); !errors.Is(err, context.Canceled) {
		t.Fatalf("AGYUnknownHeadWithQueue err = %v, want context.Canceled", err)
	}

	// Store must still support join + verify cleanly after canceled AGY queries.
	claudeNative := "77777777-8888-4999-8aaa-bbbbbbbbbbbb"
	joined, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-secret", Alias: "claude-after-cancel"})
	if err != nil || joined.Challenge == "" {
		t.Fatalf("join after canceled queries = %+v, err=%v", joined, err)
	}
	verified, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-secret", Challenge: joined.Challenge})
	if err != nil || verified.Self.State != "READY" {
		t.Fatalf("verify after canceled queries = %+v, err=%v", verified, err)
	}
}

func registryCreate(t *testing.T, s *Store, name, platform, native, secret string) Response {
	t.Helper()
	created, err := s.Do(Request{Op: "create", Project: name, Platform: platform, Native: native, Secret: secret, Alias: "master"})
	if err != nil {
		t.Fatalf("create %q: %v", name, err)
	}
	verified, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: platform, Native: native, Secret: secret, Challenge: created.Challenge})
	if err != nil {
		t.Fatalf("verify %q: %v", name, err)
	}
	created.Version = verified.Version
	return created
}

func registryReadyJoin(t *testing.T, s *Store, project, platform, native, secret, alias string) Response {
	t.Helper()
	joined, err := s.Do(Request{Op: "join", Project: project, Platform: platform, Native: native, Secret: secret, Alias: alias})
	if err != nil {
		t.Fatalf("join %q: %v", alias, err)
	}
	ready, err := s.Do(Request{Op: "verify", Project: project, Platform: platform, Native: native, Secret: secret, Challenge: joined.Challenge})
	if err != nil {
		t.Fatalf("verify %q: %v", alias, err)
	}
	joined.Version = ready.Version
	joined.Self.State = ready.Self.State
	return joined
}

func registryPeer(t *testing.T, s *Store, id string) string {
	t.Helper()
	var peer string
	if err := s.db.QueryRow(`SELECT peer FROM members WHERE id=?`, id).Scan(&peer); err != nil {
		t.Fatal(err)
	}
	return peer
}
