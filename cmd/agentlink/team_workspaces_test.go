package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamWorkspaceStoreValidationAndPersistence(t *testing.T) {
	home := t.TempDir()
	projDir := t.TempDir()
	sessDir := t.TempDir()
	projectID := "11111111-1111-4111-8111-111111111111"
	sessionID := "22222222-2222-4222-8222-222222222222"

	if _, ok := cleanOrdinaryLocalDir(""); ok {
		t.Fatal("empty dir accepted")
	}
	if _, ok := cleanOrdinaryLocalDir(filepath.Join(home, "missing-dir")); ok {
		t.Fatal("missing dir accepted")
	}
	if _, ok := cleanOrdinaryLocalDir(projDir + "\""); ok {
		t.Fatal("quoted dir accepted")
	}
	if _, ok := cleanOrdinaryLocalDir(projDir + "\n"); ok {
		t.Fatal("control char dir accepted")
	}

	recordTeamWorkspace(home, projectID, "claude", sessionID, projDir)
	cfg := readTeamWorkspaceConfig(home)
	if cfg.Projects[projectID] != filepath.Clean(projDir) || cfg.Sessions[sessionID] != filepath.Clean(projDir) {
		t.Fatalf("unexpected persisted workspace config: %+v", cfg)
	}

	// Explicit session override wins over L2 project dir, whereas passive
	// recordTeamWorkspace from another directory must not overwrite it.
	setClaudeSessionWorkspace(home, "", sessionID, sessDir)
	recordTeamWorkspace(home, projectID, "claude", sessionID, projDir)
	dir, src := resolveClaudeSessionDir(home, projectID, sessionID)
	if dir != filepath.Clean(sessDir) || src != "session" {
		t.Fatalf("L1 resolve = (%q, %q), want (%q, %q)", dir, src, filepath.Clean(sessDir), "session")
	}

	// Unknown session falls back to L2 project dir.
	dir, src = resolveClaudeSessionDir(home, projectID, "33333333-3333-4333-8333-333333333333")
	if dir != filepath.Clean(projDir) || src != "project" {
		t.Fatalf("L2 resolve = (%q, %q), want (%q, %q)", dir, src, filepath.Clean(projDir), "project")
	}
}

func TestResolveClaudeSessionDirBackfillsFromLegacyHistoryHeader(t *testing.T) {
	home := t.TempDir()
	claudeRoot := t.TempDir()
	workspace := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)

	sessionID := "44444444-4444-4444-8444-444444444444"
	projBucket := filepath.Join(claudeRoot, "projects", "test-bucket")
	if err := os.MkdirAll(projBucket, 0700); err != nil {
		t.Fatal(err)
	}
	header, _ := json.Marshal(map[string]any{"type": "queue-operation", "cwd": workspace, "secret": "never-read"})
	line := append(header, '\n')
	if err := os.WriteFile(filepath.Join(projBucket, sessionID+".jsonl"), line, 0600); err != nil {
		t.Fatal(err)
	}

	dir, src := resolveClaudeSessionDir(home, "", sessionID)
	if dir != filepath.Clean(workspace) || src != "claude_history" {
		t.Fatalf("L3b resolve = (%q, %q), want (%q, %q)", dir, src, filepath.Clean(workspace), "claude_history")
	}
	// Cached into L1 after first lookup.
	dir, src = resolveClaudeSessionDir(home, "", sessionID)
	if dir != filepath.Clean(workspace) || src != "session" {
		t.Fatalf("cached resolve = (%q, %q), want (%q, %q)", dir, src, filepath.Clean(workspace), "session")
	}
}

