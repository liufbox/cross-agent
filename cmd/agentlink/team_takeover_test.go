package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestDetectLocalGitContextLinkedWorktree(t *testing.T) {
	root := t.TempDir()
	mainGit := filepath.Join(root, ".git", "worktrees", "wt-demo")
	if err := os.MkdirAll(mainGit, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainGit, "HEAD"), []byte("ref: refs/heads/feat/takeover-test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wtDir := filepath.Join(root, ".worktrees", "wt-demo")
	subDir := filepath.Join(wtDir, "internal", "team")
	if err := os.MkdirAll(subDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, ".git"), []byte("gitdir: "+mainGit+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wd, wt, br := detectLocalGitContext(subDir)
	if wd != subDir || wt != wtDir || br != "feat/takeover-test" {
		t.Fatalf("unexpected git context: wd=%q wt=%q br=%q", wd, wt, br)
	}
}

func TestDispatchBlocksTakeoverWhenOriginalAgentRunning(t *testing.T) {
	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(home, s)
	ctx := context.Background()

	const masterNative = "123e4567-e89b-42d3-a456-426614174601"
	const claudeNative = "123e4567-e89b-42d3-a456-426614174602"
	const codexNative = "123e4567-e89b-42d3-a456-426614174603"

	created, err := d.handle(ctx, team.Request{Op: "create", Project: "TakeoverLab", Alias: "pm", Platform: "codex", Native: masterNative, Secret: "pm-sec"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "pm-sec", Challenge: d.challengeFor("codex", masterNative, "pm-sec")}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "join", Project: created.Project, Alias: "c1", Platform: "claude", Native: claudeNative, Secret: "c1-sec"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "c1-sec", Challenge: d.challengeFor("claude", claudeNative, "c1-sec")}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "join", Project: created.Project, Alias: "x2", Platform: "codex", Native: codexNative, Secret: "x2-sec"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: codexNative, Secret: "x2-sec", Challenge: d.challengeFor("codex", codexNative, "x2-sec")}); err != nil {
		t.Fatal(err)
	}

	reqID, _ := newTeamMessageID()
	sent, err := d.handle(ctx, team.Request{
		Op: "send", Platform: "codex", Native: masterNative, Secret: "pm-sec",
		Target: "@c1", Route: "center", ID: reqID, Text: "keep working on auth",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "next", Platform: "claude", Native: claudeNative, Secret: "c1-sec"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "ack", Platform: "claude", Native: claudeNative, Secret: "c1-sec", ID: sent.ID}); err != nil {
		t.Fatal(err)
	}

	oldInspect := teamTakeoverInspectClaude
	t.Cleanup(func() { teamTakeoverInspectClaude = oldInspect })

	// 1. Original Claude process is RUNNING -> preview reports blocked, authorize & execute refused.
	teamTakeoverInspectClaude = func(native string) claudeLocalSessionInfo {
		if strings.EqualFold(native, claudeNative) {
			return claudeLocalSessionInfo{Running: true, PID: 4242}
		}
		return claudeLocalSessionInfo{}
	}
	pv, err := d.handle(ctx, team.Request{Op: "takeover-preview", Platform: "codex", Native: codexNative, Secret: "x2-sec", ID: sent.ID})
	if err != nil || pv.TakeoverPreview == nil || pv.TakeoverPreview.CanTakeover || pv.TakeoverPreview.BlockReason != "ORIGINAL_AGENT_RUNNING" {
		t.Fatalf("running owner preview mismatch: %+v err=%v", pv, err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "takeover-authorize", Platform: "codex", Native: masterNative, Secret: "pm-sec", ID: sent.ID, Target: "@x2", ExpectedEpoch: 1}); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("expected running-owner block on authorize, got %v", err)
	}

	// 2. Original Claude process EXITED and no recent channel poll -> authorize + takeover succeed!
	teamTakeoverInspectClaude = func(string) claudeLocalSessionInfo { return claudeLocalSessionInfo{} }
	d.mu.Lock()
	delete(d.presence, teamPresenceKey{project: created.Project, alias: "c1"})
	d.mu.Unlock()
	if _, err := d.handle(ctx, team.Request{Op: "takeover-authorize", Platform: "codex", Native: masterNative, Secret: "pm-sec", ID: sent.ID, Target: "@x2", ExpectedEpoch: 1}); err != nil {
		t.Fatalf("authorize after exit failed: %v", err)
	}
	taken, err := d.handle(ctx, team.Request{Op: "takeover", Platform: "codex", Native: codexNative, Secret: "x2-sec", ID: sent.ID, ExpectedEpoch: 1, Reason: "process exited"})
	if err != nil || taken.Takeover == nil || taken.Takeover.OwnerEpoch != 2 || taken.Takeover.NewOwnerAlias != "x2" {
		t.Fatalf("takeover after exit failed: %+v err=%v", taken, err)
	}
	_ = time.Second
}

