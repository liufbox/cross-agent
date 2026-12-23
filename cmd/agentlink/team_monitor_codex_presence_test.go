package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func setupTeamMonitorPresenceTestStubs(t *testing.T, projects []team.HealthProject, presence []team.Presence, presOK bool) (string, time.Time) {
	t.Helper()
	oldDisk := teamMonitorDiskAvailable
	oldProbe := teamMonitorProbeService
	oldRead := teamMonitorReadHealth
	oldPresence := teamMonitorReadPresence
	oldConfig := teamMonitorUserConfigDir
	oldHome := teamMonitorUserHomeDir
	t.Cleanup(func() {
		teamMonitorDiskAvailable = oldDisk
		teamMonitorProbeService = oldProbe
		teamMonitorReadHealth = oldRead
		teamMonitorReadPresence = oldPresence
		teamMonitorUserConfigDir = oldConfig
		teamMonitorUserHomeDir = oldHome
	})

	configDir := t.TempDir()
	home := t.TempDir()
	now := time.Date(2026, time.December, 23, 7, 0, 0, 0, time.UTC)

	teamMonitorDiskAvailable = func(string) (uint64, error) { return teamRecommendedFree + 1, nil }
	teamMonitorProbeService = func(context.Context, string) error { return nil }
	teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) {
		out := make([]team.HealthProject, len(projects))
		for i, p := range projects {
			out[i] = p
			if p.SilentDropClaude != nil {
				out[i].SilentDropClaude = append([]team.ClaudeSilentDropSummary(nil), p.SilentDropClaude...)
			}
		}
		return out, nil
	}
	teamMonitorReadPresence = func(context.Context, string) ([]team.Presence, bool) {
		return presence, presOK
	}
	teamMonitorUserConfigDir = func() (string, error) { return configDir, nil }
	teamMonitorUserHomeDir = func() (string, error) { return t.TempDir(), nil }

	if err := os.MkdirAll(filepath.Join(configDir, "AgentLink"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := touchTeamMonitorHeartbeat(home, now); err != nil {
		t.Fatal(err)
	}
	return home, now
}

func findTeamMonitorIssue(issues []teamMonitorIssue, code string) *teamMonitorIssue {
	for i := range issues {
		if issues[i].Code == code {
			return &issues[i]
		}
	}
	return nil
}

func TestTeamMonitorLivePresenceClearsStaleSilentDropClaude(t *testing.T) {
	projectID := "11111111-1111-4111-8111-111111111111"
	projects := []team.HealthProject{{
		Project: projectID,
		Ready:   1,
		SilentDropClaude: []team.ClaudeSilentDropSummary{
			{Alias: "claude-a", ConsecutiveTimeouts: 3},
		},
	}}
	presence := []team.Presence{
		{AGYState: "SIDECAR", Project: projectID, Alias: "claude-a", ChannelSuspect: true},
		{Project: "", Alias: "claude-a", ChannelSuspect: true},
		{Project: projectID, Alias: "", ChannelSuspect: true},
		{Project: projectID, Alias: "claude-a", ChannelSuspect: false},
	}

	home, now := setupTeamMonitorPresenceTestStubs(t, projects, presence, true)
	report := collectTeamMonitorReport(context.Background(), home, now)

	if len(report.Projects) != 1 || len(report.Projects[0].SilentDropClaude) != 0 {
		t.Fatalf("expected stale SilentDropClaude to be dropped, got %+v", report.Projects)
	}
	if issue := findTeamMonitorIssue(report.Issues, "CLAUDE_CHANNEL_SUSPECT"); issue != nil {
		t.Fatalf("expected CLAUDE_CHANNEL_SUSPECT to be cleared, got %+v", issue)
	}
	if !report.Healthy || !report.ActiveHealthy {
		t.Fatalf("expected Healthy and ActiveHealthy to be true, got issues=%+v", report.Issues)
	}
}

func TestTeamMonitorPresenceUnavailablePreservesSilentDropClaude(t *testing.T) {
	projectID := "22222222-2222-4222-8222-222222222222"
	projects := []team.HealthProject{{
		Project: projectID,
		Ready:   1,
		SilentDropClaude: []team.ClaudeSilentDropSummary{
			{Alias: "claude-a", ConsecutiveTimeouts: 3},
		},
	}}

	home, now := setupTeamMonitorPresenceTestStubs(t, projects, nil, false)
	report := collectTeamMonitorReport(context.Background(), home, now)

	if len(report.Projects) != 1 || len(report.Projects[0].SilentDropClaude) != 1 {
		t.Fatalf("expected SilentDropClaude to be preserved when presence unavailable, got %+v", report.Projects)
	}
	issue := findTeamMonitorIssue(report.Issues, "CLAUDE_CHANNEL_SUSPECT")
	if issue == nil || issue.Project != projectID || issue.Count != 1 {
		t.Fatalf("expected CLAUDE_CHANNEL_SUSPECT count=1, got %+v (all=%+v)", issue, report.Issues)
	}
	if report.Healthy || report.ActiveHealthy {
		t.Fatalf("expected Healthy and ActiveHealthy to be false, got %+v", report)
	}
}

func TestTeamMonitorLivePresenceSuspectTrueKeepsSilentDropClaude(t *testing.T) {
	projectID := "33333333-3333-4333-8333-333333333333"
	projects := []team.HealthProject{{
		Project: projectID,
		Ready:   3,
		SilentDropClaude: []team.ClaudeSilentDropSummary{
			{Alias: "claude-cleared", ConsecutiveTimeouts: 3},
			{Alias: "claude-suspect", ConsecutiveTimeouts: 4},
			{Alias: "claude-unseen", ConsecutiveTimeouts: 2},
		},
	}}
	presence := []team.Presence{
		{Project: projectID, Alias: "claude-cleared", ChannelSuspect: false},
		{Project: projectID, Alias: "claude-suspect", ChannelSuspect: true},
	}

	home, now := setupTeamMonitorPresenceTestStubs(t, projects, presence, true)
	report := collectTeamMonitorReport(context.Background(), home, now)

	if len(report.Projects) != 1 || len(report.Projects[0].SilentDropClaude) != 2 {
		t.Fatalf("expected 2 remaining SilentDropClaude entries, got %+v", report.Projects)
	}
	if report.Projects[0].SilentDropClaude[0].Alias != "claude-suspect" || report.Projects[0].SilentDropClaude[1].Alias != "claude-unseen" {
		t.Fatalf("unexpected remaining SilentDropClaude entries: %+v", report.Projects[0].SilentDropClaude)
	}
	issue := findTeamMonitorIssue(report.Issues, "CLAUDE_CHANNEL_SUSPECT")
	if issue == nil || issue.Project != projectID || issue.Count != 2 {
		t.Fatalf("expected CLAUDE_CHANNEL_SUSPECT count=2, got %+v (all=%+v)", issue, report.Issues)
	}
	if report.Healthy || report.ActiveHealthy {
		t.Fatalf("expected Healthy and ActiveHealthy to be false, got %+v", report)
	}
}

func TestTeamMonitorInspectCodexStorageBelowAndAboveThreshold(t *testing.T) {
	oldWarn := teamMonitorCodexWarnBytes
	oldHome := teamMonitorUserHomeDir
	t.Cleanup(func() {
		teamMonitorCodexWarnBytes = oldWarn
		teamMonitorUserHomeDir = oldHome
	})

	fakeHome := t.TempDir()
	codexDir := filepath.Join(fakeHome, ".codex")
	if err := os.MkdirAll(codexDir, 0700); err != nil {
		t.Fatal(err)
	}
	teamMonitorUserHomeDir = func() (string, error) { return fakeHome, nil }
	teamMonitorCodexWarnBytes = 1024 * 1024 // 1 MiB threshold for test

	// Below threshold: returns nil.
	if err := os.WriteFile(filepath.Join(codexDir, "state_5.sqlite"), make([]byte, 512), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "logs_2.sqlite"), make([]byte, 256), 0600); err != nil {
		t.Fatal(err)
	}
	// Non-regular directory matching one of the candidate names must be ignored.
	if err := os.Mkdir(filepath.Join(codexDir, "logs_2.sqlite-wal"), 0700); err != nil {
		t.Fatal(err)
	}
	if got := inspectCodexStorage(); got != nil {
		t.Fatalf("expected nil below threshold, got %+v", got)
	}

	// Above threshold: returns populated advisory without affecting Healthy/ActiveHealthy.
	const largestSize = 2 * 1024 * 1024
	if err := os.WriteFile(filepath.Join(codexDir, "thread_history_1.sqlite"), make([]byte, largestSize), 0600); err != nil {
		t.Fatal(err)
	}
	wantTotal := int64(512 + 256 + largestSize)
	got := inspectCodexStorage()
	if got == nil {
		t.Fatal("expected non-nil CodexStorage at/above threshold")
	}
	if got.TotalBytes != wantTotal || got.TotalMB != 2 {
		t.Fatalf("unexpected totals: %+v (want bytes=%d mb=2)", got, wantTotal)
	}
	if got.LargestFile != "thread_history_1.sqlite" || got.LargestMB != 2 {
		t.Fatalf("unexpected largest file info: %+v", got)
	}
	if !strings.Contains(got.Advisory, "thread_history_1.sqlite") || !strings.Contains(got.Advisory, "not an AgentLink fault") {
		t.Fatalf("unexpected advisory: %q", got.Advisory)
	}

	home, now := setupTeamMonitorPresenceTestStubs(t, nil, nil, false)
	teamMonitorUserHomeDir = func() (string, error) { return fakeHome, nil }
	report := collectTeamMonitorReport(context.Background(), home, now)
	if report.CodexStorage == nil || report.CodexStorage.TotalBytes != wantTotal {
		t.Fatalf("expected report.CodexStorage populated with %d bytes, got %+v", wantTotal, report.CodexStorage)
	}
	if !report.Healthy || !report.ActiveHealthy || len(report.Issues) != 0 {
		t.Fatalf("codex_storage must not affect health or add issues: healthy=%v active=%v issues=%+v", report.Healthy, report.ActiveHealthy, report.Issues)
	}
}
