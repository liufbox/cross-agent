package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamMonitorTransientFailureNeedsConsecutiveChecks(t *testing.T) {
	state := newTeamMonitorAlertState()
	issue := teamMonitorIssue{Code: "SERVICE_UNAVAILABLE", Count: 1}
	if got := state.Update([]teamMonitorIssue{issue}); len(got) != 0 {
		t.Fatalf("first failure transitions = %#v", got)
	}
	if got := state.Update(nil); len(got) != 0 {
		t.Fatalf("healthy check transitions = %#v", got)
	}
	if got := state.Update([]teamMonitorIssue{issue}); len(got) != 0 {
		t.Fatalf("failure after recovery transitions = %#v", got)
	}
	if got := state.Update([]teamMonitorIssue{issue}); len(got) != 1 || got[0].Event != "ALERT" {
		t.Fatalf("second consecutive failure transitions = %#v", got)
	}
}

func TestTeamMonitorFreezesUnobservableIssues(t *testing.T) {
	state := newTeamMonitorAlertState()
	projectID := "8e449f93-864f-47c0-bcf5-4fcfd0d9c593"
	unknown := teamMonitorIssue{Code: "UNKNOWN", Project: projectID, Count: 2}
	disk := teamMonitorIssue{Code: "DISK_LOW", Count: 1}
	if got := state.Update([]teamMonitorIssue{unknown, disk}); len(got) != 2 {
		t.Fatalf("initial alerts = %#v", got)
	}
	if got := state.Update([]teamMonitorIssue{{Code: "DATABASE_UNAVAILABLE"}, {Code: "STORAGE_CHECK_FAILED"}}); len(got) != 0 {
		t.Fatalf("single dependency failure should be debounced, got %#v", got)
	}
	if _, ok := state.active[teamMonitorIssueKey(unknown)]; !ok {
		t.Fatal("UNKNOWN was incorrectly recovered while database was unavailable")
	}
	if _, ok := state.active[teamMonitorIssueKey(disk)]; !ok {
		t.Fatal("DISK_LOW was incorrectly recovered while storage check failed")
	}
}

func TestTeamMonitorRoleReminderPersistenceDedupAndRecovery(t *testing.T) {
	project := "8e449f93-864f-47c0-bcf5-4fcfd0d9c593"
	issue := teamMonitorIssue{Code: "ROLE_REMINDER", Project: project, Count: 3}
	report := teamMonitorReport{Projects: []team.HealthProject{{Project: project, RoleReminders: 3}}}
	issues := teamMonitorWatchIssues(report)
	if len(issues) != 1 || issues[0] != issue {
		t.Fatalf("watch role issue = %#v", issues)
	}
	state := newTeamMonitorAlertState()
	transitions := state.Update(issues)
	if len(transitions) != 1 || transitions[0].Event != "ALERT" || transitions[0].Issue != issue {
		t.Fatalf("role alert = %#v", transitions)
	}
	if got := state.Update(issues); len(got) != 0 {
		t.Fatalf("duplicate reminder alert = %#v", got)
	}
	text := teamMonitorNoticeText(transitions)
	if !strings.Contains(text, "3 人") || strings.Contains(text, "ROLE_REMINDER") || strings.Contains(text, "正文") {
		t.Fatalf("role notice should contain only project count: %q", text)
	}
	if got := state.Update([]teamMonitorIssue{{Code: "DATABASE_UNAVAILABLE", Count: 1}}); len(got) != 0 {
		t.Fatalf("database outage caused recovery: %#v", got)
	}
	if _, ok := state.active[teamMonitorIssueKey(issue)]; !ok {
		t.Fatal("role reminder recovered while the database was unavailable")
	}

	logPath := filepath.Join(t.TempDir(), "monitor.jsonl")
	if err := appendTeamMonitorEvent(logPath, time.Now(), transitions[0]); err != nil {
		t.Fatal(err)
	}
	restarted := newTeamMonitorAlertState()
	if err := loadTeamMonitorState(logPath, restarted); err != nil {
		t.Fatal(err)
	}
	recovery := restarted.Update(nil)
	if len(recovery) != 1 || recovery[0].Event != "RECOVERY" || recovery[0].Issue != issue {
		t.Fatalf("persisted role recovery = %#v", recovery)
	}
	recoveryText := teamMonitorNoticeText(recovery)
	if !strings.Contains(recoveryText, "职责提醒已解除") || strings.Contains(recoveryText, "3 人") {
		t.Fatalf("role recovery should not repeat the old count: %q", recoveryText)
	}
}

