package team

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func lanHashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func lanCreateAndVerify(t *testing.T, s *Store, project, platform, native, secret, alias, machineID, machineName string) (projectID string, member Member) {
	t.Helper()
	res, err := s.Do(Request{
		Op: "create", Project: project, Platform: platform, Native: native,
		Secret: secret, Alias: alias, MachineID: machineID, MachineName: machineName,
	})
	if err != nil {
		t.Fatalf("create %s: %v", alias, err)
	}
	verifyReq := Request{
		Op: "verify", Project: res.Project, Platform: platform, Native: native,
		Secret: secret, Challenge: res.Challenge, MachineID: machineID,
	}
	if platform == "antigravity" {
		ptr, err := s.BeginAGYChallenge(res.Self.ID)
		if err != nil {
			t.Fatalf("BeginAGYChallenge %s: %v", alias, err)
		}
		inboxRes, err := s.Do(Request{
			Op: "inbox", Project: res.Project, Platform: platform, Native: native,
			Secret: secret, ID: ptr, MachineID: machineID,
		})
		if err != nil {
			t.Fatalf("inbox AGY challenge %s: %v", alias, err)
		}
		verifyReq.Challenge = inboxRes.Challenge
	}
	vres, err := s.Do(verifyReq)
	if err != nil {
		t.Fatalf("verify %s: %v", alias, err)
	}
	return res.Project, vres.Self
}

func lanJoinAndVerify(t *testing.T, s *Store, projectID, platform, native, secret, alias, machineID, machineName string) Member {
	t.Helper()
	res, err := s.Do(Request{
		Op: "join", Project: projectID, Platform: platform, Native: native,
		Secret: secret, Alias: alias, MachineID: machineID, MachineName: machineName,
	})
	if err != nil {
		t.Fatalf("join %s: %v", alias, err)
	}
	verifyReq := Request{
		Op: "verify", Project: projectID, Platform: platform, Native: native,
		Secret: secret, Challenge: res.Challenge, MachineID: machineID,
	}
	if platform == "antigravity" {
		ptr, err := s.BeginAGYChallenge(res.Self.ID)
		if err != nil {
			t.Fatalf("BeginAGYChallenge %s: %v", alias, err)
		}
		inboxRes, err := s.Do(Request{
			Op: "inbox", Project: projectID, Platform: platform, Native: native,
			Secret: secret, ID: ptr, MachineID: machineID,
		})
		if err != nil {
			t.Fatalf("inbox AGY challenge %s: %v", alias, err)
		}
		verifyReq.Challenge = inboxRes.Challenge
	}
	vres, err := s.Do(verifyReq)
	if err != nil {
		t.Fatalf("verify %s: %v", alias, err)
	}
	return vres.Self
}