func TestDispatchSessionTakeoverMemoryDiscoveryAndLiveness(t *testing.T) {
	home := t.TempDir()
	workRoot := t.TempDir()
	claudeCfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeCfg)

	if err := os.WriteFile(filepath.Join(workRoot, "AGENTS.md"), []byte("# Agents\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workRoot, "CLAUDE.md"), []byte("# Claude\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const claudeNative = "123e4567-e89b-42d3-a456-426614174702"
	claudeProjDir := filepath.Join(claudeCfg, "projects", "demo-proj")
	if err := os.MkdirAll(claudeProjDir, 0700); err != nil {
		t.Fatal(err)
	}
	claudeLog := filepath.Join(claudeProjDir, claudeNative+".jsonl")
	if err := os.WriteFile(claudeLog, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}

	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(home, s)
	ctx := context.Background()

	const masterNative = "123e4567-e89b-42d3-a456-426614174701"
	const codexNative = "123e4567-e89b-42d3-a456-426614174703"

	created, err := d.handle(ctx, team.Request{Op: "create", Project: "SessionLab", Alias: "pm", Platform: "codex", Native: masterNative, Secret: "pm-sec"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "pm-sec", Challenge: d.challengeFor("codex", masterNative, "pm-sec")}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "join", Project: created.Project, Alias: "c1", Platform: "claude", Native: claudeNative, Secret: "c1-sec", Role: "ui-dev"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "c1-sec", Challenge: d.challengeFor("claude", claudeNative, "c1-sec")}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "join", Project: created.Project, Alias: "x2", Platform: "codex", Native: codexNative, Secret: "x2-sec"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: codexNative, Secret: "x2-sec", Challenge: d.challengeFor("codex", codexNative, "x2-sec")}); err != nil {
		t.Fatal(err)
	}

	oldInspect := teamTakeoverInspectClaude
	t.Cleanup(func() { teamTakeoverInspectClaude = oldInspect })

	// Running old Claude blocks admin preview & authorize.
	teamTakeoverInspectClaude = func(native string) claudeLocalSessionInfo {
		if strings.EqualFold(native, claudeNative) {
			return claudeLocalSessionInfo{Running: true, PID: 8888}
		}
		return claudeLocalSessionInfo{}
	}
	apv, err := d.handle(ctx, team.Request{Op: "admin-session-takeover-preview", Project: created.Project, Target: "@c1"})
	if err != nil || apv.SessionTakeoverPreview == nil || apv.SessionTakeoverPreview.CanTakeover || !strings.HasPrefix(apv.SessionTakeoverPreview.BlockReason, "OWNER_STILL_RUNNING") {
		t.Fatalf("expected running block on admin preview, got %+v err=%v", apv, err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "admin-session-takeover-authorize", Project: created.Project, Target: "@c1"}); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("expected running block on admin authorize, got %v", err)
	}

	// Stopped old Claude -> authorize & execute session takeover; memory & transcript discovered, FromNative cleared.
	teamTakeoverInspectClaude = func(string) claudeLocalSessionInfo { return claudeLocalSessionInfo{} }
	d.mu.Lock()
	delete(d.presence, teamPresenceKey{project: created.Project, alias: "c1"})
	d.mu.Unlock()
	if _, err := d.handle(ctx, team.Request{Op: "admin-session-takeover-authorize", Project: created.Project, Target: "@c1"}); err != nil {
		t.Fatalf("admin authorize failed: %v", err)
	}
	taken, err := d.handle(ctx, team.Request{Op: "session-takeover", Platform: "codex", Native: codexNative, Secret: "x2-sec", Target: "@c1", WorkingDir: workRoot, Worktree: workRoot})
	if err != nil || taken.SessionTakeover == nil {
		t.Fatalf("session takeover failed: %+v err=%v", taken, err)
	}
	if taken.FromNative != "" {
		t.Fatalf("FromNative leaked from dispatcher: %q", taken.FromNative)
	}
	if taken.SessionTakeover.PreviousSessionLog != claudeLog {
		t.Fatalf("PreviousSessionLog=%q, want %q", taken.SessionTakeover.PreviousSessionLog, claudeLog)
	}
	if len(taken.SessionTakeover.MemoryPaths) < 2 {
		t.Fatalf("expected AGENTS.md and CLAUDE.md in MemoryPaths, got %v", taken.SessionTakeover.MemoryPaths)
	}
}

