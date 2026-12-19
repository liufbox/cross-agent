package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInspectLocalClaudeSessionHandlesMissingAndStaleRecord(t *testing.T) {
	claudeRoot := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)
	sessionsDir := filepath.Join(claudeRoot, "sessions")
	if err := os.MkdirAll(sessionsDir, 0700); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	sessionID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

	// Missing record.
	info := inspectLocalClaudeSession(sessionID)
	if info.Running || info.Cwd != "" || info.Ambiguous {
		t.Fatalf("expected empty info for missing record, got %+v", info)
	}

	// Stale record with non-existent PID still yields cwd and Running=false.
	rec, _ := json.Marshal(map[string]any{
		"pid":       99999999,
		"sessionId": sessionID,
		"cwd":       workspace,
		"startedAt": time.Now().Add(-time.Hour).UnixMilli(),
	})
	if err := os.WriteFile(filepath.Join(sessionsDir, "99999999.json"), rec, 0600); err != nil {
		t.Fatal(err)
	}
	info = inspectLocalClaudeSession(sessionID)
	if info.Running || info.Cwd != filepath.Clean(workspace) || info.Ambiguous {
		t.Fatalf("expected stale record with cwd=%q, got %+v", workspace, info)
	}

	// Duplicate record yields Ambiguous=true.
	rec2, _ := json.Marshal(map[string]any{
		"pid":       99999998,
		"sessionId": sessionID,
		"cwd":       workspace,
		"startedAt": time.Now().Add(-time.Hour).UnixMilli(),
	})
	if err := os.WriteFile(filepath.Join(sessionsDir, "99999998.json"), rec2, 0600); err != nil {
		t.Fatal(err)
	}
	info = inspectLocalClaudeSession(sessionID)
	if !info.Ambiguous {
		t.Fatalf("expected Ambiguous=true for duplicate records, got %+v", info)
	}
}

func TestClaudeLaunchCooldownAndJoinPrompt(t *testing.T) {
	key := "test-cooldown-" + t.Name()
	now := time.Now()
	if !claimClaudeLaunchSlot(key, now) {
		t.Fatal("first launch slot denied")
	}
	if claimClaudeLaunchSlot(key, now.Add(5*time.Second)) {
		t.Fatal("second launch slot within cooldown allowed")
	}
	if !claimClaudeLaunchSlot(key, now.Add(11*time.Second)) {
		t.Fatal("launch slot after cooldown denied")
	}

	prompt := buildDashboardJoinPrompt(`C:\AgentLink\bin\team\agentlink.exe`, "11111111-1111-4111-8111-111111111111", "发布验收")
	for _, want := range []string{
		`C:\AgentLink\bin\team\agentlink.exe`,
		"11111111-1111-4111-8111-111111111111",
		`--role "发布验收"`,
		"agentlink Channel",
		"不展示挑战",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("join prompt missing %q:\n%s", want, prompt)
		}
	}
}
