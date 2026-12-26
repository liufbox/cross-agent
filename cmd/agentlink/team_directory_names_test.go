package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentlink/internal/team"
	_ "modernc.org/sqlite"
)

func TestAGYRoleSummaryIsDisplayOnlyAndCollisionVisible(t *testing.T) {
	for input, want := range map[string]string{
		"研究员：负责检索 | 只读":  "研究员",
		"架构师 | 后端":       "架构师",
		"   ":            "",
		"待分配：后续指派":       "",
		"default | task": "",
	} {
		if got := teamAGYRoleSummary(input); got != want {
			t.Errorf("teamAGYRoleSummary(%q) = %q, want %q", input, got, want)
		}
	}
	roleOnly := teamNamedMember{Member: team.Member{ID: "agy-id", Alias: "observer", Platform: "antigravity"}, SessionName: "研究员", NameSource: "agy_role"}
	if got := exactTeamNamedMatches([]teamNamedMember{roleOnly}, "研究员"); len(got) != 0 {
		t.Fatalf("role summary became a send address: %+v", got)
	}
	actualTitle := teamNamedMember{Member: team.Member{ID: "codex-id", Alias: "worker", Platform: "codex"}, SessionName: "研究员", NameSource: "codex", ExactName: "研究员"}
	if got := teamNamedNameCandidates([]teamNamedMember{roleOnly, actualTitle}, "研究员"); len(got) != 2 {
		t.Fatalf("role summary collision was hidden from the existing send ambiguity guard: %+v", got)
	}
}

