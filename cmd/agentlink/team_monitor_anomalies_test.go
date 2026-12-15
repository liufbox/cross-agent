package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamMonitorAnomalyDiffGroupsByMemberAndStage(t *testing.T) {
	now := int64(1_900_000_000)
	old := map[teamMonitorAnomalyKey]teamMonitorAnomalyValue{
		{"m", "old-1"}: {stage: "QUEUED", started: now - 1000},
		{"m", "old-2"}: {stage: "QUEUED", started: now - 50},
	}
	current := map[teamMonitorAnomalyKey]teamMonitorAnomalyValue{
		{"m", "new-1"}: {stage: "QUEUED", started: now - 10},
		{"m", "new-2"}: {stage: "QUEUED", started: now - 901},
		{"m", "old-1"}: {stage: "UNKNOWN", started: now - 1000},
	}
	events := teamMonitorDiffEvents("p", old, current, now)
	byKind := map[string]teamMonitorAnomalyEvent{}
	for _, event := range events {
		byKind[event.Kind+"/"+event.Stage] = event
	}
	added := byKind["ADDED/QUEUED"]
	if added.Count != 2 || added.Recent != 1 || added.Historical != 1 || added.OldestSeconds != 901 {
		t.Fatalf("different age rows were not coalesced: %+v", added)
	}
	if byKind["REMOVED/QUEUED"].Count != 1 || byKind["STAGE_CHANGED/QUEUED->UNKNOWN"].Count != 1 {
		t.Fatalf("missing removal or stage transition: %+v", events)
	}
	encoded, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"old-1", "old-2", "new-1", "new-2"} {
		if strings.Contains(string(encoded), id) {
			t.Fatalf("message identifier leaked to event log: %s", encoded)
		}
	}
}

func TestTeamMonitorStageChangeRetainsEarliestStartForRemoval(t *testing.T) {
	now := int64(1_900_000_000)
	key := teamMonitorAnomalyKey{"m", "message"}
	old := map[teamMonitorAnomalyKey]teamMonitorAnomalyValue{key: {stage: "CLAIMED", started: now - 300}}
	current := map[teamMonitorAnomalyKey]teamMonitorAnomalyValue{key: {stage: "UNKNOWN", started: now - 1}}
	events := teamMonitorDiffEvents("p", old, current, now)
	if current[key].started != now-300 {
		t.Fatalf("stage transition overwrote the earliest known start: %+v", current[key])
	}
	if len(events) != 1 || events[0].Kind != "STAGE_CHANGED" || events[0].OldestSeconds != 300 {
		t.Fatalf("unexpected stage-change event: %+v", events)
	}
	removed := teamMonitorDiffEvents("p", current, map[teamMonitorAnomalyKey]teamMonitorAnomalyValue{}, now+30)
	if len(removed) != 1 || removed[0].Kind != "REMOVED" || removed[0].OldestSeconds != 330 {
		t.Fatalf("removal did not retain the earliest known start: %+v", removed)
	}
}

func TestTeamMonitorAnomalyLimitRebuildAndPendingBound(t *testing.T) {
	state := newTeamMonitorAnomalyState()
	limited := team.HealthProject{Project: "p", AnomalyDetailLimited: true, Anomalies: []team.AnomalySummary{{Stage: "UNKNOWN", Recent: 5, Historical: 3, Undated: 2}}}
	if got := state.UpdateAt([]team.HealthProject{limited}, time.Unix(1000, 0)); len(got) != 1 || got[0].Kind != "DETAIL_LIMITED" || got[0].Count != 10 {
		t.Fatalf("limit transition=%+v", got)
	}
	state.ClearPending()
	if got := state.UpdateAt([]team.HealthProject{limited}, time.Unix(1030, 0)); len(got) != 0 {
		t.Fatalf("repeated limit transition=%+v", got)
	}
	complete := team.HealthProject{Project: "p", Anomalies: []team.AnomalySummary{{Alias: "a", Stage: "UNKNOWN", Recent: 1}}}
	if got := state.UpdateAt([]team.HealthProject{complete}, time.Unix(1060, 0)); len(got) != 2 || got[0].Kind != "DETAIL_REBUILT" || got[1].Kind != "DETAIL_REBUILT" {
		t.Fatalf("rebuild transition=%+v", got)
	}
	state.ClearPending()
	if got := state.UpdateAt(nil, time.Unix(1090, 0)); len(got) != 0 {
		t.Fatalf("project removal generated events=%+v", got)
	}
	if len(state.projects) != 0 {
		t.Fatalf("disappeared project snapshot retained: %+v", state.projects)
	}
	state.UpdateAt([]team.HealthProject{complete}, time.Unix(1100, 0))
	state.ClearPending()
	state.ObserveFailure()
	zero := team.HealthProject{Project: "p", Anomalies: []team.AnomalySummary{}}
	if got := state.UpdateAt([]team.HealthProject{zero}, time.Unix(1130, 0)); len(got) != 1 || got[0].Kind != "REBUILT" || got[0].Count != 0 {
		t.Fatalf("first success after an observation gap should rebuild baseline: %+v", got)
	}
	state.ClearPending()
	state.pending = make([]teamMonitorAnomalyEvent, teamMonitorMaxAnomalyPending+3)
	for i := range state.pending {
		state.pending[i].Count = int64(i)
	}
	state.UpdateAt(nil, time.Unix(1120, 0))
	if len(state.pending) != teamMonitorMaxAnomalyPending {
		t.Fatalf("pending queue is not bounded: %d", len(state.pending))
	}
}

