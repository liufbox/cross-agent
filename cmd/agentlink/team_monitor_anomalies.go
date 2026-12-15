package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"time"

	"agentlink/internal/team"
)

type teamMonitorAnomalyKey struct{ member, message string }
type teamMonitorAnomalyValue struct {
	stage   string
	started int64
}
type teamMonitorAnomalyProject struct {
	ids     map[teamMonitorAnomalyKey]teamMonitorAnomalyValue
	limited bool
	gap     bool
}
type teamMonitorAnomalyState struct {
	projects map[string]teamMonitorAnomalyProject
	gap      bool
	pending  []teamMonitorAnomalyEvent
}

const teamMonitorMaxAnomalyPending = 512

type teamMonitorAnomalyEvent struct {
	AtUTC         string `json:"at_utc"`
	Kind          string `json:"kind"`
	Project       string `json:"project"`
	Member        string `json:"member"`
	Stage         string `json:"stage"`
	Count         int64  `json:"count"`
	Recent        int64  `json:"recent,omitempty"`
	Historical    int64  `json:"historical,omitempty"`
	Undated       int64  `json:"undated,omitempty"`
	OldestSeconds int64  `json:"oldest_seconds,omitempty"`
}

func newTeamMonitorAnomalyState() *teamMonitorAnomalyState {
	return &teamMonitorAnomalyState{projects: make(map[string]teamMonitorAnomalyProject)}
}

func (s *teamMonitorAnomalyState) ObserveFailure() {
	s.gap = true
	for id, project := range s.projects {
		project.gap = true
		s.projects[id] = project
	}
}
func (s *teamMonitorAnomalyState) ClearPending() { s.pending = nil }

func (s *teamMonitorAnomalyState) Update(projects []team.HealthProject) []teamMonitorAnomalyEvent {
	return s.UpdateAt(projects, time.Now())
}

func (s *teamMonitorAnomalyState) UpdateAt(projects []team.HealthProject, sampledAt time.Time) []teamMonitorAnomalyEvent {
	if s.projects == nil {
		s.projects = make(map[string]teamMonitorAnomalyProject)
	}
	var events []teamMonitorAnomalyEvent
	now := sampledAt.Unix()
	seenProjects := make(map[string]bool, len(projects))
	for _, project := range projects {
		seenProjects[project.Project] = true
		old, exists := s.projects[project.Project]
		if project.AnomalyDetailLimited {
			if !exists || !old.limited {
				limitEvents := teamMonitorBaselineEvents(project, "DETAIL_LIMITED")
				if len(limitEvents) == 0 {
					limitEvents = append(limitEvents, teamMonitorAnomalyEvent{Kind: "DETAIL_LIMITED", Project: project.Project})
				}
				events = append(events, limitEvents...)
			}
			s.projects[project.Project] = teamMonitorAnomalyProject{limited: true, gap: true}
			continue
		}
		current := make(map[teamMonitorAnomalyKey]teamMonitorAnomalyValue)
		for _, item := range project.AnomalyIDsForWatch() {
			current[teamMonitorAnomalyKey{item.MemberID, item.MessageID}] = teamMonitorAnomalyValue{item.Stage, item.StartedAt}
		}
		if !exists || old.limited || old.gap || s.gap {
			kind := "BASELINE"
			if exists || s.gap || old.gap {
				kind = "REBUILT"
			}
			if old.limited {
				kind = "DETAIL_REBUILT"
			}
			if kind != "BASELINE" {
				events = append(events, teamMonitorAnomalyEvent{Kind: kind, Project: project.Project})
			}
			events = append(events, teamMonitorBaselineEvents(project, kind)...)
			s.projects[project.Project] = teamMonitorAnomalyProject{ids: current}
			continue
		}
		events = append(events, teamMonitorDiffEvents(project.Project, old.ids, current, now)...)
		s.projects[project.Project] = teamMonitorAnomalyProject{ids: current}
	}
	for id := range s.projects {
		if !seenProjects[id] {
			delete(s.projects, id)
		}
	}
	s.gap = false
	stamp := sampledAt.UTC().Format(time.RFC3339Nano)
	for i := range events {
		events[i].AtUTC = stamp
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].Project != events[j].Project {
			return events[i].Project < events[j].Project
		}
		if events[i].Member != events[j].Member {
			return events[i].Member < events[j].Member
		}
		if events[i].Kind != events[j].Kind {
			return events[i].Kind < events[j].Kind
		}
		return events[i].Stage < events[j].Stage
	})
	s.pending = append(s.pending, events...)
	if len(s.pending) > teamMonitorMaxAnomalyPending {
		s.pending = append([]teamMonitorAnomalyEvent(nil), s.pending[len(s.pending)-teamMonitorMaxAnomalyPending:]...)
	}
	return append([]teamMonitorAnomalyEvent(nil), s.pending...)
}

