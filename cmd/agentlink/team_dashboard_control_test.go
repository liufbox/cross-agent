package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentlink/internal/team"
)

func postDashboardAPI(url, host, origin string, withHeader bool, payload any) *http.Request {
	data, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if withHeader {
		req.Header.Set("X-AgentLink-Dashboard", "1")
	}
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestTeamDashboardAPIStrictOriginAndHeaderChecks(t *testing.T) {
	home := t.TempDir()
	var last atomic.Int64
	h := teamDashboardHandler("tok", "127.0.0.1:43127", home, &last)

	for name, req := range map[string]*http.Request{
		"empty origin":   postDashboardAPI("http://127.0.0.1:43127/tok/api/service/start", "127.0.0.1:43127", "", true, map[string]any{}),
		"evil origin":    postDashboardAPI("http://127.0.0.1:43127/tok/api/service/start", "127.0.0.1:43127", "http://evil.example", true, map[string]any{}),
		"missing header": postDashboardAPI("http://127.0.0.1:43127/tok/api/service/start", "127.0.0.1:43127", "http://127.0.0.1:43127", false, map[string]any{}),
		"root post":      postDashboardAPI("http://127.0.0.1:43127/tok/", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{}),
	} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code == http.StatusOK {
			t.Errorf("%s unexpectedly succeeded", name)
		}
	}
	if last.Load() != 0 {
		t.Fatal("rejected POST extended dashboard lifetime")
	}
}

