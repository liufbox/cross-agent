package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamMonitorTransientFailureNeedsConsecutiveChecks(t *testing.T) {
	for _, code := range []string{"SERVICE_UNAVAILABLE", "SERVICE_INCOMPATIBLE", "DATABASE_UNAVAILABLE"} {
		t.Run(code, func(t *testing.T) {
			state := newTeamMonitorAlertState()
			issue := teamMonitorIssue{Code: code, Count: 1}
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
		})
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
	oldConfig := teamMonitorUserConfigDir
	config := t.TempDir()
	teamMonitorUserConfigDir = func() (string, error) { return config, nil }
	t.Cleanup(func() { teamMonitorUserConfigDir = oldConfig })
	if err := os.MkdirAll(filepath.Join(config, "AgentLink"), 0700); err != nil {
		t.Fatal(err)
	}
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
	if strings.Contains(text, "3 人") || strings.Contains(text, "ROLE_REMINDER") || strings.Contains(text, "正文") {
		t.Fatalf("quiet role reminder reached notification text: %q", text)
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
	if got := teamMonitorNoticeText(recovery); strings.Contains(got, "职责提醒") || strings.Contains(got, "3 人") {
		t.Fatalf("quiet role recovery reached notification text: %q", got)
	}

	// Role reminders and their recoveries remain in the audit log, but never
	// reach the desktop notification callback.
	channel, err := loadTeamMonitorChannelState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	channel.enqueue(append(transitions, recovery...))
	channel.reconcileNotifyPending(restarted)
	notices := 0
	channel.flush(filepath.Join(t.TempDir(), "monitor.jsonl"), time.Now(), func(string, string) error {
		notices++
		return nil
	})
	if notices != 0 {
		t.Fatalf("role reminder/recovery reached notification callback %d times", notices)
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
	issue := teamMonitorIssue{Code: "SERVICE_UNAVAILABLE", Count: 1}
	transition := teamMonitorTransition{Event: "ALERT", Issue: issue}
	state, err := loadTeamMonitorChannelState(home)
	if err != nil {
		t.Fatal(err)
	}
	state.enqueue([]teamMonitorTransition{transition})
	notices := 0
	state.reconcileNotifyPending(&teamMonitorAlertState{active: map[string]teamMonitorIssue{teamMonitorIssueKey(issue): issue}})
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
	restarted.reconcileNotifyPending(&teamMonitorAlertState{active: map[string]teamMonitorIssue{teamMonitorIssueKey(issue): issue}})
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
	state.reconcileNotifyPending(&teamMonitorAlertState{active: map[string]teamMonitorIssue{teamMonitorIssueKey(issue): issue}})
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
	restarted.reconcileNotifyPending(&teamMonitorAlertState{active: map[string]teamMonitorIssue{teamMonitorIssueKey(issue): issue}})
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

func TestTeamMonitorOnlyConfirmedFailureAlertsReachNotificationCallback(t *testing.T) {
	project := "8e449f93-864f-47c0-bcf5-4fcfd0d9c593"
	transitions := []teamMonitorTransition{
		{Event: "ALERT", Issue: teamMonitorIssue{Code: "SERVICE_UNAVAILABLE", Count: 1}},
		{Event: "ALERT", Issue: teamMonitorIssue{Code: "SERVICE_INCOMPATIBLE", Count: 1}},
		{Event: "ALERT", Issue: teamMonitorIssue{Code: "DATABASE_UNAVAILABLE", Count: 1}},
		{Event: "ALERT", Issue: teamMonitorIssue{Code: "STORAGE_CHECK_FAILED", Count: 1}},
		{Event: "ALERT", Issue: teamMonitorIssue{Code: "DISK_LOW", Count: 1}},
		{Event: "ALERT", Issue: teamMonitorIssue{Code: "UNKNOWN", Project: project, Count: 2}},
		{Event: "ALERT", Issue: teamMonitorIssue{Code: "ROLE_REMINDER", Project: project, Count: 3}},
		{Event: "RECOVERY", Issue: teamMonitorIssue{Code: "UNCONFIRMED", Project: project, Count: 1}},
	}
	alerts := newTeamMonitorAlertState()
	for _, transition := range transitions {
		if transition.Event == "ALERT" {
			alerts.active[teamMonitorIssueKey(transition.Issue)] = transition.Issue
		}
	}
	channel := &teamMonitorChannelState{path: filepath.Join(t.TempDir(), "channel.json")}
	channel.enqueue(transitions)
	channel.reconcileNotifyPending(alerts)
	logPath := filepath.Join(t.TempDir(), "monitor.jsonl")
	notices := 0
	var gotTitle, gotText string
	notify := func(title, body string) error {
		notices++
		gotTitle, gotText = title, body
		return nil
	}
	channel.flush(logPath, time.Now(), notify)
	if notices != 1 {
		t.Fatalf("notification callback calls=%d, want one mixed batch", notices)
	}
	if gotTitle != "AgentLink 健康告警" {
		t.Fatalf("notification title=%q", gotTitle)
	}
	for _, code := range []string{"SERVICE_UNAVAILABLE", "SERVICE_INCOMPATIBLE", "DATABASE_UNAVAILABLE"} {
		if !strings.Contains(gotText, "告警 "+code) {
			t.Errorf("notification omitted allowed alert %s: %q", code, gotText)
		}
	}
	for _, code := range []string{"STORAGE_CHECK_FAILED", "DISK_LOW", "UNKNOWN", "ROLE_REMINDER", "恢复"} {
		if strings.Contains(gotText, code) {
			t.Errorf("notification included quiet transition %s: %q", code, gotText)
		}
	}
	if strings.Contains(gotText, "另有") {
		t.Fatalf("filtered mixed batch should not count quiet items: %q", gotText)
	}
	channel.flush(logPath, time.Now(), notify)
	if notices != 1 {
		t.Fatalf("successful notification was duplicated on next flush: %d calls", notices)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var events []teamMonitorLogEvent
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event teamMonitorLogEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("invalid monitor event %q: %v", line, err)
		}
		events = append(events, event)
	}
	if len(events) != len(transitions) {
		t.Fatalf("log event count=%d, want every transition (%d): %s", len(events), len(transitions), data)
	}
	seen := map[string]bool{}
	for _, event := range events {
		seen[event.Event+":"+event.Code] = true
	}
	for _, transition := range transitions {
		if !seen[transition.Event+":"+transition.Issue.Code] {
			t.Errorf("monitor log omitted %s %s: %#v", transition.Event, transition.Issue.Code, events)
		}
	}
}

func TestTeamMonitorHealthyCheckDoesNotNotify(t *testing.T) {
	state := newTeamMonitorAlertState()
	transitions := state.Update(nil)
	if len(transitions) != 0 {
		t.Fatalf("healthy check transitions=%#v", transitions)
	}
	channel := &teamMonitorChannelState{path: filepath.Join(t.TempDir(), "channel.json")}
	channel.enqueue(transitions)
	notices := 0
	channel.flush(filepath.Join(t.TempDir(), "monitor.jsonl"), time.Now(), func(string, string) error {
		notices++
		return nil
	})
	if notices != 0 {
		t.Fatalf("healthy check triggered %d notifications", notices)
	}
}

func TestTeamMonitorLegacyPendingAlertIsNotReplayedAfterHealthyProbe(t *testing.T) {
	oldConfig := teamMonitorUserConfigDir
	config := t.TempDir()
	teamMonitorUserConfigDir = func() (string, error) { return config, nil }
	t.Cleanup(func() { teamMonitorUserConfigDir = oldConfig })
	if err := os.MkdirAll(filepath.Join(config, "AgentLink"), 0700); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	issue := teamMonitorIssue{Code: "SERVICE_UNAVAILABLE", Count: 1}
	alert := teamMonitorTransition{Event: "ALERT", Issue: issue}
	channelPath, err := teamMonitorAlertStatePath(home)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := json.Marshal(struct {
		LogPending    []teamMonitorTransition `json:"log_pending,omitempty"`
		NotifyPending []teamMonitorTransition `json:"notify_pending,omitempty"`
	}{[]teamMonitorTransition{alert}, []teamMonitorTransition{alert}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(channelPath, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	channel, err := loadTeamMonitorChannelState(home)
	if err != nil {
		t.Fatal(err)
	}
	state := newTeamMonitorAlertState()
	channel.applyLogPending(state)
	logPath := filepath.Join(home, "monitor.jsonl")
	notices := 0
	notify := func(string, string) error { notices++; return nil }

	if transitions := state.Update(nil); len(transitions) != 0 {
		t.Fatalf("first healthy sample transitions=%#v", transitions)
	}
	channel.reconcileNotifyPending(state)
	channel.flush(logPath, time.Now(), notify)
	if notices != 0 {
		t.Fatalf("legacy failure notification replayed after one healthy probe: calls=%d", notices)
	}
	if len(channel.LogPending) != 0 || len(channel.NotifyPending) != 1 {
		t.Fatalf("first healthy sample should log old alert and defer its notification: %#v", channel)
	}

	transitions := state.Update(nil)
	if len(transitions) != 1 || transitions[0].Event != "RECOVERY" {
		t.Fatalf("second healthy sample recovery=%#v", transitions)
	}
	channel.enqueue(transitions)
	channel.reconcileNotifyPending(state)
	channel.flush(logPath, time.Now(), notify)
	if notices != 0 || len(channel.NotifyPending) != 0 {
		t.Fatalf("stale notification survived confirmed recovery: notices=%d state=%#v", notices, channel)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), `"event":"ALERT"`) != 1 || strings.Count(string(data), `"event":"RECOVERY"`) != 1 {
		t.Fatalf("legacy alert and recovery were not both logged exactly once: %s", data)
	}
}

func TestTeamMonitorFinalizeSeparatesActiveAndHistoricalUnknown(t *testing.T) {
	report := teamMonitorReport{
		Projects: []team.HealthProject{
			{
				Project: "p1",
				Unknown: 5,
				Anomalies: []team.AnomalySummary{
					{Alias: "old-member", Stage: "UNKNOWN", Recent: 0, Historical: 5, Undated: 0},
				},
			},
		},
		Issues: []teamMonitorIssue{
			{Code: "UNKNOWN", Project: "p1", Count: 5},
		},
	}
	finalizeTeamMonitorHealth(&report)
	if report.Healthy || !report.ActiveHealthy || report.HistoricalUnknown != 5 || len(report.ActiveIssues) != 0 {
		t.Fatalf("historical-only unknown mismatch: %+v", report)
	}
	report.Projects[0].Anomalies = append(report.Projects[0].Anomalies, team.AnomalySummary{Alias: "live-member", Stage: "UNKNOWN", Recent: 1, Historical: 0, Undated: 0})
	report.Projects[0].Unknown = 6
	report.Issues[0].Count = 6
	finalizeTeamMonitorHealth(&report)
	if report.ActiveHealthy || len(report.ActiveIssues) != 1 || report.ActiveIssues[0].Count != 1 {
		t.Fatalf("active unknown mismatch: %+v", report)
	}
}

func TestTeamMonitorLogPendingFIFOIsBoundedAndPreservesAlertRecovery(t *testing.T) {
	const limit = 512
	state := &teamMonitorChannelState{path: filepath.Join(t.TempDir(), "channel.json")}
	transitions := make([]teamMonitorTransition, 0, limit+1)
	for i := 0; i < limit+1; i++ {
		issue := teamMonitorIssue{Code: "UNKNOWN", Project: fmt.Sprintf("00000000-0000-0000-0000-%012x", i+1), Count: int64(i + 1)}
		transitions = append(transitions, teamMonitorTransition{Event: "ALERT", Issue: issue})
	}
	state.enqueue(transitions)
	if len(state.LogPending) != limit+1 {
		t.Fatalf("successful write queue was truncated early: pending=%d", len(state.LogPending))
	}
	writePath := filepath.Join(t.TempDir(), "monitor.jsonl")
	state.flush(writePath, time.Now(), func(string, string) error { return nil })
	if len(state.LogPending) != 0 {
		t.Fatalf("successful batch left events pending: %d", len(state.LogPending))
	}
	data, err := os.ReadFile(writePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), `"event":"ALERT"`) != limit+1 {
		t.Fatalf("successful batch dropped log events: %d", strings.Count(string(data), `"event":"ALERT"`))
	}

	failed := &teamMonitorChannelState{path: filepath.Join(t.TempDir(), "channel.json")}
	failed.enqueue(transitions)
	failed.flush(filepath.Join(t.TempDir(), "missing", "monitor.jsonl"), time.Now(), func(string, string) error { return nil })
	if len(failed.LogPending) != limit {
		t.Fatalf("failed write queue length=%d, want last %d", len(failed.LogPending), limit)
	}
	if got := failed.LogPending[0].Issue.Project; got != fmt.Sprintf("00000000-0000-0000-0000-%012x", 2) {
		t.Fatalf("oldest pending event=%q, want second event after eviction", got)
	}
	if got := failed.LogPending[len(failed.LogPending)-1].Issue.Project; got != fmt.Sprintf("00000000-0000-0000-0000-%012x", limit+1) {
		t.Fatalf("newest pending event=%q", got)
	}

	home := t.TempDir()
	issue := teamMonitorIssue{Code: "SERVICE_UNAVAILABLE", Count: 1}
	alert := teamMonitorTransition{Event: "ALERT", Issue: issue}
	recovery := teamMonitorTransition{Event: "RECOVERY", Issue: issue}
	channel := &teamMonitorChannelState{path: filepath.Join(home, "state.json")}
	channel.enqueue([]teamMonitorTransition{alert})
	channel.flush(filepath.Join(home, "missing", "monitor.jsonl"), time.Now(), func(string, string) error { return nil })
	channel.enqueue([]teamMonitorTransition{recovery})
	if len(channel.LogPending) != 2 || channel.LogPending[0].Event != "ALERT" || channel.LogPending[1].Event != "RECOVERY" {
		t.Fatalf("pending audit transitions lost FIFO order: %#v", channel.LogPending)
	}
	logPath := filepath.Join(home, "monitor.jsonl")
	channel.flush(logPath, time.Now(), func(string, string) error { return nil })
	data, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), `"event":"ALERT"`) != 1 || strings.Count(string(data), `"event":"RECOVERY"`) != 1 {
		t.Fatalf("recovered log write omitted alert/recovery: %s", data)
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
	if strings.Index(text, "告警 DATABASE_UNAVAILABLE") < 0 || strings.Index(text, "告警 SERVICE_UNAVAILABLE") < 0 || strings.Contains(text, "DISK_LOW") || strings.Contains(text, "另有") {
		t.Fatalf("notice should include only notifiable alerts: %s", text)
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

func TestTeamMonitorReportsInFlightStallAndHighDuplicateAcks(t *testing.T) {
	oldDisk, oldProbe, oldRead := teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadHealth
	t.Cleanup(func() {
		teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadHealth = oldDisk, oldProbe, oldRead
	})
	teamMonitorDiskAvailable = func(string) (uint64, error) { return teamRecommendedFree + 1, nil }
	teamMonitorProbeService = func(context.Context, string) error { return nil }
	teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) {
		return []team.HealthProject{{
			Project:               "11111111-1111-4111-8111-111111111111",
			Ready:                 2,
			StalledInFlight:       2,
			OldestInFlightSeconds: 188,
			HighDuplicateAcks:     1,
			MaxDuplicateAcks:      312,
		}}, nil
	}
	report := collectTeamMonitorReport(context.Background(), t.TempDir(), time.Now())
	if report.ActiveHealthy {
		t.Fatalf("expected ActiveHealthy=false for in-flight stall and high duplicate_acks: %+v", report)
	}
	got := map[string]teamMonitorIssue{}
	for _, issue := range report.ActiveIssues {
		got[issue.Code] = issue
	}
	if got["ATTEMPTED_OVER_120S"].Count != 2 || got["ATTEMPTED_OVER_120S"].OldestInFlightSeconds != 188 {
		t.Fatalf("missing/wrong ATTEMPTED_OVER_120S: %+v", got["ATTEMPTED_OVER_120S"])
	}
	if got["HIGH_DUPLICATE_ACKS"].Count != 1 || got["HIGH_DUPLICATE_ACKS"].MaxDuplicateAcks != 312 {
		t.Fatalf("missing/wrong HIGH_DUPLICATE_ACKS: %+v", got["HIGH_DUPLICATE_ACKS"])
	}
	if !validTeamMonitorTransition(teamMonitorTransition{Event: "ALERT", Issue: got["ATTEMPTED_OVER_120S"]}) ||
		!validTeamMonitorTransition(teamMonitorTransition{Event: "ALERT", Issue: got["HIGH_DUPLICATE_ACKS"]}) {
		t.Fatalf("new issue codes rejected by transition validator: %+v", got)
	}
	if isTeamMonitorNotifiableAlert(teamMonitorTransition{Event: "ALERT", Issue: got["ATTEMPTED_OVER_120S"]}) ||
		isTeamMonitorNotifiableAlert(teamMonitorTransition{Event: "ALERT", Issue: got["HIGH_DUPLICATE_ACKS"]}) {
		t.Fatalf("project-scoped alerts must not bypass desktop popup suppression: %+v", got)
	}
}

func TestTeamMonitorQueuedOver120UsesExactCountAcrossRoutes(t *testing.T) {
	oldDisk, oldProbe, oldRead := teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadHealth
	t.Cleanup(func() {
		teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadHealth = oldDisk, oldProbe, oldRead
	})
	teamMonitorDiskAvailable = func(string) (uint64, error) { return teamRecommendedFree + 1, nil }
	teamMonitorProbeService = func(context.Context, string) error { return nil }
	teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) {
		return []team.HealthProject{{
			Project:             "11111111-1111-4111-8111-111111111111",
			Ready:               2,
			Queued:              9,
			Stalled:             0,
			QueuedOver120:       4,
			OldestQueuedSeconds: 200,
		}}, nil
	}
	report := collectTeamMonitorReport(context.Background(), t.TempDir(), time.Now())
	var found *teamMonitorIssue
	for i := range report.ActiveIssues {
		if report.ActiveIssues[i].Code == "QUEUED_OVER_120S" {
			found = &report.ActiveIssues[i]
			break
		}
	}
	if found == nil || found.Count != 4 || found.OldestQueuedSeconds != 200 {
		t.Fatalf("QUEUED_OVER_120S=%+v, want count=4 oldest=200", found)
	}
}

func TestProbeTeamServiceAndPresenceSingleHandshake(t *testing.T) {
	runCase := func(t *testing.T, serverVersion int64, wantErr error, wantOps []string, wantPresOK bool) {
		t.Helper()
		home := t.TempDir()
		secret := "test-install-secret-1234567890"
		var mu sync.Mutex
		var ops []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req team.Request
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			mu.Lock()
			ops = append(ops, req.Op)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch req.Op {
			case "handshake":
				_ = json.NewEncoder(w).Encode(team.Response{
					State:     "VERIFIED",
					Version:   serverVersion,
					Challenge: teamHandshakeServerMAC(secret, req.Challenge),
				})
			case "health-probe":
				_ = json.NewEncoder(w).Encode(team.Response{State: "READY"})
			case "dashboard-presence":
				_ = json.NewEncoder(w).Encode(team.Response{
					State:    "READY",
					Presence: []team.Presence{{Project: "p1", Alias: "a1", LastChannel: time.Now().Unix()}},
				})
			default:
				http.Error(w, "unexpected op", http.StatusBadRequest)
			}
		}))
		defer srv.Close()
		addr := strings.TrimPrefix(srv.URL, "http://")
		if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: addr, Secret: secret}); err != nil {
			t.Fatal(err)
		}
		err, pres, presOK := probeTeamMonitorWithPresence(context.Background(), home)
		if wantErr != nil {
			if !errors.Is(err, wantErr) {
				t.Fatalf("err=%v, want %v", err, wantErr)
			}
		} else if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if presOK != wantPresOK {
			t.Fatalf("presOK=%v, want %v", presOK, wantPresOK)
		}
		if wantPresOK && len(pres) != 1 {
			t.Fatalf("presence len=%d, want 1", len(pres))
		}
		mu.Lock()
		gotOps := append([]string(nil), ops...)
		mu.Unlock()
		if strings.Join(gotOps, ",") != strings.Join(wantOps, ",") {
			t.Fatalf("ops=%v, want %v", gotOps, wantOps)
		}
	}

	t.Run("compatible_single_handshake", func(t *testing.T) {
		runCase(t, teamProtocolVersion, nil, []string{"handshake", "health-probe", "dashboard-presence"}, true)
	})
	t.Run("incompatible_stops_after_handshake", func(t *testing.T) {
		runCase(t, teamProtocolVersion-1, errTeamIncompatible, []string{"handshake"}, false)
	})
}