func teamMonitorBaselineEvents(project team.HealthProject, kind string) []teamMonitorAnomalyEvent {
	var out []teamMonitorAnomalyEvent
	for _, item := range project.Anomalies {
		count := item.Recent + item.Historical + item.Undated
		if count == 0 {
			continue
		}
		out = append(out, teamMonitorAnomalyEvent{Kind: kind, Project: project.Project, Member: teamMonitorMemberHash(item.WatchMemberID()), Stage: item.Stage, Count: count, Recent: item.Recent, Historical: item.Historical, Undated: item.Undated, OldestSeconds: item.OldestSeconds})
	}
	return out
}

type teamMonitorAnomalyGroup struct {
	kind, project, member, stage               string
	count, recent, historical, undated, oldest int64
}
type teamMonitorAnomalyGroupKey struct{ kind, project, member, stage string }

func teamMonitorDiffEvents(project string, old, current map[teamMonitorAnomalyKey]teamMonitorAnomalyValue, now int64) []teamMonitorAnomalyEvent {
	groups := make(map[teamMonitorAnomalyGroupKey]teamMonitorAnomalyGroup)
	add := func(kind, member, stage string, value teamMonitorAnomalyValue) {
		g := teamMonitorAnomalyGroup{kind: kind, project: project, member: teamMonitorMemberHash(member), stage: stage}
		g.count = 1
		if value.started <= 0 {
			g.undated = 1
		} else if value.started >= now-900 {
			g.recent = 1
		} else {
			g.historical = 1
		}
		if value.started > 0 && now > value.started {
			g.oldest = now - value.started
		}
		key := teamMonitorAnomalyGroupKey{g.kind, g.project, g.member, g.stage}
		prev := groups[key]
		g.count += prev.count
		g.recent += prev.recent
		g.historical += prev.historical
		g.undated += prev.undated
		if prev.oldest > g.oldest {
			g.oldest = prev.oldest
		}
		groups[key] = g
	}
	for key, value := range current {
		previous, ok := old[key]
		if !ok {
			add("ADDED", key.member, value.stage, value)
			continue
		}
		value.started = earliestAnomalyTime(previous.started, value.started)
		current[key] = value
		if previous.stage != value.stage {
			add("STAGE_CHANGED", key.member, previous.stage+"->"+value.stage, value)
		}
	}
	for key, value := range old {
		if _, ok := current[key]; !ok {
			add("REMOVED", key.member, value.stage, value)
		}
	}
	out := make([]teamMonitorAnomalyEvent, 0, len(groups))
	for _, g := range groups {
		out = append(out, teamMonitorAnomalyEvent{Kind: g.kind, Project: g.project, Member: g.member, Stage: g.stage, Count: g.count, Recent: g.recent, Historical: g.historical, Undated: g.undated, OldestSeconds: g.oldest})
	}
	return out
}

func earliestAnomalyTime(first, second int64) int64 {
	if first <= 0 {
		return second
	}
	if second <= 0 || first < second {
		return first
	}
	return second
}

func teamMonitorMemberHash(member string) string {
	if member == "" {
		return "unknown"
	}
	digest := sha256.Sum256([]byte(member))
	return hex.EncodeToString(digest[:8])
}

func appendTeamMonitorAnomalyEvents(path string, now time.Time, events []teamMonitorAnomalyEvent) error {
	if len(events) == 0 {
		return nil
	}
	for i := range events {
		if events[i].AtUTC == "" {
			events[i].AtUTC = now.UTC().Format(time.RFC3339Nano)
		}
	}
	var data bytes.Buffer
	for _, event := range events {
		line, err := json.Marshal(event)
		if err != nil {
			return err
		}
		data.Write(line)
		data.WriteByte('\n')
	}
	info, err := os.Stat(path)
	if err == nil && info.Size()+int64(data.Len()) > teamMonitorMaxLogBytes {
		if err := os.Remove(path + ".1"); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := os.Rename(path, path+".1"); err != nil {
			return err
		}
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data.Bytes())
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}
