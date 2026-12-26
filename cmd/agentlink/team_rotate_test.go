package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestCheckOwnerRunningRecordFoundAndChannelEOF(t *testing.T) {
	home := t.TempDir()
	store, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now()
	d := newTeamDispatch(home, store)
	d.now = func() time.Time { return now }
	key := teamPresenceKey{project: "p1", alias: "c1"}
	d.presence[key] = team.Presence{Project: "p1", Alias: "c1", LastChannel: now.Unix() - 5}

	oldInspect := teamTakeoverInspectClaude
	t.Cleanup(func() { teamTakeoverInspectClaude = oldInspect })

	// !RecordFound and no EOF => MUST conservatively keep 60s cooldown.
	teamTakeoverInspectClaude = func(string) claudeLocalSessionInfo { return claudeLocalSessionInfo{} }
	if running, detail := d.checkOwnerRunning("p1", "c1", "claude", "11111111-1111-4111-8111-111111111111"); !running || !strings.Contains(detail, "cooldown") {
		t.Fatalf("expected cooldown lock when !RecordFound and no EOF, got running=%v detail=%q", running, detail)
	}

	// RecordFound && !Running && !Ambiguous => skips 60s cooldown.
	teamTakeoverInspectClaude = func(string) claudeLocalSessionInfo { return claudeLocalSessionInfo{RecordFound: true} }
	if running, detail := d.checkOwnerRunning("p1", "c1", "claude", "11111111-1111-4111-8111-111111111111"); running {
		t.Fatalf("expected skip cooldown when RecordFound && !Running, got detail=%q", detail)
	}

	// !RecordFound with EOF >= LastChannel and >= 1s elapsed => skips 60s cooldown.
	teamTakeoverInspectClaude = func(string) claudeLocalSessionInfo { return claudeLocalSessionInfo{} }
	d.channelEOF[key] = now.Unix() - 2
	if running, detail := d.checkOwnerRunning("p1", "c1", "claude", "11111111-1111-4111-8111-111111111111"); running {
		t.Fatalf("expected skip cooldown when EOF >= LastChannel and >=1s elapsed, got detail=%q", detail)
	}
}

func TestPollTeamChannelStopsOnRetiredMember(t *testing.T) {
	home := t.TempDir()
	native := "90000000-0000-4000-8000-000000000001"
	credDir := filepath.Join(home, "team", "claude")
	if err := os.MkdirAll(credDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cred, _ := json.Marshal(teamCredential{Secret: "sec-retired"})
	if err := os.WriteFile(filepath.Join(credDir, native+".json"), cred, 0o600); err != nil {
		t.Fatal(err)
	}
	oldCall := teamCallCLI
	t.Cleanup(func() { teamCallCLI = oldCall })
	var calls atomic.Int32
	teamCallCLI = func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		if req.Op == "wait" {
			calls.Add(1)
			return team.Response{}, errors.New("member_retired: this session has been retired")
		}
		return team.Response{}, nil
	}
	var errBuf bytes.Buffer
	cmd := &command{stderr: &errBuf, stdout: &bytes.Buffer{}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd.pollTeamChannel(ctx, home, "claude", native, &syncMuForTest)
	if calls.Load() != 1 || !strings.Contains(errBuf.String(), "retired") {
		t.Fatalf("expected pollTeamChannel to stop after 1 retired response, calls=%d stderr=%q", calls.Load(), errBuf.String())
	}
}

var syncMuForTest sync.Mutex

func TestPollTeamChannelStopsOnRetiredMemberClean(t *testing.T) {
	// Verify Store.IsRetiredSecret integration inside d.wait.
	home := t.TempDir()
	store, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cr, err := store.Do(team.Request{Op: "create", Project: "RetProj", Platform: "claude", Native: "91000000-0000-4000-8000-000000000001", Secret: "s-old", Alias: "old"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "claude", Native: "91000000-0000-4000-8000-000000000001", Secret: "s-old", Challenge: cr.Challenge}); err != nil {
		t.Fatal(err)
	}
	nr, err := store.Do(team.Request{Op: "join", Project: cr.Project, Platform: "claude", Native: "91000000-0000-4000-8000-000000000002", Secret: "s-new", Alias: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "claude", Native: "91000000-0000-4000-8000-000000000002", Secret: "s-new", Challenge: nr.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AdminSessionRotateAuthorize(cr.Project, "old", "", "slim", false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "session-rotate", Platform: "claude", Native: "91000000-0000-4000-8000-000000000002", Secret: "s-new", Target: "@old"}); err != nil {
		t.Fatal(err)
	}
	d := newTeamDispatch(home, store)
	if _, err := d.wait(context.Background(), team.Request{Op: "wait", Platform: "claude", Native: "91000000-0000-4000-8000-000000000001", Secret: "s-old"}); err == nil || !strings.Contains(err.Error(), "member_retired") {
		t.Fatalf("expected member_retired from d.wait, got %v", err)
	}
}

func TestInspectMemberLogBytesColdCacheBudgetAndSymlink(t *testing.T) {
	resetHumanWaitCache()
	resetSessionLogBytesCache()
	claudeRoot := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)
	projDir := filepath.Join(claudeRoot, "projects", "p1")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	activeID := "92000000-0000-4000-8000-000000000001"
	stoppedID := "92000000-0000-4000-8000-000000000002"
	logFile := filepath.Join(projDir, activeID+".jsonl")
	if err := os.WriteFile(logFile, make([]byte, 128), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, stoppedID+".jsonl"), make([]byte, 128), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if sz, ok := inspectMemberLogBytes("claude", stoppedID, false, now); ok || sz != 0 {
		t.Fatalf("cold stopped session must be skipped, got sz=%d ok=%v", sz, ok)
	}
	if sz, ok := inspectMemberLogBytes("claude", activeID, true, now); !ok || sz != 128 {
		t.Fatalf("active session log bytes mismatch: sz=%d ok=%v", sz, ok)
	}
	start := time.Now()
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("92000000-0000-4000-8000-%012d", 10+i)
		_, _ = inspectMemberLogBytes("claude", id, false, now)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("15 cold stopped checks exceeded 500ms budget: %v", elapsed)
	}
}

