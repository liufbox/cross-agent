package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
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

func TestTeamDashboardRoutesRequireLocalRequestAndHeaders(t *testing.T) {
	oldNow := teamDashboardNow
	teamDashboardNow = func() time.Time { return time.Unix(1_900_000_000, 0) }
	t.Cleanup(func() { teamDashboardNow = oldNow })
	var last atomic.Int64
	handler := teamDashboardHandler("secret-token", "127.0.0.1:43127", t.TempDir(), &last)
	for name, req := range map[string]*http.Request{
		"wrong host":   request("GET", "http://127.0.0.1:43128/secret-token/", "127.0.0.1:43128", "", false),
		"wrong origin": request("GET", "http://127.0.0.1:43127/secret-token/", "127.0.0.1:43127", "http://evil.example", false),
		"write method": request("POST", "http://127.0.0.1:43127/secret-token/", "127.0.0.1:43127", "", false),
		"unknown path": request("GET", "http://127.0.0.1:43127/not-secret/", "127.0.0.1:43127", "", false),
	} {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code == http.StatusOK {
			t.Errorf("%s received success", name)
		}
	}
	missingHeader := request("GET", "http://127.0.0.1:43127/secret-token/snapshot", "127.0.0.1:43127", "", false)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, missingHeader)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("snapshot without request header status=%d", rr.Code)
	}
	if rr.Header().Get("Cache-Control") != "no-store" || rr.Header().Get("Referrer-Policy") != "no-referrer" || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers: %#v", rr.Header())
	}
	if last.Load() != 0 {
		t.Fatal("rejected request extended dashboard lifetime")
	}
}

func TestApplyTeamDashboardPresenceStatusBoundariesAndEvidence(t *testing.T) {
	now := int64(1_900_000_000)
	projects := []team.DashboardProject{{Project: "p1", Members: []team.DashboardMember{
		{Alias: "channel", Platform: "claude", State: "READY"},
		{Alias: "stale", Platform: "claude", State: "READY"},
		{Alias: "active-contact", Platform: "codex", State: "READY"},
		{Alias: "active-activity", Platform: "codex", State: "READY", LastActivity: now - 900},
		{Alias: "unknown", Platform: "claude", State: "READY"},
		{Alias: "pending", Platform: "claude", State: "PENDING"},
		{Alias: "unregistered", Platform: "claude", State: "INVITED"},
		{Alias: "future", Platform: "claude", State: "READY", LastActivity: now + 1},
		{Alias: "too-old", Platform: "codex", State: "READY", LastActivity: now - 7201},
	}}}
	presence := []team.Presence{
		{Project: "p1", Alias: "channel", LastChannel: now - 60, LastContact: now + 10},
		{Project: "p1", Alias: "stale", LastChannel: now - 7200},
		{Project: "p1", Alias: "active-contact", LastContact: now - 900, LastChannel: now - 30},
		{Project: "p1", Alias: "unknown", LastChannel: now - 7201, LastContact: now - 7201},
		{Project: "p1", Alias: "pending", LastChannel: now, LastContact: now},
		{Project: "p1", Alias: "future", LastContact: now + 1},
		{Project: "p1", Alias: "too-old", LastContact: now - 7201},
	}
	applyTeamDashboardPresence(projects, presence, now)
	want := map[string]string{"channel": "CHANNEL", "stale": "STALE", "active-contact": "ACTIVE", "active-activity": "ACTIVE", "unknown": "UNKNOWN", "pending": "PENDING", "unregistered": "UNKNOWN", "future": "UNKNOWN", "too-old": "UNKNOWN"}
	for _, member := range projects[0].Members {
		if member.SessionStatus != want[member.Alias] {
			t.Errorf("%s status=%q want %q", member.Alias, member.SessionStatus, want[member.Alias])
		}
		if member.Alias == "channel" && member.LastContact != 0 {
			t.Errorf("future contact was retained: %d", member.LastContact)
		}
		if member.Alias == "active-contact" && member.LastChannel != 0 {
			t.Errorf("non-Claude channel was retained: %d", member.LastChannel)
		}
	}
}