func TestDiscoverCrossAgentContextClaudeDoubleDashAndAGYBrain(t *testing.T) {
	workRoot := filepath.Join(t.TempDir(), "CrossSure")
	claudeCfg := t.TempDir()
	brainDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeCfg)
	t.Setenv("ANTIGRAVITY_BRAIN_DIR", brainDir)

	if err := os.MkdirAll(workRoot, 0700); err != nil {
		t.Fatal(err)
	}
	exactEnc := strings.Trim(claudeProjectExactEncodeRex.ReplaceAllString(filepath.Clean(workRoot), "-"), "-")
	memDir := filepath.Join(claudeCfg, "projects", exactEnc, "memory")
	if err := os.MkdirAll(memDir, 0700); err != nil {
		t.Fatal(err)
	}
	memIndex := filepath.Join(memDir, "MEMORY.md")
	memTopic := filepath.Join(memDir, "f3-notes.md")
	if err := os.WriteFile(memIndex, []byte("# Memory\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memTopic, []byte("# F3\n"), 0600); err != nil {
		t.Fatal(err)
	}

	const agyNative = "123e4567-e89b-42d3-a456-426614174799"
	convDir := filepath.Join(brainDir, agyNative)
	logDir := filepath.Join(convDir, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0700); err != nil {
		t.Fatal(err)
	}
	taskMD := filepath.Join(convDir, "task.md")
	transcript := filepath.Join(logDir, "transcript.jsonl")
	if err := os.WriteFile(taskMD, []byte("- [ ] task\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}

	memPaths, prevLog := discoverCrossAgentContext("", workRoot, workRoot, "antigravity", agyNative)
	if prevLog != transcript {
		t.Fatalf("prevLog=%q, want %q", prevLog, transcript)
	}
	joined := strings.Join(memPaths, "\n")
	for _, want := range []string{memIndex, memTopic, taskMD} {
		if !strings.Contains(joined, want) {
			t.Fatalf("memoryPaths missing %q: %v", want, memPaths)
		}
	}
}

func TestDispatchSessionTakeoverLeaseReleaseAndRunningGuard(t *testing.T) {
	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(home, s)
	ctx := context.Background()

	const masterNative = "123e4567-e89b-42d3-a456-426614174801"
	const claudeNative = "123e4567-e89b-42d3-a456-426614174802"
	const codexNative = "123e4567-e89b-42d3-a456-426614174803"

	created, err := d.handle(ctx, team.Request{Op: "create", Project: "LeaseLab", Alias: "pm", Platform: "codex", Native: masterNative, Secret: "pm-sec"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "pm-sec", Challenge: d.challengeFor("codex", masterNative, "pm-sec")}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "join", Project: created.Project, Alias: "c1", Platform: "claude", Native: claudeNative, Secret: "c1-sec"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "c1-sec", Challenge: d.challengeFor("claude", claudeNative, "c1-sec")}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "join", Project: created.Project, Alias: "x2", Platform: "codex", Native: codexNative, Secret: "x2-sec"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: codexNative, Secret: "x2-sec", Challenge: d.challengeFor("codex", codexNative, "x2-sec")}); err != nil {
		t.Fatal(err)
	}

	reqID, _ := newTeamMessageID()
	sent, err := d.handle(ctx, team.Request{
		Op: "send", Platform: "codex", Native: masterNative, Secret: "pm-sec",
		Target: "@c1", Route: "center", ID: reqID, Text: "lease release task",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "next", Platform: "claude", Native: claudeNative, Secret: "c1-sec"}); err != nil {
		t.Fatal(err)
	}

	oldInspect := teamTakeoverInspectClaude
	t.Cleanup(func() { teamTakeoverInspectClaude = oldInspect })

	// 1. Stopped predecessor + active CLAIMED lease -> cannot release.
	teamTakeoverInspectClaude = func(string) claudeLocalSessionInfo { return claudeLocalSessionInfo{} }
	d.mu.Lock()
	delete(d.presence, teamPresenceKey{project: created.Project, alias: "c1"})
	d.mu.Unlock()
	cpv, err := d.handle(ctx, team.Request{Op: "admin-session-takeover-preview", Project: created.Project, Target: "@c1"})
	if err != nil || cpv.SessionTakeoverPreview == nil {
		t.Fatalf("claimed admin preview failed: %+v err=%v", cpv, err)
	}
	if cpv.SessionTakeoverPreview.CanTakeover ||
		cpv.SessionTakeoverPreview.BlockReason != "ACTIVE_DELIVERY_LEASE" ||
		cpv.SessionTakeoverPreview.ActiveClaimedLeaseCount != 1 ||
		cpv.SessionTakeoverPreview.CanReleaseAttemptedLease {
		t.Fatalf("unexpected claimed preview: %+v", cpv.SessionTakeoverPreview)
	}
	if _, err := d.handle(ctx, team.Request{Op: "admin-session-takeover-authorize", Project: created.Project, Target: "@c1", ReleaseAttemptedLease: true}); err == nil {
		t.Fatal("expected claimed lease authorize with release to fail")
	}

	// Transition CLAIMED -> ATTEMPTED.
	if _, err := s.Do(team.Request{Op: "result", Platform: "claude", Native: claudeNative, Secret: "c1-sec", ID: sent.ID, State: "ATTEMPTED"}); err != nil {
		t.Fatal(err)
	}

	// 2. Running predecessor + active ATTEMPTED lease -> OWNER_STILL_RUNNING and CanReleaseAttemptedLease=false.
	teamTakeoverInspectClaude = func(native string) claudeLocalSessionInfo {
		if strings.EqualFold(native, claudeNative) {
			return claudeLocalSessionInfo{Running: true, PID: 7777}
		}
		return claudeLocalSessionInfo{}
	}
	rpv, err := d.handle(ctx, team.Request{Op: "admin-session-takeover-preview", Project: created.Project, Target: "@c1"})
	if err != nil || rpv.SessionTakeoverPreview == nil {
		t.Fatalf("running attempted admin preview failed: %+v err=%v", rpv, err)
	}
	if rpv.SessionTakeoverPreview.CanTakeover ||
		!strings.HasPrefix(rpv.SessionTakeoverPreview.BlockReason, "OWNER_STILL_RUNNING") ||
		rpv.SessionTakeoverPreview.CanReleaseAttemptedLease {
		t.Fatalf("running predecessor with ATTEMPTED lease must block release: %+v", rpv.SessionTakeoverPreview)
	}
	spv, err := d.handle(ctx, team.Request{Op: "session-takeover-preview", Platform: "codex", Native: codexNative, Secret: "x2-sec", Target: "@c1"})
	if err != nil || spv.SessionTakeoverPreview == nil ||
		!strings.HasPrefix(spv.SessionTakeoverPreview.BlockReason, "OWNER_STILL_RUNNING") ||
		spv.SessionTakeoverPreview.CanReleaseAttemptedLease {
		t.Fatalf("session-takeover-preview must block running predecessor with ATTEMPTED lease: %+v err=%v", spv, err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "admin-session-takeover-authorize", Project: created.Project, Target: "@c1", ReleaseAttemptedLease: true}); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("expected running-owner block on authorize with release, got %v", err)
	}

	// 3. Stopped predecessor + active ATTEMPTED lease -> preview allows release, authorize releases, takeover succeeds.
	teamTakeoverInspectClaude = func(string) claudeLocalSessionInfo { return claudeLocalSessionInfo{} }
	d.mu.Lock()
	delete(d.presence, teamPresenceKey{project: created.Project, alias: "c1"})
	d.mu.Unlock()
	apv, err := d.handle(ctx, team.Request{Op: "admin-session-takeover-preview", Project: created.Project, Target: "@c1"})
	if err != nil || apv.SessionTakeoverPreview == nil {
		t.Fatalf("stopped attempted admin preview failed: %+v err=%v", apv, err)
	}
	if apv.SessionTakeoverPreview.CanTakeover ||
		apv.SessionTakeoverPreview.BlockReason != "ACTIVE_DELIVERY_LEASE" ||
		apv.SessionTakeoverPreview.ActiveAttemptedLeaseCount != 1 ||
		apv.SessionTakeoverPreview.ActiveLeaseRemainingSeconds <= 0 ||
		!apv.SessionTakeoverPreview.CanReleaseAttemptedLease {
		t.Fatalf("unexpected stopped attempted preview: %+v", apv.SessionTakeoverPreview)
	}
	if _, err := d.handle(ctx, team.Request{Op: "admin-session-takeover-authorize", Project: created.Project, Target: "@c1", ReleaseAttemptedLease: true}); err != nil {
		t.Fatalf("authorize with ReleaseAttemptedLease failed: %v", err)
	}
	taken, err := d.handle(ctx, team.Request{Op: "session-takeover", Platform: "codex", Native: codexNative, Secret: "x2-sec", Target: "@c1"})
	if err != nil || taken.SessionTakeover == nil {
		t.Fatalf("session-takeover after lease release failed: %+v err=%v", taken, err)
	}
	if taken.SessionTakeover.TransferredCount != 1 || !taken.SessionTakeover.PreviousOwnerRetired ||
		len(taken.SessionTakeover.Tasks) != 1 || taken.SessionTakeover.Tasks[0].State != "ACKED" ||
		taken.SessionTakeover.Tasks[0].OwnerEpoch != 2 {
		t.Fatalf("unexpected takeover bundle: %+v", taken.SessionTakeover)
	}
}

