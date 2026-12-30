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
	resetCache := func() {
		claudeSessionDirCacheMu.Lock()
		claudeSessionDirCache = claudeSessionDirCacheEntry{}
		claudeSessionDirCacheMu.Unlock()
	}
	resetCache()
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
	resetCache()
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
	resetCache()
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
	if strings.Contains(prompt, `C:\AgentLink\bin\team\agentlink.exe`) || strings.Contains(prompt, "& '") {
		t.Errorf("join prompt must be portable without hardcoded exe path:\n%s", prompt)
	}
	for _, want := range []string{
		"runtime-exe.json",
		"executable_match=false",
		"11111111-1111-4111-8111-111111111111",
		`--role '发布验收'`,
		"agentlink Channel",
		"不展示挑战",
		"本机已授权 agentlink Channel 通知用同一程序按协议执行 team inbox/ack/consume 除外",
		"同机同 Agent 会话一律用原生通知，跨 Agent 才用 AgentLink。",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("join prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestBuildStartTeamClaudePSCommand(t *testing.T) {
	resumeCmd := buildStartTeamClaudePSCommand(
		`F:\code\O'Reilly\Start-TeamClaude.ps1`,
		`F:\code\cross-agent\bin\team\agentlink.exe`,
		`F:\code\CrossSure`,
		"11111111-1111-4111-8111-111111111111",
		"AgentLink · CrossSure · PM (@dev)",
		"22222222-2222-4222-8222-222222222222",
		"PM",
		"should not be sent on resume",
		[]string{"--model", "opus", "--permission-mode", "auto"},
		true,
	)
	for _, want := range []string{
		`try { & 'F:\code\O''Reilly\Start-TeamClaude.ps1'`,
		`-Exe 'F:\code\cross-agent\bin\team\agentlink.exe'`,
		`-Directory 'F:\code\CrossSure'`,
		`-Project '11111111-1111-4111-8111-111111111111'`,
		`-WindowTitle 'AgentLink · CrossSure · PM (@dev)'`,
		`-Session '22222222-2222-4222-8222-222222222222'`,
		`-SessionName 'PM'`,
		`-ExtraClaudeArgs @('--model','opus','--permission-mode','auto')`,
		`Read-Host '启动失败，按回车关闭窗口'`,
	} {
		if !strings.Contains(resumeCmd, want) {
			t.Errorf("resume command missing %q:\n%s", want, resumeCmd)
		}
	}
	if strings.Contains(resumeCmd, "-InitialPrompt") {
		t.Errorf("resume command must not pass -InitialPrompt:\n%s", resumeCmd)
	}

	launchCodeNameCmd := buildStartTeamClaudePSCommand(
		`F:\code\cross-agent\scripts\Start-TeamClaude.ps1`,
		`F:\code\cross-agent\bin\team\agentlink.exe`,
		`F:\code\CrossSure`,
		"11111111-1111-4111-8111-111111111111",
		"AgentLink · CrossSure · @dev",
		"22222222-2222-4222-8222-222222222222",
		"al-222222222222",
		"",
		nil,
		true,
	)
	if strings.Contains(launchCodeNameCmd, "-SessionName") {
		t.Errorf("resume command must not pass al- launch code as -SessionName:\n%s", launchCodeNameCmd)
	}

	newCmd := buildStartTeamClaudePSCommand(
		`F:\code\cross-agent\scripts\Start-TeamClaude.ps1`,
		`F:\code\cross-agent\bin\team\agentlink.exe`,
		`F:\code\CrossSure`,
		"11111111-1111-4111-8111-111111111111",
		"AgentLink · CrossSure · 新会话",
		"22222222-2222-4222-8222-222222222222",
		"",
		"line1\nline2 'ok'",
		nil,
		false,
	)
	if strings.Contains(newCmd, "-Session ") {
		t.Errorf("new session command must not pass -Session:\n%s", newCmd)
	}
	if strings.Contains(newCmd, "-ExtraClaudeArgs") {
		t.Errorf("new session command without extra args must not pass -ExtraClaudeArgs:\n%s", newCmd)
	}
	if !strings.Contains(newCmd, `-InitialPrompt 'line1 line2 ''ok'''`) {
		t.Errorf("new session command missing sanitized -InitialPrompt:\n%s", newCmd)
	}
	wrapped := wrapPSWithAgentLinkHome(`C:\Users\O'Reilly\AppData\Roaming\AgentLink\team`, newCmd)
	if !strings.HasPrefix(wrapped, `$env:AGENTLINK_HOME = 'C:\Users\O''Reilly\AppData\Roaming\AgentLink\team'; `) {
		t.Errorf("wrapPSWithAgentLinkHome failed to escape home:\n%s", wrapped)
	}
	if got := cleanWindowsTerminalTitle("moao-care; dev\r\n"); got != "moao-care  dev" {
		t.Errorf("unexpected cleaned wt title: %q", got)
	}
	if got := formatClaudeWindowTitle("moao-care", "版本发布 (@member-7)"); got != "moao-care · 版本发布 (@member-7)" {
		t.Errorf("unexpected formatted Claude window title: %q", got)
	}
	if got := formatClaudeWindowTitle("", ""); got != "Claude" {
		t.Errorf("expected fallback title Claude, got %q", got)
	}
}
