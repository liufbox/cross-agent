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
	home, now := setupTeamMonitorPresenceTestStubs(t, nil, nil, true)
	projects := []team.HealthProject{{
		Project: projectID,
		Ready:   1,
		SilentDropClaude: []team.ClaudeSilentDropSummary{
			{Alias: "claude-a", ConsecutiveTimeouts: 3, LatestTimeoutAt: now.Unix() - 120},
		},
	}}
	presence := []team.Presence{
		{AGYState: "SIDECAR", Project: projectID, Alias: "claude-a", ChannelSuspect: true, LastChannel: now.Unix() - 5},
		{Project: "", Alias: "claude-a", ChannelSuspect: true, LastChannel: now.Unix() - 5},
		{Project: projectID, Alias: "", ChannelSuspect: true, LastChannel: now.Unix() - 5},
		{Project: projectID, Alias: "claude-a", ChannelSuspect: false, LastChannel: now.Unix() - 10},
	}
	teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) {
		return projects, nil
	}
	teamMonitorReadPresence = func(context.Context, string) ([]team.Presence, bool) {
		return presence, true
	}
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
	home, now := setupTeamMonitorPresenceTestStubs(t, nil, nil, true)
	projects := []team.HealthProject{{
		Project: projectID,
		Ready:   3,
		SilentDropClaude: []team.ClaudeSilentDropSummary{
			{Alias: "claude-cleared", ConsecutiveTimeouts: 3, LatestTimeoutAt: now.Unix() - 120},
			{Alias: "claude-suspect", ConsecutiveTimeouts: 4, LatestTimeoutAt: now.Unix() - 120},
			{Alias: "claude-unseen", ConsecutiveTimeouts: 2, LatestTimeoutAt: now.Unix() - 120},
		},
	}}
	presence := []team.Presence{
		{Project: projectID, Alias: "claude-cleared", ChannelSuspect: false, LastChannel: now.Unix() - 10},
		{Project: projectID, Alias: "claude-suspect", ChannelSuspect: true, LastChannel: now.Unix() - 10},
	}
	teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) {
		return projects, nil
	}
	teamMonitorReadPresence = func(context.Context, string) ([]team.Presence, bool) {
		return presence, true
	}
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

func TestTeamMonitorStaleChannelAndOutboundContactDoNotClearSuspect(t *testing.T) {
	projectID := "44444444-4444-4444-8444-444444444444"
	home, now := setupTeamMonitorPresenceTestStubs(t, nil, nil, true)
	nowUnix := now.Unix()
	projects := []team.HealthProject{{
		Project: projectID,
		Ready:   4,
		SilentDropClaude: []team.ClaudeSilentDropSummary{
			{Alias: "claude-stale-chan", ConsecutiveTimeouts: 3, LatestTimeoutAt: nowUnix - 180},
			{Alias: "claude-older-than-timeout", ConsecutiveTimeouts: 3, LatestTimeoutAt: nowUnix - 5},
			{Alias: "claude-outbound-only", ConsecutiveTimeouts: 3, LatestTimeoutAt: nowUnix - 120},
			{Alias: "claude-fresh-ok", ConsecutiveTimeouts: 3, LatestTimeoutAt: nowUnix - 120},
		},
	}}
	presence := []team.Presence{
		{Project: projectID, Alias: "claude-stale-chan", ChannelSuspect: false, LastChannel: nowUnix - 61},
		{Project: projectID, Alias: "claude-older-than-timeout", ChannelSuspect: false, LastChannel: nowUnix - 10},
		{Project: projectID, Alias: "claude-outbound-only", ChannelSuspect: false, LastContact: nowUnix - 2, LastChannel: 0},
		{Project: projectID, Alias: "claude-fresh-ok", ChannelSuspect: false, LastChannel: nowUnix - 10},
	}
	teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) {
		return projects, nil
	}
	teamMonitorReadPresence = func(context.Context, string) ([]team.Presence, bool) {
		return presence, true
	}

	report := collectTeamMonitorReport(context.Background(), home, now)
	if len(report.Projects) != 1 || len(report.Projects[0].SilentDropClaude) != 3 {
		t.Fatalf("expected 3 suspect entries kept, got %+v", report.Projects)
	}
	gotAliases := []string{
		report.Projects[0].SilentDropClaude[0].Alias,
		report.Projects[0].SilentDropClaude[1].Alias,
		report.Projects[0].SilentDropClaude[2].Alias,
	}
	wantAliases := []string{"claude-stale-chan", "claude-older-than-timeout", "claude-outbound-only"}
	if strings.Join(gotAliases, ",") != strings.Join(wantAliases, ",") {
		t.Fatalf("unexpected kept aliases: got=%v want=%v", gotAliases, wantAliases)
	}
	issue := findTeamMonitorIssue(report.Issues, "CLAUDE_CHANNEL_SUSPECT")
	if issue == nil || issue.Count != 3 {
		t.Fatalf("expected CLAUDE_CHANNEL_SUSPECT count=3, got %+v", issue)
	}
}

func TestTeamMonitorFinalizeHistoricalUnknownIsolatedPerProject(t *testing.T) {
	projA := "55555555-5555-4555-8555-555555555555"
	projB := "66666666-6666-4666-8666-666666666666"
	report := teamMonitorReport{
		Projects: []team.HealthProject{
			{
				Project:   projA,
				Unknown:   1,
				Anomalies: []team.AnomalySummary{{Stage: "UNKNOWN", Historical: 1}},
			},
			{
				Project:   projB,
				Unknown:   2,
				Anomalies: nil,
			},
		},
		Issues: []teamMonitorIssue{
			{Code: "UNKNOWN", Project: projA, Count: 1},
			{Code: "UNKNOWN", Project: projB, Count: 2},
		},
	}
	finalizeTeamMonitorHealth(&report)
	if report.HistoricalUnknown != 1 {
		t.Fatalf("expected HistoricalUnknown=1, got %d", report.HistoricalUnknown)
	}
	if report.ActiveHealthy {
		t.Fatal("expected ActiveHealthy=false because projB has active unannotated UNKNOWNs")
	}
	if len(report.ActiveIssues) != 1 || report.ActiveIssues[0].Project != projB || report.ActiveIssues[0].Count != 2 {
		t.Fatalf("expected only projB count=2 active UNKNOWN, got %+v", report.ActiveIssues)
	}
}

func TestTeamMonitorInspectCodexStorageBelowAndAboveThreshold(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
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

func TestTeamMonitorInspectCodexStorageUsesCodexHomeEnv(t *testing.T) {
	oldWarn := teamMonitorCodexWarnBytes
	oldHome := teamMonitorUserHomeDir
	t.Cleanup(func() {
		teamMonitorCodexWarnBytes = oldWarn
		teamMonitorUserHomeDir = oldHome
	})
	overrideDir := t.TempDir()
	emptyHome := t.TempDir()
	t.Setenv("CODEX_HOME", overrideDir)
	teamMonitorUserHomeDir = func() (string, error) { return emptyHome, nil }
	teamMonitorCodexWarnBytes = 1024

	if err := os.WriteFile(filepath.Join(overrideDir, "state_5.sqlite"), make([]byte, 2048), 0600); err != nil {
		t.Fatal(err)
	}
	got := inspectCodexStorage()
	if got == nil || got.TotalBytes != 2048 || got.LargestFile != "state_5.sqlite" {
		t.Fatalf("expected inspectCodexStorage to read CODEX_HOME, got %+v", got)
	}
}