func TestValidateClaudeDefaultArgsAllowlist(t *testing.T) {
	valid, err := validateClaudeDefaultArgs([]string{"--model", "sonnet", "--permission-mode", "acceptEdits"})
	if err != nil {
		t.Fatalf("valid args rejected: %v", err)
	}
	if len(valid) != 4 || valid[1] != "sonnet" || valid[3] != "acceptEdits" {
		t.Fatalf("unexpected valid args: %v", valid)
	}
	for _, bad := range [][]string{
		{"--dangerously-skip-permissions"},
		{"--model"},
		{"--model", "bad value with spaces"},
		{"--permission-mode", "bypassPermissions"},
		{"--settings", "evil.json"},
		{"--mcp-config", "other.json"},
	} {
		if _, err := validateClaudeDefaultArgs(bad); err == nil {
			t.Errorf("expected error for args %v", bad)
		}
	}
}

func TestPollTeamChannelRetriesPendingResumeAfterTransientFailure(t *testing.T) {
	home := t.TempDir()
	sessionID := "55555555-5555-4555-8555-555555555555"
	credPath, err := teamCredentialPath(home, "claude", sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(credPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credPath, []byte(`{"secret":"test-secret-01234567890123456789"}`), 0600); err != nil {
		t.Fatal(err)
	}

	var whoamiCalls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req team.Request
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Op == "handshake" {
			_ = json.NewEncoder(w).Encode(team.Response{Version: teamProtocolVersion, Challenge: teamHandshakeServerMAC("disc-secret", req.Challenge)})
			return
		}
		if req.Op == "whoami" {
			n := whoamiCalls.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"starting"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(team.Response{State: "READY", Project: "11111111-1111-4111-8111-111111111111", Self: team.Member{State: "READY"}})
			return
		}
		if req.Op == "wait" {
			cancel()
			_ = json.NewEncoder(w).Encode(team.Response{})
			return
		}
		_ = json.NewEncoder(w).Encode(team.Response{})
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: addr, Secret: "disc-secret"}); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	var mu sync.Mutex
	cmd := &command{stdout: &out, stderr: &errBuf, getenv: os.Getenv}
	done := make(chan struct{})
	go func() {
		defer close(done)
		cmd.pollTeamChannel(ctx, home, "claude", sessionID, &mu)
	}()

	select {
	case <-done:
	case <-time.After(8 * time.Second):
		cancel()
		t.Fatal("pollTeamChannel did not finish after retry")
	}
	if got := whoamiCalls.Load(); got < 2 {
		t.Fatalf("expected resumePendingClaude retry (>=2 whoami calls), got %d", got)
	}
}