func TestCheckOwnerRunningAGYRecentContactAndExplicitTakeoverFlags(t *testing.T) {
	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(home, s)
	now := time.Unix(1_900_000_000, 0)
	d.now = func() time.Time { return now }

	const projectID = "55555555-5555-4555-8555-555555555555"
	const agyNative = "123e4567-e89b-42d3-a456-426614174901"

	// Recent LastContact (within 90s) blocks takeover even when d.agy has no entry (e.g., after restart).
	d.mu.Lock()
	d.presence[teamPresenceKey{project: projectID, alias: "agy1"}] = team.Presence{LastContact: now.Unix() - 30}
	d.mu.Unlock()
	if running, detail := d.checkOwnerRunning(projectID, "agy1", "antigravity", agyNative); !running || !strings.Contains(detail, "antigravity session contacted service") {
		t.Fatalf("expected AGY recent LastContact to block takeover, got running=%v detail=%q", running, detail)
	}

	// Stale LastContact (>90s) does not block takeover.
	d.mu.Lock()
	d.presence[teamPresenceKey{project: projectID, alias: "agy1"}] = team.Presence{LastContact: now.Unix() - 95}
	d.mu.Unlock()
	if running, detail := d.checkOwnerRunning(projectID, "agy1", "antigravity", agyNative); running {
		t.Fatalf("expected stale AGY LastContact not to block takeover, got detail=%q", detail)
	}

	// Explicit --workdir/--worktree/--branch override os.Getwd() detection.
	wd, wt, br := resolveTakeoverGitContext(`C:\explicit\dir`, `C:\explicit\wt`, "feat/override")
	if wd != `C:\explicit\dir` || wt != `C:\explicit\wt` || br != "feat/override" {
		t.Fatalf("resolveTakeoverGitContext did not honor explicit flags: wd=%q wt=%q br=%q", wd, wt, br)
	}

	// safeTeamReason preserves TAKEOVER_LEASE_RELEASED.
	if got := safeTeamReason("TAKEOVER_LEASE_RELEASED"); got != "TAKEOVER_LEASE_RELEASED" {
		t.Fatalf("safeTeamReason(TAKEOVER_LEASE_RELEASED) = %q, want TAKEOVER_LEASE_RELEASED", got)
	}

	// Unknown/unregistered platform defaults to fail-closed (running=true).
	if running, detail := d.checkOwnerRunning(projectID, "u1", "mystery_agent", "nat-u1"); !running || !strings.Contains(detail, "takeover-escalate") {
		t.Fatalf("expected unknown platform checkOwnerRunning fail-closed, got running=%v detail=%q", running, detail)
	}
}