func TestTeamDashboardPresenceJoinsByProjectAliasAndKeepsOptionalFailures(t *testing.T) {
	oldProbe, oldDisk, oldRead, oldConfig, oldNow := teamMonitorProbeService, teamMonitorDiskAvailable, teamDashboardRead, teamMonitorUserConfigDir, teamDashboardNow
	t.Cleanup(func() {
		teamMonitorProbeService, teamMonitorDiskAvailable, teamDashboardRead, teamMonitorUserConfigDir, teamDashboardNow = oldProbe, oldDisk, oldRead, oldConfig, oldNow
	})
	config := t.TempDir()
	teamMonitorUserConfigDir = func() (string, error) { return config, nil }
	teamMonitorProbeService = func(context.Context, string) error { return nil }
	teamMonitorDiskAvailable = func(string) (uint64, error) { return teamRecommendedFree + 1, nil }
	teamDashboardNow = func() time.Time { return time.Unix(1_900_000_000, 0) }
	teamDashboardRead = func(context.Context, string) ([]team.DashboardProject, error) {
		return []team.DashboardProject{
			{Project: "uuid-a", Members: []team.DashboardMember{{Alias: "same", Platform: "claude", State: "READY"}}},
			{Project: "uuid-b", Members: []team.DashboardMember{{Alias: "same", Platform: "claude", State: "READY"}}},
		}, nil
	}
	server := presenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == teamLanLocalPath {
			http.NotFound(w, r)
			return
		}
		var request team.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if request.Op == "handshake" {
			_ = json.NewEncoder(w).Encode(team.Response{Version: teamProtocolVersion, Challenge: teamHandshakeServerMAC("test-secret", request.Challenge)})
			return
		}
		if request.Op != "dashboard-presence" || r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Errorf("unexpected presence request: op=%q auth=%q", request.Op, r.Header.Get("Authorization"))
			return
		}
		_ = json.NewEncoder(w).Encode(team.Response{State: "READY", Presence: []team.Presence{{Project: "uuid-a", Alias: "same", LastChannel: 1_900_000_000}}})
	})
	home := t.TempDir()
	writePresenceDiscovery(t, home, strings.TrimPrefix(server.URL, "http://"))
	snapshot, err := readTeamDashboardSnapshot(context.Background(), home, time.Unix(1_899_999_950, 0))
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.PresenceOK || snapshot.Now != 1_900_000_000 || snapshot.Projects[0].Members[0].SessionStatus != "CHANNEL" || snapshot.Projects[1].Members[0].SessionStatus != "UNKNOWN" {
		t.Fatalf("project-scoped presence merge failed: %#v", snapshot)
	}

	// Old servers reject the optional operation; dashboard snapshot remains available.
	unsupported := presenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		var request team.Request
		_ = json.NewDecoder(r.Body).Decode(&request)
		if request.Op == "handshake" {
			_ = json.NewEncoder(w).Encode(team.Response{Challenge: teamHandshakeServerMAC("test-secret", request.Challenge)})
			return
		}
		http.NotFound(w, r)
	})
	writePresenceDiscovery(t, home, strings.TrimPrefix(unsupported.URL, "http://"))
	snapshot, err = readTeamDashboardSnapshot(context.Background(), home, time.Unix(1_899_999_950, 0))
	if err != nil || snapshot.PresenceOK || len(snapshot.Projects) != 2 {
		t.Fatalf("unsupported optional operation broke snapshot: err=%v snapshot=%#v", err, snapshot)
	}

	teamMonitorProbeService = func(context.Context, string) error { return errors.New("service down") }
	snapshot, err = readTeamDashboardSnapshot(context.Background(), t.TempDir(), time.Unix(1_899_999_950, 0))
	if err != nil || snapshot.PresenceOK || len(snapshot.Projects) != 2 {
		t.Fatalf("service outage broke snapshot: err=%v snapshot=%#v", err, snapshot)
	}
}

func presenceTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func TestTeamLegacyHandshakeNeverReceivesBusinessRequest(t *testing.T) {
	home := t.TempDir()
	legacy := presenceTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		var req team.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Op != "handshake" {
			t.Errorf("unexpected request on old service: %s", req.Op)
			return
		}
		_ = json.NewEncoder(w).Encode(team.Response{State: "VERIFIED", Challenge: teamHandshakeServerMAC("test-secret", req.Challenge)})
	})
	writePresenceDiscovery(t, home, strings.TrimPrefix(legacy.URL, "http://"))
	if _, err := teamCall(context.Background(), home, team.Request{Op: "join", Secret: "must-not-send"}); !errors.Is(err, errTeamIncompatible) {
		t.Fatalf("expected compatibility error, got %v", err)
	}
	report := collectTeamMonitorReport(context.Background(), home, time.Now())
	if report.ServiceCompatible == nil || *report.ServiceCompatible {
		t.Fatal("did not flag old service")
	}
}

func writePresenceDiscovery(t *testing.T, home, address string) {
	t.Helper()
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(teamDiscovery{Address: address, Secret: "test-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, teamDiscoveryName), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestTeamDashboardSnapshotKeepsServiceFailureAndSanitizesDBError(t *testing.T) {
	oldProbe, oldDisk, oldRead, oldConfig := teamMonitorProbeService, teamMonitorDiskAvailable, teamDashboardRead, teamMonitorUserConfigDir
	config := t.TempDir()
	teamMonitorUserConfigDir = func() (string, error) { return config, nil }
	t.Cleanup(func() {
		teamMonitorProbeService, teamMonitorDiskAvailable, teamDashboardRead, teamMonitorUserConfigDir = oldProbe, oldDisk, oldRead, oldConfig
	})
	if err := os.MkdirAll(filepath.Join(config, "AgentLink"), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	home := t.TempDir()
	if err := touchTeamMonitorHeartbeat(home, now); err != nil {
		t.Fatal(err)
	}
	channelState, err := loadTeamMonitorChannelState(home)
	if err != nil {
		t.Fatal(err)
	}
	unknown := teamMonitorTransition{Event: "ALERT", Issue: teamMonitorIssue{Code: "UNKNOWN", Project: "8e449f93-864f-47c0-bcf5-4fcfd0d9c593", Count: 1}}
	service := teamMonitorTransition{Event: "ALERT", Issue: teamMonitorIssue{Code: "SERVICE_UNAVAILABLE", Count: 1}}
	channelState.enqueue([]teamMonitorTransition{unknown, service})
	if len(channelState.NotifyPending) != 1 || channelState.NotifyPending[0] != service {
		t.Fatalf("dashboard state should keep only allowed alerts for notification: %#v", channelState.NotifyPending)
	}
	if err := channelState.persist(); err != nil {
		t.Fatal(err)
	}
	teamMonitorProbeService = func(context.Context, string) error { return errors.New("secret endpoint") }
	teamMonitorDiskAvailable = func(string) (uint64, error) { return teamRecommendedFree + 1, nil }
	teamDashboardRead = func(context.Context, string) ([]team.DashboardProject, error) {
		return []team.DashboardProject{{Project: "p-123", Name: "sample", Members: []team.DashboardMember{{Alias: "worker", Platform: "codex", Role: "review", State: "READY", Main: true}}}}, nil
	}
	snapshot, err := readTeamDashboardSnapshot(context.Background(), home, now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ServiceOK || !snapshot.WatchOK || snapshot.DiskFreeBytes < 0 || len(snapshot.Projects) != 1 || len(snapshot.Issues) != 3 || !containsString(snapshot.Issues, "SERVICE_UNAVAILABLE") || !containsString(snapshot.Issues, "ALERT_LOG_FAILED") || !containsString(snapshot.Issues, "ALERT_NOTIFY_FAILED") {
		t.Fatalf("snapshot does not preserve local data and safe issues: %#v", snapshot)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"secret endpoint", "native_id", `"secret"`} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("private data leaked: %s", encoded)
		}
	}
	teamDashboardRead = func(context.Context, string) ([]team.DashboardProject, error) {
		return nil, errors.New("sensitive filesystem path")
	}
	last := &atomic.Int64{}
	handler := teamDashboardHandler("token", "127.0.0.1:43128", t.TempDir(), last)
	req := request("GET", "http://127.0.0.1:43128/token/snapshot", "127.0.0.1:43128", "", true)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable || strings.Contains(rr.Body.String(), "sensitive filesystem path") || !strings.Contains(rr.Body.String(), "local dashboard data unavailable") {
		t.Fatalf("unsafe database error response: code=%d body=%q", rr.Code, rr.Body.String())
	}
}

func TestTeamDashboardSnapshotRequiresHeaderAndServesEmbeddedPage(t *testing.T) {
	var last atomic.Int64
	handler := teamDashboardHandler("short-token", "127.0.0.1:43129", t.TempDir(), &last)
	pageReq := request("GET", "http://127.0.0.1:43129/short-token/", "127.0.0.1:43129", "http://127.0.0.1:43129", false)
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, pageReq)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "AgentLink") || !strings.Contains(page.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("embedded page status=%d headers=%#v", page.Code, page.Header())
	}
	if teamDashboardIdle != 24*time.Hour {
		t.Fatalf("teamDashboardIdle = %v, want 24h", teamDashboardIdle)
	}
	for _, want := range []string{"24 小时无访问", "重试连接", "AgentLink 项目看板", "ctrl-modal", "quick-action-bar", "member-search", "离线可恢复", "有异常", "agentlink.dashboard.prefs.v1", "detail-backdrop", "设置项目默认根目录", "本机弹窗选择", "复制设为主控提示", "setMainMemberPrompt", "主控代次"} {
		if !strings.Contains(page.Body.String(), want) {
			t.Fatalf("embedded dashboard page missing %q", want)
		}
	}
	if strings.Contains(page.Body.String(), "innerHTML") {
		t.Fatal("embedded dashboard page must not use innerHTML")
	}
	if !strings.Contains(page.Body.String(), `id="task-group-filter"`) {
		t.Fatal("embedded dashboard page must include task group filter")
	}
	if got := strings.Count(page.Body.String(), "sessionNameDisplay(m)"); got != 3 {
		t.Fatalf("expected exactly 3 occurrences of sessionNameDisplay(m), got %d", got)
	}
	base := time.Unix(2000, 0)
	if !teamDashboardExpired(base.Add(teamDashboardIdle), base.UnixNano()) || teamDashboardExpired(base.Add(teamDashboardIdle-time.Nanosecond), base.UnixNano()) {
		t.Fatal("dashboard idle expiry boundary is incorrect")
	}
}