func TestCanonicalProjectRootAndNoAutoOverwrite(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	wtSub := filepath.Join(root, ".worktrees", "shopify-fix", "sub")
	claudeSub := filepath.Join(root, ".claude", "skills", "release")
	localSub := filepath.Join(root, ".local", "evidence", "run1")
	for _, p := range []string{wtSub, claudeSub, localSub} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
		if got := canonicalProjectRoot(p); got != filepath.Clean(root) {
			t.Errorf("canonicalProjectRoot(%q) = %q, want %q", p, got, filepath.Clean(root))
		}
	}

	// Linked git worktree outside .worktrees resolves back to main repo root.
	mainRepo := t.TempDir()
	linkedWT := t.TempDir()
	if err := os.MkdirAll(filepath.Join(mainRepo, ".git", "worktrees", "wt1"), 0700); err != nil {
		t.Fatal(err)
	}
	gitFile := "gitdir: " + filepath.Join(mainRepo, ".git", "worktrees", "wt1") + "\n"
	if err := os.WriteFile(filepath.Join(linkedWT, ".git"), []byte(gitFile), 0600); err != nil {
		t.Fatal(err)
	}
	if got := canonicalProjectRoot(linkedWT); got != filepath.Clean(mainRepo) {
		t.Errorf("canonicalProjectRoot(linkedWT) = %q, want %q", got, filepath.Clean(mainRepo))
	}

	projectID := "66666666-6666-4666-8666-666666666666"
	sessionA := "77777777-7777-4777-8777-777777777777"
	sessionB := "88888888-8888-4888-8888-888888888888"

	// First record from a worktree subdir normalizes the project default to root.
	recordTeamWorkspace(home, projectID, "claude", sessionA, wtSub)
	cfg := readTeamWorkspaceConfig(home)
	if cfg.Projects[projectID] != filepath.Clean(root) {
		t.Fatalf("first project dir = %q, want normalized root %q", cfg.Projects[projectID], filepath.Clean(root))
	}
	if cfg.Sessions[sessionA] != filepath.Clean(wtSub) {
		t.Fatalf("session dir should stay exact, got %q", cfg.Sessions[sessionA])
	}

	// Subsequent automatic record from another directory must NOT overwrite valid project root.
	otherDir := t.TempDir()
	recordTeamWorkspace(home, projectID, "claude", sessionB, otherDir)
	cfg = readTeamWorkspaceConfig(home)
	if cfg.Projects[projectID] != filepath.Clean(root) {
		t.Fatalf("automatic record overwrote valid project dir: got %q, want %q", cfg.Projects[projectID], filepath.Clean(root))
	}
	if cfg.Sessions[sessionB] != filepath.Clean(otherDir) {
		t.Fatalf("sessionB dir = %q, want %q", cfg.Sessions[sessionB], filepath.Clean(otherDir))
	}

	// Explicit user update via setProjectWorkspace MUST overwrite.
	if err := setProjectWorkspace(home, projectID, otherDir); err != nil {
		t.Fatal(err)
	}
	cfg = readTeamWorkspaceConfig(home)
	if cfg.Projects[projectID] != filepath.Clean(otherDir) {
		t.Fatalf("explicit setProjectWorkspace got %q, want %q", cfg.Projects[projectID], filepath.Clean(otherDir))
	}
}

func TestRecordTeamWorkspaceDoesNotPolluteSessionOnSubdirCD(t *testing.T) {
	home := t.TempDir()
	claudeRoot := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)

	rootDir := t.TempDir()
	serverSub := filepath.Join(rootDir, "CrossSure-server")
	localSub := filepath.Join(rootDir, ".local", "claude-task-supervisor", "evidence")
	claudeSub := filepath.Join(rootDir, ".claude", "skills", "scripts")
	for _, p := range []string{serverSub, localSub, claudeSub} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}

	projectID := "91111111-1111-4111-8111-111111111111"
	sid1 := "92222222-2222-4222-8222-222222222222"
	sid2 := "93333333-3333-4333-8333-333333333333"
	sid3 := "94444444-4444-4444-8444-444444444444"

	recordTeamWorkspace(home, projectID, "claude", sid1, rootDir)
	for _, drifted := range []string{serverSub, localSub, claudeSub} {
		recordTeamWorkspace(home, projectID, "claude", sid1, drifted)
	}
	cfg := readTeamWorkspaceConfig(home)
	if cfg.Sessions[sid1] != filepath.Clean(rootDir) {
		t.Fatalf("session drifted after subdir CLI calls: got %q, want %q", cfg.Sessions[sid1], filepath.Clean(rootDir))
	}

	// First-time record from a subdir under an existing project root collapses to project root.
	recordTeamWorkspace(home, projectID, "claude", sid2, serverSub)
	recordTeamWorkspace(home, projectID, "claude", sid3, claudeSub)
	cfg = readTeamWorkspaceConfig(home)
	if cfg.Sessions[sid2] != filepath.Clean(rootDir) {
		t.Fatalf("new session under project subdir got %q, want %q", cfg.Sessions[sid2], filepath.Clean(rootDir))
	}
	if cfg.Sessions[sid3] != filepath.Clean(rootDir) {
		t.Fatalf("new session under .claude subdir got %q, want %q", cfg.Sessions[sid3], filepath.Clean(rootDir))
	}
}