func TestTeamDashboardClaudeResumeNewAndNoSecretLeak(t *testing.T) {
	oldInspect, oldLaunch, oldNow := teamDashboardInspectClaude, teamDashboardLaunchClaude, teamDashboardNow
	t.Cleanup(func() {
		teamDashboardInspectClaude, teamDashboardLaunchClaude, teamDashboardNow = oldInspect, oldLaunch, oldNow
	})
	now := time.Unix(1_900_000_000, 0)
	teamDashboardNow = func() time.Time { return now }

	home := t.TempDir()
	projDir := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	createResp, err := s.Do(team.Request{Op: "create", Project: "CtrlProj", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "top-secret-main", Alias: "lead", Role: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Do(team.Request{Op: "verify", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "top-secret-main", Challenge: createResp.Challenge})
	claudeNative := "22222222-2222-4222-8222-222222222222"
	joinResp, err := s.Do(team.Request{Op: "join", Project: createResp.Project, Platform: "claude", Native: claudeNative, Secret: "top-secret-claude", Alias: "dev1", Role: "dev", Peer: "al-222222222222"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Do(team.Request{Op: "verify", Platform: "claude", Native: claudeNative, Secret: "top-secret-claude", Challenge: joinResp.Challenge})
	_ = s.Close()

	// Create local credential file.
	credPath, _ := teamCredentialPath(home, "claude", claudeNative)
	if err := os.MkdirAll(filepath.Dir(credPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credPath, []byte(`{"secret":"top-secret-claude"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte("01234567890123456789012345678901\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Running locally blocks resume.
	teamDashboardInspectClaude = func(string) claudeLocalSessionInfo { return claudeLocalSessionInfo{Running: true, PID: 4321} }
	var launched int
	var lastSessionName string
	var lastInitialPrompt string
	teamDashboardLaunchClaude = func(home, exePath, projectID, projectName, sessionUUID, dir, displayName, sessionName, initialPrompt string, extraArgs []string, isResume bool) error {
		launched++
		lastSessionName = sessionName
		lastInitialPrompt = initialPrompt
		return nil
	}

	var last atomic.Int64
	h := teamDashboardHandler("tok", "127.0.0.1:43127", home, &last)

	// Verify snapshot omits raw native UUID and secrets.
	snapReq := request("GET", "http://127.0.0.1:43127/tok/snapshot", "127.0.0.1:43127", "", true)
	snapRR := httptest.NewRecorder()
	h.ServeHTTP(snapRR, snapReq)
	if snapRR.Code != http.StatusOK {
		t.Fatalf("snapshot status=%d body=%s", snapRR.Code, snapRR.Body.String())
	}
	body := snapRR.Body.String()
	if !strings.Contains(body, `"exe_path"`) {
		t.Fatalf("snapshot missing controls.exe_path for desktop prompt copy: %s", body)
	}
	for _, secret := range []string{claudeNative, joinResp.Self.ID, "top-secret-claude", "top-secret-main", "01234567890123456789012345678901"} {
		if strings.Contains(body, secret) {
			t.Fatalf("snapshot leaked sensitive value %q", secret)
		}
	}

	// Resume while running returns ALREADY_RUNNING.
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/claude/resume", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": createResp.Project,
		"aliases": []string{"dev1"},
	}))
	if !strings.Contains(rr.Body.String(), "ALREADY_RUNNING") || launched != 0 {
		t.Fatalf("expected ALREADY_RUNNING, got %s (launched=%d)", rr.Body.String(), launched)
	}

	// Stopped but no saved dir returns DIR_REQUIRED.
	teamDashboardInspectClaude = func(string) claudeLocalSessionInfo { return claudeLocalSessionInfo{} }
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/claude/resume", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": createResp.Project,
		"aliases": []string{"dev1"},
	}))
	if !strings.Contains(rr.Body.String(), "DIR_REQUIRED") || launched != 0 {
		t.Fatalf("expected DIR_REQUIRED, got %s", rr.Body.String())
	}

	// Save project dir once and registered readable title -> resume passes readable name, not al- code!
	recordTeamWorkspace(home, createResp.Project, "claude", claudeNative, projDir)
	titleDir := filepath.Join(home, "claude-sessions", claudeNative)
	if err := os.MkdirAll(titleDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := saveTeamClaudeTitle(home, claudeNative, "PM助理"); err != nil {
		t.Fatal(err)
	}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/claude/resume", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": createResp.Project,
		"aliases": []string{"dev1"},
	}))
	if launched != 1 || !strings.Contains(rr.Body.String(), `"ok":true`) || lastSessionName != "PM助理" || lastInitialPrompt != "" {
		t.Fatalf("expected resume success with session_name=PM助理 and empty prompt, got %s (launched=%d name=%q prompt=%q)", rr.Body.String(), launched, lastSessionName, lastInitialPrompt)
	}

	// Cooldown prevents immediate duplicate resume.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/claude/resume", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": createResp.Project,
		"aliases": []string{"dev1"},
	}))
	if launched != 1 || !strings.Contains(rr.Body.String(), "COOLDOWN") {
		t.Fatalf("expected COOLDOWN, got %s (launched=%d)", rr.Body.String(), launched)
	}

	// New Claude session uses saved project dir and returns join_prompt.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/claude/new", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project":      createResp.Project,
		"session_name": "发布验收",
		"role":         "release",
	}))
	if launched != 2 || !strings.Contains(rr.Body.String(), "join_prompt") || !strings.Contains(lastInitialPrompt, "team join --project "+createResp.Project) {
		t.Fatalf("expected claude/new success with auto initial join_prompt, got %s (launched=%d prompt=%q)", rr.Body.String(), launched, lastInitialPrompt)
	}
}

func TestTeamDashboardMemberRemoveRequiresNativeConfirmation(t *testing.T) {
	oldConfirm := teamDashboardConfirmAdminRemove
	t.Cleanup(func() { teamDashboardConfirmAdminRemove = oldConfirm })

	home := t.TempDir()
	adminKey := "admin-secret-key-01234567890123456789"
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(adminKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cResp, err := s.Do(team.Request{Op: "create", Project: "RemProj", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "s1", Alias: "lead", Role: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Do(team.Request{Op: "verify", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "s1", Challenge: cResp.Challenge})
	jResp, err := s.Do(team.Request{Op: "join", Project: cResp.Project, Platform: "claude", Native: "22222222-2222-4222-8222-222222222222", Secret: "s2", Alias: "old", Role: "dev", Peer: "al-222222222222"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Do(team.Request{Op: "verify", Platform: "claude", Native: "22222222-2222-4222-8222-222222222222", Secret: "s2", Challenge: jResp.Challenge})

	handler := teamHTTPHandler("disc-secret", teamAdminHandler(s, adminKey, func(ctx context.Context, r team.Request) (team.Response, error) {
		return s.Do(r)
	}))
	srv := httptest.NewServer(handler)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: addr, Secret: "disc-secret"}); err != nil {
		t.Fatal(err)
	}

	var last atomic.Int64
	dash := teamDashboardHandler("tok", "127.0.0.1:43127", home, &last)

	// Preview succeeds.
	pr := httptest.NewRecorder()
	dash.ServeHTTP(pr, postDashboardAPI("http://127.0.0.1:43127/tok/api/member/remove-preview", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": cResp.Project,
		"alias":   "old",
	}))
	var preview struct {
		OK      bool  `json:"ok"`
		Version int64 `json:"version"`
	}
	if err := json.Unmarshal(pr.Body.Bytes(), &preview); err != nil || !preview.OK {
		t.Fatalf("preview failed: %s", pr.Body.String())
	}

	// Cancel in native dialog aborts removal.
	teamDashboardConfirmAdminRemove = func(string, string, string, int64, int64, int64, bool) error {
		return errors.New("cancelled")
	}
	rr := httptest.NewRecorder()
	dash.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/member/remove", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": cResp.Project,
		"alias":   "old",
		"version": preview.Version,
	}))
	if !strings.Contains(rr.Body.String(), `"cancelled":true`) {
		t.Fatalf("expected cancelled response, got %s", rr.Body.String())
	}

	// Confirm in native dialog executes removal.
	teamDashboardConfirmAdminRemove = func(string, string, string, int64, int64, int64, bool) error {
		return nil
	}
	rr = httptest.NewRecorder()
	dash.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/member/remove", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": cResp.Project,
		"alias":   "old",
		"version": preview.Version,
	}))
	if !strings.Contains(rr.Body.String(), `"state":"LEFT"`) {
		t.Fatalf("expected LEFT state after confirmed remove, got %s", rr.Body.String())
	}
}

func TestTeamDashboardMemberRemoveUsesFreshContextAfterSlowDialog(t *testing.T) {
	oldConfirm, oldTimeout := teamDashboardConfirmAdminRemove, teamDashboardRemoveTimeout
	t.Cleanup(func() {
		teamDashboardConfirmAdminRemove = oldConfirm
		teamDashboardRemoveTimeout = oldTimeout
	})
	teamDashboardRemoveTimeout = 150 * time.Millisecond

	home := t.TempDir()
	adminKey := "admin-secret-key-01234567890123456789"
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(adminKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cResp, err := s.Do(team.Request{Op: "create", Project: "SlowRem", Platform: "codex", Native: "11111111-1111-4111-8111-111111111121", Secret: "s1", Alias: "lead", Role: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Do(team.Request{Op: "verify", Platform: "codex", Native: "11111111-1111-4111-8111-111111111121", Secret: "s1", Challenge: cResp.Challenge})
	jResp, err := s.Do(team.Request{Op: "join", Project: cResp.Project, Platform: "codex", Native: "22222222-2222-4222-8222-222222222221", Secret: "s2", Alias: "slow-old", Role: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Do(team.Request{Op: "verify", Platform: "codex", Native: "22222222-2222-4222-8222-222222222221", Secret: "s2", Challenge: jResp.Challenge})

	handler := teamHTTPHandler("disc-secret", teamAdminHandler(s, adminKey, func(ctx context.Context, r team.Request) (team.Response, error) {
		return s.Do(r)
	}))
	srv := httptest.NewServer(handler)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: addr, Secret: "disc-secret"}); err != nil {
		t.Fatal(err)
	}

	var last atomic.Int64
	dash := teamDashboardHandler("tok", "127.0.0.1:43127", home, &last)

	pr := httptest.NewRecorder()
	dash.ServeHTTP(pr, postDashboardAPI("http://127.0.0.1:43127/tok/api/member/remove-preview", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": cResp.Project,
		"alias":   "slow-old",
	}))
	var preview struct {
		OK      bool  `json:"ok"`
		Version int64 `json:"version"`
	}
	if err := json.Unmarshal(pr.Body.Bytes(), &preview); err != nil || !preview.OK {
		t.Fatalf("preview failed: %s", pr.Body.String())
	}

	// Simulate user taking longer than teamDashboardRemoveTimeout to click "Yes".
	teamDashboardConfirmAdminRemove = func(string, string, string, int64, int64, int64, bool) error {
		time.Sleep(250 * time.Millisecond)
		return nil
	}
	rr := httptest.NewRecorder()
	dash.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/member/remove", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": cResp.Project,
		"alias":   "slow-old",
		"version": preview.Version,
	}))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"ok":true`) || !strings.Contains(rr.Body.String(), `"state":"LEFT"`) {
		t.Fatalf("slow dialog remove failed: code=%d body=%s", rr.Code, rr.Body.String())
	}

	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(html)
	if !strings.Contains(src, "try{const response=await fetch") {
		t.Fatal("postControlAPI must guard fetch with try/catch")
	}
	if strings.Contains(src, "innerHTML") {
		t.Fatal("dashboard.html must not use innerHTML")
	}
}

func TestTeamDashboardTakeoverPrepareAndLaunchClaude(t *testing.T) {
	oldInspect, oldLaunch, oldTakeoverInspect := teamDashboardInspectClaude, teamDashboardLaunchClaude, teamTakeoverInspectClaude
	t.Cleanup(func() {
		teamDashboardInspectClaude, teamDashboardLaunchClaude, teamTakeoverInspectClaude = oldInspect, oldLaunch, oldTakeoverInspect
	})

	home := t.TempDir()
	projDir := t.TempDir()
	adminKey := "fedcba9876543210fedcba9876543210"
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(adminKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(home, s)

	const masterNative = "11111111-1111-4111-8111-111111111131"
	const claudeNative = "22222222-2222-4222-8222-222222222231"
	cResp, err := d.handle(context.Background(), team.Request{Op: "create", Project: "DashTakeover", Platform: "codex", Native: masterNative, Secret: "s1", Alias: "lead", Role: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "verify", Project: cResp.Project, Platform: "codex", Native: masterNative, Secret: "s1", Challenge: d.challengeFor("codex", masterNative, "s1")}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "join", Project: cResp.Project, Platform: "claude", Native: claudeNative, Secret: "s2", Alias: "old-dev", Role: "payments"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "verify", Project: cResp.Project, Platform: "claude", Native: claudeNative, Secret: "s2", Challenge: d.challengeFor("claude", claudeNative, "s2")}); err != nil {
		t.Fatal(err)
	}

	handler := teamHTTPHandler("disc-secret", teamAdminHandler(s, adminKey, d.handle))
	srv := httptest.NewServer(handler)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: addr, Secret: "disc-secret"}); err != nil {
		t.Fatal(err)
	}

	var last atomic.Int64
	dash := teamDashboardHandler("tok", "127.0.0.1:43127", home, &last)

	// 1. Running old Claude blocks /api/takeover/prepare.
	teamTakeoverInspectClaude = func(native string) claudeLocalSessionInfo {
		if strings.EqualFold(native, claudeNative) {
			return claudeLocalSessionInfo{Running: true, PID: 7777}
		}
		return claudeLocalSessionInfo{}
	}
	rrBlock := httptest.NewRecorder()
	dash.ServeHTTP(rrBlock, postDashboardAPI("http://127.0.0.1:43127/tok/api/takeover/prepare", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": cResp.Project,
		"alias":   "old-dev",
	}))
	if rrBlock.Code != http.StatusOK || !strings.Contains(rrBlock.Body.String(), `"ok":false`) || !strings.Contains(rrBlock.Body.String(), "仍在运行") {
		t.Fatalf("expected running block from takeover/prepare, got code=%d body=%s", rrBlock.Code, rrBlock.Body.String())
	}

	// 2. Stopped old Claude -> prepare succeeds with zero popup and universal prompt.
	teamTakeoverInspectClaude = func(string) claudeLocalSessionInfo { return claudeLocalSessionInfo{} }
	d.mu.Lock()
	delete(d.presence, teamPresenceKey{project: cResp.Project, alias: "old-dev"})
	d.mu.Unlock()

	rrPrep := httptest.NewRecorder()
	dash.ServeHTTP(rrPrep, postDashboardAPI("http://127.0.0.1:43127/tok/api/takeover/prepare", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": cResp.Project,
		"alias":   "old-dev",
	}))
	var prep struct {
		OK     bool   `json:"ok"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(rrPrep.Body.Bytes(), &prep); err != nil || !prep.OK {
		t.Fatalf("takeover/prepare failed: code=%d body=%s", rrPrep.Code, rrPrep.Body.String())
	}
	for _, want := range []string{"--from '@old-dev'", "@lead", "memory_paths", "previous_session_log"} {
		if !strings.Contains(prep.Prompt, want) {
			t.Fatalf("takeover prompt missing %q: %s", want, prep.Prompt)
		}
	}

	// 3. launch-claude without project dir returns DIR_REQUIRED.
	rrNoDir := httptest.NewRecorder()
	dash.ServeHTTP(rrNoDir, postDashboardAPI("http://127.0.0.1:43127/tok/api/takeover/launch-claude", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": cResp.Project,
		"alias":   "old-dev",
	}))
	if !strings.Contains(rrNoDir.Body.String(), `"code":"DIR_REQUIRED"`) {
		t.Fatalf("expected DIR_REQUIRED without dir, got: %s", rrNoDir.Body.String())
	}

	// 4. After saving project default dir, launch-claude spawns Claude with takeover prompt.
	if err := setProjectWorkspace(home, cResp.Project, projDir); err != nil {
		t.Fatal(err)
	}
	var launchedDir, launchedPrompt string
	teamDashboardLaunchClaude = func(home, exePath, projectID, projectName, sessionUUID, dir, displayName, sessionName, initialPrompt string, extraArgs []string, isResume bool) error {
		launchedDir = dir
		launchedPrompt = initialPrompt
		return nil
	}
	rrLaunch := httptest.NewRecorder()
	dash.ServeHTTP(rrLaunch, postDashboardAPI("http://127.0.0.1:43127/tok/api/takeover/launch-claude", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": cResp.Project,
		"alias":   "old-dev",
	}))
	if rrLaunch.Code != http.StatusOK || !strings.Contains(rrLaunch.Body.String(), `"ok":true`) || launchedDir != projDir || !strings.Contains(launchedPrompt, "--from '@old-dev'") {
		t.Fatalf("takeover/launch-claude failed: code=%d body=%s dir=%q", rrLaunch.Code, rrLaunch.Body.String(), launchedDir)
	}
}