func TestTeamDashboardSnapshotTimesOutWithoutExposingError(t *testing.T) {
	oldRead, oldTimeout := teamDashboardRead, teamDashboardReadTimeout
	teamDashboardReadTimeout = 10 * time.Millisecond
	teamDashboardRead = func(ctx context.Context, _ string) ([]team.DashboardProject, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	t.Cleanup(func() { teamDashboardRead, teamDashboardReadTimeout = oldRead, oldTimeout })
	var last atomic.Int64
	handler := teamDashboardHandler("token", "127.0.0.1:43130", t.TempDir(), &last)
	req := request("GET", "http://127.0.0.1:43130/token/snapshot", "127.0.0.1:43130", "", true)
	rr := httptest.NewRecorder()
	started := time.Now()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable || time.Since(started) > time.Second || strings.Contains(rr.Body.String(), "context deadline") {
		t.Fatalf("timeout response code=%d elapsed=%s body=%q", rr.Code, time.Since(started), rr.Body.String())
	}
}

func TestTeamDashboardNoOpenPrintsURLAndStopsOnContext(t *testing.T) {
	home := filepath.Join(t.TempDir(), "team-data")
	t.Setenv("AGENTLINK_HOME", home)
	oldRead := teamDashboardRead
	teamDashboardRead = func(context.Context, string) ([]team.DashboardProject, error) { return nil, nil }
	t.Cleanup(func() { teamDashboardRead = oldRead })
	stdout := make(chan string, 1)
	cmd := &command{stdout: dashboardOutputChannel(stdout), stderr: io.Discard}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- cmd.teamDashboard(ctx, []string{"--no-open"}) }()
	var url string
	select {
	case url = <-stdout:
	case err := <-done:
		t.Fatalf("dashboard exited before printing URL: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("dashboard did not print local URL")
	}
	resp, err := http.Get(strings.TrimSpace(url))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page status=%d", resp.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("dashboard server did not stop on context cancellation")
	}
}