func TestTeamMonitorLimitRecoveryWithZeroAnomaliesStillLogsGap(t *testing.T) {
	state := newTeamMonitorAnomalyState()
	limited := team.HealthProject{Project: "p", AnomalyDetailLimited: true, Anomalies: []team.AnomalySummary{{Stage: "UNKNOWN", Recent: 257}}}
	state.UpdateAt([]team.HealthProject{limited}, time.Unix(1000, 0))
	state.ClearPending()
	zero := team.HealthProject{Project: "p", Anomalies: []team.AnomalySummary{}}
	events := state.UpdateAt([]team.HealthProject{zero}, time.Unix(1030, 0))
	found := false
	for _, event := range events {
		if event.Kind == "DETAIL_REBUILT" && event.Project == "p" && event.Count == 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("empty recovery after detail truncation lost its observation gap: %+v", events)
	}
}

func TestTeamMonitorAnomalyLogRotationPreservesAlertRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.jsonl")
	issue := teamMonitorIssue{Code: "UNKNOWN", Project: "p", Count: 1}
	if err := appendTeamMonitorEvent(path, time.Unix(1000, 0), teamMonitorTransition{Event: "ALERT", Issue: issue}); err != nil {
		t.Fatal(err)
	}
	padding := strings.Repeat("{"+strings.Repeat(" ", 60000)+"}\n", 18)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(padding)); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	event := teamMonitorAnomalyEvent{Kind: "ADDED", Project: "p", Member: "0123456789abcdef", Stage: "UNKNOWN", Count: 1}
	if err := appendTeamMonitorAnomalyEvents(path, time.Unix(1030, 0), []teamMonitorAnomalyEvent{event}); err != nil {
		t.Fatal(err)
	}
	state := newTeamMonitorAlertState()
	if err := loadTeamMonitorState(path, state); err != nil {
		t.Fatal(err)
	}
	if _, ok := state.active[teamMonitorIssueKey(issue)]; !ok {
		t.Fatal("anomaly log rotation disturbed the existing alert state")
	}
}

func TestTeamMonitorAnomalyLogPendingPersistsWithoutNotification(t *testing.T) {
	dir := t.TempDir()
	state := &teamMonitorChannelState{path: filepath.Join(dir, "alerts.json")}
	logPath := filepath.Join(dir, "monitor.jsonl")
	state.setAnomalyLogPending(true)
	notifications := 0
	state.flush(logPath, time.Unix(1000, 0), func(string, string) error {
		notifications++
		return nil
	})
	data, err := os.ReadFile(state.path)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded teamMonitorChannelState
	if err := json.Unmarshal(data, &reloaded); err != nil {
		t.Fatal(err)
	}
	reloaded.path = state.path
	if codes := reloaded.issueCodes(); len(codes) != 1 || codes[0] != "ALERT_LOG_FAILED" {
		t.Fatalf("persisted B1 log failure missing from channel health: %v", codes)
	}
	if notifications != 0 {
		t.Fatalf("B1 log failure unexpectedly notified desktop: %d", notifications)
	}
	if err := appendTeamMonitorAnomalyEvents(logPath, time.Unix(1030, 0), []teamMonitorAnomalyEvent{{Kind: "B1_LOG_RECHECK"}}); err != nil {
		t.Fatal(err)
	}
	reloaded.setAnomalyLogPending(false)
	reloaded.flush(logPath, time.Unix(1030, 0), func(string, string) error {
		notifications++
		return nil
	})
	if _, err := os.Stat(state.path); !os.IsNotExist(err) {
		t.Fatalf("successfully retried B1 log failure state was not removed: %v", err)
	}
	if notifications != 0 {
		t.Fatalf("B1 log retry unexpectedly notified desktop: %d", notifications)
	}
}