func TestLanEnableSharingPreservesLocalProject(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lan-enable.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	pid, creator := lanCreateAndVerify(t, s, "LocalProj", "codex", uid(), "sec-1", "creator", "", "")
	worker := lanJoinAndVerify(t, s, pid, "claude", uid(), "sec-2", "worker", "", "")

	// Create a task and a message before enabling LAN sharing.
	if _, err := s.Do(Request{
		Op: "task-create", Project: pid, Platform: "codex", Native: lookupNative(t, s, creator.ID), Secret: "sec-1",
		Task: &TaskRequest{Title: "Existing task"},
	}); err != nil {
		t.Fatalf("task-create: %v", err)
	}
	reqID := fmt.Sprintf("%d-pre-lan", time.Now().Unix())
	if _, err := s.Do(Request{
		Op: "send", Project: pid, Platform: "codex", Native: lookupNative(t, s, creator.ID), Secret: "sec-1",
		ID: reqID, Target: "@" + worker.Alias, Route: "center", MsgType: "task", Text: "hello before LAN",
	}); err != nil {
		t.Fatalf("send: %v", err)
	}

	hash := lanHashToken("join-secret-1")
	cfg1, err := s.EnableLanSharing(pid, "agentlink://lan/localproj", hash)
	if err != nil {
		t.Fatalf("EnableLanSharing: %v", err)
	}
	if !cfg1.Enabled || cfg1.Epoch != 1 || cfg1.Locator != "agentlink://lan/localproj" || cfg1.TokenHash != hash || cfg1.Retired {
		t.Fatalf("unexpected LanProjectConfig: %+v", cfg1)
	}
	// Idempotent second call.
	cfg2, err := s.EnableLanSharing(pid, "", "")
	if err != nil {
		t.Fatalf("second EnableLanSharing: %v", err)
	}
	if !cfg2.Enabled || cfg2.Epoch != 1 || cfg2.TokenHash != hash || cfg2.Locator != cfg1.Locator {
		t.Fatalf("idempotent EnableLanSharing changed config: %+v", cfg2)
	}

	shared, err := s.ListLanSharedProjects()
	if err != nil || len(shared) != 1 || shared[0].Project != pid {
		t.Fatalf("ListLanSharedProjects = %+v, err=%v", shared, err)
	}
	gotCfg, err := s.GetLanProject(pid)
	if err != nil || !gotCfg.Enabled {
		t.Fatalf("GetLanProject = %+v, err=%v", gotCfg, err)
	}

	// Verify existing members, tasks, and messages remain intact.
	var members, tasks, msgs int64
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM members WHERE project=?`, pid).Scan(&members)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE project=?`, pid).Scan(&tasks)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=?`, pid).Scan(&msgs)
	if members != 2 || tasks != 1 || msgs != 1 {
		t.Fatalf("expected members=2 tasks=1 msgs=1, got %d %d %d", members, tasks, msgs)
	}
}

func lookupNative(t *testing.T, s *Store, memberID string) string {
	t.Helper()
	var native string
	if err := s.db.QueryRow(`SELECT native FROM members WHERE id=?`, memberID).Scan(&native); err != nil {
		t.Fatalf("lookupNative(%s): %v", memberID, err)
	}
	return native
}

func TestLanCrossMachineRoutingAndSameMachineBlocked(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lan-route.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	aCodex1N, aCodex2N := uid(), uid()
	bCodexN, bClaude1N, bClaude2N := uid(), uid(), uid()
	aClaudeN, aAGYN, bAGYN := uid(), uid(), uid()
	localCodex1N, localCodex2N := uid(), uid()

	pid, _ := lanCreateAndVerify(t, s, "CrossMach", "codex", localCodex1N, "s-l1", "local-c1", "", "")
	lanJoinAndVerify(t, s, pid, "codex", localCodex2N, "s-l2", "local-c2", "", "")
	lanJoinAndVerify(t, s, pid, "codex", aCodex1N, "s-ac1", "a-codex-1", "MACHINE-A", "Host A")
	lanJoinAndVerify(t, s, pid, "codex", aCodex2N, "s-ac2", "a-codex-2", "machine-a", "Host A")
	lanJoinAndVerify(t, s, pid, "claude", aClaudeN, "s-acl", "a-claude", "machine-a", "Host A")
	lanJoinAndVerify(t, s, pid, "antigravity", aAGYN, "s-aagy", "a-agy", "machine-a", "Host A")

	lanJoinAndVerify(t, s, pid, "codex", bCodexN, "s-bc", "b-codex", "MACHINE-B", "Host B")
	lanJoinAndVerify(t, s, pid, "claude", bClaude1N, "s-bcl1", "b-claude-1", "machine-b", "Host B")
	lanJoinAndVerify(t, s, pid, "claude", bClaude2N, "s-bcl2", "b-claude-2", "machine-b", "Host B")
	lanJoinAndVerify(t, s, pid, "antigravity", bAGYN, "s-bagy", "b-agy", "machine-b", "Host B")

	// Cross-machine allowed cases:
	crossCases := []struct {
		name      string
		platform  string
		native    string
		secret    string
		machineID string
		target    string
		wantRoute string
	}{
		{"A codex -> B codex", "codex", aCodex1N, "s-ac1", "machine-a", "@b-codex", "center"},
		{"A claude -> B claude", "claude", aClaudeN, "s-acl", "machine-a", "@b-claude-1", "center"},
		{"A agy -> B agy", "antigravity", aAGYN, "s-aagy", "machine-a", "@b-agy", "agy_sidecar"},
		{"A codex -> B agy", "codex", aCodex1N, "s-ac1", "machine-a", "@b-agy", "agy_sidecar"},
		{"local codex -> B codex", "codex", localCodex1N, "s-l1", "", "@b-codex", "center"},
	}

	now := time.Now().Unix()
	for i, tc := range crossCases {
		res, err := s.Do(Request{
			Op: "resolve", Project: pid, Platform: tc.platform, Native: tc.native,
			Secret: tc.secret, MachineID: tc.machineID, Target: tc.target,
		})
		if err != nil {
			t.Fatalf("%s resolve failed: %v", tc.name, err)
		}
		if res.Route != tc.wantRoute {
			t.Fatalf("%s resolve route = %q, want %q", tc.name, res.Route, tc.wantRoute)
		}
		sres, err := s.Do(Request{
			Op: "send", Project: pid, Platform: tc.platform, Native: tc.native,
			Secret: tc.secret, MachineID: tc.machineID,
			ID: fmt.Sprintf("%d-cross-%d", now, i), Target: tc.target, Route: tc.wantRoute,
			MsgType: "task", Text: fmt.Sprintf("secret body %d", i),
		})
		if err != nil {
			t.Fatalf("%s send failed: %v", tc.name, err)
		}
		if sres.Route != tc.wantRoute || sres.State != "QUEUED" {
			t.Fatalf("%s send = %+v, want route=%s state=QUEUED", tc.name, sres, tc.wantRoute)
		}
	}

	// Same-machine same-platform must still be blocked for both resolve and send.
	blockedCases := []struct {
		name      string
		platform  string
		native    string
		secret    string
		machineID string
		target    string
	}{
		{"A codex -> A codex", "codex", aCodex1N, "s-ac1", "machine-a", "@a-codex-2"},
		{"B claude -> B claude", "claude", bClaude1N, "s-bcl1", "machine-b", "@b-claude-2"},
		{"local codex -> local codex", "codex", localCodex1N, "s-l1", "", "@local-c2"},
	}
	for i, tc := range blockedCases {
		if _, err := s.Do(Request{
			Op: "resolve", Project: pid, Platform: tc.platform, Native: tc.native,
			Secret: tc.secret, MachineID: tc.machineID, Target: tc.target,
		}); err == nil || !strings.Contains(err.Error(), "same-machine same-agent") {
			t.Fatalf("%s resolve should return samePlatformNativeError, got: %v", tc.name, err)
		}
		if _, err := s.Do(Request{
			Op: "send", Project: pid, Platform: tc.platform, Native: tc.native,
			Secret: tc.secret, MachineID: tc.machineID,
			ID: fmt.Sprintf("%d-block-%d", now, i), Target: tc.target, Route: "center",
			MsgType: "task", Text: "must fail",
		}); err == nil || !strings.Contains(err.Error(), "same-machine same-agent") {
			t.Fatalf("%s send should return samePlatformNativeError, got: %v", tc.name, err)
		}
	}

	// ListPendingDispatchesForMachine excludes projects without LAN sharing enabled.
	if pre, err := s.ListPendingDispatchesForMachine(pid, "MACHINE-B", 10); err != nil || len(pre) != 0 {
		t.Fatalf("expected 0 dispatches before EnableLanSharing, got %d: %+v err=%v", len(pre), pre, err)
	}
	if _, err := s.EnableLanSharing(pid, "loc-cross", lanHashToken("tok-cross")); err != nil {
		t.Fatalf("EnableLanSharing: %v", err)
	}
	// ListPendingDispatchesForMachine returns both center and agy_sidecar pointers with NO body leakage.
	dispatches, err := s.ListPendingDispatchesForMachine(pid, "MACHINE-B", 10)
	if err != nil {
		t.Fatalf("ListPendingDispatchesForMachine: %v", err)
	}
	if len(dispatches) != 5 {
		t.Fatalf("expected 5 queued dispatches for machine-b, got %d: %+v", len(dispatches), dispatches)
	}
	raw, _ := json.Marshal(dispatches)
	if strings.Contains(string(raw), "secret body") {
		t.Fatalf("ListPendingDispatchesForMachine leaked message body: %s", string(raw))
	}
	for _, d := range dispatches {
		if d.MachineID != "machine-b" || (d.Route != "center" && d.Route != "agy_sidecar") {
			t.Fatalf("unexpected dispatch entry: %+v", d)
		}
	}
}

func TestLanMachineOwnershipAntiSpoofing(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lan-auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	localN, remoteN := uid(), uid()
	pid, _ := lanCreateAndVerify(t, s, "AuthProj", "codex", localN, "s-local", "local", "", "")
	lanJoinAndVerify(t, s, pid, "codex", remoteN, "s-remote", "remote", "Machine-A", "Box A")

	// Remote member authenticated with matching MachineID (case-insensitive) succeeds.
	res, err := s.Do(Request{Op: "whoami", Project: pid, Platform: "codex", Native: remoteN, Secret: "s-remote", MachineID: "machine-a"})
	if err != nil || res.Self.MachineID != "machine-a" || res.Self.MachineName != "Box A" {
		t.Fatalf("matching machine whoami = %+v, err=%v", res, err)
	}
	// Wrong MachineID rejected.
	if _, err := s.Do(Request{Op: "whoami", Project: pid, Platform: "codex", Native: remoteN, Secret: "s-remote", MachineID: "machine-b"}); err == nil {
		t.Fatal("expected wrong machine_id to be rejected")
	}
	// Remote RPC impersonating local-only member rejected.
	if _, err := s.Do(Request{Op: "whoami", Project: pid, Platform: "codex", Native: localN, Secret: "s-local", MachineID: "machine-b"}); err == nil {
		t.Fatal("expected remote RPC against local member to be rejected")
	}
	// Local CLI call (empty MachineID) still works for local member.
	if _, err := s.Do(Request{Op: "whoami", Project: pid, Platform: "codex", Native: localN, Secret: "s-local"}); err != nil {
		t.Fatalf("local whoami failed: %v", err)
	}
	// Reconnecting join with wrong machine_id rejected.
	if _, err := s.Do(Request{Op: "join", Project: pid, Platform: "codex", Native: remoteN, Secret: "s-remote", MachineID: "machine-b"}); err == nil {
		t.Fatal("expected join reconnect with wrong machine_id to be rejected")
	}
}

func TestLanPeerLifecycleAndTokenRotation(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lan-peers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	pid, _ := lanCreateAndVerify(t, s, "PeerProj", "codex", uid(), "s-1", "creator", "", "")
	hash1 := lanHashToken("tok-1")
	hash2 := lanHashToken("tok-2")

	// Disabled project rejects attach.
	if _, _, err := s.AttachLanPeer(pid, "MACHINE-1", "DevBox", []byte{1, 2, 3}, hash1); err == nil {
		t.Fatal("expected AttachLanPeer to fail when LAN sharing is disabled")
	}
	if _, err := s.EnableLanSharing(pid, "loc-1", hash1); err != nil {
		t.Fatal(err)
	}
	// Wrong token rejected.
	if _, _, err := s.AttachLanPeer(pid, "MACHINE-1", "DevBox", []byte{1, 2, 3}, hash2); err == nil {
		t.Fatal("expected AttachLanPeer to reject wrong token hash")
	}
	peer, cfg, err := s.AttachLanPeer(pid, "MACHINE-1", "DevBox", []byte{1, 2, 3}, hash1)
	if err != nil {
		t.Fatalf("AttachLanPeer: %v", err)
	}
	if peer.MachineID != "machine-1" || peer.State != "ACTIVE" || cfg.Project != pid {
		t.Fatalf("unexpected attach result: peer=%+v cfg=%+v", peer, cfg)
	}

	verified, err := s.VerifyLanPeer(pid, "machine-1")
	if err != nil || verified.State != "ACTIVE" {
		t.Fatalf("VerifyLanPeer = %+v, err=%v", verified, err)
	}
	// Token rotation invalidates old hash and enables new hash.
	rot, err := s.RotateLanToken(pid, hash2)
	if err != nil || rot.TokenVersion != 2 {
		t.Fatalf("RotateLanToken = %+v, err=%v", rot, err)
	}
	if _, _, err := s.AttachLanPeer(pid, "machine-2", "DevBox2", []byte{4, 5}, hash1); err == nil {
		t.Fatal("expected old token hash to be rejected after rotation")
	}
	if _, _, err := s.AttachLanPeer(pid, "machine-2", "DevBox2", []byte{4, 5}, hash2); err != nil {
		t.Fatalf("AttachLanPeer with rotated token: %v", err)
	}

	// Disable without force blocked by active peers.
	if err := s.DisableLanSharing(pid, false); err == nil {
		t.Fatal("expected DisableLanSharing(force=false) to fail with active peers")
	}
	if err := s.RevokeLanPeer(pid, "machine-1"); err != nil {
		t.Fatalf("RevokeLanPeer: %v", err)
	}
	if _, err := s.VerifyLanPeer(pid, "machine-1"); err == nil {
		t.Fatal("expected revoked peer VerifyLanPeer to fail")
	}
	peers, err := s.ListLanPeers(pid)
	if err != nil || len(peers) != 2 {
		t.Fatalf("ListLanPeers = %+v, err=%v", peers, err)
	}
	// Force disable succeeds even with active peer machine-2.
	if err := s.DisableLanSharing(pid, true); err != nil {
		t.Fatalf("DisableLanSharing(force=true): %v", err)
	}
}

func TestLanRemoteProjectsAndOutbox(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lan-remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	rp1 := RemoteProject{
		Project: "proj-1", Name: "Alpha", Locator: "loc-1", CenterPin: "pin-1",
		CenterAddrs: []string{"192.168.1.10:8443"}, DirectoryURL: "http://dir",
		LanEpoch: 2, JoinToken: "jt-1", State: "ATTACHED",
	}
	if err := s.SaveRemoteProject(rp1); err != nil {
		t.Fatalf("SaveRemoteProject: %v", err)
	}
	got, err := s.GetRemoteProject("proj-1")
	if err != nil || got.Name != "Alpha" || len(got.CenterAddrs) != 1 || got.LanEpoch != 2 {
		t.Fatalf("GetRemoteProject = %+v, err=%v", got, err)
	}
	found, err := s.FindRemoteProjectByNameOrID("alpha")
	if err != nil || found.Project != "proj-1" {
		t.Fatalf("FindRemoteProjectByNameOrID(name) = %+v, err=%v", found, err)
	}
	// Duplicate name causes ambiguity error.
	if err := s.SaveRemoteProject(RemoteProject{Project: "proj-2", Name: "ALPHA", CenterPin: "pin-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FindRemoteProjectByNameOrID("alpha"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguous error, got: %v", err)
	}
	if err := s.UpdateRemoteProjectStatus("proj-1", []string{"10.0.0.5:8443"}, 3, 12345, "temp"); err != nil {
		t.Fatalf("UpdateRemoteProjectStatus: %v", err)
	}
	got, _ = s.GetRemoteProject("proj-1")
	if got.LanEpoch != 3 || got.LastConnectedAt != 12345 || got.LastError != "temp" || got.CenterAddrs[0] != "10.0.0.5:8443" {
		t.Fatalf("unexpected updated remote project: %+v", got)
	}
	list, err := s.ListRemoteProjects()
	if err != nil || len(list) != 2 {
		t.Fatalf("ListRemoteProjects = %+v, err=%v", list, err)
	}
	if err := s.DeleteRemoteProject("proj-2"); err != nil {
		t.Fatalf("DeleteRemoteProject: %v", err)
	}

	item := OutboxItem{
		RequestID: "req-1", Project: "proj-1", SenderPlatform: "codex",
		SenderNative: uid(), SenderSecret: "sec", Target: "@bob", Text: "hello offline",
	}
	staged1, err := s.StageOutbox(item)
	if err != nil || staged1.State != "STAGED" || staged1.MsgType != "task" {
		t.Fatalf("StageOutbox: %+v, err=%v", staged1, err)
	}
	// Idempotent replay.
	staged2, err := s.StageOutbox(item)
	if err != nil || staged2.RequestID != staged1.RequestID {
		t.Fatalf("StageOutbox idempotent replay: %+v, err=%v", staged2, err)
	}
	// Conflicting content rejected.
	bad := item
	bad.Text = "different"
	if _, err := s.StageOutbox(bad); err == nil {
		t.Fatal("expected conflicting StageOutbox request_id to fail")
	}
	stagedList, err := s.ListStagedOutbox("proj-1")
	if err != nil || len(stagedList) != 1 {
		t.Fatalf("ListStagedOutbox = %+v, err=%v", stagedList, err)
	}
	if err := s.MarkOutboxSubmitted("req-1", "msg-99"); err != nil {
		t.Fatalf("MarkOutboxSubmitted: %v", err)
	}
	if rem, err := s.ListStagedOutbox(""); err != nil || len(rem) != 0 {
		t.Fatalf("expected 0 staged items after submit, got %+v err=%v", rem, err)
	}
	item2 := item
	item2.RequestID = "req-2"
	if _, err := s.StageOutbox(item2); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkOutboxFailed("req-2", "network unreachable"); err != nil {
		t.Fatalf("MarkOutboxFailed: %v", err)
	}
}

func TestLanProjectSnapshotExportImportAndRetirement(t *testing.T) {
	src, err := Open(filepath.Join(t.TempDir(), "src.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	// Project 1 (target for migration) + Project 2 (must be excluded).
	c1N, w1N := uid(), uid()
	p1, c1 := lanCreateAndVerify(t, src, "MigrateMe", "codex", c1N, "s-c1", "creator", "", "")
	w1 := lanJoinAndVerify(t, src, p1, "claude", w1N, "s-w1", "worker", "machine-b", "Host B")
	if _, err := src.EnableLanSharing(p1, "loc-p1", lanHashToken("tok-p1")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := src.AttachLanPeer(p1, "machine-b", "Host B", []byte{9, 8, 7}, lanHashToken("tok-p1")); err != nil {
		t.Fatal(err)
	}

	p2, _ := lanCreateAndVerify(t, src, "StayHere", "codex", uid(), "s-c2", "other", "", "")
	if _, err := src.EnableLanSharing(p2, "loc-p2", lanHashToken("tok-p2")); err != nil {
		t.Fatal(err)
	}

	// Create task + message + lifecycle rows across all 15 tables for P1.
	tRes, err := src.Do(Request{
		Op: "task-create", Project: p1, Platform: "codex", Native: c1N, Secret: "s-c1",
		Task: &TaskRequest{Title: "Migration Task"},
	})
	if err != nil {
		t.Fatalf("task-create: %v", err)
	}
	msgID := ""
	now := time.Now().Unix()
	sRes, err := src.Do(Request{
		Op: "send", Project: p1, Platform: "codex", Native: c1N, Secret: "s-c1",
		ID: fmt.Sprintf("%d-mig-1", now), Target: "@" + w1.Alias, Route: "center",
		MsgType: "task", Text: "migrate payload", TaskID: tRes.Task.TaskID,
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	msgID = sRes.ID

	// Seed remaining tables for P1 to verify all 15 tables export & import.
	for _, stmt := range []string{
		fmt.Sprintf(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at,exit_kind,actor_id,version) VALUES('%s','%s','HANDOFF',100,0,'transfer','%s',2)`, "fake-exit-1", p1, c1.ID),
		fmt.Sprintf(`INSERT INTO mail_late_acks(message_id,project,receiver_id,acked_at) VALUES('%s','%s','%s',200)`, msgID, p1, w1.ID),
		fmt.Sprintf(`INSERT INTO mail_work_state(message_id,project,task_id,owner_member_id,owner_alias,owner_platform,owner_native,owner_epoch,work_stage,updated_at) VALUES('%s','%s','%s','%s','%s','claude','%s',1,'IN_PROGRESS',300)`, msgID, p1, tRes.Task.TaskID, w1.ID, w1.Alias, w1N),
		fmt.Sprintf(`INSERT INTO mail_ownership_history(message_id,project,from_member_id,from_alias,from_platform,to_member_id,to_alias,to_platform,owner_epoch,authorized_by,reason,created_at) VALUES('%s','%s','%s','%s','codex','%s','%s','claude',1,'admin','test',400)`, msgID, p1, c1.ID, c1.Alias, w1.ID, w1.Alias),
		fmt.Sprintf(`INSERT INTO session_takeover_grants(project,from_member_id,to_member_id,authorized_by,authorized_until,reason,created_at) VALUES('%s','%s','%s','admin',9999999,'test',500)`, p1, c1.ID, w1.ID),
	} {
		if _, err := src.db.Exec(stmt); err != nil {
			t.Fatalf("seed stmt failed (%s): %v", stmt, err)
		}
	}

	// Claim the message -> retire=true must refuse.
	if _, err := src.Do(Request{Op: "next", Project: p1, Platform: "claude", Native: w1N, Secret: "s-w1", MachineID: "machine-b"}); err != nil {
		t.Fatalf("next: %v", err)
	}
	if _, err := src.ExportProjectSnapshot(p1, true); err == nil || !strings.Contains(err.Error(), "CLAIMED") {
		t.Fatalf("expected retire=true to fail on CLAIMED message, got: %v", err)
	}
	// Reset message to ACKED so retire can proceed cleanly.
	if _, err := src.Do(Request{Op: "ack", Project: p1, Platform: "claude", Native: w1N, Secret: "s-w1", MachineID: "machine-b", ID: msgID}); err != nil {
		t.Fatalf("ack: %v", err)
	}

	snap, err := src.ExportProjectSnapshot(p1, true)
	if err != nil {
		t.Fatalf("ExportProjectSnapshot(retire=true): %v", err)
	}
	if !snap.Retired || snap.ProjectID != p1 || snap.Version != 1 || snap.LanEpoch != 1 {
		t.Fatalf("unexpected snapshot header: %+v", snap)
	}
	// Verify JSON round-trip.
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("json.Marshal snapshot: %v", err)
	}
	if strings.Contains(string(raw), p2) || strings.Contains(string(raw), "StayHere") {
		t.Fatal("snapshot leaked data from unrelated project P2")
	}
	var decoded ProjectSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal snapshot: %v", err)
	}

	// Verify writes on retired P1 are blocked, while read-only ops still work.
	if _, err := src.Do(Request{Op: "profile", Project: p1, Platform: "codex", Native: c1N, Secret: "s-c1", Role: "new role"}); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("expected profile write blocked on retired project, got: %v", err)
	}
	if _, err := src.Do(Request{Op: "task-create", Project: p1, Platform: "codex", Native: c1N, Secret: "s-c1", Task: &TaskRequest{Title: "Nope"}}); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("expected task-create blocked on retired project, got: %v", err)
	}
	if _, err := src.Do(Request{Op: "join", Project: p1, Platform: "codex", Native: uid(), Secret: "s-new"}); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("expected join blocked on retired project, got: %v", err)
	}
	if _, err := src.SetMain(p1, "@"+w1.Alias, 999); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("expected SetMain blocked on retired project, got: %v", err)
	}
	// Read-only ops continue to work.
	for _, op := range []string{"whoami", "members", "find", "status", "status-unknown", "events", "recover"} {
		if _, err := src.Do(Request{Op: op, Project: p1, Platform: "codex", Native: c1N, Secret: "s-c1"}); err != nil {
			t.Fatalf("read-only op %q failed on retired project: %v", op, err)
		}
	}
	if _, err := src.Do(Request{Op: "task-list", Project: p1, Platform: "codex", Native: c1N, Secret: "s-c1", Task: &TaskRequest{}}); err != nil {
		t.Fatalf("task-list failed on retired project: %v", err)
	}
	if _, err := src.Do(Request{Op: "status-id", Project: p1, Platform: "codex", Native: c1N, Secret: "s-c1", ID: msgID}); err != nil {
		t.Fatalf("status-id failed on retired project: %v", err)
	}
	if _, err := src.Do(Request{Op: "task-show", Project: p1, Platform: "codex", Native: c1N, Secret: "s-c1", Task: &TaskRequest{ID: tRes.Task.TaskID}}); err != nil {
		t.Fatalf("task-show failed on retired project: %v", err)
	}

	// Import into a fresh DB (pre-populated with another project to test multi-project safety).
	dst, err := Open(filepath.Join(t.TempDir(), "dst.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	_, _ = lanCreateAndVerify(t, dst, "ExistingDstProj", "codex", uid(), "s-dst", "dst-c", "", "")

	badSnap := decoded
	badSnap.Version = 99
	if err := dst.ImportProjectSnapshot(badSnap, true); err == nil {
		t.Fatal("expected unsupported version error")
	}
	if err := dst.ImportProjectSnapshot(decoded, true); err != nil {
		t.Fatalf("ImportProjectSnapshot: %v", err)
	}
	// Duplicate import rejected.
	if err := dst.ImportProjectSnapshot(decoded, true); err == nil {
		t.Fatal("expected duplicate project import to be rejected")
	}

	cfg, err := dst.GetLanProject(p1)
	if err != nil {
		t.Fatalf("dst GetLanProject: %v", err)
	}
	if !cfg.Enabled || cfg.Retired || cfg.Epoch != 2 {
		t.Fatalf("expected enabled=true retired=false epoch=2, got %+v", cfg)
	}

	// Verify all 15 tables restored cleanly for p1.
	checks := map[string]int{
		"projects":                1,
		"members":                 len(decoded.Members),
		"member_exits":            len(decoded.MemberExits),
		"member_events":           len(decoded.MemberEvents),
		"mail_messages":           len(decoded.MailMessages),
		"mail_events":             len(decoded.MailEvents),
		"mail_stats":              1,
		"member_mail_stats":       len(decoded.MemberMailStats),
		"mail_late_acks":          len(decoded.MailLateAcks),
		"mail_work_state":         len(decoded.MailWorkState),
		"mail_ownership_history":  len(decoded.MailOwnershipHistory),
		"session_takeover_grants": len(decoded.SessionTakeoverGrants),
		"tasks":                   len(decoded.Tasks),
		"task_events":             len(decoded.TaskEvents),
		"lan_peers":               len(decoded.LanPeers),
	}
	for table, want := range checks {
		var got int
		col := "project"
		if table == "projects" {
			col = "id"
		}
		if err := dst.db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s=?`, table, col), p1).Scan(&got); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if got != want || got == 0 {
			t.Fatalf("table %s count = %d, want %d (>0)", table, got, want)
		}
	}
}

func TestLanDashboardCompatibility(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "dash-lan.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	pLocal, _ := lanCreateAndVerify(t, s, "LocalOnly", "codex", uid(), "s-1", "loc-c", "", "")
	pCenter, _ := lanCreateAndVerify(t, s, "SharedCenter", "codex", uid(), "s-2", "cen-c", "", "")
	lanJoinAndVerify(t, s, pCenter, "claude", uid(), "s-3", "rem-w", "machine-x", "Laptop X")
	if _, err := s.EnableLanSharing(pCenter, "loc-c", lanHashToken("tok-c")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AttachLanPeer(pCenter, "machine-x", "Laptop X", []byte{1}, lanHashToken("tok-c")); err != nil {
		t.Fatal(err)
	}

	projects, err := ReadDashboard(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("ReadDashboard: %v", err)
	}
	byID := make(map[string]DashboardProject)
	for _, p := range projects {
		byID[p.Project] = p
	}
	if byID[pLocal].LanRole != "local" || byID[pLocal].LanEnabled || byID[pLocal].LanPeerCount != 0 {
		t.Fatalf("unexpected local dashboard project: %+v", byID[pLocal])
	}
	c := byID[pCenter]
	if c.LanRole != "center" || !c.LanEnabled || c.LanRetired || c.LanEpoch != 1 || c.LanPeerCount != 1 {
		t.Fatalf("unexpected center dashboard project: %+v", c)
	}
	var foundRemote bool
	for _, m := range c.Members {
		if m.Alias == "rem-w" {
			foundRemote = true
			if m.MachineID != "machine-x" || m.MachineName != "Laptop X" {
				t.Fatalf("unexpected remote member metadata: %+v", m)
			}
		}
	}
	if !foundRemote {
		t.Fatal("remote member rem-w not found in dashboard")
	}

	// Legacy DB without lan_* columns, machine_id/machine_name, or lan_peers table must still load.
	for _, stmt := range []string{
		`DROP TABLE lan_peers`,
		`ALTER TABLE projects DROP COLUMN lan_enabled`,
		`ALTER TABLE projects DROP COLUMN lan_epoch`,
		`ALTER TABLE projects DROP COLUMN lan_retired`,
		`ALTER TABLE members DROP COLUMN machine_id`,
		`ALTER TABLE members DROP COLUMN machine_name`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("legacy schema drop (%s): %v", stmt, err)
		}
	}
	legacy, err := ReadDashboard(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("legacy ReadDashboard failed: %v", err)
	}
	for _, p := range legacy {
		if p.LanRole != "local" || p.LanEnabled || p.LanRetired || p.LanPeerCount != 0 {
			t.Fatalf("unexpected legacy dashboard LAN state: %+v", p)
		}
	}
}

func TestLanTeamConfigLifecycle(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lan-team-cfg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Empty initially.
	if _, ok, err := s.GetLanTeamConfig(); err != nil || ok {
		t.Fatalf("expected empty team config, ok=%v err=%v", ok, err)
	}
	if err := s.UpdateLanTeamRegistration("192.168.1.10", 100); err == nil {
		t.Fatal("expected UpdateLanTeamRegistration to fail when config does not exist")
	}
	// Validation: team_key and team_secret required.
	if err := s.SaveLanTeamConfig(LanTeamConfig{TeamName: "Bad", TeamKey: "", TeamSecret: "sec"}); err == nil {
		t.Fatal("expected error for empty team_key")
	}
	if err := s.SaveLanTeamConfig(LanTeamConfig{TeamName: "Bad", TeamKey: "tk", TeamSecret: ""}); err == nil {
		t.Fatal("expected error for empty team_secret")
	}

	// Default port when <= 0.
	if err := s.SaveLanTeamConfig(LanTeamConfig{
		TeamName:     "Core Team",
		TeamKey:      "team-key-1",
		TeamSecret:   "team-secret-1",
		DirectoryURL: "http://192.168.1.2:46170",
		MachineName:  "Workstation A",
		LanPort:      0,
		RegisteredAt: 1000,
		LastIP:       "192.168.1.10",
	}); err != nil {
		t.Fatalf("SaveLanTeamConfig: %v", err)
	}
	got, ok, err := s.GetLanTeamConfig()
	if err != nil || !ok {
		t.Fatalf("GetLanTeamConfig: ok=%v err=%v", ok, err)
	}
	if got.TeamName != "Core Team" || got.TeamKey != "team-key-1" || got.TeamSecret != "team-secret-1" ||
		got.DirectoryURL != "http://192.168.1.2:46170" || got.MachineName != "Workstation A" ||
		got.LanPort != 46172 || got.RegisteredAt != 1000 || got.LastIP != "192.168.1.10" {
		t.Fatalf("unexpected LanTeamConfig: %+v", got)
	}

	// Update registration IP change.
	if err := s.UpdateLanTeamRegistration("192.168.1.42", 2000); err != nil {
		t.Fatalf("UpdateLanTeamRegistration: %v", err)
	}
	got, ok, err = s.GetLanTeamConfig()
	if err != nil || !ok || got.LastIP != "192.168.1.42" || got.RegisteredAt != 2000 || got.TeamKey != "team-key-1" {
		t.Fatalf("after IP update: got=%+v ok=%v err=%v", got, ok, err)
	}

	// Clear config.
	if err := s.ClearLanTeamConfig(); err != nil {
		t.Fatalf("ClearLanTeamConfig: %v", err)
	}
	if _, ok, err := s.GetLanTeamConfig(); err != nil || ok {
		t.Fatalf("expected cleared team config, ok=%v err=%v", ok, err)
	}
	// Idempotent second clear.
	if err := s.ClearLanTeamConfig(); err != nil {
		t.Fatalf("idempotent ClearLanTeamConfig: %v", err)
	}
}

func TestLanMachineRegistryAndRevocationPersistence(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lan-machines.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.UpsertLanMachine(LanMachine{}); err == nil {
		t.Fatal("expected error for empty machine_id")
	}

	if err := s.UpsertLanMachine(LanMachine{
		MachineID:   "MACHINE-B",
		MachineName: "Box B",
		PublicKey:   []byte{1, 2, 3},
		IP:          "192.168.1.20",
		Port:        46172,
		State:       "ACTIVE",
		LastSeenAt:  100,
		UpdatedAt:   100,
	}); err != nil {
		t.Fatalf("UpsertLanMachine B: %v", err)
	}
	if err := s.UpsertLanMachine(LanMachine{
		MachineID:   "machine-a",
		MachineName: "Box A",
		IP:          "192.168.1.10",
		Port:        46172,
		LastSeenAt:  150,
		UpdatedAt:   150,
	}); err != nil {
		t.Fatalf("UpsertLanMachine A: %v", err)
	}

	// Reboot IP change preserves machine_id and key.
	if err := s.UpsertLanMachine(LanMachine{
		MachineID:  "machine-b",
		IP:         "192.168.1.99",
		Port:       46175,
		State:      "ACTIVE",
		LastSeenAt: 200,
		UpdatedAt:  200,
	}); err != nil {
		t.Fatalf("reboot IP update B: %v", err)
	}
	b, err := s.GetLanMachine("MACHINE-B")
	if err != nil {
		t.Fatalf("GetLanMachine B: %v", err)
	}
	if b.MachineID != "machine-b" || b.MachineName != "Box B" || b.IP != "192.168.1.99" || b.Port != 46175 ||
		len(b.PublicKey) != 3 || b.State != "ACTIVE" || b.LastSeenAt != 200 || b.UpdatedAt != 200 {
		t.Fatalf("unexpected machine B after IP change: %+v", b)
	}

	// List ordered by machine_id.
	list, err := s.ListLanMachines()
	if err != nil || len(list) != 2 || list[0].MachineID != "machine-a" || list[1].MachineID != "machine-b" {
		t.Fatalf("ListLanMachines = %+v, err=%v", list, err)
	}

	// Revoke machine-b.
	if err := s.RevokeLanMachine("MACHINE-B"); err != nil {
		t.Fatalf("RevokeLanMachine: %v", err)
	}
	// Directory sync claiming ACTIVE must NOT un-revoke machine-b, while still updating IP/name/last_seen_at/updated_at.
	if err := s.UpsertLanMachine(LanMachine{
		MachineID:   "MACHINE-B",
		MachineName: "Box B Renamed",
		IP:          "192.168.1.123",
		Port:        46179,
		State:       "ACTIVE",
		LastSeenAt:  300,
		UpdatedAt:   300,
	}); err != nil {
		t.Fatalf("sync after revoke: %v", err)
	}
	b, err = s.GetLanMachine("machine-b")
	if err != nil {
		t.Fatalf("GetLanMachine B after sync: %v", err)
	}
	if b.State != "REVOKED" {
		t.Fatalf("expected REVOKED to be preserved on sync, got %q", b.State)
	}
	if b.MachineName != "Box B Renamed" || b.IP != "192.168.1.123" || b.Port != 46179 || b.LastSeenAt != 300 || b.UpdatedAt != 300 {
		t.Fatalf("expected metadata updates to apply on revoked machine, got %+v", b)
	}
	if err := s.RevokeLanMachine("no-such-machine"); err == nil {
		t.Fatal("expected error revoking unknown machine")
	}
}

func TestLanAllowlistAndAutoDiscoveryAccessControl(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "lan-discover.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Invite-only access control: lan_machines(ACTIVE) alone NEVER grants access;
	// ONLY lan_peers(ACTIVE) grants access, and REVOKED in either table blocks access.
	pLocal, _ := lanCreateAndVerify(t, s, "PureLocal", "codex", uid(), "s-1", "loc-c", "", "")
	pOpen, _ := lanCreateAndVerify(t, s, "TeamOpen", "codex", uid(), "s-2", "open-c", "", "")
	lanJoinAndVerify(t, s, pOpen, "claude", uid(), "s-2b", "open-w", "", "")
	pRetired, _ := lanCreateAndVerify(t, s, "OldCenter", "codex", uid(), "s-4", "ret-c", "", "")

	tok := lanHashToken("join-tok")
	for _, p := range []struct {
		id  string
		loc string
	}{
		{pOpen, "loc-open"},
		{pRetired, "loc-ret"},
	} {
		if _, err := s.EnableLanSharing(p.id, p.loc, tok); err != nil {
			t.Fatalf("EnableLanSharing %s: %v", p.id, err)
		}
	}
	if _, err := s.ExportProjectSnapshot(pRetired, true); err != nil {
		t.Fatalf("retire %s: %v", pRetired, err)
	}

	for _, m := range []LanMachine{
		{MachineID: "m-invited", MachineName: "Invited", State: "ACTIVE", IP: "10.0.0.1", Port: 46172},
		{MachineID: "m-uninvited", MachineName: "Uninvited", State: "ACTIVE", IP: "10.0.0.2", Port: 46172},
		{MachineID: "m-revoked-team", MachineName: "BadTeam", State: "ACTIVE", IP: "10.0.0.3", Port: 46172},
		{MachineID: "m-revoked-peer", MachineName: "BadPeer", State: "ACTIVE", IP: "10.0.0.4", Port: 46172},
	} {
		if err := s.UpsertLanMachine(m); err != nil {
			t.Fatalf("UpsertLanMachine %s: %v", m.MachineID, err)
		}
	}
	if _, _, err := s.AttachLanPeer(pOpen, "m-invited", "Invited", []byte{1}, tok); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AttachLanPeer(pOpen, "m-revoked-team", "BadTeam", []byte{1}, tok); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeLanMachine("m-revoked-team"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AttachLanPeer(pOpen, "m-revoked-peer", "BadPeer", []byte{2}, tok); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeLanPeer(pOpen, "m-revoked-peer"); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name      string
		project   string
		machineID string
		want      bool
	}{
		{"empty machineID", pOpen, "", false},
		{"unknown machine", pOpen, "m-unknown", false},
		{"pure local hidden", pLocal, "m-invited", false},
		{"retired blocked", pRetired, "m-invited", false},
		{"invited peer allowed", pOpen, "m-invited", true},
		{"invited peer case-insensitive", pOpen, "M-INVITED", true},
		{"uninvited active team machine blocked", pOpen, "m-uninvited", false},
		{"revoked team machine blocked even with active peer", pOpen, "m-revoked-team", false},
		{"revoked project peer blocked even if team active", pOpen, "m-revoked-peer", false},
	}
	for _, tc := range cases {
		got, err := s.CanMachineAccessProject(tc.project, tc.machineID)
		if err != nil {
			t.Fatalf("%s error: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}

	// ListDiscoverableLanProjects returns ONLY projects where machineID is an ACTIVE peer.
	sumInvited, err := s.ListDiscoverableLanProjects("M-INVITED")
	if err != nil || len(sumInvited) != 1 || sumInvited[0].Project != pOpen {
		t.Fatalf("expected only pOpen for m-invited, got %+v err=%v", sumInvited, err)
	}
	for _, blocked := range []string{"m-uninvited", "m-revoked-team", "m-revoked-peer", ""} {
		sums, err := s.ListDiscoverableLanProjects(blocked)
		if err != nil || len(sums) != 0 {
			t.Fatalf("expected 0 discoverable projects for %q, got %+v err=%v", blocked, sums, err)
		}
	}
}

func TestLanBackupStateAndSnapshotAllowlistRoundTrip(t *testing.T) {
	src, err := Open(filepath.Join(t.TempDir(), "backup-src.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	// Backup metadata lifecycle.
	if _, ok, err := src.GetBackupState("proj-a"); err != nil || ok {
		t.Fatalf("expected missing backup state, ok=%v err=%v", ok, err)
	}
	if err := src.SetBackupEnabled("proj-a", true); err != nil {
		t.Fatalf("SetBackupEnabled(true): %v", err)
	}
	if err := src.SetBackupEnabled("proj-b", false); err != nil {
		t.Fatalf("SetBackupEnabled(false): %v", err)
	}
	enabled, err := src.ListEnabledBackups()
	if err != nil || len(enabled) != 1 || enabled[0].Project != "proj-a" || !enabled[0].Enabled {
		t.Fatalf("ListEnabledBackups = %+v, err=%v", enabled, err)
	}
	if err := src.RecordBackupResult("proj-a", 7, 2, 123456, "/backups/proj-a.json", ""); err != nil {
		t.Fatalf("RecordBackupResult(ok): %v", err)
	}
	// Error recording preserves previous good snapshot metadata.
	if err := src.RecordBackupResult("proj-a", 0, 0, 0, "", "connection refused"); err != nil {
		t.Fatalf("RecordBackupResult(err): %v", err)
	}
	st, ok, err := src.GetBackupState("proj-a")
	if err != nil || !ok {
		t.Fatalf("GetBackupState: ok=%v err=%v", ok, err)
	}
	if !st.Enabled || st.LastVersion != 7 || st.LastLanEpoch != 2 || st.LastSnapshotAt != 123456 ||
		st.SnapshotPath != "/backups/proj-a.json" || st.LastError != "connection refused" {
		t.Fatalf("unexpected backup state: %+v", st)
	}
	if err := src.SetBackupEnabled("proj-a", false); err != nil {
		t.Fatalf("SetBackupEnabled(disable): %v", err)
	}
	if enabled, err := src.ListEnabledBackups(); err != nil || len(enabled) != 0 {
		t.Fatalf("expected 0 enabled backups, got %+v err=%v", enabled, err)
	}

	// Snapshot round-trip preserving allowlist.
	pid, _ := lanCreateAndVerify(t, src, "SnapAllow", "codex", uid(), "s-1", "creator", "", "")
	if _, err := src.EnableLanSharing(pid, "loc-snap", lanHashToken("tok-snap")); err != nil {
		t.Fatal(err)
	}
	if err := src.SetProjectAllowlist(pid, []string{"MACHINE-Z", "machine-a"}); err != nil {
		t.Fatal(err)
	}
	snap, err := src.ExportProjectSnapshot(pid, false)
	if err != nil {
		t.Fatalf("ExportProjectSnapshot: %v", err)
	}
	if len(snap.Allowlist) != 2 || snap.Allowlist[0] != "machine-a" || snap.Allowlist[1] != "machine-z" {
		t.Fatalf("unexpected exported allowlist: %+v", snap.Allowlist)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var decoded ProjectSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}

	dst, err := Open(filepath.Join(t.TempDir(), "backup-dst.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err := dst.ImportProjectSnapshot(decoded, true); err != nil {
		t.Fatalf("ImportProjectSnapshot: %v", err)
	}
	gotAL, err := dst.GetProjectAllowlist(pid)
	if err != nil || len(gotAL) != 2 || gotAL[0] != "machine-a" || gotAL[1] != "machine-z" {
		t.Fatalf("dst GetProjectAllowlist = %+v, err=%v", gotAL, err)
	}
}

func TestLanSecurityAndProtocolRegressions(t *testing.T) {
	// 1. OutboxItem JSON marshal omits sender_secret.
	t.Run("outbox_json_omits_sender_secret", func(t *testing.T) {
		raw, err := json.Marshal(OutboxItem{
			RequestID: "r1", Project: "p1", SenderPlatform: "codex",
			SenderNative: uid(), SenderSecret: "TOP-SECRET-VALUE", Target: "@bob", Text: "hi",
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "TOP-SECRET-VALUE") || strings.Contains(string(raw), "sender_secret") {
			t.Fatalf("OutboxItem JSON leaked sender_secret: %s", string(raw))
		}
	})

	// 2. AttachLanPeer refuses REVOKED peer, REVOKED team machine, non-allowlisted machine;
	//    CanMachineAccessProject enforces allowlist even with active lan_peers row.
	t.Run("attach_and_access_allowlist_and_revocation", func(t *testing.T) {
		s, err := Open(filepath.Join(t.TempDir(), "attach-sec.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		pid, _ := lanCreateAndVerify(t, s, "SecProj", "codex", uid(), "s-1", "creator", "", "")
		tok := lanHashToken("join-tok-sec")
		if _, err := s.EnableLanSharing(pid, "loc-sec", tok); err != nil {
			t.Fatal(err)
		}
		// Attach active peer via valid join token; invite-only ignores legacy allowlist.
		if _, _, err := s.AttachLanPeer(pid, "m-active-peer", "Peer1", []byte{1}, tok); err != nil {
			t.Fatal(err)
		}
		if ok, err := s.CanMachineAccessProject(pid, "m-active-peer"); err != nil || !ok {
			t.Fatalf("expected attached active peer allowed, got ok=%v err=%v", ok, err)
		}
		if _, _, err := s.AttachLanPeer(pid, "m-bad-tok", "BadTok", []byte{2}, lanHashToken("wrong")); err == nil {
			t.Fatal("expected wrong join token to be rejected on attach")
		}
		if _, _, err := s.AttachLanPeer(pid, "m-only-allowed", "Allowed", []byte{3}, tok); err != nil {
			t.Fatalf("valid-token machine attach failed: %v", err)
		}
		// Revoke peer and verify re-attach refused.
		if err := s.RevokeLanPeer(pid, "m-only-allowed"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AttachLanPeer(pid, "m-only-allowed", "Allowed", []byte{3}, tok); err == nil || !strings.Contains(err.Error(), "revoked") {
			t.Fatalf("expected revoked peer re-attach error, got: %v", err)
		}
		// Revoke team machine tombstone (agl1:-only machine never in lan_machines before).
		if err := s.RevokeLanMachineOrTombstone("M-AGL1-ONLY"); err != nil {
			t.Fatalf("RevokeLanMachineOrTombstone: %v", err)
		}
		gotTomb, err := s.GetLanMachine("m-agl1-only")
		if err != nil || gotTomb.State != "REVOKED" {
			t.Fatalf("expected REVOKED tombstone, got %+v err=%v", gotTomb, err)
		}
		revs, err := s.ListLanMachineRevocations()
		if err != nil || len(revs) != 1 || revs[0] != "m-agl1-only" {
			t.Fatalf("ListLanMachineRevocations = %+v err=%v", revs, err)
		}
		if _, _, err := s.AttachLanPeer(pid, "m-agl1-only", "Bad", []byte{4}, tok); err == nil || !strings.Contains(err.Error(), "revoked") {
			t.Fatalf("expected revoked team tombstone attach error, got: %v", err)
		}
		// RevokeLanPeerOrTombstone returns (true, nil) when found and (false, nil) when missing.
		found, err := s.RevokeLanPeerOrTombstone(pid, "m-active-peer")
		if err != nil || !found {
			t.Fatalf("RevokeLanPeerOrTombstone existing = (%v, %v), want (true, nil)", found, err)
		}
		found, err = s.RevokeLanPeerOrTombstone(pid, "m-never-attached")
		if err != nil || found {
			t.Fatalf("RevokeLanPeerOrTombstone missing = (%v, %v), want (false, nil)", found, err)
		}
	})

	// 3. UpsertLanMachine anti-replay (older IssuedMS rejected), stale port/ip clear, REVOKED preserved.
	t.Run("upsert_machine_issued_ms_and_clear", func(t *testing.T) {
		s, err := Open(filepath.Join(t.TempDir(), "machine-ms.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		if err := s.UpsertLanMachine(LanMachine{
			MachineID: "m1", MachineName: "Node1", PublicKey: []byte{1, 2},
			IP: "192.168.1.50", Port: 46172, State: "ACTIVE", IssuedMS: 2000, LastSeenAt: 20, UpdatedAt: 20,
		}); err != nil {
			t.Fatal(err)
		}
		// Strictly older IssuedMS must NOT overwrite ip/port/name/key.
		if err := s.UpsertLanMachine(LanMachine{
			MachineID: "m1", MachineName: "OldName", PublicKey: []byte{9},
			IP: "10.0.0.1", Port: 1234, State: "ACTIVE", IssuedMS: 1000, LastSeenAt: 10, UpdatedAt: 10,
		}); err != nil {
			t.Fatal(err)
		}
		m, err := s.GetLanMachine("m1")
		if err != nil {
			t.Fatal(err)
		}
		if m.IP != "192.168.1.50" || m.Port != 46172 || m.MachineName != "Node1" || len(m.PublicKey) != 2 || m.IssuedMS != 2000 {
			t.Fatalf("older IssuedMS overwrote newer machine state: %+v", m)
		}
		// Newer IssuedMS with empty IP and Port=0 clears stale endpoint.
		if err := s.UpsertLanMachine(LanMachine{
			MachineID: "m1", IP: "", Port: 0, State: "ACTIVE", IssuedMS: 3000, LastSeenAt: 30, UpdatedAt: 30,
		}); err != nil {
			t.Fatal(err)
		}
		m, err = s.GetLanMachine("m1")
		if err != nil {
			t.Fatal(err)
		}
		if m.IP != "" || m.Port != 0 || m.MachineName != "Node1" || m.IssuedMS != 3000 {
			t.Fatalf("newer IssuedMS failed to clear stale ip/port: %+v", m)
		}
		// Revoked state always preserved even on newer IssuedMS.
		if err := s.RevokeLanMachine("m1"); err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertLanMachine(LanMachine{
			MachineID: "m1", IP: "192.168.1.88", Port: 46172, State: "ACTIVE", IssuedMS: 4000, LastSeenAt: 40, UpdatedAt: 40,
		}); err != nil {
			t.Fatal(err)
		}
		m, err = s.GetLanMachine("m1")
		if err != nil {
			t.Fatal(err)
		}
		if m.State != "REVOKED" || m.IP != "192.168.1.88" || m.IssuedMS != 4000 {
			t.Fatalf("expected REVOKED preserved with updated metadata, got %+v", m)
		}
	})

	// 4. ProjectDataRevision changes on new mail message, new task, and new peer.
	t.Run("project_data_revision_tracks_changes", func(t *testing.T) {
		s, err := Open(filepath.Join(t.TempDir(), "rev.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		cN := uid()
		pid, _ := lanCreateAndVerify(t, s, "RevProj", "codex", cN, "s-c", "creator", "", "")
		w := lanJoinAndVerify(t, s, pid, "claude", uid(), "s-w", "worker", "m-w", "WorkerBox")
		tok := lanHashToken("tok-rev")
		if _, err := s.EnableLanSharing(pid, "loc-rev", tok); err != nil {
			t.Fatal(err)
		}

		r0, err := s.ProjectDataRevision(pid)
		if err != nil || r0 == "" {
			t.Fatalf("ProjectDataRevision r0 = %q, err=%v", r0, err)
		}
		r0b, err := s.ProjectDataRevision(pid)
		if err != nil || r0b != r0 {
			t.Fatalf("ProjectDataRevision not deterministic: %q vs %q", r0, r0b)
		}

		// New mail message changes revision.
		if _, err := s.Do(Request{
			Op: "send", Project: pid, Platform: "codex", Native: cN, Secret: "s-c",
			ID: fmt.Sprintf("%d-rev-1", time.Now().Unix()), Target: "@" + w.Alias, Route: "center",
			MsgType: "task", Text: "ping",
		}); err != nil {
			t.Fatal(err)
		}
		r1, err := s.ProjectDataRevision(pid)
		if err != nil || r1 == r0 {
			t.Fatalf("revision did not change on new message: r0=%q r1=%q err=%v", r0, r1, err)
		}

		// New task changes revision.
		if _, err := s.Do(Request{
			Op: "task-create", Project: pid, Platform: "codex", Native: cN, Secret: "s-c",
			Task: &TaskRequest{Title: "Rev Task"},
		}); err != nil {
			t.Fatal(err)
		}
		r2, err := s.ProjectDataRevision(pid)
		if err != nil || r2 == r1 {
			t.Fatalf("revision did not change on new task: r1=%q r2=%q err=%v", r1, r2, err)
		}

		// New peer changes revision.
		if _, _, err := s.AttachLanPeer(pid, "m-peer-1", "Peer1", []byte{1}, tok); err != nil {
			t.Fatal(err)
		}
		r3, err := s.ProjectDataRevision(pid)
		if err != nil || r3 == r2 {
			t.Fatalf("revision did not change on new peer: r2=%q r3=%q err=%v", r2, r3, err)
		}

		// Allowlist change changes revision.
		if err := s.SetProjectAllowlist(pid, []string{"m-peer-1"}); err != nil {
			t.Fatal(err)
		}
		r4, err := s.ProjectDataRevision(pid)
		if err != nil || r4 == r3 {
			t.Fatalf("revision did not change on allowlist update: r3=%q r4=%q err=%v", r3, r4, err)
		}
	})

	// 5. ExportProjectSnapshotForMachine backfills empty machine_id/machine_name only on exported snapshot.
	//    ImportProjectSnapshot checks activateCenter requirements and member collision errors.
	t.Run("export_backfill_and_import_checks", func(t *testing.T) {
		src, err := Open(filepath.Join(t.TempDir(), "bf-src.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()

		cN := uid()
		pid, _ := lanCreateAndVerify(t, src, "BFProj", "codex", cN, "s-c", "creator", "", "")
		lanJoinAndVerify(t, src, pid, "claude", uid(), "s-w", "worker", "m-remote", "RemoteBox")
		if _, err := src.EnableLanSharing(pid, "loc-bf", lanHashToken("tok-bf")); err != nil {
			t.Fatal(err)
		}

		snap, err := src.ExportProjectSnapshotForMachine(pid, false, "M-CENTER", "CenterHost")
		if err != nil {
			t.Fatalf("ExportProjectSnapshotForMachine: %v", err)
		}
		for _, m := range snap.Members {
			if m.Alias == "creator" && (m.MachineID != "m-center" || m.MachineName != "CenterHost") {
				t.Fatalf("expected creator backfilled to m-center/CenterHost, got %+v", m)
			}
			if m.Alias == "worker" && (m.MachineID != "m-remote" || m.MachineName != "RemoteBox") {
				t.Fatalf("expected worker machine preserved, got %+v", m)
			}
		}
		// Source DB row remains empty.
		var dbMID string
		if err := src.db.QueryRow(`SELECT machine_id FROM members WHERE project=? AND alias='creator'`, pid).Scan(&dbMID); err != nil || dbMID != "" {
			t.Fatalf("source DB machine_id mutated: %q err=%v", dbMID, err)
		}

		// activateCenter=true rejects empty locator/token_hash.
		dst, err := Open(filepath.Join(t.TempDir(), "bf-dst.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer dst.Close()
		missingLoc := snap
		missingLoc.Project.LanLocator = ""
		if err := dst.ImportProjectSnapshot(missingLoc, true); err == nil {
			t.Fatal("expected error when activateCenter=true with empty lan_locator")
		}
		missingHash := snap
		missingHash.Project.LanTokenHash = ""
		if err := dst.ImportProjectSnapshot(missingHash, true); err == nil {
			t.Fatal("expected error when activateCenter=true with empty lan_token_hash")
		}
		// Cross-project (platform, native) collision returns clear human-readable error.
		_, _ = lanCreateAndVerify(t, dst, "OtherProj", "codex", cN, "s-other", "other-creator", "", "")
		if err := dst.ImportProjectSnapshot(snap, true); err == nil || !strings.Contains(err.Error(), "same platform and native session") {
			t.Fatalf("expected clear collision error, got: %v", err)
		}
	})

	// 6. Retired project blocks PullAGY, ClaimAGY, FinishAGY, AdminRemove, AdminSessionTakeoverAuthorize, SetProjectAllowlist.
	t.Run("retired_project_blocks_all_writes", func(t *testing.T) {
		s, err := Open(filepath.Join(t.TempDir(), "ret-guards.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		cN, agyN := uid(), uid()
		pid, _ := lanCreateAndVerify(t, s, "RetGuard", "codex", cN, "s-c", "creator", "", "")
		agy := lanJoinAndVerify(t, s, pid, "antigravity", agyN, "s-agy", "agy-w", "", "")
		if _, err := s.EnableLanSharing(pid, "loc-rg", lanHashToken("tok-rg")); err != nil {
			t.Fatal(err)
		}
		// Queue a message for AGY before retiring.
		sendRes, err := s.Do(Request{
			Op: "send", Project: pid, Platform: "codex", Native: cN, Secret: "s-c",
			ID: fmt.Sprintf("%d-rg-1", time.Now().Unix()), Target: "@" + agy.Alias, Route: "agy_sidecar",
			MsgType: "task", Text: "before retire",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ExportProjectSnapshot(pid, true); err != nil {
			t.Fatalf("retire: %v", err)
		}

		if _, err := s.PullAGY(Request{Op: "pull", Project: pid, Platform: "antigravity", Native: agyN, Secret: "s-agy"}); err == nil || !strings.Contains(err.Error(), "retired") {
			t.Fatalf("PullAGY should be blocked on retired project, got: %v", err)
		}
		if _, err := s.ClaimAGY(agy.ID, "att-1"); err == nil || !strings.Contains(err.Error(), "retired") {
			t.Fatalf("ClaimAGY should be blocked on retired project, got: %v", err)
		}
		if err := s.FinishAGY(agy.ID, sendRes.ID, "att-1", "ATTEMPTED", 10); err == nil || !strings.Contains(err.Error(), "retired") {
			t.Fatalf("FinishAGY should be blocked on retired project, got: %v", err)
		}
		if _, err := s.AdminRemove(pid, agy.ID, 0, true); err == nil || !strings.Contains(err.Error(), "retired") {
			t.Fatalf("AdminRemove should be blocked on retired project, got: %v", err)
		}
		if _, err := s.AdminSessionTakeoverAuthorize(pid, "@"+agy.Alias, "test"); err == nil || !strings.Contains(err.Error(), "retired") {
			t.Fatalf("AdminSessionTakeoverAuthorize should be blocked on retired project, got: %v", err)
		}
		if err := s.SetProjectAllowlist(pid, []string{"m-1"}); err == nil || !strings.Contains(err.Error(), "retired") {
			t.Fatalf("SetProjectAllowlist should be blocked on retired project, got: %v", err)
		}
	})

	// 7. StageOutbox rejects mismatched TargetID/SenderSecret on duplicate request_id.
	// 8. SaveRemoteProject does not persist plaintext JoinToken.
	// 9. ListAllBackups returns both enabled and disabled rows.
	t.Run("outbox_secret_target_and_remote_token_and_all_backups", func(t *testing.T) {
		s, err := Open(filepath.Join(t.TempDir(), "misc-sec.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		item := OutboxItem{
			RequestID: "dup-1", Project: "p-1", SenderPlatform: "codex",
			SenderNative: uid(), SenderSecret: "sec-correct", Target: "@bob", TargetID: "tid-1", Text: "hello",
		}
		if _, err := s.StageOutbox(item); err != nil {
			t.Fatal(err)
		}
		badSecret := item
		badSecret.SenderSecret = "sec-wrong"
		if _, err := s.StageOutbox(badSecret); err == nil {
			t.Fatal("expected StageOutbox to reject mismatched SenderSecret")
		}
		badTargetID := item
		badTargetID.TargetID = "tid-2"
		if _, err := s.StageOutbox(badTargetID); err == nil {
			t.Fatal("expected StageOutbox to reject mismatched TargetID")
		}

		// SaveRemoteProject never persists JoinToken.
		if err := s.SaveRemoteProject(RemoteProject{
			Project: "rp-sec", Name: "SecretFree", CenterPin: "pin-x", JoinToken: "PLAINTEXT-TOKEN",
		}); err != nil {
			t.Fatal(err)
		}
		gotRP, err := s.GetRemoteProject("rp-sec")
		if err != nil {
			t.Fatal(err)
		}
		if gotRP.JoinToken != "" {
			t.Fatalf("expected empty JoinToken stored, got %q", gotRP.JoinToken)
		}

		// ListAllBackups returns both enabled and disabled rows.
		if err := s.SetBackupEnabled("bk-on", true); err != nil {
			t.Fatal(err)
		}
		if err := s.SetBackupEnabled("bk-off", false); err != nil {
			t.Fatal(err)
		}
		all, err := s.ListAllBackups()
		if err != nil || len(all) != 2 {
			t.Fatalf("ListAllBackups = %+v, err=%v", all, err)
		}

		// ListPendingDispatchesForMachine returns empty when project is disabled or retired.
		wN := uid()
		pid, _ := lanCreateAndVerify(t, s, "DispProj", "codex", uid(), "s-1", "creator", "", "")
		w := lanJoinAndVerify(t, s, pid, "claude", wN, "s-2", "worker", "m-d", "BoxD")
		cN := lookupNative(t, s, func() string {
			var id string
			_ = s.db.QueryRow(`SELECT main_id FROM projects WHERE id=?`, pid).Scan(&id)
			return id
		}())
		if _, err := s.Do(Request{
			Op: "send", Project: pid, Platform: "codex", Native: cN, Secret: "s-1",
			ID: fmt.Sprintf("%d-disp-1", time.Now().Unix()), Target: "@" + w.Alias, Route: "center",
			MsgType: "task", Text: "queued",
		}); err != nil {
			t.Fatal(err)
		}
		// lan_enabled=0 -> excluded.
		disps, err := s.ListPendingDispatchesForMachine(pid, "m-d", 10)
		if err != nil || len(disps) != 0 {
			t.Fatalf("expected 0 dispatches when lan_enabled=0, got %+v err=%v", disps, err)
		}
		if _, err := s.EnableLanSharing(pid, "loc-d", lanHashToken("tok-d")); err != nil {
			t.Fatal(err)
		}
		disps, err = s.ListPendingDispatchesForMachine(pid, "m-d", 10)
		if err != nil || len(disps) != 1 {
			t.Fatalf("expected 1 dispatch when lan_enabled=1, got %+v err=%v", disps, err)
		}
		if _, err := s.ExportProjectSnapshot(pid, true); err != nil {
			t.Fatal(err)
		}
		disps, err = s.ListPendingDispatchesForMachine(pid, "m-d", 10)
		if err != nil || len(disps) != 0 {
			t.Fatalf("expected 0 dispatches when lan_retired=1, got %+v err=%v", disps, err)
		}
	})
}

func TestProjectSnapshotPreservesR68GroupsBriefsAndRotation(t *testing.T) {
	s1, err := Open(filepath.Join(t.TempDir(), "r68-snap-src.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()

	masterNative := uid()
	pid, master := lanCreateAndVerify(t, s1, "R68Snap", "codex", masterNative, "s-m", "master", "", "")
	leadNative := uid()
	lead := lanJoinAndVerify(t, s1, pid, "claude", leadNative, "s-l", "lead", "pc-b", "BoxB")
	workerNative := uid()
	worker := lanJoinAndVerify(t, s1, pid, "claude", workerNative, "s-w", "worker", "pc-b", "BoxB")

	if _, err := s1.AdminGroupCreate(Request{
		Project:       pid,
		GroupID:       "core",
		GroupName:     "核心组",
		GroupKind:     "dev",
		GroupScope:    "backend",
		Target:        "@" + lead.Alias,
		MemberAliases: lead.Alias + "," + worker.Alias,
	}); err != nil {
		t.Fatalf("AdminGroupCreate: %v", err)
	}
	if _, err := s1.AdminProjectTier(Request{
		Project:          pid,
		TierMode:         "two_tier",
		CrossGroupPolicy: "allow",
	}); err != nil {
		t.Fatalf("AdminProjectTier: %v", err)
	}
	if _, err := s1.Do(Request{
		Op: "task-create", Project: pid, Platform: "codex", Native: masterNative, Secret: "s-m",
		Task: &TaskRequest{ID: "T-680", Title: "Group Task", GroupID: "core", Owner: "@" + worker.Alias},
	}); err != nil {
		t.Fatalf("task-create: %v", err)
	}

	revBeforeBrief, err := s1.ProjectDataRevision(pid)
	if err != nil {
		t.Fatalf("ProjectDataRevision before brief: %v", err)
	}
	if _, err := s1.Do(Request{
		Op: "handoff-brief", Project: pid, Platform: "claude", Native: leadNative, Secret: "s-l",
		Goal: "keep going", Decisions: "locked", InFlight: "T-680", PendingHuman: "none", NextSteps: "ship",
	}); err != nil {
		t.Fatalf("handoff-brief: %v", err)
	}
	revAfterBrief, err := s1.ProjectDataRevision(pid)
	if err != nil {
		t.Fatalf("ProjectDataRevision after brief: %v", err)
	}
	if revAfterBrief == revBeforeBrief {
		t.Fatalf("expected ProjectDataRevision to change after handoff-brief write")
	}

	if _, err := s1.AdminGroupUpdate(Request{Project: pid, GroupID: "core", GroupName: "核心研发组"}); err != nil {
		t.Fatalf("AdminGroupUpdate: %v", err)
	}
	revAfterGroup, err := s1.ProjectDataRevision(pid)
	if err != nil {
		t.Fatalf("ProjectDataRevision after group update: %v", err)
	}
	if revAfterGroup == revAfterBrief {
		t.Fatalf("expected ProjectDataRevision to change after group update")
	}

	if _, err := s1.AdminSessionRotateAuthorize(pid, lead.Alias, "", "R68_ROTATE_TEST", false); err != nil {
		t.Fatalf("AdminSessionRotateAuthorize: %v", err)
	}
	if _, err := s1.db.Exec(`UPDATE members SET rotated_to_member_id=? WHERE id=?`, worker.ID, master.ID); err != nil {
		t.Fatalf("seed rotated_to_member_id: %v", err)
	}

	snap, err := s1.ExportProjectSnapshot(pid, false)
	if err != nil {
		t.Fatalf("ExportProjectSnapshot: %v", err)
	}
	if snap.Project.TierMode != "two_tier" || snap.Project.CrossGroupPolicy != "allow" {
		t.Fatalf("unexpected snapshot project tier fields: %+v", snap.Project)
	}
	if len(snap.Groups) != 1 || snap.Groups[0].Name != "核心研发组" {
		t.Fatalf("unexpected snapshot groups: %+v", snap.Groups)
	}
	if len(snap.SessionHandoffBriefs) != 1 || snap.SessionHandoffBriefs[0].Goal != "keep going" {
		t.Fatalf("unexpected snapshot briefs: %+v", snap.SessionHandoffBriefs)
	}

	s2, err := Open(filepath.Join(t.TempDir(), "r68-snap-dst.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s2.ImportProjectSnapshot(snap, false); err != nil {
		t.Fatalf("ImportProjectSnapshot: %v", err)
	}
	var tierMode, crossPolicy string
	if err := s2.db.QueryRow(`SELECT tier_mode,cross_group_policy FROM projects WHERE id=?`, pid).Scan(&tierMode, &crossPolicy); err != nil {
		t.Fatalf("query imported project: %v", err)
	}
	if tierMode != "two_tier" || crossPolicy != "allow" {
		t.Fatalf("imported tier fields mismatch: %q %q", tierMode, crossPolicy)
	}
	var gName, gLead string
	if err := s2.db.QueryRow(`SELECT name,lead_member_id FROM groups WHERE project=? AND group_id='core'`, pid).Scan(&gName, &gLead); err != nil {
		t.Fatalf("query imported group: %v", err)
	}
	if gName != "核心研发组" || gLead != lead.ID {
		t.Fatalf("imported group mismatch: name=%q lead=%q", gName, gLead)
	}
	var briefGoal string
	if err := s2.db.QueryRow(`SELECT goal FROM session_handoff_briefs WHERE project=? AND member_id=?`, pid, lead.ID).Scan(&briefGoal); err != nil {
		t.Fatalf("query imported brief: %v", err)
	}
	if briefGoal != "keep going" {
		t.Fatalf("imported brief goal mismatch: %q", briefGoal)
	}
	var taskGroup string
	if err := s2.db.QueryRow(`SELECT group_id FROM tasks WHERE project=? AND task_id='T-680'`, pid).Scan(&taskGroup); err != nil {
		t.Fatalf("query imported task: %v", err)
	}
	if taskGroup != "core" {
		t.Fatalf("imported task group mismatch: %q", taskGroup)
	}
	var grantMode string
	var expLeadEpoch int64
	if err := s2.db.QueryRow(`SELECT mode,expected_lead_epoch FROM session_takeover_grants WHERE project=? AND from_member_id=?`, pid, lead.ID).Scan(&grantMode, &expLeadEpoch); err != nil {
		t.Fatalf("query imported grant: %v", err)
	}
	if grantMode != "rotate" || expLeadEpoch != 1 {
		t.Fatalf("imported grant mismatch: mode=%q expLeadEpoch=%d", grantMode, expLeadEpoch)
	}
	var rotatedTo string
	if err := s2.db.QueryRow(`SELECT rotated_to_member_id FROM members WHERE project=? AND id=?`, pid, master.ID).Scan(&rotatedTo); err != nil {
		t.Fatalf("query rotated_to_member_id: %v", err)
	}
	if rotatedTo != worker.ID {
		t.Fatalf("imported rotated_to_member_id mismatch: %q", rotatedTo)
	}
}

func TestRetiredProjectBlocksR68Writes(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "r68-test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	masterNative := uid()
	pid, _ := lanCreateAndVerify(t, s, "RetiredR68", "codex", masterNative, "s-m", "master", "", "")
	workerNative := uid()
	worker := lanJoinAndVerify(t, s, pid, "claude", workerNative, "s-w", "worker", "", "")
	if _, err := s.AdminGroupCreate(Request{
		Project: pid, GroupID: "alpha", GroupName: "Alpha", Target: "@" + worker.Alias,
	}); err != nil {
		t.Fatalf("AdminGroupCreate: %v", err)
	}
	if _, err := s.ExportProjectSnapshot(pid, true); err != nil {
		t.Fatalf("retire project: %v", err)
	}

	checks := []struct {
		name string
		err  error
	}{
		{"AdminGroupCreate", func() error { _, e := s.AdminGroupCreate(Request{Project: pid, GroupID: "beta", GroupName: "Beta"}); return e }()},
		{"AdminGroupNotify", func() error { _, e := s.AdminGroupNotify(Request{Project: pid, MemberAliases: worker.Alias, Text: "hi"}); return e }()},
		{"AdminProjectTier", func() error { _, e := s.AdminProjectTier(Request{Project: pid, TierMode: "two_tier"}); return e }()},
		{"AdminSessionRotateAuthorize", func() error { _, e := s.AdminSessionRotateAuthorize(pid, worker.Alias, "", "test", false); return e }()},
		{"AdminSessionRotateRevoke", func() error { _, e := s.AdminSessionRotateRevoke(pid, worker.Alias); return e }()},
		{"AdminCloseHistoricalUnknown", func() error { _, e := s.AdminCloseHistoricalUnknown(pid, ""); return e }()},
		{"group-create", func() error {
			_, e := s.Do(Request{Op: "group-create", Project: pid, Platform: "codex", Native: masterNative, Secret: "s-m", GroupID: "gamma", GroupName: "Gamma"})
			return e
		}()},
		{"handoff-brief", func() error {
			_, e := s.Do(Request{Op: "handoff-brief", Project: pid, Platform: "claude", Native: workerNative, Secret: "s-w", Goal: "g"})
			return e
		}()},
		{"session-rotate", func() error {
			_, e := s.Do(Request{Op: "session-rotate", Project: pid, Platform: "claude", Native: workerNative, Secret: "s-w", Target: "@master"})
			return e
		}()},
		{"mail-ack-batch", func() error {
			_, e := s.Do(Request{Op: "mail-ack-batch", Project: pid, Platform: "claude", Native: workerNative, Secret: "s-w", BatchIDs: "00000000-0000-0000-0000-000000000001"})
			return e
		}()},
	}
	for _, tc := range checks {
		if !errors.Is(tc.err, errProjectRetired) {
			t.Errorf("%s: expected errProjectRetired, got %v", tc.name, tc.err)
		}
	}

	if _, err := s.Do(Request{Op: "group-list", Project: pid, Platform: "claude", Native: workerNative, Secret: "s-w"}); err != nil {
		t.Fatalf("expected read-only group-list on retired project, got %v", err)
	}
	if _, err := s.Do(Request{Op: "mail-inbox-batch", Project: pid, Platform: "claude", Native: workerNative, Secret: "s-w", BatchIDs: "00000000-0000-0000-0000-000000000001"}); err != nil {
		t.Fatalf("expected read-only mail-inbox-batch on retired project, got %v", err)
	}
}

func TestCrossMachineGroupLeadRouting(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "r68-test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	centerClaudeNative := uid()
	pid, _ := lanCreateAndVerify(t, s, "CrossGroup", "claude", centerClaudeNative, "s-cc", "center-claude", "", "")
	remoteLeadNative := uid()
	remoteLead := lanJoinAndVerify(t, s, pid, "claude", remoteLeadNative, "s-rl", "remote-lead", "pc-b", "BoxB")
	remoteMemberNative := uid()
	remoteMember := lanJoinAndVerify(t, s, pid, "claude", remoteMemberNative, "s-rm", "remote-member", "pc-b", "BoxB")

	if _, err := s.AdminGroupCreate(Request{
		Project:       pid,
		GroupID:       "edge",
		GroupName:     "边缘组",
		Target:        "@" + remoteLead.Alias,
		MemberAliases: remoteLead.Alias + "," + remoteMember.Alias,
	}); err != nil {
		t.Fatalf("AdminGroupCreate: %v", err)
	}
	if _, err := s.AdminProjectTier(Request{Project: pid, TierMode: "two_tier", CrossGroupPolicy: "via_lead"}); err != nil {
		t.Fatalf("AdminProjectTier: %v", err)
	}

	// Center Claude -> @group:edge (remote Claude on pc-b) MUST route via center, NOT same_platform_native!
	res, err := s.Do(Request{
		Op: "resolve", Project: pid, Platform: "claude", Native: centerClaudeNative, Secret: "s-cc",
		Target: "@group:edge",
	})
	if err != nil {
		t.Fatalf("resolve @group:edge failed: %v", err)
	}
	if res.Route != "center" || res.Target != remoteLead.ID {
		t.Fatalf("expected center route to remote lead %s, got %+v", remoteLead.ID, res)
	}

	// Remote ordinary member -> @master without --ref must be blocked by two_tier.
	_, err = s.Do(Request{
		Op: "resolve", Project: pid, Platform: "claude", Native: remoteMemberNative, Secret: "s-rm",
		Target: "@master",
	})
	var trErr *TierRouteBlockedError
	if !errors.As(err, &trErr) {
		t.Fatalf("expected TierRouteBlockedError for remote member -> @master, got %v", err)
	}

	// BypassTier allows direct resolution across machines.
	resBypass, err := s.Do(Request{
		Op: "resolve", Project: pid, Platform: "claude", Native: centerClaudeNative, Secret: "s-cc",
		Target: "@" + remoteMember.Alias, BypassTier: true,
	})
	if err != nil {
		t.Fatalf("resolve with BypassTier failed: %v", err)
	}
	if resBypass.Route != "center" || resBypass.Target != remoteMember.ID {
		t.Fatalf("expected center route with BypassTier, got %+v", resBypass)
	}
}

func TestLanLocalMachineNameDirectoryAndDashboardProjection(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "team.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Rename works before team registration (pure-local mode).
	saved, err := s.SaveLocalMachineName("  研发主机-A  ", "")
	if err != nil || saved != "研发主机-A" {
		t.Fatalf("SaveLocalMachineName pre-register = %q, err=%v", saved, err)
	}
	gotName, err := s.GetLocalMachineName()
	if err != nil || gotName != "研发主机-A" {
		t.Fatalf("GetLocalMachineName = %q, err=%v", gotName, err)
	}

	// Create local member and remote peer member.
	pid, _ := lanCreateAndVerify(t, s, "NameProj", "claude", uid(), "s-local", "creator", "", "")
	if _, err := s.EnableLanSharing(pid, "loc-name", lanHashToken("tok")); err != nil {
		t.Fatal(err)
	}
	const peerID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, _, err := s.AttachLanPeer(pid, peerID, "old-peer-name", []byte{1}, lanHashToken("tok")); err != nil {
		t.Fatal(err)
	}
	lanJoinAndVerify(t, s, pid, "claude", uid(), "s-remote", "peer-dev", peerID, "old-peer-name")

	// Register team config and update directory URL.
	if err := s.SaveLanTeamConfig(LanTeamConfig{
		TeamName:     "DevTeam",
		TeamKey:      strings.Repeat("a", 64),
		TeamSecret:   "sec-123",
		DirectoryURL: "http://127.0.0.1:18670",
		MachineName:  "研发主机-A",
		LanPort:      46172,
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := s.UpdateLanTeamDirectoryURL("http://192.168.10.20:18670")
	if err != nil || updated.DirectoryURL != "http://192.168.10.20:18670" {
		t.Fatalf("UpdateLanTeamDirectoryURL = %+v err=%v", updated, err)
	}
	invUpdated, err := s.UpdateLanTeamInvite("invite-token-value-1234567890123456", 2)
	if err != nil || invUpdated.InviteToken != "invite-token-value-1234567890123456" || invUpdated.InviteEpoch != 2 {
		t.Fatalf("UpdateLanTeamInvite = %+v err=%v", invUpdated, err)
	}
	// Rename again after registration -> updates local profile, team config, and local members.
	if _, err := s.SaveLocalMachineName("中心主控机", ""); err != nil {
		t.Fatal(err)
	}
	cfg, ok, err := s.GetLanTeamConfig()
	if err != nil || !ok || cfg.MachineName != "中心主控机" {
		t.Fatalf("expected updated team config machine name, got %+v ok=%v err=%v", cfg, ok, err)
	}

	// Peer rename propagates into lan_peers, lan_machines, and members.
	if err := s.UpsertLanMachine(LanMachine{MachineID: peerID, MachineName: "old-peer-name", State: "ACTIVE", IP: "10.0.0.2", Port: 46172}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateLanPeerMachineName(pid, peerID, "运维节点-B"); err != nil {
		t.Fatal(err)
	}

	projects, err := ReadDashboard(context.Background(), dbPath)
	if err != nil || len(projects) != 1 {
		t.Fatalf("ReadDashboard = %+v err=%v", projects, err)
	}
	dp := projects[0]
	if dp.CenterMachineName != "中心主控机" {
		t.Fatalf("CenterMachineName = %q, want 中心主控机", dp.CenterMachineName)
	}
	var sawLocal, sawRemote bool
	for _, m := range dp.Members {
		switch m.Alias {
		case "creator":
			sawLocal = true
			if m.MachineID != "" {
				t.Fatalf("local member MachineID must stay empty for host process probes, got %q", m.MachineID)
			}
			if m.MachineName != "中心主控机" {
				t.Fatalf("local member MachineName = %q, want 中心主控机", m.MachineName)
			}
		case "peer-dev":
			sawRemote = true
			if m.MachineName != "运维节点-B" {
				t.Fatalf("remote member MachineName = %q, want 运维节点-B", m.MachineName)
			}
		}
	}
	if !sawLocal || !sawRemote {
		t.Fatalf("missing expected members: sawLocal=%v sawRemote=%v members=%+v", sawLocal, sawRemote, dp.Members)
	}
}

func TestImportProjectSnapshotForMachineAndRetiredLookup(t *testing.T) {
	srcPath := filepath.Join(t.TempDir(), "src.db")
	dstPath := filepath.Join(t.TempDir(), "dst.db")
	src, err := Open(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := Open(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()

	const centerAID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const peerBID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	aNative := uid()
	pid, _ := lanCreateAndVerify(t, src, "MigProj", "claude", aNative, "s-a", "master", "", "")
	if _, err := src.EnableLanSharing(pid, "loc-mig", lanHashToken("tok")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := src.AttachLanPeer(pid, peerBID, "PC-B", []byte{2, 2}, lanHashToken("tok")); err != nil {
		t.Fatal(err)
	}
	if err := src.SetProjectAllowlist(pid, []string{peerBID}); err != nil {
		t.Fatal(err)
	}
	bNative := uid()
	lanJoinAndVerify(t, src, pid, "claude", bNative, "s-b", "b-dev", peerBID, "PC-B")

	snap, err := src.ExportProjectSnapshotForMachine(pid, true, centerAID, "Host-A")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	snap.CenterPublicKey = []byte{1, 1, 1}

	// Old center A's local member must resolve via RetiredMemberProject.
	retProj, found, err := src.RetiredMemberProject("claude", aNative)
	if err != nil || !found || retProj != pid {
		t.Fatalf("RetiredMemberProject = (%q, %v, %v), want (%q, true, nil)", retProj, found, err, pid)
	}

	// Import onto new center B: B's own member becomes local (machine_id=""), A is enrolled as ACTIVE peer & kept in allowlist.
	if err := dst.ImportProjectSnapshotForMachine(snap, true, peerBID, "Host-B-New"); err != nil {
		t.Fatalf("import: %v", err)
	}
	members, err := ReadDashboard(context.Background(), dstPath)
	if err != nil || len(members) != 1 {
		t.Fatalf("ReadDashboard dst = %+v err=%v", members, err)
	}
	var bLocal, aRemote bool
	for _, m := range members[0].Members {
		if m.Alias == "b-dev" {
			bLocal = true
			if m.MachineID != "" {
				t.Fatalf("expected new-center member b-dev MachineID == \"\", got %q", m.MachineID)
			}
		}
		if m.Alias == "creator" || m.Main {
			aRemote = true
			if m.MachineID != centerAID {
				t.Fatalf("expected old-center member MachineID == %q, got %q", centerAID, m.MachineID)
			}
		}
	}
	if !bLocal || !aRemote {
		t.Fatalf("missing expected members after migration: bLocal=%v aRemote=%v", bLocal, aRemote)
	}
	ok, err := dst.CanMachineAccessProject(pid, centerAID)
	if err != nil || !ok {
		t.Fatalf("expected retiring center A to keep access on B (even with allowlist), got ok=%v err=%v", ok, err)
	}
}

func TestCrossMachineTakeoverAndPendingRotations(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "xrot.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const machA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const machB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	pid, _ := lanCreateAndVerify(t, s, "CrossRot", "claude", uid(), "s-m", "master", machA, "Host-A")
	aNat := uid()
	lanJoinAndVerify(t, s, pid, "claude", aNat, "s-a", "dev-a", machA, "Host-A")
	bNat := uid()
	lanJoinAndVerify(t, s, pid, "claude", bNat, "s-b", "dev-b", machB, "Host-B")

	// Authorize rotate for dev-a -> ReadDashboard exposes PendingRotations.
	if _, err := s.AdminSessionRotateAuthorize(pid, "@dev-a", "", "test", false); err != nil {
		t.Fatalf("AdminSessionRotateAuthorize: %v", err)
	}
	dp, err := ReadDashboard(context.Background(), dbPath)
	if err != nil || len(dp) != 1 || len(dp[0].PendingRotations) != 1 {
		t.Fatalf("expected 1 PendingRotation, got %+v err=%v", dp, err)
	}
	if dp[0].PendingRotations[0].FromAlias != "dev-a" || dp[0].PendingRotations[0].FromMachineName != "Host-A" {
		t.Fatalf("unexpected PendingRotation: %+v", dp[0].PendingRotations[0])
	}

	// Cross-machine session-rotate sets CrossMachine=true and attaches handoff brief.
	rotResp, err := s.Do(Request{
		Op: "session-rotate", Project: pid, Platform: "claude", Native: bNat, Secret: "s-b", Target: "@dev-a",
	})
	if err != nil || rotResp.SessionRotate == nil {
		t.Fatalf("session-rotate failed: resp=%+v err=%v", rotResp, err)
	}
	if !rotResp.SessionRotate.CrossMachine || rotResp.SessionRotate.HandoffBrief == nil {
		t.Fatalf("expected CrossMachine=true and HandoffBrief, got %+v", rotResp.SessionRotate)
	}
	if rotResp.SessionRotate.PreviousMachineName != "Host-A" || rotResp.SessionRotate.NewMachineName != "Host-B" {
		t.Fatalf("unexpected machine names: %+v", rotResp.SessionRotate)
	}

	// Cross-machine crash takeover strips local paths and attaches HandoffBrief.
	cNat := uid()
	lanJoinAndVerify(t, s, pid, "claude", cNat, "s-c", "dev-c", machA, "Host-A")
	if _, err := s.AdminSessionTakeoverAuthorize(pid, "@dev-b", "crash"); err != nil {
		t.Fatalf("AdminSessionTakeoverAuthorize: %v", err)
	}
	tkResp, err := s.Do(Request{
		Op: "session-takeover", Project: pid, Platform: "claude", Native: cNat, Secret: "s-c", Target: "@dev-b",
		WorkingDir: `C:\should\be\stripped`, Worktree: `C:\wt\strip`, GitBranch: "feat/keep-branch",
	})
	if err != nil || tkResp.SessionTakeover == nil {
		t.Fatalf("session-takeover failed: resp=%+v err=%v", tkResp, err)
	}
	st := tkResp.SessionTakeover
	if !st.CrossMachine || st.WorkingDir != "" || st.Worktree != "" || st.GitBranch != "feat/keep-branch" || st.HandoffBrief == nil {
		t.Fatalf("unexpected cross-machine takeover bundle: %+v", st)
	}
}

func TestUpdateLanPeerMachineNameSkipsRedundantWrite(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "peer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const peerID = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	pid, _ := lanCreateAndVerify(t, s, "NoChurn", "claude", uid(), "s-1", "creator", "", "")
	if _, err := s.EnableLanSharing(pid, "loc", lanHashToken("tok")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AttachLanPeer(pid, peerID, "StablePC", []byte{1}, lanHashToken("tok")); err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := s.db.QueryRow(`SELECT last_seen_at FROM lan_peers WHERE project=? AND machine_id=?`, pid, peerID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateLanPeerMachineName(pid, peerID, "StablePC"); err != nil {
		t.Fatal(err)
	}
	var after int64
	if err := s.db.QueryRow(`SELECT last_seen_at FROM lan_peers WHERE project=? AND machine_id=?`, pid, peerID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("expected steady-state UpdateLanPeerMachineName to skip write (before=%d after=%d)", before, after)
	}
	// Empty machineName refreshes last_seen_at after the 90s throttle without clobbering machine_name.
	oldSeen := time.Now().Unix() - 120
	if _, err := s.db.Exec(`UPDATE lan_peers SET last_seen_at=? WHERE project=? AND machine_id=?`, oldSeen, pid, peerID); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateLanPeerMachineName(pid, peerID, ""); err != nil {
		t.Fatal(err)
	}
	var refreshedName string
	var refreshedSeen int64
	if err := s.db.QueryRow(`SELECT machine_name, last_seen_at FROM lan_peers WHERE project=? AND machine_id=?`, pid, peerID).Scan(&refreshedName, &refreshedSeen); err != nil {
		t.Fatal(err)
	}
	if refreshedName != "StablePC" || refreshedSeen <= oldSeen {
		t.Fatalf("expected empty-name refresh to preserve name and bump last_seen_at, got name=%q seen=%d (old=%d)", refreshedName, refreshedSeen, oldSeen)
	}
	// Immediate second empty-name call within 90s is throttled.
	if err := s.UpdateLanPeerMachineName(pid, peerID, ""); err != nil {
		t.Fatal(err)
	}
	var throttledSeen int64
	if err := s.db.QueryRow(`SELECT last_seen_at FROM lan_peers WHERE project=? AND machine_id=?`, pid, peerID).Scan(&throttledSeen); err != nil {
		t.Fatal(err)
	}
	if throttledSeen != refreshedSeen {
		t.Fatalf("expected empty-name refresh within 90s to be throttled (got %d want %d)", throttledSeen, refreshedSeen)
	}
}

func TestLanSmoothUpgradeMigration(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "upgrade.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := lanCreateAndVerify(t, s, "LegacyShared", "codex", uid(), "s-1", "master", "", "")
	if _, err := s.EnableLanSharing(pid, "loc-legacy", lanHashToken("legacy-tok")); err != nil {
		t.Fatal(err)
	}
	// Seed legacy lan_team_config + lan_machines + active/departed remote members WITHOUT lan_peers rows.
	if err := s.SaveLanTeamConfig(LanTeamConfig{
		TeamName:     "OldTeam",
		TeamKey:      strings.Repeat("a", 64),
		TeamSecret:   strings.Repeat("b", 64),
		DirectoryURL: "http://192.0.2.50:18670",
		MachineName:  "LegacyHost",
		LanPort:      46172,
	}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []LanMachine{
		{MachineID: "m-active-member", MachineName: "PeerActive", State: "ACTIVE", IP: "10.0.0.10", Port: 0},
		{MachineID: "m-excluded", MachineName: "PeerExcluded", State: "ACTIVE", IP: "10.0.0.11", Port: 0},
		{MachineID: "m-revoked", MachineName: "PeerRevoked", State: "REVOKED", IP: "10.0.0.12", Port: 0},
		{MachineID: "m-never-joined", MachineName: "PeerDiscoveredOnly", State: "ACTIVE", IP: "10.0.0.13", Port: 0},
	} {
		if err := s.UpsertLanMachine(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO lan_project_allowlist(project,machine_id) VALUES(?,?)`, pid, "m-active-member"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO lan_project_allowlist(project,machine_id) VALUES(?,?)`, pid, "m-revoked"); err != nil {
		t.Fatal(err)
	}
	// Insert remote members directly to simulate old team-discovery join with no lan_peers row.
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,state,secret,machine_id,machine_name) VALUES
		('mem-act', ?, 'claude', 'n-act', 'act', 'dev', 'READY', 'sec1', 'm-active-member', 'PeerActive'),
		('mem-exc', ?, 'claude', 'n-exc', 'exc', 'dev', 'READY', 'sec2', 'm-excluded', 'PeerExcluded'),
		('mem-rev', ?, 'claude', 'n-rev', 'rev', 'dev', 'READY', 'sec3', 'm-revoked', 'PeerRevoked')`,
		pid, pid, pid); err != nil {
		t.Fatal(err)
	}
	// Clear directory_url in lan_local_profile to simulate pre-upgrade DB.
	if _, err := s.db.Exec(`UPDATE lan_local_profile SET directory_url='' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen simulates in-place binary upgrade.
	s2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	dirURL, err := s2.GetLocalDirectoryURL()
	if err != nil || dirURL != "http://192.0.2.50:18670" {
		t.Fatalf("expected migrated directory_url, got %q err=%v", dirURL, err)
	}
	if ok, err := s2.CanMachineAccessProject(pid, "m-active-member"); err != nil || !ok {
		t.Fatalf("expected active allowed remote member backfilled into lan_peers, got ok=%v err=%v", ok, err)
	}
	for _, denied := range []string{"m-excluded", "m-revoked", "m-never-joined"} {
		if ok, err := s2.CanMachineAccessProject(pid, denied); err != nil || ok {
			t.Fatalf("expected %s denied after migration, got ok=%v err=%v", denied, ok, err)
		}
	}
}

func TestLanClearLanTokenAndPreserveLocator(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "token.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pid, _ := lanCreateAndVerify(t, s, "TokenProj", "codex", uid(), "s-1", "master", "", "")
	tok1 := lanHashToken("tok-1")
	cfg1, err := s.EnableLanSharing(pid, "loc-original", tok1)
	if err != nil || cfg1.Locator != "loc-original" || !cfg1.HasJoinToken {
		t.Fatalf("EnableLanSharing: %+v err=%v", cfg1, err)
	}
	// Re-enabling preserves existing locator!
	cfg2, err := s.EnableLanSharing(pid, "loc-should-not-replace", tok1)
	if err != nil || cfg2.Locator != "loc-original" {
		t.Fatalf("expected preserved locator loc-original, got %+v err=%v", cfg2, err)
	}
	if _, _, err := s.AttachLanPeer(pid, "m-existing", "Existing", []byte{1}, tok1); err != nil {
		t.Fatal(err)
	}
	// ClearLanToken revokes invite code without kicking existing peer.
	cleared, err := s.ClearLanToken(pid)
	if err != nil || cleared.HasJoinToken {
		t.Fatalf("ClearLanToken: %+v err=%v", cleared, err)
	}
	if ok, err := s.CanMachineAccessProject(pid, "m-existing"); err != nil || !ok {
		t.Fatalf("existing peer must stay active after ClearLanToken, got ok=%v err=%v", ok, err)
	}
	if _, _, err := s.AttachLanPeer(pid, "m-new", "New", []byte{2}, tok1); err == nil {
		t.Fatal("revoked invite token must reject new attach")
	}
	// Rotating token issues a new usable invite code while keeping locator intact.
	tok2 := lanHashToken("tok-2")
	rot, err := s.RotateLanToken(pid, tok2)
	if err != nil || !rot.HasJoinToken || rot.Locator != "loc-original" {
		t.Fatalf("RotateLanToken: %+v err=%v", rot, err)
	}
	if _, _, err := s.AttachLanPeer(pid, "m-new", "New", []byte{2}, tok2); err != nil {
		t.Fatalf("new token attach failed: %v", err)
	}
}