func TestTeamDashboardReusesExistingInstanceAndCleansUpState(t *testing.T) {
	home := filepath.Join(t.TempDir(), "team-data")
	t.Setenv("AGENTLINK_HOME", home)
	oldRead := teamDashboardRead
	teamDashboardRead = func(context.Context, string) ([]team.DashboardProject, error) { return nil, nil }
	t.Cleanup(func() { teamDashboardRead = oldRead })

	stdout := make(chan string, 1)
	cmd := &command{stdout: dashboardOutputChannel(stdout), stderr: io.Discard}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- cmd.teamDashboard(ctx, []string{"--no-open"}) }()

	var rawURL string
	select {
	case rawURL = <-stdout:
	case err := <-done:
		t.Fatalf("dashboard exited before printing URL: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("dashboard did not print local URL")
	}
	firstURL := strings.TrimSpace(rawURL)
	statePath := filepath.Join(home, teamDashboardStateName)
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("expected %s to exist: %v", teamDashboardStateName, err)
	}

	// Ping endpoint requires X-AgentLink-Dashboard header.
	noHeaderResp, err := http.Get(firstURL + "ping")
	if err != nil {
		t.Fatal(err)
	}
	_ = noHeaderResp.Body.Close()
	if noHeaderResp.StatusCode != http.StatusNotFound {
		t.Fatalf("ping without header status=%d, want 404", noHeaderResp.StatusCode)
	}
	pingReq, err := http.NewRequest(http.MethodGet, firstURL+"ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	pingReq.Header.Set("X-AgentLink-Dashboard", "1")
	pingResp, err := http.DefaultClient.Do(pingReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = pingResp.Body.Close()
	if pingResp.StatusCode != http.StatusOK {
		t.Fatalf("ping with header status=%d, want 200", pingResp.StatusCode)
	}

	// Second invocation with the same home reuses the running URL and exits immediately,
	// even if proxy environment variables point to an unreachable port.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	var secondStdout strings.Builder
	cmd2 := &command{stdout: &secondStdout, stderr: io.Discard}
	reuseDone := make(chan error, 1)
	go func() { reuseDone <- cmd2.teamDashboard(context.Background(), []string{"--no-open"}) }()
	select {
	case err := <-reuseDone:
		if err != nil {
			t.Fatalf("second dashboard invocation failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second dashboard invocation did not reuse and exit promptly")
	}
	if got := strings.TrimSpace(secondStdout.String()); got != firstURL {
		t.Fatalf("second dashboard URL=%q, want %q", got, firstURL)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first dashboard did not stop on context cancellation")
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed on exit, stat err=%v", teamDashboardStateName, err)
	}
}

func TestTeamDashboardReusesPreviousEndpointAfterRestart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	oldRead := teamDashboardRead
	teamDashboardRead = func(context.Context, string) ([]team.DashboardProject, error) {
		return []team.DashboardProject{}, nil
	}
	t.Cleanup(func() { teamDashboardRead = oldRead })

	startOnce := func() (string, context.CancelFunc, chan error) {
		t.Helper()
		stdout := make(chan string, 1)
		cmd := &command{stdout: dashboardOutputChannel(stdout), stderr: io.Discard}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- cmd.teamDashboard(ctx, []string{"--no-open"}) }()
		select {
		case rawURL := <-stdout:
			return strings.TrimSpace(rawURL), cancel, done
		case err := <-done:
			cancel()
			t.Fatalf("dashboard exited before printing URL: %v", err)
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatal("dashboard did not print local URL")
		}
		return "", nil, nil
	}
	stopOnce := func(cancel context.CancelFunc, done chan error) {
		t.Helper()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("dashboard exit error: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("dashboard did not stop on cancel")
		}
	}

	firstURL, cancel1, done1 := startOnce()
	stopOnce(cancel1, done1)
	if _, err := os.Stat(filepath.Join(home, teamDashboardStateName)); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed on exit, err=%v", teamDashboardStateName, err)
	}
	if _, err := os.Stat(filepath.Join(home, teamDashboardEndpointName)); err != nil {
		t.Fatalf("expected %s preserved on exit, err=%v", teamDashboardEndpointName, err)
	}

	// Second start reuses the exact same port & token so stale browser tabs can reconnect.
	secondURL, cancel2, done2 := startOnce()
	if secondURL != firstURL {
		stopOnce(cancel2, done2)
		t.Fatalf("restarted dashboard URL=%q, want %q", secondURL, firstURL)
	}
	stopOnce(cancel2, done2)

	// Occupying the old port triggers graceful fallback to a fresh port & token.
	prev, ok := readPreferredDashboardEndpoint(home)
	if !ok {
		t.Fatal("expected preferred endpoint to exist")
	}
	blocker, err := net.Listen("tcp", prev.Host)
	if err != nil {
		t.Fatalf("failed to occupy old port %s: %v", prev.Host, err)
	}
	defer blocker.Close()

	thirdURL, cancel3, done3 := startOnce()
	defer stopOnce(cancel3, done3)
	if thirdURL == firstURL {
		t.Fatalf("expected fallback to a new port/token when %s is occupied, got %q", prev.Host, thirdURL)
	}
	pingReq, err := http.NewRequest(http.MethodGet, thirdURL+"ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	pingReq.Header.Set("X-AgentLink-Dashboard", "1")
	resp, err := http.DefaultClient.Do(pingReq)
	if err != nil {
		t.Fatalf("fallback ping failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fallback ping status=%d, want 200", resp.StatusCode)
	}
}