func TestDashboardRotateUnknownPlatformFallsBack(t *testing.T) {
	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m, err := s.Do(team.Request{Op: "create", Project: "RotFallback", Platform: "codex", Native: "codex-rf-1", Secret: "s1", Alias: "master"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Project: m.Project, Platform: "codex", Native: "codex-rf-1", Secret: "s1", Challenge: m.Challenge}); err != nil {
		t.Fatal(err)
	}
	// Verify isLivenessLookupNotFound distinguishes not-found vs unexpected DB error.
	if !isLivenessLookupNotFound(errors.New("invalid project or @alias")) {
		t.Fatal("expected invalid project or @alias treated as not-found")
	}
	if isLivenessLookupNotFound(errors.New("disk I/O error")) {
		t.Fatal("expected disk I/O error NOT treated as not-found (fail-closed)")
	}
}

func TestTakeoverWithAdminSecretAndEmptyProjectRechecksOwnerLiveness(t *testing.T) {
	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(home, s)
	now := time.Now()
	d.now = func() time.Time { return now }
	ctx := context.Background()

	master, err := d.handle(ctx, team.Request{Op: "create", Project: "AdminLiveness", Platform: "claude", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m", Alias: "master"})
	if err != nil {
		t.Fatal(err)
	}
	chM := d.peekChallenge("claude", "11111111-1111-4111-8111-111111111111")
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: master.Project, Platform: "claude", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m", Challenge: chM}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "join", Project: master.Project, Platform: "codex", Native: "codex-al-owner", Secret: "s-o", Alias: "owner"}); err != nil {
		t.Fatal(err)
	}
	chO := d.peekChallenge("codex", "codex-al-owner")
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: master.Project, Platform: "codex", Native: "codex-al-owner", Secret: "s-o", Challenge: chO}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "join", Project: master.Project, Platform: "codex", Native: "codex-al-new", Secret: "s-n", Alias: "taker"}); err != nil {
		t.Fatal(err)
	}
	chN := d.peekChallenge("codex", "codex-al-new")
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: master.Project, Platform: "codex", Native: "codex-al-new", Secret: "s-n", Challenge: chN}); err != nil {
		t.Fatal(err)
	}
	res, err := d.handle(ctx, team.Request{Op: "resolve", Project: master.Project, Platform: "claude", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m", Target: "@owner"})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := d.handle(ctx, team.Request{
		Op: "send", Project: master.Project, Platform: "claude", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-m",
		ID: fmt.Sprintf("%d-al-1", now.Unix()), Target: "@owner", Query: res.Target, Route: "center", Text: "work item",
	})
	if err != nil {
		t.Fatal(err)
	}
	msgID := sent.ID
	// Owner becomes active (recent LastContact) right before admin-confirmed takeover with empty Project.
	d.mu.Lock()
	d.presence[teamPresenceKey{project: master.Project, alias: "owner"}] = team.Presence{LastContact: now.Unix()}
	d.mu.Unlock()
	_, err = d.handle(ctx, team.Request{
		Op: "takeover", ID: msgID, Platform: "codex", Native: "codex-al-new", Secret: "s-n",
		AdminSecret: "admin-confirmed-token",
	})
	if err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("expected takeover with AdminSecret and empty Project to be blocked by owner liveness, got err=%v", err)
	}
}