func TestTeamMonitorReportKeepsSafeCountsAndWatchdog(t *testing.T) {
	oldDisk, oldProbe, oldRead, oldNow := teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadHealth, teamMonitorNow
	t.Cleanup(func() {
		teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadHealth, teamMonitorNow = oldDisk, oldProbe, oldRead, oldNow
	})
	teamMonitorDiskAvailable = func(string) (uint64, error) { return teamRecommendedFree + 1, nil }
	teamMonitorProbeService = func(context.Context, string) error { return nil }
	teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) {
		return []team.HealthProject{{Project: "project-id", Name: "private-name", Ready: 2, Joining: 3, Queued: 1, Stalled: 1, Unconfirmed: 4, Unknown: 5, AwaitingConsumption: 6, RoleReminders: 7}}, nil
	}
	teamMonitorNow = time.Now
	report := collectTeamMonitorReport(context.Background(), t.TempDir(), time.Now())
	if report.Healthy || !report.DiskKnown || report.DiskFreeBytes <= teamRecommendedFree {
		t.Fatalf("unexpected health/disk: %#v", report)
	}
	if len(report.Projects) != 1 || report.Projects[0].Ready != 2 || report.Projects[0].Joining != 3 || report.Projects[0].AwaitingConsumption != 6 {
		t.Fatalf("project summary missing non-alert counts: %#v", report.Projects)
	}
	codes := map[string]bool{}
	for _, issue := range report.Issues {
		codes[issue.Code] = true
	}
	for _, code := range []string{"UNKNOWN", "UNCONFIRMED", "QUEUED_OVER_120S", "WATCHDOG_MISSING"} {
		if !codes[code] {
			t.Errorf("missing issue %s: %#v", code, report.Issues)
		}
	}
	if codes["READY"] || codes["JOINING"] || codes["AWAITING_CONSUMPTION"] {
		t.Fatalf("non-alert counts became issues: %#v", report.Issues)
	}
	if codes["ROLE_REMINDER"] || report.Projects[0].RoleReminders != 7 {
		t.Fatalf("role reminder affected health issues or count was omitted: %#v", report)
	}
}

