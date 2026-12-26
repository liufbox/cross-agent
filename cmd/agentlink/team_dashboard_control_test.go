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

	handler := teamHTTPHandler("disc-secret", teamAdminHandler(s, adminKey, newTeamDispatch(home, s).handle))
	srv := httptest.NewServer(handler)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: addr, Secret: "disc-secret"}); err != nil {
		t.Fatal(err)
	}

	var last atomic.Int64
	dash := teamDashboardHandler("tok", "127.0.0.1:43127", home, &last)

	// Preview succeeds.
	claudeDir := filepath.Join(home, "claude-sessions", "22222222-2222-4222-8222-222222222222")
	if err := os.MkdirAll(claudeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := saveTeamClaudeTitle(home, "22222222-2222-4222-8222-222222222222", "业务2"); err != nil {
		t.Fatal(err)
	}
	pr := httptest.NewRecorder()
	dash.ServeHTTP(pr, postDashboardAPI("http://127.0.0.1:43127/tok/api/member/remove-preview", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": cResp.Project,
		"alias":   "old",
	}))
	var preview struct {
		OK          bool   `json:"ok"`
		Version     int64  `json:"version"`
		SessionName string `json:"session_name"`
	}
	if err := json.Unmarshal(pr.Body.Bytes(), &preview); err != nil || !preview.OK {
		t.Fatalf("preview failed: %s", pr.Body.String())
	}
	if preview.SessionName != "业务2" {
		t.Fatalf("expected preview session_name=业务2, got %q (body=%s)", preview.SessionName, pr.Body.String())
	}

	// Cancel in native dialog aborts removal and receives human-readable target name.
	var gotConfirmTarget string
	teamDashboardConfirmAdminRemove = func(_ string, target string, _ string, _ int64, _ int64, _ int64, _ bool) error {
		gotConfirmTarget = target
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
	if gotConfirmTarget != "业务2 (@old)" {
		t.Fatalf("expected confirm target '业务2 (@old)', got %q", gotConfirmTarget)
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

	handler := teamHTTPHandler("disc-secret", teamAdminHandler(s, adminKey, newTeamDispatch(home, s).handle))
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

func TestFormatTakeoverLeaseRemaining(t *testing.T) {
	cases := []struct {
		sec  int64
		want string
	}{
		{-5, "1 秒"},
		{0, "1 秒"},
		{1, "1 秒"},
		{45, "45 秒"},
		{60, "1 分钟"},
		{120, "2 分钟"},
		{425, "7 分 5 秒"},
	}
	for _, tc := range cases {
		if got := formatTakeoverLeaseRemaining(tc.sec); got != tc.want {
			t.Errorf("formatTakeoverLeaseRemaining(%d) = %q, want %q", tc.sec, got, tc.want)
		}
	}
}

func TestTeamDashboardTakeoverActiveLeaseReleaseFlow(t *testing.T) {
	oldInspect, oldLaunch := teamDashboardInspectClaude, teamDashboardLaunchClaude
	t.Cleanup(func() {
		teamDashboardInspectClaude, teamDashboardLaunchClaude = oldInspect, oldLaunch
	})

	home := t.TempDir()
	projDir := t.TempDir()
	const projectID = "33333333-3333-4333-8333-333333333333"
	const adminKey = "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(adminKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := setProjectWorkspace(home, projectID, projDir); err != nil {
		t.Fatal(err)
	}

	var authorizeCalls atomic.Int32
	var lastAuthorizeRelease atomic.Bool
	var previewMode atomic.Value
	previewMode.Store("attempted")

	mockAdmin := func(ctx context.Context, req team.Request) (team.Response, error) {
		switch req.Op {
		case "admin-session-takeover-preview":
			mode, _ := previewMode.Load().(string)
			if mode == "claimed" {
				return team.Response{
					SessionTakeoverPreview: &team.SessionTakeoverPreview{
						Project:                     projectID,
						FromAlias:                   "old-dev",
						FromPlatform:                "claude",
						CanTakeover:                 false,
						BlockReason:                 "ACTIVE_DELIVERY_LEASE",
						ActiveLeaseCount:            1,
						ActiveClaimedLeaseCount:     1,
						ActiveLeaseRemainingSeconds: 45,
						CanReleaseAttemptedLease:    false,
					},
				}, nil
			}
			return team.Response{
				SessionTakeoverPreview: &team.SessionTakeoverPreview{
					Project:                     projectID,
					FromAlias:                   "old-dev",
					FromPlatform:                "claude",
					FromRole:                    "payments",
					MasterAlias:                 "lead",
					UnsettledCount:              2,
					WorkingDir:                  projDir,
					CanTakeover:                 false,
					BlockReason:                 "ACTIVE_DELIVERY_LEASE",
					ActiveLeaseCount:            1,
					ActiveAttemptedLeaseCount:   1,
					ActiveLeaseRemainingSeconds: 425,
					CanReleaseAttemptedLease:    true,
				},
			}, nil
		case "admin-session-takeover-authorize":
			authorizeCalls.Add(1)
			lastAuthorizeRelease.Store(req.ReleaseAttemptedLease)
			if !req.ReleaseAttemptedLease {
				return team.Response{}, errors.New("ACTIVE_DELIVERY_LEASE")
			}
			return team.Response{
				SessionTakeoverPreview: &team.SessionTakeoverPreview{
					Project:         projectID,
					FromAlias:       "old-dev",
					FromPlatform:    "claude",
					FromRole:        "payments",
					MasterAlias:     "lead",
					UnsettledCount:  2,
					WorkingDir:      projDir,
					CanTakeover:     true,
					AuthorizedUntil: 1900001800,
				},
			}, nil
		default:
			return team.Response{}, errors.New("unexpected op: " + req.Op)
		}
	}

	srv := httptest.NewServer(teamHTTPHandler("disc-secret", teamAdminHandler(nil, adminKey, mockAdmin)))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: addr, Secret: "disc-secret"}); err != nil {
		t.Fatal(err)
	}

	var last atomic.Int64
	dash := teamDashboardHandler("tok", "127.0.0.1:43127", home, &last)

	// 1. First POST without release_attempted_lease returns block metadata and Chinese countdown.
	rr1 := httptest.NewRecorder()
	dash.ServeHTTP(rr1, postDashboardAPI("http://127.0.0.1:43127/tok/api/takeover/prepare", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": projectID,
		"alias":   "old-dev",
	}))
	var blockResp struct {
		OK                        bool   `json:"ok"`
		Code                      string `json:"code"`
		Error                     string `json:"error"`
		ActiveLeaseCount          int    `json:"active_lease_count"`
		ActiveAttemptedLeaseCount int    `json:"active_attempted_lease_count"`
		ActiveClaimedLeaseCount   int    `json:"active_claimed_lease_count"`
		LeaseRemainingSeconds     int64  `json:"lease_remaining_seconds"`
		CanReleaseAttemptedLease  bool   `json:"can_release_attempted_lease"`
	}
	if err := json.Unmarshal(rr1.Body.Bytes(), &blockResp); err != nil {
		t.Fatalf("decode blockResp failed: %v body=%s", err, rr1.Body.String())
	}
	if blockResp.OK || blockResp.Code != "ACTIVE_DELIVERY_LEASE" || !blockResp.CanReleaseAttemptedLease ||
		blockResp.ActiveLeaseCount != 1 || blockResp.ActiveAttemptedLeaseCount != 1 || blockResp.ActiveClaimedLeaseCount != 0 ||
		blockResp.LeaseRemainingSeconds != 425 || !strings.Contains(blockResp.Error, "7 分 5 秒") {
		t.Fatalf("unexpected blockResp: %+v", blockResp)
	}
	if authorizeCalls.Load() != 0 {
		t.Fatalf("expected 0 authorize calls before explicit release confirmation, got %d", authorizeCalls.Load())
	}

	// 2. Second POST with release_attempted_lease: true forwards flag to authorize and returns prompt.
	rr2 := httptest.NewRecorder()
	dash.ServeHTTP(rr2, postDashboardAPI("http://127.0.0.1:43127/tok/api/takeover/prepare", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project":                 projectID,
		"alias":                   "old-dev",
		"release_attempted_lease": true,
	}))
	var okResp struct {
		OK     bool   `json:"ok"`
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(rr2.Body.Bytes(), &okResp); err != nil || !okResp.OK || !strings.Contains(okResp.Prompt, "--from '@old-dev'") {
		t.Fatalf("expected ok response with prompt, got code=%d body=%s", rr2.Code, rr2.Body.String())
	}
	if authorizeCalls.Load() != 1 || !lastAuthorizeRelease.Load() {
		t.Fatalf("expected authorize called once with ReleaseAttemptedLease=true, got calls=%d flag=%v", authorizeCalls.Load(), lastAuthorizeRelease.Load())
	}

	// 3. CLAIMED lease remains non-releasable even when release_attempted_lease is true.
	previewMode.Store("claimed")
	rr3 := httptest.NewRecorder()
	dash.ServeHTTP(rr3, postDashboardAPI("http://127.0.0.1:43127/tok/api/takeover/launch-claude", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project":                 projectID,
		"alias":                   "old-dev",
		"release_attempted_lease": true,
	}))
	var claimedResp struct {
		OK                       bool   `json:"ok"`
		Code                     string `json:"code"`
		Error                    string `json:"error"`
		ActiveClaimedLeaseCount  int    `json:"active_claimed_lease_count"`
		LeaseRemainingSeconds    int64  `json:"lease_remaining_seconds"`
		CanReleaseAttemptedLease bool   `json:"can_release_attempted_lease"`
	}
	if err := json.Unmarshal(rr3.Body.Bytes(), &claimedResp); err != nil {
		t.Fatalf("decode claimedResp failed: %v body=%s", err, rr3.Body.String())
	}
	if claimedResp.OK || claimedResp.Code != "ACTIVE_DELIVERY_LEASE" || claimedResp.CanReleaseAttemptedLease ||
		claimedResp.ActiveClaimedLeaseCount != 1 || claimedResp.LeaseRemainingSeconds != 45 ||
		!strings.Contains(claimedResp.Error, "45 秒") {
		t.Fatalf("unexpected claimedResp: %+v", claimedResp)
	}
	if authorizeCalls.Load() != 1 {
		t.Fatalf("claimed lease must not call authorize, got %d", authorizeCalls.Load())
	}

	// 4. Verify dashboard.html contracts for lease release modal.
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(html)
	if strings.Contains(src, "innerHTML") {
		t.Fatal("dashboard.html must not use innerHTML")
	}
	if got := strings.Count(src, "sessionNameDisplay(m)"); got != 3 {
		t.Fatalf("sessionNameDisplay(m) count = %d, want 3", got)
	}
	for _, want := range []string{"release_attempted_lease", "takeover-lease"} {
		if !strings.Contains(src, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
}

func TestTeamDashboardTakeoverFixesAndContracts(t *testing.T) {
	// 1. Verify buildDashboardTakeoverPrompt emits --target (never --to).
	prompt := buildDashboardTakeoverPrompt(`C:\agentlink.exe`, "33333333-3333-4333-8333-333333333333", "old-dev", "claude", "dev", "lead", `C:\repo`, "main", 2, false)
	if !strings.Contains(prompt, "--target '@lead'") {
		t.Fatalf("buildDashboardTakeoverPrompt must emit --target '@lead', got: %s", prompt)
	}
	if strings.Contains(prompt, " --to ") || strings.Contains(prompt, "--to '@") {
		t.Fatalf("buildDashboardTakeoverPrompt must not emit --to, got: %s", prompt)
	}

	// 2. Verify launch-claude returns DIR_REQUIRED with zero authorize calls when no directory is configured.
	home := t.TempDir()
	const projectID = "44444444-4444-4444-8444-444444444444"
	const adminKey = "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(adminKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var authorizeCalls atomic.Int32
	mockAdmin := func(ctx context.Context, req team.Request) (team.Response, error) {
		switch req.Op {
		case "admin-session-takeover-preview":
			return team.Response{
				SessionTakeoverPreview: &team.SessionTakeoverPreview{
					Project:                     projectID,
					FromAlias:                   "old-dev",
					FromPlatform:                "claude",
					FromRole:                    "payments",
					MasterAlias:                 "lead",
					UnsettledCount:              1,
					CanTakeover:                 false,
					BlockReason:                 "ACTIVE_DELIVERY_LEASE",
					ActiveLeaseCount:            1,
					ActiveAttemptedLeaseCount:   1,
					ActiveLeaseRemainingSeconds: 300,
					CanReleaseAttemptedLease:    true,
				},
			}, nil
		case "admin-session-takeover-authorize":
			authorizeCalls.Add(1)
			return team.Response{}, errors.New("authorize must not be called when DIR_REQUIRED")
		default:
			return team.Response{}, errors.New("unexpected op: " + req.Op)
		}
	}
	srv := httptest.NewServer(teamHTTPHandler("disc-secret", teamAdminHandler(nil, adminKey, mockAdmin)))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: addr, Secret: "disc-secret"}); err != nil {
		t.Fatal(err)
	}
	var last atomic.Int64
	dash := teamDashboardHandler("tok", "127.0.0.1:43127", home, &last)
	rr := httptest.NewRecorder()
	dash.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/takeover/launch-claude", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project":                 projectID,
		"alias":                   "old-dev",
		"release_attempted_lease": true,
	}))
	if !strings.Contains(rr.Body.String(), `"code":"DIR_REQUIRED"`) {
		t.Fatalf("expected DIR_REQUIRED without dir, got: %s", rr.Body.String())
	}
	if authorizeCalls.Load() != 0 {
		t.Fatalf("expected 0 authorize calls when DIR_REQUIRED, got %d", authorizeCalls.Load())
	}

	// 3. Verify dashboard.html takeover-lease handler and historicalUnknownCloseoutPrompt.
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(html)
	if strings.Contains(src, "innerHTML") {
		t.Fatal("dashboard.html must not use innerHTML")
	}
	if got := strings.Count(src, "sessionNameDisplay(m)"); got != 3 {
		t.Fatalf("sessionNameDisplay(m) count = %d, want 3", got)
	}
	leaseIdx := strings.Index(src, "if(state.ctrlPanel==='takeover-lease'){")
	if leaseIdx < 0 {
		t.Fatal("dashboard.html missing takeover-lease handler")
	}
	leaseEnd := leaseIdx + 1200
	if leaseEnd > len(src) {
		leaseEnd = len(src)
	}
	leaseBlock := src[leaseIdx:leaseEnd]
	callIdx := strings.Index(leaseBlock, "triggerLaunchClaudeTakeover(")
	if callIdx < 0 {
		t.Fatal("takeover-lease block missing triggerLaunchClaudeTakeover call")
	}
	beforeCall := leaseBlock[:callIdx]
	if strings.Contains(beforeCall, "confirmBtn.disabled=true") {
		t.Fatalf("takeover-lease handler must not set confirmBtn.disabled=true before calling takeover triggers")
	}
	if strings.Contains(src, "仅供原发件人或主控使用") {
		t.Fatal("historicalUnknownCloseoutPrompt still contains misleading text '仅供原发件人或主控使用'")
	}
	if !strings.Contains(src, "仅供原发件人使用（仅原发件人可执行 team close-unknown；收件人请按原编号核对）") {
		t.Fatal("historicalUnknownCloseoutPrompt missing corrected sender-only guidance")
	}
}