func TestSessionTakeoverEarlyUnlockAndNoFromNativeLeak(t *testing.T) {
	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(home, s)
	oldInspect := teamTakeoverInspectClaude
	teamTakeoverInspectClaude = func(string) claudeLocalSessionInfo {
		return claudeLocalSessionInfo{RecordFound: true, Running: false}
	}
	t.Cleanup(func() { teamTakeoverInspectClaude = oldInspect })

	ctx := context.Background()
	master, err := d.handle(ctx, team.Request{Op: "create", Project: "EarlyUnlock", Platform: "codex", Native: "codex-master-eu", Secret: "s-master", Alias: "master"})
	if err != nil {
		t.Fatal(err)
	}
	ch := d.peekChallenge("codex", "codex-master-eu")
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: master.Project, Platform: "codex", Native: "codex-master-eu", Secret: "s-master", Challenge: ch}); err != nil {
		t.Fatal(err)
	}
	oldNative := "22222222-2222-4222-8222-222222222222"
	if _, err := d.handle(ctx, team.Request{Op: "join", Project: master.Project, Platform: "claude", Native: oldNative, Secret: "s-old", Alias: "old"}); err != nil {
		t.Fatal(err)
	}
	chOld := d.peekChallenge("claude", oldNative)
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: master.Project, Platform: "claude", Native: oldNative, Secret: "s-old", Challenge: chOld}); err != nil {
		t.Fatal(err)
	}
	newNative := "33333333-3333-4333-8333-333333333333"
	if _, err := d.handle(ctx, team.Request{Op: "join", Project: master.Project, Platform: "claude", Native: newNative, Secret: "s-new", Alias: "new"}); err != nil {
		t.Fatal(err)
	}
	chNew := d.peekChallenge("claude", newNative)
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: master.Project, Platform: "claude", Native: newNative, Secret: "s-new", Challenge: chNew}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(ctx, team.Request{Op: "session-takeover-authorize", Project: master.Project, Platform: "codex", Native: "codex-master-eu", Secret: "s-master", Ref: "@old", Target: "@new"}); err != nil {
		t.Fatalf("authorize: %v", err)
	}
	resp, err := d.handle(ctx, team.Request{Op: "session-takeover", Project: master.Project, Platform: "claude", Native: newNative, Secret: "s-new", Target: "@old"})
	if err != nil {
		t.Fatalf("session-takeover: %v", err)
	}
	if resp.FromNative != "" {
		t.Fatalf("FromNative leaked: %q", resp.FromNative)
	}
	if resp.SessionTakeover == nil {
		t.Fatalf("missing SessionTakeover payload: %#v", resp)
	}
}