func TestTeamMonitorHeartbeatStates(t *testing.T) {
	oldConfig := teamMonitorUserConfigDir
	t.Cleanup(func() { teamMonitorUserConfigDir = oldConfig })
	config := t.TempDir()
	teamMonitorUserConfigDir = func() (string, error) { return config, nil }
	home := filepath.Join(t.TempDir(), "data")
	now := time.Date(2026, time.December, 13, 10, 0, 0, 0, time.UTC)
	if got := inspectTeamMonitorHeartbeat(home, now); got.State != "missing" {
		t.Fatalf("missing heartbeat state=%#v", got)
	}
	if err := os.MkdirAll(filepath.Join(config, "AgentLink"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := touchTeamMonitorHeartbeat(home, now); err != nil {
		t.Fatal(err)
	}
	if got := inspectTeamMonitorHeartbeat(home, now); got.State != "fresh" || got.LastSuccessUTC == "" || got.AgeSeconds == nil || *got.AgeSeconds != 0 {
		t.Fatalf("fresh heartbeat state=%#v", got)
	}
	if err := touchTeamMonitorHeartbeat(home, now.Add(-teamMonitorHeartbeatAge-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := inspectTeamMonitorHeartbeat(home, now); got.State != "stale" {
		t.Fatalf("stale heartbeat state=%#v", got)
	}
	if err := touchTeamMonitorHeartbeat(home, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := inspectTeamMonitorHeartbeat(home, now); got.State != "stale" {
		t.Fatalf("future heartbeat must be stale: %#v", got)
	}
}

func TestTeamMonitorLockPathResolvesDirectoryAliases(t *testing.T) {
	oldConfig := teamMonitorUserConfigDir
	config := t.TempDir()
	teamMonitorUserConfigDir = func() (string, error) { return config, nil }
	t.Cleanup(func() { teamMonitorUserConfigDir = oldConfig })
	root := t.TempDir()
	actual := filepath.Join(root, "actual")
	alias := filepath.Join(root, "alias")
	if err := os.Mkdir(actual, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(actual, alias); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	actualLock, err := teamMonitorLockPath(actual)
	if err != nil {
		t.Fatal(err)
	}
	aliasLock, err := teamMonitorLockPath(alias)
	if err != nil {
		t.Fatal(err)
	}
	if actualLock != aliasLock {
		t.Fatalf("symlink aliases produce different locks: %q != %q", actualLock, aliasLock)
	}
	missingActualLock, err := teamMonitorLockPath(filepath.Join(actual, "not-created"))
	if err != nil {
		t.Fatal(err)
	}
	missingAliasLock, err := teamMonitorLockPath(filepath.Join(alias, "not-created"))
	if err != nil {
		t.Fatal(err)
	}
	if missingActualLock != missingAliasLock {
		t.Fatalf("uncreated path aliases produce different locks: %q != %q", missingActualLock, missingAliasLock)
	}
}

func TestTeamMonitorWatchOnceIsReadOnly(t *testing.T) {
	home, config := t.TempDir(), t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	oldDisk, oldProbe, oldRead, oldConfig := teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadHealth, teamMonitorUserConfigDir
	teamMonitorDiskAvailable = func(string) (uint64, error) { return teamRecommendedFree + 1, nil }
	teamMonitorProbeService = func(context.Context, string) error { return nil }
	teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) { return nil, nil }
	teamMonitorUserConfigDir = func() (string, error) { return config, nil }
	t.Cleanup(func() {
		teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadHealth, teamMonitorUserConfigDir = oldDisk, oldProbe, oldRead, oldConfig
	})
	var stdout strings.Builder
	c := &command{stdout: &stdout, stderr: io.Discard}
	if err := c.teamWatch(context.Background(), []string{"--once"}); err == nil {
		t.Fatal("read-only --once should report the missing watchdog")
	}
	if stdout.Len() == 0 {
		t.Fatal("--once did not produce the health JSON")
	}
	for _, path := range []string{filepath.Join(home, "monitor.jsonl"), filepath.Join(config, "AgentLink")} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("--once wrote %q (stat error %v)", path, err)
		}
	}
}

func TestTeamMonitorAlertChannelsRetryIndependentlyAcrossRestart(t *testing.T) {
	oldConfig := teamMonitorUserConfigDir
	config := t.TempDir()
	teamMonitorUserConfigDir = func() (string, error) { return config, nil }
	t.Cleanup(func() { teamMonitorUserConfigDir = oldConfig })
	if err := os.MkdirAll(filepath.Join(config, "AgentLink"), 0700); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	issue := teamMonitorIssue{Code: "UNKNOWN", Project: "8e449f93-864f-47c0-bcf5-4fcfd0d9c593", Count: 1}
	transition := teamMonitorTransition{Event: "ALERT", Issue: issue}
	state, err := loadTeamMonitorChannelState(home)
	if err != nil {
		t.Fatal(err)
	}
	state.enqueue([]teamMonitorTransition{transition})
	notices := 0
	state.flush(filepath.Join(home, "missing", "monitor.jsonl"), time.Now(), func(string, string) error { notices++; return nil })
	if notices != 1 || len(state.LogPending) != 1 || len(state.NotifyPending) != 0 {
		t.Fatalf("first independent result: %#v notices=%d", state, notices)
	}
	if got := state.issueCodes(); len(got) != 1 || got[0] != "ALERT_LOG_FAILED" {
		t.Fatalf("failure issues=%v", got)
	}
	restarted, err := loadTeamMonitorChannelState(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(home, "logs", "monitor.jsonl")
	restarted.flush(logPath, time.Now(), func(string, string) error { notices++; return nil })
	if notices != 1 || len(restarted.LogPending) != 0 {
		t.Fatalf("successful notification was repeated or log wasn't retried: notices=%d state=%#v", notices, restarted)
	}
	if _, err := os.Stat(restarted.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resolved state file remains: %v", err)
	}

	state, err = loadTeamMonitorChannelState(home)
	if err != nil {
		t.Fatal(err)
	}
	state.enqueue([]teamMonitorTransition{transition})
	state.flush(logPath, time.Now(), func(string, string) error { return errors.New("simulated notification failure") })
	if len(state.LogPending) != 0 || len(state.NotifyPending) != 1 {
		t.Fatalf("log and notification were not tracked separately: %#v", state)
	}
	if got := state.issueCodes(); len(got) != 1 || got[0] != "ALERT_NOTIFY_FAILED" {
		t.Fatalf("failure issues=%v", got)
	}
	restarted, err = loadTeamMonitorChannelState(home)
	if err != nil {
		t.Fatal(err)
	}
	restarted.flush(logPath, time.Now(), func(string, string) error { notices++; return nil })
	if notices != 2 || len(restarted.NotifyPending) != 0 {
		t.Fatalf("notification wasn't retried after restart: notices=%d state=%#v", notices, restarted)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), `"event":"ALERT"`) != 2 {
		t.Fatalf("successful log channel was repeated: %s", data)
	}
}

func TestTeamMonitorAlertStateWriteFailureIsReportedAndRecovers(t *testing.T) {
	state := &teamMonitorChannelState{path: filepath.Join(t.TempDir(), "missing", "alerts.json")}
	state.enqueue([]teamMonitorTransition{{Event: "ALERT", Issue: teamMonitorIssue{Code: "SERVICE_UNAVAILABLE"}}})
	state.flush(filepath.Join(t.TempDir(), "missing", "monitor.jsonl"), time.Now(), func(string, string) error { return errors.New("notify failed") })
	if codes := state.issueCodes(); !containsString(codes, "ALERT_STATE_FAILED") {
		t.Fatalf("state write failure not reported: %v", codes)
	}
	if err := os.Mkdir(filepath.Dir(state.path), 0700); err != nil {
		t.Fatal(err)
	}
	state.flush(filepath.Join(filepath.Dir(state.path), "monitor.jsonl"), time.Now(), func(string, string) error { return nil })
	if codes := state.issueCodes(); containsString(codes, "ALERT_STATE_FAILED") {
		t.Fatalf("state persistence did not recover: %v", codes)
	}
}

func TestTeamMonitorNoticePrioritizesAlertsAndCountsRemainder(t *testing.T) {
	text := teamMonitorNoticeText([]teamMonitorTransition{
		{Event: "RECOVERY", Issue: teamMonitorIssue{Code: "DISK_LOW"}},
		{Event: "RECOVERY", Issue: teamMonitorIssue{Code: "UNKNOWN", Project: "8e449f93-864f-47c0-bcf5-4fcfd0d9c593"}},
		{Event: "ALERT", Issue: teamMonitorIssue{Code: "SERVICE_UNAVAILABLE"}},
		{Event: "ALERT", Issue: teamMonitorIssue{Code: "DATABASE_UNAVAILABLE"}},
		{Event: "ALERT", Issue: teamMonitorIssue{Code: "DISK_LOW"}},
	})
	if strings.Index(text, "告警 DATABASE_UNAVAILABLE") < 0 || strings.Index(text, "告警 DISK_LOW") < 0 || strings.Index(text, "告警 SERVICE_UNAVAILABLE") < 0 || !strings.Contains(text, "另有 2 项") {
		t.Fatalf("notice order/truncation not clear: %s", text)
	}
	if strings.Contains(text, "恢复 ") {
		t.Fatalf("recovery appeared before a pending alert: %s", text)
	}
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func TestTeamMonitorLogRotatesAndContainsOnlyIssueMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.jsonl")
	content := strings.Repeat("x", teamMonitorMaxLogBytes-1)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	issue := teamMonitorIssue{Code: "UNKNOWN", Project: "project-id", Count: 1}
	if err := appendTeamMonitorEvent(path, time.Unix(1_900_000_000, 0), teamMonitorTransition{Event: "ALERT", Issue: issue}); err != nil {
		t.Fatal(err)
	}
	rotated, err := os.ReadFile(path + ".1")
	if err != nil || len(rotated) != teamMonitorMaxLogBytes-1 {
		t.Fatalf("rotation backup size=%d err=%v", len(rotated), err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var event teamMonitorLogEvent
	if err := json.Unmarshal(data, &event); err != nil {
		t.Fatal(err)
	}
	if event.Code != "UNKNOWN" || event.Project != "project-id" || strings.Contains(string(data), "secret") || strings.Contains(string(data), "body") {
		t.Fatalf("unsafe log event: %s", data)
	}
}

func TestTeamMonitorServiceFailureStillReadsDatabase(t *testing.T) {
	oldDisk, oldProbe, oldRead := teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadHealth
	t.Cleanup(func() {
		teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadHealth = oldDisk, oldProbe, oldRead
	})
	teamMonitorDiskAvailable = func(string) (uint64, error) { return teamRecommendedFree + 1, nil }
	teamMonitorProbeService = func(context.Context, string) error { return errors.New("do not expose this") }
	read := false
	teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) { read = true; return nil, nil }
	report := collectTeamMonitorReport(context.Background(), t.TempDir(), time.Now())
	if !read {
		t.Fatal("database health was skipped when service was unavailable")
	}
	for _, issue := range report.Issues {
		if strings.Contains(issue.Code, "expose") {
			t.Fatalf("raw error leaked: %#v", report.Issues)
		}
	}
}