type dashboardOutputChannel chan string

func (c dashboardOutputChannel) Write(p []byte) (int, error) {
	c <- string(append([]byte(nil), p...))
	return len(p), nil
}

func request(method, rawURL, host, origin string, withHeader bool) *http.Request {
	req := httptest.NewRequest(method, rawURL, nil)
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if withHeader {
		req.Header.Set("X-AgentLink-Dashboard", "1")
	}
	return req
}

func TestTeamDashboardSnapshotRunsProbeConcurrentlyWithDBRead(t *testing.T) {
	oldRead, oldProbe, oldPres := teamDashboardRead, teamMonitorProbeService, teamMonitorReadPresence
	t.Cleanup(func() {
		teamDashboardRead, teamMonitorProbeService, teamMonitorReadPresence = oldRead, oldProbe, oldPres
	})
	teamDashboardRead = func(context.Context, string) ([]team.DashboardProject, error) {
		time.Sleep(100 * time.Millisecond)
		return []team.DashboardProject{{Project: "11111111-1111-4111-8111-111111111111", Name: "p"}}, nil
	}
	teamMonitorProbeService = func(context.Context, string) error {
		time.Sleep(50 * time.Millisecond)
		return nil
	}
	teamMonitorReadPresence = func(context.Context, string) ([]team.Presence, bool) {
		time.Sleep(50 * time.Millisecond)
		return []team.Presence{{Project: "11111111-1111-4111-8111-111111111111", Alias: "pm", LastChannel: time.Now().Unix()}}, true
	}
	started := time.Now()
	snap, err := readTeamDashboardSnapshot(context.Background(), t.TempDir(), time.Now())
	elapsed := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.ServiceOK || !snap.PresenceOK {
		t.Fatalf("expected ServiceOK=true and PresenceOK=true, got %+v", snap)
	}
	if elapsed >= 180*time.Millisecond {
		t.Fatalf("expected probe+presence to overlap with DB read (<180ms), elapsed=%s", elapsed)
	}
}

