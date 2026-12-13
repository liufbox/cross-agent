package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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
	channelState.enqueue([]teamMonitorTransition{{Event: "ALERT", Issue: teamMonitorIssue{Code: "UNKNOWN", Project: "8e449f93-864f-47c0-bcf5-4fcfd0d9c593", Count: 1}}})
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
	if !teamDashboardExpired(time.Unix(500, 0), time.Unix(255, 0).UnixNano()) || teamDashboardExpired(time.Unix(500, 0), time.Unix(260, 1).UnixNano()) {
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
