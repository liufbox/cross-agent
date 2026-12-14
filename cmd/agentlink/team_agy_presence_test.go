package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestAGYPresenceOptInMultipleSessionsStopAndRemoval(t *testing.T) {
	home := t.TempDir()
	projects := createAGYProjects(t, home, 1)
	const session1 = "123e4567-e89b-42d3-a456-426614174011"
	const session2 = "123e4567-e89b-42d3-a456-426614174012"
	now := time.Now().Unix()

	if err := runAGYHook(t, home, projects[0], agyHookEvent{HookEventName: "PreInvocation", ConversationID: session1, LastUserInput: "ordinary request"}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "agy-presence")); !os.IsNotExist(err) {
		t.Fatalf("opt-out created status files: %v", err)
	}
	if err := runAGYHook(t, home, projects[0], agyHookEvent{HookEventName: "PreInvocation", ConversationID: session1, LastUserInput: "AgentLink 看板登记 开发者_一"}, now); err != nil {
		t.Fatal(err)
	}
	if err := runAGYHook(t, home, projects[0], agyHookEvent{HookEventName: "PreInvocation", ConversationID: session2, LastUserInput: "AgentLink 看板登记 测试"}, now); err != nil {
		t.Fatal(err)
	}
	if err := runAGYHook(t, home, projects[0], agyHookEvent{HookEventName: "Stop", ConversationID: session1, FullyIdle: true}, now+10); err != nil {
		t.Fatal(err)
	}
	if err := runAGYHook(t, home, projects[0], agyHookEvent{HookEventName: "Stop", ConversationID: session1, FullyIdle: false}, now+20); err != nil {
		t.Fatal(err)
	}
	dashboard := []team.DashboardProject{{Project: projects[0]}}
	if err := appendAGYPresence(home, dashboard, now+20); err != nil {
		t.Fatal(err)
	}
	if len(dashboard[0].Members) != 2 {
		t.Fatalf("members=%#v, want two registered sessions", dashboard[0].Members)
	}
	states := map[string]string{}
	for _, member := range dashboard[0].Members {
		states[member.Role] = member.SessionStatus
		if member.Platform != "antigravity" || member.State != "OBSERVED" || !strings.HasPrefix(member.Alias, "agy-") {
			t.Fatalf("unexpected dashboard member: %#v", member)
		}
	}
	if states["开发者_一"] != "ACTIVE" || states["测试"] != "ACTIVE" {
		t.Fatalf("Stop false did not restore ACTIVE: %#v", states)
	}
	if err := runAGYHook(t, home, projects[0], agyHookEvent{HookEventName: "PreInvocation", ConversationID: session1, LastUserInput: "AgentLink 看板移除"}, now+30); err != nil {
		t.Fatal(err)
	}
	dashboard = []team.DashboardProject{{Project: projects[0]}}
	if err := appendAGYPresence(home, dashboard, now+30); err != nil || len(dashboard[0].Members) != 1 {
		t.Fatalf("removal did not remove only the opted-in session: %#v, %v", dashboard, err)
	}
}

func TestAGYPresenceFreshnessProjectIsolationAndIgnoredEvents(t *testing.T) {
	home := t.TempDir()
	projects := createAGYProjects(t, home, 2)
	const session1 = "123e4567-e89b-42d3-a456-426614174021"
	const session2 = "123e4567-e89b-42d3-a456-426614174022"
	now := time.Now().Unix()
	if err := runAGYHook(t, home, projects[0], agyHookEvent{HookEventName: "PreInvocation", ConversationID: session1, LastUserInput: "AgentLink 看板登记 alpha"}, now); err != nil {
		t.Fatal(err)
	}
	if err := runAGYHook(t, home, projects[1], agyHookEvent{HookEventName: "PreInvocation", ConversationID: session2, LastUserInput: "AgentLink 看板登记 beta"}, now-16*60); err != nil {
		t.Fatal(err)
	}
	if err := runAGYHook(t, home, projects[0], agyHookEvent{HookEventName: "PreInvocation", ConversationID: session1, RootConversationID: "123e4567-e89b-42d3-a456-426614174099", LastUserInput: "AgentLink 看板登记 wrong"}, now+1); err != nil {
		t.Fatal(err)
	}
	if err := runAGYHook(t, home, projects[0], agyHookEvent{HookEventName: "SessionStart", ConversationID: "123e4567-e89b-42d3-a456-426614174023", LastUserInput: "AgentLink 看板登记 ignored"}, now+1); err != nil {
		t.Fatal(err)
	}
	if err := runAGYHook(t, home, projects[0], agyHookEvent{HookEventName: "PreInvocation", ConversationID: "123e4567-e89b-42d3-a456-426614174024", LastUserInput: "AgentLink 看板登记 too long!"}, now+1); err != nil {
		t.Fatal(err)
	}
	rows := []team.DashboardProject{{Project: projects[0]}, {Project: projects[1]}}
	if err := appendAGYPresence(home, rows, now); err != nil {
		t.Fatal(err)
	}
	if len(rows[0].Members) != 1 || rows[0].Members[0].Role != "alpha" || rows[0].Members[0].SessionStatus != "ACTIVE" {
		t.Fatalf("project 1 presence mismatch: %#v", rows[0].Members)
	}
	if len(rows[1].Members) != 1 || rows[1].Members[0].Role != "beta" || rows[1].Members[0].SessionStatus != "UNKNOWN" {
		t.Fatalf("project 2 stale presence mismatch: %#v", rows[1].Members)
	}
}