func TestDashboardSessionRotateAPIsAndRollback(t *testing.T) {
	home := t.TempDir()
	store, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cr, err := store.Do(team.Request{Op: "create", Project: "DashRot", Platform: "codex", Native: "93000000-0000-4000-8000-000000000001", Secret: "s-pm", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "codex", Native: "93000000-0000-4000-8000-000000000001", Secret: "s-pm", Challenge: cr.Challenge}); err != nil {
		t.Fatal(err)
	}
	proj := cr.Project
	workDir := t.TempDir()
	if err := setProjectWorkspace(home, proj, workDir); err != nil {
		t.Fatal(err)
	}
	adminKey := "dash-rotate-admin-key"
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(adminKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := newTeamDispatch(home, store)
	apiSrv := httptest.NewServer(teamHTTPHandler("sec-rot", teamAdminHandler(store, adminKey, d.handle)))
	defer apiSrv.Close()
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: strings.TrimPrefix(apiSrv.URL, "http://"), Secret: "sec-rot"}); err != nil {
		t.Fatal(err)
	}

	oldResolve := teamDashboardResolveStartScript
	oldConfirm := teamDashboardConfirmMainRotate
	oldLaunch := teamDashboardLaunchClaude
	t.Cleanup(func() {
		teamDashboardResolveStartScript = oldResolve
		teamDashboardConfirmMainRotate = oldConfirm
		teamDashboardLaunchClaude = oldLaunch
	})

	var confirms atomic.Int32
	teamDashboardConfirmMainRotate = func(_, _ string, _ int64, _ int, _ int) error {
		confirms.Add(1)
		return nil
	}
	var last atomic.Int64
	h := teamDashboardHandler("tok", "127.0.0.1:43129", home, &last)

	postJSON := func(route string, body map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:43129/tok/api/"+route, bytes.NewReader(raw))
		req.Host = "127.0.0.1:43129"
		req.Header.Set("Origin", "http://127.0.0.1:43129")
		req.Header.Set("X-AgentLink-Dashboard", "1")
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	// P1-3: missing Start-TeamClaude.ps1 fails BEFORE popping confirmTeamMainRotate.
	teamDashboardResolveStartScript = func(string) (string, error) { return "", errors.New("script missing") }
	rr := postJSON("session-rotate/launch-claude", map[string]any{"project": proj, "alias": "pm"})
	if !strings.Contains(rr.Body.String(), "SCRIPT_MISSING") || confirms.Load() != 0 {
		t.Fatalf("expected SCRIPT_MISSING before desktop confirm, body=%s confirms=%d", rr.Body.String(), confirms.Load())
	}

	// Launch failure rolls back the open mode='rotate' grant via revoke.
	teamDashboardResolveStartScript = func(string) (string, error) { return filepath.Join(workDir, "Start-TeamClaude.ps1"), nil }
	teamDashboardLaunchClaude = func(_, _, _, _, _, _, _, _, _ string, _ []string, _ bool) error {
		return errors.New("spawn failed")
	}
	rr = postJSON("session-rotate/launch-claude", map[string]any{"project": proj, "alias": "pm"})
	if !strings.Contains(rr.Body.String(), "LAUNCH_FAILED") || confirms.Load() != 1 {
		t.Fatalf("expected LAUNCH_FAILED after 1 confirm, body=%s confirms=%d", rr.Body.String(), confirms.Load())
	}
	pvResp, err := store.AdminSessionRotatePreview(proj, "pm")
	if err != nil || pvResp.SessionTakeoverPreview.AuthorizedUntil != 0 {
		t.Fatalf("expected rotate grant rolled back after launch failure, pv=%+v err=%v", pvResp.SessionTakeoverPreview, err)
	}

	// Verify session_name reuse for launch-claude (displayName & sessionName args + JSON response).
	var gotDisplay, gotSessionName string
	teamDashboardLaunchClaude = func(_, _, _, _, _, _, displayName, sessionName, _ string, _ []string, _ bool) error {
		gotDisplay, gotSessionName = displayName, sessionName
		return nil
	}
	rr = postJSON("session-rotate/launch-claude", map[string]any{"project": proj, "alias": "pm", "session_name": "业务2"})
	if !strings.Contains(rr.Body.String(), `"session_name":"业务2"`) || gotDisplay != "业务2" || gotSessionName != "业务2" {
		t.Fatalf("expected session_name 业务2 reused in launch-claude, got display=%q session=%q body=%s", gotDisplay, gotSessionName, rr.Body.String())
	}
	// Clean up open grant before testing authorize.
	_, _ = store.AdminSessionRotateRevoke(proj, "pm")

	// Verify session_name reuse embedded in authorize desktop prompt (for Antigravity).
	rr = postJSON("session-rotate/authorize", map[string]any{"project": proj, "alias": "pm", "session_name": "E2E验证协调"})
	if !strings.Contains(rr.Body.String(), `"session_name":"E2E验证协调"`) || !strings.Contains(rr.Body.String(), "team session-name --name 'E2E验证协调'") {
		t.Fatalf("expected session-name instruction in authorize prompt, body=%s", rr.Body.String())
	}

	// Claude rotate prompt has ZERO double quotes, explicit same-turn verify->rotate, and ledger/worktree preservation.
	prompt := buildDashboardClaudeRotatePrompt(`C:\AgentLink\agentlink.exe`, proj, "pm", "buy")
	if strings.Contains(prompt, `"`) || !strings.Contains(prompt, "PENDING") || !strings.Contains(prompt, "同一回合") || !strings.Contains(prompt, "session-rotate --from @pm") || !strings.Contains(prompt, ".worktrees") || !strings.Contains(prompt, "台账 .md") || !strings.Contains(prompt, "/loop") || !strings.Contains(prompt, "定时任务") || !strings.Contains(prompt, "向用户确认后重建") {
		t.Fatalf("invalid Claude rotate prompt: %q", prompt)
	}
	briefPrompt := buildDashboardHandoffBriefPrompt(`C:\AgentLink\agentlink.exe`, proj, "pm")
	if !strings.Contains(briefPrompt, ".worktrees") || !strings.Contains(briefPrompt, "ledger-*.md") || !strings.Contains(briefPrompt, "/loop") || !strings.Contains(briefPrompt, "/schedule") || !strings.Contains(briefPrompt, "IsDaemon") || !strings.Contains(briefPrompt, "防双跑") {
		t.Fatalf("invalid handoff brief prompt: %q", briefPrompt)
	}
	desktopPrompt := buildDashboardDesktopRotatePrompt(`C:\AgentLink\agentlink.exe`, proj, "pm", "antigravity", "buy", "PM")
	if !strings.Contains(desktopPrompt, ".worktrees") || !strings.Contains(desktopPrompt, "台账 .md") || !strings.Contains(desktopPrompt, "/loop") || !strings.Contains(desktopPrompt, "/schedule") || !strings.Contains(desktopPrompt, "双跑") {
		t.Fatalf("invalid desktop rotate prompt: %q", desktopPrompt)
	}
}

func TestDashboardStage2HTMLContracts(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if strings.Contains(src, "innerHTML") {
		t.Fatal("dashboard.html must not contain innerHTML")
	}
	if got := strings.Count(src, "sessionNameDisplay(m)"); got != 3 {
		t.Fatalf("sessionNameDisplay(m) count = %d, want 3", got)
	}
	for _, want := range []string{
		"瘦身换班",
		"建议瘦身换班",
		"session-rotate/preview",
		"session-rotate/notify-brief",
		"session-rotate/authorize",
		"session-rotate/launch-claude",
		"通知旧会话写简报",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("dashboard.html missing Stage 2 contract: %q", want)
		}
	}
}