func TestLocalTeamNamedMembersUsesOnlyCurrentRosterAndExactness(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	home := t.TempDir()
	dbPath := filepath.Join(home, "team.db")
	s, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	masterNative := "11111111-2222-4333-8444-abcdefabcdef"
	created, err := s.Do(team.Request{Op: "create", Project: "names", Platform: "codex", Native: masterNative, Secret: "master-secret", Alias: "master"})
	if err != nil {
		t.Fatal(err)
	}
	master, err := s.Do(team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "master-secret", Challenge: created.Challenge})
	if err != nil {
		t.Fatal(err)
	}
	claudeNative := "12345678-1234-4234-8234-123456789abc"
	claudePeer := "al-123456781234"
	joined, err := s.Do(team.Request{Op: "join", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-secret", Alias: "review", Peer: claudePeer})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-secret", Challenge: joined.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES(?,?,?,?,?,?,?,?, 'READY')`,
		"33333333-2222-4333-8444-abcdefabcdef", created.Project, "antigravity", "observer-conversation", "observe", "", "", "observer-secret"); err != nil {
		t.Fatal(err)
	}
	roster, err := s.Do(team.Request{Op: "members", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "master-secret"})
	if err != nil {
		t.Fatal(err)
	}
	oldCodexHome := os.Getenv("CODEX_HOME")
	codexHome := t.TempDir()
	if err := os.Setenv("CODEX_HOME", codexHome); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Setenv("CODEX_HOME", oldCodexHome) })
	long := strings.Repeat("x", 140)
	index := `{"id":"` + masterNative + `","thread_name":"` + long + `"}` + "\n" +
		`{"id":"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee","thread_name":"unlisted private title"}` + "\n"
	if err := os.WriteFile(filepath.Join(codexHome, "session_index.jsonl"), []byte(index), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "claude-sessions", claudeNative), 0700); err != nil {
		t.Fatal(err)
	}
	if err := saveTeamClaudeTitle(home, claudeNative, "PM"); err != nil {
		t.Fatal(err)
	}
	named, err := localTeamNamedMembers(context.Background(), home, roster)
	if err != nil {
		t.Fatal(err)
	}
	byAlias := make(map[string]teamNamedMember, len(named))
	for _, member := range named {
		byAlias[member.Alias] = member
	}
	if len(named) != 2 {
		t.Fatalf("named roster size = %d, want 2: %#v", len(named), named)
	}
	validated, err := team.ReadVerifiedDirectoryNames(context.Background(), dbPath, roster)
	if err != nil {
		t.Fatal(err)
	}
	localWire, err := json.Marshal(validated)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{masterNative, claudeNative, claudePeer} {
		if strings.Contains(string(localWire), private) {
			t.Fatalf("validation helper serialized native identity %q: %s", private, localWire)
		}
	}
	r5Roster := roster
	r5Roster.Self.RoleSource = ""
	for i := range r5Roster.Members {
		r5Roster.Members[i].RoleSource = ""
	}
	if _, err := localTeamNamedMembers(context.Background(), home, r5Roster); err != nil {
		t.Fatalf("R5 service with omitted role source was rejected: %v", err)
	}
	if _, err := rawDB.Exec(`ALTER TABLE members DROP COLUMN role_updated_at`); err != nil {
		t.Fatal(err)
	}
	if _, err := localTeamNamedMembers(context.Background(), home, r5Roster); err != nil {
		t.Fatalf("legacy database without role timestamp was rejected: %v", err)
	}
	if byAlias["creator"].SessionName == "" || len([]rune(byAlias["creator"].SessionName)) != 128 || byAlias["creator"].ExactName != "" {
		t.Fatalf("truncated Codex title should display without direct match: %+v", byAlias["creator"])
	}
	if byAlias["review"].SessionName != "PM" || byAlias["review"].ExactName != "PM" || byAlias["review"].NameSource != "claude" {
		t.Fatalf("exact Claude title missing: %+v", byAlias["review"])
	}
	wire, err := json.Marshal(named)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{masterNative, claudeNative, claudePeer, "unlisted private title"} {
		if strings.Contains(string(wire), private) {
			t.Fatalf("local title output leaked native or unlisted data %q: %s", private, wire)
		}
	}
	if _, ok := byAlias["review"]; !ok {
		t.Fatal("current Claude roster entry disappeared")
	}
	if _, err := rawDB.Exec(`UPDATE members SET alias='review-renamed' WHERE id=?`, byAlias["review"].ID); err != nil {
		t.Fatal(err)
	}
	if partial, err := localTeamNamedMembers(context.Background(), home, roster); err == nil || partial != nil {
		t.Fatalf("stale roster returned partial name hits: %#v, %v", partial, err)
	}
	_ = master
}

func TestLocalTeamNamedMembersUsesVerifiedClaudeLaunchNameAndLegacyTitleIsQueryOnly(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	masterNative := "11111111-2222-4333-8444-abcdefabcdef"
	created, err := s.Do(team.Request{Op: "create", Project: "names", Platform: "codex", Native: masterNative, Secret: "master-secret", Alias: "master"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "master-secret", Challenge: created.Challenge}); err != nil {
		t.Fatal(err)
	}
	claudeNative := "12345678-1234-4234-8234-123456789abc"
	joined, err := s.Do(team.Request{Op: "join", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-secret", Alias: "review", Peer: "al-123456781234"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-secret", Challenge: joined.Challenge}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "claude-sessions", claudeNative), 0700); err != nil {
		t.Fatal(err)
	}
	if err := saveTeamClaudeTitle(home, claudeNative, "Old title"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "claude-sessions", claudeNative, "title.json")
	data := `{"session_id":"` + claudeNative + `","title":"Old title"}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	roster, err := s.Do(team.Request{Op: "members", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "master-secret"})
	if err != nil {
		t.Fatal(err)
	}
	named, err := localTeamNamedMembers(context.Background(), home, roster)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range named {
		if member.Alias == "review" {
			if member.SessionName != "Old title" || member.ExactName != "al-123456781234" {
				t.Fatalf("legacy title / verified launch name policy: %+v", member)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			withoutFile, err := localTeamNamedMembers(context.Background(), home, roster)
			if err != nil {
				t.Fatal(err)
			}
			for _, fallback := range withoutFile {
				if fallback.Alias == "review" && (fallback.SessionName != "al-123456781234" || fallback.ExactName != "al-123456781234" || fallback.NameSource != "claude_launch") {
					t.Fatalf("no-file launch compatibility missing: %+v", fallback)
				}
			}
			return
		}
	}
	t.Fatal("Claude member missing")
}

func TestEnrichTeamResponseSessionNames(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	home := t.TempDir()
	dbPath := filepath.Join(home, "team.db")
	s, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	masterNative := "11111111-2222-4333-8444-111111111111"
	created, err := s.Do(team.Request{Op: "create", Project: "enrich", Platform: "codex", Native: masterNative, Secret: "master-secret", Alias: "member-29"})
	if err != nil {
		t.Fatal(err)
	}
	master, err := s.Do(team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "master-secret", Challenge: created.Challenge})
	if err != nil {
		t.Fatal(err)
	}

	claudeNative := "22222222-2222-4333-8444-222222222222"
	joined, err := s.Do(team.Request{Op: "join", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-secret", Alias: "member-11", Peer: "al-222222222222"})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := s.Do(team.Request{Op: "verify", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-secret", Challenge: joined.Challenge})
	if err != nil {
		t.Fatal(err)
	}

	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	if err := os.WriteFile(filepath.Join(codexHome, "session_index.jsonl"), []byte(`{"id":"`+masterNative+`","thread_name":"PM"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "claude-sessions", claudeNative), 0700); err != nil {
		t.Fatal(err)
	}
	if err := saveTeamClaudeTitle(home, claudeNative, "规格"); err != nil {
		t.Fatal(err)
	}

	resp := team.Response{
		Project:     created.Project,
		State:       "READY",
		Self:        worker.Self,
		MasterAlias: "member-29",
		Messages: []team.Message{
			{ID: "msg-1", From: "member-29", To: "member-11"},
		},
		BatchInbox: []team.BatchInboxItem{
			{ID: "msg-2", OK: true, Message: &team.Message{ID: "msg-2", From: "member-11", To: "member-29"}},
		},
	}
	enrichTeamResponseSessionNames(context.Background(), home, &resp, master.Self.ID, "@member-29")
	if resp.SelfSessionName != "规格" || resp.TargetSessionName != "PM" || resp.MasterSessionName != "PM" {
		t.Fatalf("unexpected response session names: self=%q target=%q master=%q", resp.SelfSessionName, resp.TargetSessionName, resp.MasterSessionName)
	}
	if resp.Messages[0].FromSessionName != "PM" || resp.Messages[0].ToSessionName != "规格" {
		t.Fatalf("unexpected message session names: %+v", resp.Messages[0])
	}
	if resp.BatchInbox[0].Message.FromSessionName != "规格" || resp.BatchInbox[0].Message.ToSessionName != "PM" {
		t.Fatalf("unexpected batch inbox session names: %+v", resp.BatchInbox[0].Message)
	}

	// PENDING responses must never be enriched.
	pending := team.Response{Project: created.Project, State: "PENDING", Self: worker.Self, MasterAlias: "member-29"}
	enrichTeamResponseSessionNames(context.Background(), home, &pending, master.Self.ID, "@member-29")
	if pending.SelfSessionName != "" || pending.TargetSessionName != "" || pending.MasterSessionName != "" {
		t.Fatalf("PENDING response leaked session names: %+v", pending)
	}

	// Missing DB degrades gracefully without error.
	missing := team.Response{Project: created.Project, State: "READY", Self: worker.Self, MasterAlias: "member-29"}
	enrichTeamResponseSessionNames(context.Background(), t.TempDir(), &missing, master.Self.ID, "@member-29")
	if missing.SelfSessionName != "" || missing.TargetSessionName != "" || missing.MasterSessionName != "" {
		t.Fatalf("missing DB should leave session names empty: %+v", missing)
	}
}