func TestAGYPresenceRegistrationValidatesProjectAndStoresOnlyStatus(t *testing.T) {
	home := t.TempDir()
	const session = "123e4567-e89b-42d3-a456-426614174031"
	now := time.Now().Unix()
	if err := processAGYHook(context.Background(), home, "123e4567-e89b-42d3-a456-426614174032", strings.NewReader(`{"hookEventName":"PreInvocation","conversationId":"`+session+`","lastUserInput":"AgentLink 看板登记 alpha"}`), now); err == nil {
		t.Fatal("registration succeeded for a missing project")
	}
	if _, err := os.Stat(filepath.Join(home, "team.db")); !os.IsNotExist(err) {
		t.Fatalf("read-only project check created a database: %v", err)
	}
	project := createAGYProjects(t, home, 1)[0]
	if err := runAGYHook(t, home, project, agyHookEvent{HookEventName: "PreInvocation", ConversationID: session, LastUserInput: "AgentLink 看板登记 alpha"}, now); err != nil {
		t.Fatal(err)
	}
	path, err := agyStatusPath(home, project, session)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), session) || strings.Contains(string(data), "lastUserInput") || strings.Contains(string(data), "credentials") {
		t.Fatalf("private hook data was persisted: %s", data)
	}
	var status agySessionStatus
	if err := json.Unmarshal(data, &status); err != nil || status.Label != "alpha" || status.State != "ACTIVE" || status.EventTime != now {
		t.Fatalf("unexpected status JSON: %#v, %v", status, err)
	}
	info, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatalf("status file is not private: info=%v err=%v", info, err)
	}
}

func runAGYHook(t *testing.T, home, project string, event agyHookEvent, now int64) error {
	t.Helper()
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return processAGYHook(context.Background(), home, project, strings.NewReader(string(data)), now)
}

func TestAGYStopCannotRestoreRemovedObservation(t *testing.T) {
	home := t.TempDir()
	project := createAGYProjects(t, home, 1)[0]
	session := "123e4567-e89b-42d3-a456-426614174031"
	now := time.Now().Unix()
	event := agyHookEvent{HookEventName: "PreInvocation", ConversationID: session, LastUserInput: "AgentLink 看板登记 test"}
	if err := runAGYHook(t, home, project, event, now); err != nil {
		t.Fatal(err)
	}
	path, err := agyStatusPath(home, project, session)
	if err != nil {
		t.Fatal(err)
	}
	locked, err := lockAGYStatus(context.Background(), filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		result <- runAGYHook(t, home, project, agyHookEvent{HookEventName: "Stop", ConversationID: session, FullyIdle: true}, now+1)
	}()
	time.Sleep(40 * time.Millisecond)
	err = removeAGYStatus(path)
	locked()
	if err != nil {
		t.Fatal(err)
	}
	if err = <-result; err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("removed observation reappeared: %v", err)
	}
}

func createAGYProjects(t *testing.T, home string, count int) []string {
	t.Helper()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	projects := make([]string, 0, count)
	for i := 0; i < count; i++ {
		response, err := s.Do(team.Request{Op: "create", Project: "AGY " + string(rune('A'+i)), Platform: "codex", Native: "agy-session-" + string(rune('a'+i)), Secret: "secret", Alias: "master"})
		if err != nil {
			t.Fatal(err)
		}
		projects = append(projects, response.Project)
	}
	return projects
}