func TestResolveClaudeSessionDirPrefersAuthoritativeClaudeHistoryAndHealsPollution(t *testing.T) {
	home := t.TempDir()
	claudeRoot := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)

	rootDir := t.TempDir()
	subDir := filepath.Join(rootDir, "CrossSure-doc")
	if err := os.MkdirAll(subDir, 0700); err != nil {
		t.Fatal(err)
	}
	projectID := "a1111111-1111-4111-8111-111111111111"
	sidWithHistory := "a2222222-2222-4222-8222-222222222222"
	sidNoHistory := "a3333333-3333-4333-8333-333333333333"

	// Create authoritative transcript pointing to rootDir.
	projBucket := filepath.Join(claudeRoot, "projects", "test-bucket")
	if err := os.MkdirAll(projBucket, 0700); err != nil {
		t.Fatal(err)
	}
	header, _ := json.Marshal(map[string]any{"type": "queue-operation", "cwd": rootDir})
	if err := os.WriteFile(filepath.Join(projBucket, sidWithHistory+".jsonl"), append(header, '\n'), 0600); err != nil {
		t.Fatal(err)
	}

	// Simulate polluted session records under an existing project rootDir.
	if err := setProjectWorkspace(home, projectID, rootDir); err != nil {
		t.Fatal(err)
	}
	setClaudeSessionWorkspace(home, projectID, sidWithHistory, subDir)
	setClaudeSessionWorkspace(home, projectID, sidNoHistory, subDir)

	// With transcript: returns rootDir as claude_history and self-heals disk entry.
	dir, src := resolveClaudeSessionDir(home, projectID, sidWithHistory)
	if dir != filepath.Clean(rootDir) || src != "claude_history" {
		t.Fatalf("resolve polluted with history = (%q, %q), want (%q, claude_history)", dir, src, filepath.Clean(rootDir))
	}
	cfg := readTeamWorkspaceConfig(home)
	if cfg.Sessions[sidWithHistory] != filepath.Clean(rootDir) {
		t.Fatalf("disk entry not self-healed: got %q, want %q", cfg.Sessions[sidWithHistory], filepath.Clean(rootDir))
	}
	// Second call hits healed cache.
	dir, src = resolveClaudeSessionDir(home, projectID, sidWithHistory)
	if dir != filepath.Clean(rootDir) || src != "session" {
		t.Fatalf("second resolve after heal = (%q, %q), want (%q, session)", dir, src, filepath.Clean(rootDir))
	}

	// Without transcript: polluted subdir inside project root falls back to project root.
	dir, src = resolveClaudeSessionDir(home, projectID, sidNoHistory)
	if dir != filepath.Clean(rootDir) || src != "project" {
		t.Fatalf("resolve polluted without history = (%q, %q), want (%q, project)", dir, src, filepath.Clean(rootDir))
	}
}

func TestProcessTeamClaudeTitleIgnoresUserPromptSubmitCwdDrift(t *testing.T) {
	home := t.TempDir()
	claudeRoot := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)

	rootDir := t.TempDir()
	subDir := filepath.Join(rootDir, "CrossSure-doc")
	if err := os.MkdirAll(subDir, 0700); err != nil {
		t.Fatal(err)
	}
	sid := "b1111111-1111-4111-8111-111111111111"
	startEvent, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": sid, "cwd": rootDir})
	if err := processTeamClaudeTitle(bytes.NewReader(startEvent), home, sid); err != nil {
		t.Fatal(err)
	}
	promptEvent, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": sid, "cwd": subDir})
	if err := processTeamClaudeTitle(bytes.NewReader(promptEvent), home, sid); err != nil {
		t.Fatal(err)
	}
	cfg := readTeamWorkspaceConfig(home)
	if cfg.Sessions[sid] != filepath.Clean(rootDir) {
		t.Fatalf("UserPromptSubmit drifted session cwd: got %q, want %q", cfg.Sessions[sid], filepath.Clean(rootDir))
	}
}