func TestTeamDashboardControlsHumanWaitAndUIContract(t *testing.T) {
	oldInspectClaude, oldInspectHW := teamDashboardInspectClaude, teamDashboardInspectHumanWait
	t.Cleanup(func() {
		teamDashboardInspectClaude = oldInspectClaude
		teamDashboardInspectHumanWait = oldInspectHW
	})

	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	const (
		codexNative  = "11111111-1111-4111-8111-111111111141"
		claudeNative = "22222222-2222-4222-8222-222222222241"
		agyNative    = "33333333-3333-4333-8333-333333333341"
	)
	cResp, err := s.Do(team.Request{Op: "create", Project: "HumanWaitProj", Platform: "codex", Native: codexNative, Secret: "s1", Alias: "lead", Role: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Platform: "codex", Native: codexNative, Secret: "s1", Challenge: cResp.Challenge}); err != nil {
		t.Fatal(err)
	}
	jClaude, err := s.Do(team.Request{Op: "join", Project: cResp.Project, Platform: "claude", Native: claudeNative, Secret: "s2", Alias: "claude-dev", Role: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Platform: "claude", Native: claudeNative, Secret: "s2", Challenge: jClaude.Challenge}); err != nil {
		t.Fatal(err)
	}
	jAgy, err := s.Do(team.Request{Op: "join", Project: cResp.Project, Platform: "antigravity", Native: agyNative, Secret: "s3", Alias: "agy-dev", Role: "qa"})
	if err != nil {
		t.Fatal(err)
	}
	ctrlID, err := s.BeginAGYChallenge(jAgy.Self.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctrlMsg, err := s.Do(team.Request{Op: "inbox", Platform: "antigravity", Native: agyNative, Secret: "s3", ID: ctrlID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Platform: "antigravity", Native: agyNative, Secret: "s3", Challenge: ctrlMsg.Challenge}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	teamDashboardInspectClaude = func(native string) claudeLocalSessionInfo {
		if strings.EqualFold(native, claudeNative) {
			return claudeLocalSessionInfo{Running: true, PID: 9876}
		}
		return claudeLocalSessionInfo{}
	}
	var gotClaudeAlive bool
	teamDashboardInspectHumanWait = func(platform, native string, claudeAlive bool, now time.Time) memberHumanWaitState {
		switch native {
		case codexNative:
			return memberHumanWaitState{Waiting: true, Kind: "request_user_input", Since: 1900000100}
		case claudeNative:
			gotClaudeAlive = claudeAlive
			return memberHumanWaitState{Waiting: true, Kind: "ask_user_question", Since: 1900000200}
		default:
			return memberHumanWaitState{}
		}
	}

	snap := teamDashboardSnapshot{
		Projects: []team.DashboardProject{
			{
				Project: cResp.Project,
				Name:    "HumanWaitProj",
				Members: []team.DashboardMember{
					{ID: cResp.Self.ID, Alias: "lead", Platform: "codex", State: "READY", Main: true},
					{ID: jClaude.Self.ID, Alias: "claude-dev", Platform: "claude", State: "READY"},
					{ID: jAgy.Self.ID, Alias: "agy-dev", Platform: "antigravity", State: "READY"},
				},
			},
		},
	}

	controls := buildTeamDashboardControls(context.Background(), home, snap)
	if !gotClaudeAlive {
		t.Fatal("expected claudeAlive=true when local Claude process is running")
	}

	leadMC := controls.Members[dashboardControlMemberKey(cResp.Project, "lead")]
	if !leadMC.AwaitingHuman || leadMC.AwaitingHumanKind != "request_user_input" || leadMC.AwaitingHumanSince != 1900000100 {
		t.Fatalf("unexpected lead human-wait control: %+v", leadMC)
	}
	claudeMC := controls.Members[dashboardControlMemberKey(cResp.Project, "claude-dev")]
	if !claudeMC.AwaitingHuman || claudeMC.AwaitingHumanKind != "ask_user_question" || claudeMC.AwaitingHumanSince != 1900000200 {
		t.Fatalf("unexpected claude-dev human-wait control: %+v", claudeMC)
	}
	agyMC := controls.Members[dashboardControlMemberKey(cResp.Project, "agy-dev")]
	if agyMC.AwaitingHuman || agyMC.AwaitingHumanKind != "" || agyMC.AwaitingHumanSince != 0 {
		t.Fatalf("expected agy-dev not waiting for human, got: %+v", agyMC)
	}
	rawAgy, err := json.Marshal(agyMC)
	if err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{"awaiting_human", "awaiting_human_kind", "awaiting_human_since"} {
		if strings.Contains(string(rawAgy), omitted) {
			t.Errorf("non-waiting member JSON must omit %q, got %s", omitted, string(rawAgy))
		}
	}

	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(html)
	if got := strings.Count(src, "innerHTML"); got != 0 {
		t.Fatalf("dashboard.html innerHTML count = %d, want 0", got)
	}
	if got := strings.Count(src, "sessionNameDisplay(m)"); got != 3 {
		t.Fatalf("dashboard.html sessionNameDisplay(m) count = %d, want 3", got)
	}
	for _, want := range []string{"awaiting_human", "等待人工确认", ".human-wait-badge", "function memberRefLabel(", "移出成员 ${rmLabel}", "释放 ${memberRefLabel(p,tl.alias)}", "memberRefLabel(p,t.owner_alias)", "memberRefLabel(p,x.m)"} {
		if !strings.Contains(src, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
}
