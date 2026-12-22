package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func writeE2ECredential(t *testing.T, home, platform, native, secret string) {
	t.Helper()
	path, err := teamCredentialPath(home, platform, native)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(teamCredential{Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func runE2ECLI(t *testing.T, exe string, env []string, workDir string, args ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command(exe, args...)
	cmd.Env = env
	if workDir != "" {
		cmd.Dir = workDir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func filterEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(k)
		if strings.HasPrefix(upper, "ANTIGRAVITY") || upper == "CODEX_THREAD_ID" || upper == "CLAUDE_SESSION_ID" || upper == "CLAUDE_CONFIG_DIR" || upper == "AGENTLINK_HOME" || upper == "CODEX_HOME" {
			continue
		}
		if _, replaced := overrides[k]; replaced {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		if v != "" {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func TestE2ERealBinarySessionTakeover(t *testing.T) {
	// 1. Build a real standalone agentlink.exe in an isolated temp dir.
	binDir := t.TempDir()
	exePath := filepath.Join(binDir, "agentlink.exe")
	buildCmd := exec.Command("go", "build", "-o", exePath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

	home := t.TempDir()
	workRoot := t.TempDir()
	claudeCfg := t.TempDir()

	// Create fake git repo + memory docs + Claude session transcript.
	if err := os.MkdirAll(filepath.Join(workRoot, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workRoot, ".git", "HEAD"), []byte("ref: refs/heads/feat/e2e-takeover\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workRoot, "AGENTS.md"), []byte("# E2E Agents\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workRoot, "CLAUDE.md"), []byte("# E2E Claude\n"), 0600); err != nil {
		t.Fatal(err)
	}

	const leadNative = "11111111-1111-4111-8111-111111111901"
	const oldClaudeNative = "22222222-2222-4222-8222-222222222902"
	const newCodexNative = "33333333-3333-4333-8333-333333333903"
	const leadSecret = "lead-secret-e2e-0001"
	const oldSecret = "old-secret-e2e-0002"
	const newSecret = "new-secret-e2e-0003"
	const adminKey = "0123456789abcdef0123456789abcdef"

	claudeProjDir := filepath.Join(claudeCfg, "projects", "e2e-proj")
	if err := os.MkdirAll(claudeProjDir, 0700); err != nil {
		t.Fatal(err)
	}
	claudeTranscript := filepath.Join(claudeProjDir, oldClaudeNative+".jsonl")
	if err := os.WriteFile(claudeTranscript, []byte("{\"type\":\"summary\",\"text\":\"e2e transcript\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// 2. Seed real SQLite team.db, credentials, and main-admin.key.
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(adminKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	created, err := s.Do(team.Request{Op: "create", Project: "E2ETakeover", Platform: "codex", Native: leadNative, Secret: leadSecret, Alias: "lead", Role: "master-pm"})
	if err != nil {
		t.Fatal(err)
	}
	projID := created.Project
	if _, err := s.Do(team.Request{Op: "verify", Platform: "codex", Native: leadNative, Secret: leadSecret, Challenge: created.Challenge}); err != nil {
		t.Fatal(err)
	}
	oldJoin, err := s.Do(team.Request{Op: "join", Project: projID, Platform: "claude", Native: oldClaudeNative, Secret: oldSecret, Alias: "old-claude", Role: "auth-backend", Peer: "al-222222222222"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Platform: "claude", Native: oldClaudeNative, Secret: oldSecret, Challenge: oldJoin.Challenge}); err != nil {
		t.Fatal(err)
	}
	newJoin, err := s.Do(team.Request{Op: "join", Project: projID, Platform: "codex", Native: newCodexNative, Secret: newSecret, Alias: "new-codex", Role: "待分配"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Platform: "codex", Native: newCodexNative, Secret: newSecret, Challenge: newJoin.Challenge}); err != nil {
		t.Fatal(err)
	}

	// Seed 2 unsettled messages for @old-claude:
	//   msg1: ACKED + INTERRUPTED (RESPONSE_BLOCKED) with checkpoint context
	//   msg2: QUEUED (never dispatched yet)
	reqID1, _ := newTeamMessageID()
	m1, err := s.Do(team.Request{
		Op: "send", Platform: "codex", Native: leadNative, Secret: leadSecret,
		Target: "@old-claude", Route: "center", ID: reqID1,
		MsgType: "task", Text: "SENSITIVE_BODY_ALPHA_FINISH_AUTH",
		Scope: "internal/auth/", Acceptance: "tests pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "next", Platform: "claude", Native: oldClaudeNative, Secret: oldSecret}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{
		Op: "ack", Platform: "claude", Native: oldClaudeNative, Secret: oldSecret, ID: m1.ID,
		WorkingDir: workRoot, Worktree: workRoot, GitBranch: "feat/e2e-takeover",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{
		Op: "checkpoint", Platform: "claude", Native: oldClaudeNative, Secret: oldSecret, ID: m1.ID,
		TaskID: "E2E-1", WorkStage: "INTERRUPTED", AnomalyKind: "RESPONSE_BLOCKED",
		WorkingDir: workRoot, Worktree: workRoot, GitBranch: "feat/e2e-takeover",
		Summary: "auth middleware updated", Remaining: "add 403 test", Verification: "pending",
	}); err != nil {
		t.Fatal(err)
	}
	reqID2, _ := newTeamMessageID()
	m2, err := s.Do(team.Request{
		Op: "send", Platform: "codex", Native: leadNative, Secret: leadSecret,
		Target: "@old-claude", Route: "center", ID: reqID2,
		MsgType: "update", Text: "SENSITIVE_BODY_BETA_DOC_SYNC",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	writeE2ECredential(t, home, "codex", leadNative, leadSecret)
	writeE2ECredential(t, home, "claude", oldClaudeNative, oldSecret)
	writeE2ECredential(t, home, "codex", newCodexNative, newSecret)

	baseEnv := filterEnv(os.Environ(), map[string]string{
		"AGENTLINK_HOME":    home,
		"CLAUDE_CONFIG_DIR": claudeCfg,
	})

	// 3. Start real `agentlink.exe team serve --existing`.
	serveCmd := exec.Command(exePath, "team", "serve", "--existing")
	serveCmd.Env = baseEnv
	var serveOut bytes.Buffer
	serveCmd.Stdout = &serveOut
	serveCmd.Stderr = &serveOut
	if err := serveCmd.Start(); err != nil {
		t.Fatalf("start team serve failed: %v", err)
	}
	t.Cleanup(func() {
		_ = serveCmd.Process.Kill()
		_, _ = serveCmd.Process.Wait()
	})

	discPath := filepath.Join(home, teamDiscoveryName)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(discPath); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Stat(discPath); err != nil {
		t.Fatalf("team serve did not write discovery file: %v\noutput:\n%s", err, serveOut.String())
	}

	// 4. Start real `agentlink.exe team dashboard --no-open`.
	dashCmd := exec.Command(exePath, "team", "dashboard", "--no-open")
	dashCmd.Env = baseEnv
	dashStdout, err := dashCmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var dashErr bytes.Buffer
	dashCmd.Stderr = &dashErr
	if err := dashCmd.Start(); err != nil {
		t.Fatalf("start team dashboard failed: %v", err)
	}
	t.Cleanup(func() {
		_ = dashCmd.Process.Kill()
		_, _ = dashCmd.Process.Wait()
	})

	urlCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(dashStdout)
		if sc.Scan() {
			urlCh <- strings.TrimSpace(sc.Text())
		}
	}()
	var dashURL string
	select {
	case dashURL = <-urlCh:
	case <-time.After(15 * time.Second):
		t.Fatalf("team dashboard did not print URL\nstderr:\n%s", dashErr.String())
	}
	parsedURL, err := url.Parse(dashURL)
	if err != nil || parsedURL.Scheme != "http" {
		t.Fatalf("invalid dashboard URL: %q err=%v", dashURL, err)
	}
	origin := parsedURL.Scheme + "://" + parsedURL.Host
	client := &http.Client{Timeout: 10 * time.Second}

	// 5. Real HTTP verification against dashboard: HTML, snapshot, /api/takeover/prepare.
	htmlResp, err := client.Get(dashURL)
	if err != nil {
		t.Fatalf("GET dashboard HTML failed: %v", err)
	}
	htmlBytes, _ := io.ReadAll(htmlResp.Body)
	htmlResp.Body.Close()
	if htmlResp.StatusCode != http.StatusOK {
		t.Fatalf("GET dashboard status=%d", htmlResp.StatusCode)
	}
	htmlText := string(htmlBytes)
	for _, want := range []string{"复制接管", "复制接管提示", "新开 Claude 接管"} {
		if !strings.Contains(htmlText, want) {
			t.Fatalf("live dashboard HTML missing button %q", want)
		}
	}

	snapReq, _ := http.NewRequest(http.MethodGet, dashURL+"snapshot", nil)
	snapReq.Header.Set("X-AgentLink-Dashboard", "1")
	snapResp, err := client.Do(snapReq)
	if err != nil {
		t.Fatalf("GET snapshot failed: %v", err)
	}
	snapBytes, _ := io.ReadAll(snapResp.Body)
	snapResp.Body.Close()
	snapText := string(snapBytes)
	if snapResp.StatusCode != http.StatusOK || !strings.Contains(snapText, `"service_ok":true`) {
		t.Fatalf("snapshot unhealthy: status=%d body=%s", snapResp.StatusCode, snapText)
	}
	for _, secret := range []string{oldClaudeNative, newCodexNative, oldSecret, newSecret, "SENSITIVE_BODY_ALPHA"} {
		if strings.Contains(snapText, secret) {
			t.Fatalf("snapshot leaked %q", secret)
		}
	}

	prepBody, _ := json.Marshal(map[string]any{"project": projID, "alias": "old-claude"})
	prepReq, _ := http.NewRequest(http.MethodPost, dashURL+"api/takeover/prepare", bytes.NewReader(prepBody))
	prepReq.Header.Set("Content-Type", "application/json")
	prepReq.Header.Set("Origin", origin)
	prepReq.Header.Set("X-AgentLink-Dashboard", "1")
	prepResp, err := client.Do(prepReq)
	if err != nil {
		t.Fatalf("POST takeover/prepare failed: %v", err)
	}
	prepBytes, _ := io.ReadAll(prepResp.Body)
	prepResp.Body.Close()
	var prep struct {
		OK     bool   `json:"ok"`
		Prompt string `json:"prompt"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(prepBytes, &prep); err != nil || !prep.OK {
		t.Fatalf("takeover/prepare failed: status=%d body=%s err=%v", prepResp.StatusCode, string(prepBytes), err)
	}
	for _, want := range []string{"--from '@old-claude'", "@lead", "memory_paths", "previous_session_log"} {
		if !strings.Contains(prep.Prompt, want) {
			t.Fatalf("prepared prompt missing %q:\n%s", want, prep.Prompt)
		}
	}

	// 6. Execute real CLI takeover as @new-codex.
	newCodexEnv := filterEnv(os.Environ(), map[string]string{
		"AGENTLINK_HOME":    home,
		"CLAUDE_CONFIG_DIR": claudeCfg,
		"CODEX_THREAD_ID":   newCodexNative,
	})
	oldClaudeEnv := filterEnv(os.Environ(), map[string]string{
		"AGENTLINK_HOME":    home,
		"CLAUDE_CONFIG_DIR": claudeCfg,
		"CLAUDE_SESSION_ID": oldClaudeNative,
	})
	leadEnv := filterEnv(os.Environ(), map[string]string{
		"AGENTLINK_HOME":    home,
		"CLAUDE_CONFIG_DIR": claudeCfg,
		"CODEX_THREAD_ID":   leadNative,
	})

	takeOut, takeErr, err := runE2ECLI(t, exePath, newCodexEnv, workRoot, "team", "takeover", "--project", projID, "--from", "@old-claude")
	if err != nil {
		t.Fatalf("CLI takeover failed: %v\nstdout: %s\nstderr: %s", err, takeOut, takeErr)
	}
	if strings.Contains(takeOut, "from_native") {
		t.Fatalf("CLI takeover leaked from_native field: %s", takeOut)
	}
	var takeResp team.Response
	if err := json.Unmarshal([]byte(takeOut), &takeResp); err != nil || takeResp.SessionTakeover == nil {
		t.Fatalf("invalid takeover JSON: %s err=%v", takeOut, err)
	}
	if takeResp.FromNative != "" {
		t.Fatalf("expected empty FromNative, got %q", takeResp.FromNative)
	}
	b := takeResp.SessionTakeover
	if b.TransferredCount != 2 || !b.AdoptedRole || b.NewOwnerRole != "auth-backend" || !b.PreviousOwnerRetired {
		t.Fatalf("unexpected E2E takeover bundle: %+v", b)
	}
	if b.PreviousSessionLog != claudeTranscript {
		t.Fatalf("PreviousSessionLog=%q, want %q", b.PreviousSessionLog, claudeTranscript)
	}
	if len(b.MemoryPaths) < 2 {
		t.Fatalf("expected AGENTS.md & CLAUDE.md in MemoryPaths, got %v", b.MemoryPaths)
	}
	if !strings.Contains(b.Warning, "RESPONSE_BLOCKED") {
		t.Fatalf("expected RESPONSE_BLOCKED warning, got %q", b.Warning)
	}

	// 7. Re-taking over @old-claude MUST fail (single-use grant consumed + retired).
	if _, _, err := runE2ECLI(t, exePath, newCodexEnv, workRoot, "team", "takeover", "--project", projID, "--from", "@old-claude"); err == nil {
		t.Fatal("duplicate CLI takeover unexpectedly succeeded")
	}

	// 8. Old Claude attempting to ACK msg1 MUST fail (retired/fenced).
	if _, _, err := runE2ECLI(t, exePath, oldClaudeEnv, workRoot, "team", "ack", "--id", m1.ID); err == nil {
		t.Fatal("retired old Claude unexpectedly ACKed transferred message")
	}

	// 9. New Codex checkpoints SAVED and consumes both transferred messages.
	if out, errOut, err := runE2ECLI(t, exePath, newCodexEnv, workRoot, "team", "checkpoint", "--id", m1.ID, "--stage", "SAVED", "--verification", "e2e pass"); err != nil {
		t.Fatalf("checkpoint SAVED failed: %v\nstdout: %s\nstderr: %s", err, out, errOut)
	}
	for _, mid := range []string{m1.ID, m2.ID} {
		if out, errOut, err := runE2ECLI(t, exePath, newCodexEnv, workRoot, "team", "consume", "--id", mid); err != nil || !strings.Contains(out, `"CONSUMED"`) {
			t.Fatalf("consume %s failed: %v\nstdout: %s\nstderr: %s", mid, err, out, errOut)
		}
	}

	// 10. Lead checks status --id <msg1>: sees lifecycle events including TAKEOVER & CONSUMED, zero body leak.
	statOut, statErr, err := runE2ECLI(t, exePath, leadEnv, workRoot, "team", "status", "--id", m1.ID)
	if err != nil {
		t.Fatalf("status --id failed: %v\nstdout: %s\nstderr: %s", err, statOut, statErr)
	}
	if !strings.Contains(statOut, `"TAKEOVER"`) || !strings.Contains(statOut, `"CONSUMED"`) || strings.Contains(statOut, "SENSITIVE_BODY_ALPHA") {
		t.Fatalf("unexpected status output: %s", statOut)
	}

	// 11. Audit log records SESSION_TAKEOVER & CONSUME with zero body/secret leak.
	auditBytes, err := os.ReadFile(filepath.Join(home, teamMailAuditFileName))
	if err != nil {
		t.Fatalf("read mail-audit.jsonl failed: %v", err)
	}
	auditText := string(auditBytes)
	if !strings.Contains(auditText, `"SESSION_TAKEOVER"`) || !strings.Contains(auditText, `"CONSUME"`) {
		t.Fatalf("audit log missing expected events: %s", auditText)
	}
	for _, secret := range []string{"SENSITIVE_BODY_ALPHA", "SENSITIVE_BODY_BETA", leadSecret, oldSecret, newSecret} {
		if strings.Contains(auditText, secret) {
			t.Fatalf("audit log leaked %q", secret)
		}
	}
}