func TestTeamDashboardSnapshotSingleFlightAndClaudeTitleCache(t *testing.T) {
	oldRead, oldProbe, oldPres := teamDashboardRead, teamMonitorProbeService, teamMonitorReadPresence
	t.Cleanup(func() {
		teamDashboardRead, teamMonitorProbeService, teamMonitorReadPresence = oldRead, oldProbe, oldPres
	})
	var calls atomic.Int32
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	teamDashboardRead = func(context.Context, string) ([]team.DashboardProject, error) {
		n := calls.Add(1)
		started <- struct{}{}
		if n == 1 {
			<-release
		}
		return []team.DashboardProject{{Project: "11111111-1111-4111-8111-111111111111", Name: "p"}}, nil
	}
	teamMonitorProbeService = func(context.Context, string) error { return nil }
	teamMonitorReadPresence = func(context.Context, string) ([]team.Presence, bool) { return nil, true }

	var last atomic.Int64
	handler := teamDashboardHandler("tok", "127.0.0.1:43127", t.TempDir(), &last)
	done1, done2 := make(chan int, 1), make(chan int, 1)
	go func() {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, request("GET", "http://127.0.0.1:43127/tok/snapshot", "127.0.0.1:43127", "", true))
		done1 <- rr.Code
	}()
	<-started
	go func() {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, request("GET", "http://127.0.0.1:43127/tok/snapshot", "127.0.0.1:43127", "", true))
		done2 <- rr.Code
	}()
	time.Sleep(40 * time.Millisecond)
	close(release)
	if c1, c2 := <-done1, <-done2; c1 != http.StatusOK || c2 != http.StatusOK {
		t.Fatalf("expected 200/200, got %d/%d", c1, c2)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected concurrent /snapshot calls to coalesce into 1 read, got %d", got)
	}
	// Sequential request triggers a fresh read (no stale cache).
	rr3 := httptest.NewRecorder()
	handler.ServeHTTP(rr3, request("GET", "http://127.0.0.1:43127/tok/snapshot", "127.0.0.1:43127", "", true))
	if rr3.Code != http.StatusOK || calls.Load() != 2 {
		t.Fatalf("expected sequential request to trigger fresh read (code=%d calls=%d)", rr3.Code, calls.Load())
	}

	// Claude custom-title cache hits and invalidates immediately on update/delete.
	resetClaudeCustomTitleCache()
	t.Cleanup(resetClaudeCustomTitleCache)
	claudeCfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeCfg)
	const native = "123e4567-e89b-42d3-a456-426614175088"
	sessDir := filepath.Join(claudeCfg, "projects", "proj-x", native)
	if err := os.MkdirAll(sessDir, 0700); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(sessDir, "custom-title.json")
	if err := os.WriteFile(metaPath, []byte(`{"customTitle":"Alpha","by":"user"}`), 0600); err != nil {
		t.Fatal(err)
	}
	wanted := map[string]struct{}{native: {}}
	if got := readTeamClaudeCustomTitles(wanted)[native]; got != "Alpha" {
		t.Fatalf("expected Alpha, got %q", got)
	}
	if got := readTeamClaudeCustomTitles(wanted)[native]; got != "Alpha" {
		t.Fatalf("expected cached Alpha, got %q", got)
	}
	if err := os.WriteFile(metaPath, []byte(`{"customTitle":"Beta-2","by":"user"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeCustomTitles(wanted)[native]; got != "Beta-2" {
		t.Fatalf("expected updated Beta-2, got %q", got)
	}
	if err := os.Remove(metaPath); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeCustomTitles(wanted)[native]; got != "" {
		t.Fatalf("expected cleared title after delete, got %q", got)
	}
}
