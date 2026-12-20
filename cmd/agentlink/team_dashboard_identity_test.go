package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamDashboardNamesDoNotChangeTeamIdentityOrRouting(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "isolated-project", "team.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	const (
		senderNative = "11111111-2222-4333-8444-000000000001"
		nativeNative = "11111111-2222-4333-8444-000000000002"
		crossNative  = "11111111-2222-4333-8444-000000000003"
		otherNative  = "11111111-2222-4333-8444-000000000004"
		senderSecret = "temporary-sender-secret"
		nativeSecret = "temporary-native-secret"
		crossSecret  = "temporary-cross-secret"
		otherSecret  = "temporary-other-secret"
	)
	created := teamDashboardIdentityReady(t, s, team.Request{
		Op: "create", Project: "Isolated dashboard identity test", Platform: "codex",
		Native: senderNative, Secret: senderSecret, Alias: "sender", Role: "coordinator",
	})
	native := teamDashboardIdentityReady(t, s, team.Request{
		Op: "join", Project: created.Project, Platform: "codex", Native: nativeNative,
		Secret: nativeSecret, Alias: "native-target", Role: "worker",
	})
	cross := teamDashboardIdentityReady(t, s, team.Request{
		Op: "join", Project: created.Project, Platform: "claude", Native: crossNative,
		Secret: crossSecret, Alias: "cross-target", Role: "worker",
	})
	teamDashboardIdentityReady(t, s, team.Request{
		Op: "join", Project: created.Project, Platform: "claude", Native: otherNative,
		Secret: otherSecret, Alias: "other-recipient", Role: "worker",
	})

	codexHome := filepath.Join(root, "codex-home")
	if err := os.MkdirAll(codexHome, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", codexHome)
	claudeConfig := filepath.Join(root, "claude-config")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeConfig)
	customDir := filepath.Join(claudeConfig, "projects", "isolated", crossNative)
	if err := os.MkdirAll(customDir, 0700); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(codexHome, "session_index.jsonl")
	claudeTitleDir := filepath.Join(filepath.Dir(dbPath), "claude-sessions", crossNative)
	if err := os.MkdirAll(claudeTitleDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeNames := func(senderName, nativeName, crossName string) {
		t.Helper()
		var lines []byte
		for _, item := range []struct{ id, name string }{
			{senderNative, senderName}, {nativeNative, nativeName}, {crossNative, crossName},
		} {
			line, err := json.Marshal(map[string]string{"id": item.id, "thread_name": item.name, "updated_at": time.Now().UTC().Format(time.RFC3339Nano)})
			if err != nil {
				t.Fatal(err)
			}
			lines = append(append(lines, line...), '\n')
		}
		if err := os.WriteFile(indexPath, lines, 0600); err != nil {
			t.Fatal(err)
		}
		if err := saveTeamClaudeTitle(filepath.Dir(dbPath), crossNative, crossName); err != nil {
			t.Fatal(err)
		}
		customTitle, err := json.Marshal(map[string]string{"customTitle": "Custom " + crossName, "by": "user"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(customDir, "custom-title.json"), customTitle, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeNames("Duplicate", "Duplicate", "Duplicate")
	projects, err := teamDashboardReadWithNames(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("read initial dashboard: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("dashboard projects = %d, want 1", len(projects))
	}
	initial := map[string]team.DashboardMember{}
	for _, member := range projects[0].Members {
		initial[member.Alias] = member
	}
	for alias, want := range map[string]struct{ name, source string }{"sender": {"Duplicate", "codex"}, "native-target": {"Duplicate", "codex"}, "cross-target": {"Custom Duplicate", "claude"}} {
		if initial[alias].SessionName != want.name || initial[alias].NameSource != want.source {
			t.Errorf("same-name title for %q = %q from %q, want %q from %s", alias, initial[alias].SessionName, initial[alias].NameSource, want.name, want.source)
		}
	}

	resolve := func(target string) team.Response {
		t.Helper()
		got, err := s.Do(team.Request{Op: "resolve", Project: created.Project, Platform: "codex", Native: senderNative, Secret: senderSecret, Target: target})
		if err != nil {
			t.Fatalf("resolve %s: %v", target, err)
		}
		return got
	}
	_, nativeErr := s.Do(team.Request{Op: "resolve", Project: created.Project, Platform: "codex", Native: senderNative, Secret: senderSecret, Target: "@native-target"})
	if nativeErr == nil || !strings.Contains(nativeErr.Error(), "same-machine same-agent") || !strings.Contains(nativeErr.Error(), native.Self.Alias) {
		t.Fatalf("same-platform resolve @native-target err=%v, want same-agent refusal for %s", nativeErr, native.Self.Alias)
	}
	crossRoute := resolve("@cross-target")
	if crossRoute.Route != "center" || crossRoute.Target != cross.Self.ID {
		t.Fatalf("cross-center route = %+v, want target %q", crossRoute, cross.Self.ID)
	}

	writeNames("Renamed sender", "Renamed native target", "Renamed cross target")
	profile, err := s.Do(team.Request{Op: "profile", Project: created.Project, Platform: "codex", Native: senderNative, Secret: senderSecret, Role: "reviewer"})
	if err != nil {
		t.Fatalf("update own role: %v", err)
	}
	if profile.Self.Role != "reviewer" || profile.Self.ID != created.Self.ID {
		t.Fatalf("profile update changed member identity: %+v", profile.Self)
	}
	projects, err = teamDashboardReadWithNames(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("read renamed dashboard: %v", err)
	}
	seen := map[string]team.DashboardMember{}
	for _, member := range projects[0].Members {
		seen[member.Alias] = member
	}
	for alias, want := range map[string]struct{ name, source string }{
		"sender": {"Renamed sender", "codex"}, "native-target": {"Renamed native target", "codex"}, "cross-target": {"Custom Renamed cross target", "claude"},
	} {
		if seen[alias].SessionName != want.name || seen[alias].NameSource != want.source {
			t.Errorf("renamed title for %q = %q from %q, want %q from %s", alias, seen[alias].SessionName, seen[alias].NameSource, want.name, want.source)
		}
	}
	if seen["sender"].Role != "reviewer" {
		t.Errorf("dashboard sender role = %q, want reviewer", seen["sender"].Role)
	}
	if _, err := s.Do(team.Request{Op: "resolve", Project: created.Project, Platform: "codex", Native: senderNative, Secret: senderSecret, Target: "@native-target"}); err == nil || !strings.Contains(err.Error(), "same-machine same-agent") {
		t.Errorf("same-platform resolve after rename err=%v, want same-agent refusal", err)
	}
	if got := resolve("@cross-target"); got.Route != crossRoute.Route || got.Target != crossRoute.Target || got.Peer != crossRoute.Peer {
		t.Errorf("cross-center address changed after rename/profile: before=%+v after=%+v", crossRoute, got)
	}

	messageID := fmt.Sprintf("%d-dashboard-identity", time.Now().Unix())
	sent, err := s.Do(team.Request{Op: "send", Project: created.Project, Platform: "codex", Native: senderNative, Secret: senderSecret,
		ID: messageID, Target: "@cross-target", Query: crossRoute.Target, Route: crossRoute.Route, Text: "temporary routing regression"})
	if err != nil {
		t.Fatalf("send cross-center message: %v", err)
	}
	if _, err := s.Do(team.Request{Op: "ack", Project: created.Project, Platform: "claude", Native: otherNative, Secret: otherSecret, ID: sent.ID}); err == nil {
		t.Fatal("wrong recipient was allowed to confirm the message")
	}
	for _, op := range []string{"ack", "consume"} {
		if _, err := s.Do(team.Request{Op: op, Project: created.Project, Platform: "claude", Native: crossNative, Secret: crossSecret, ID: sent.ID}); err != nil {
			t.Fatalf("correct recipient %s: %v", op, err)
		}
	}

}

func teamDashboardIdentityReady(t *testing.T, s *team.Store, request team.Request) team.Response {
	t.Helper()
	joined, err := s.Do(request)
	if err != nil {
		t.Fatalf("%s %q: %v", request.Op, request.Alias, err)
	}
	request.Op = "verify"
	request.Project = joined.Project
	request.Challenge = joined.Challenge
	ready, err := s.Do(request)
	if err != nil {
		t.Fatalf("verify %q: %v", request.Alias, err)
	}
	return ready
}
