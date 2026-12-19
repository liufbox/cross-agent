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

	// L1 session dir overrides L2 project dir.
	recordTeamWorkspace(home, "", "claude", sessionID, sessDir)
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
