package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"agentlink/internal/team"
	_ "modernc.org/sqlite"
)

func TestLocalTeamNamedMembersUsesCustomClaudeTitlesWithoutMisrouting(t *testing.T) {
	home := t.TempDir()
	claudeConfig := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeConfig)
	projects := filepath.Join(claudeConfig, "projects", "fixture")
	if err := os.MkdirAll(projects, 0700); err != nil {
		t.Fatal(err)
	}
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
	created, err := s.Do(team.Request{Op: "create", Project: "custom title names", Platform: "codex", Native: masterNative, Secret: "master-secret", Alias: "master"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "master-secret", Challenge: created.Challenge}); err != nil {
		t.Fatal(err)
	}
	ids := []string{
		"12345678-1234-4234-8234-123456789abc",
		"22345678-1234-4234-8234-123456789abd",
		"32345678-1234-4234-8234-123456789abe",
		"42345678-1234-4234-8234-123456789abf",
	}
	peers := []string{"al-123456781234", "al-223456781234", "al-323456781234", "al-423456781234"}
	aliases := []string{"review-one", "review-two", "cleaned-title", "launch-only"}
	for i, id := range ids {
		joined, err := s.Do(team.Request{Op: "join", Project: created.Project, Platform: "claude", Native: id, Secret: "claude-secret-" + aliases[i], Alias: aliases[i], Peer: peers[i]})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Do(team.Request{Op: "verify", Project: created.Project, Platform: "claude", Native: id, Secret: "claude-secret-" + aliases[i], Challenge: joined.Challenge}); err != nil {
			t.Fatal(err)
		}
	}
	writeCustom := func(id, title string) {
		t.Helper()
		dir := filepath.Join(projects, id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(map[string]string{"customTitle": title, "by": "user"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "custom-title.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeCustom(ids[0], "Shared title")
	writeCustom(ids[1], "Shared title")
	writeCustom(ids[2], "Clean\tme")
	if err := saveTeamClaudeTitle(home, ids[3], "al-999999999999"); err != nil {
		t.Fatal(err)
	}
	// Keep Codex names in an isolated config directory; the test must not read a real session index.
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	roster, err := s.Do(team.Request{Op: "members", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "master-secret"})
	if err != nil {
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
	for _, alias := range aliases[:2] {
		if byAlias[alias].SessionName != "Shared title" || byAlias[alias].NameSource != "claude" || byAlias[alias].ExactName != "Shared title" {
			t.Fatalf("custom title not visible and exact for %s: %+v", alias, byAlias[alias])
		}
	}
	if got := exactTeamNamedMatches(named, "Shared title"); len(got) != 2 {
		t.Fatalf("duplicate human title should be ambiguous, matches=%+v", got)
	}
	if got := teamNamedNameCandidates(named, "Shared title"); len(got) != 2 {
		t.Fatalf("duplicate title candidates = %+v", got)
	}
	if byAlias["launch-only"].ExactName != peers[3] || byAlias["launch-only"].NameSource != "claude_launch" {
		t.Fatalf("verified launch name fallback missing: %+v", byAlias["launch-only"])
	}
	if byAlias["review-two"].ExactName == peers[1] {
		t.Fatalf("human title must not expose a launch peer as an exact match: %+v", byAlias["review-two"])
	}
	if byAlias["cleaned-title"].SessionName != "Clean me" || byAlias["cleaned-title"].ExactName != "" {
		t.Fatalf("lossily cleaned custom title should display without exact match: %+v", byAlias["cleaned-title"])
	}
	if got := exactTeamNamedMatches(named, peers[2]); len(got) != 0 {
		t.Fatalf("lossily cleaned human title allowed launch-name routing: %+v", got)
	}

	writeCustom(ids[1], "Renamed title")
	updated, err := localTeamNamedMembers(context.Background(), home, roster)
	if err != nil {
		t.Fatal(err)
	}
	if got := exactTeamNamedMatches(updated, "Shared title"); len(got) != 1 || got[0].Alias != aliases[0] {
		t.Fatalf("old title after rename should identify only its unchanged owner: %+v", got)
	}
	if got := exactTeamNamedMatches(updated, "Renamed title"); len(got) != 1 || got[0].Alias != aliases[1] {
		t.Fatalf("new custom title was not queryable: %+v", got)
	}
}

func TestResolveClaudeSessionNameRejectsCleanedTechnicalCustomTitles(t *testing.T) {
	const native = "12345678-1234-4234-8234-123456789abc"
	const peer = "al-123456781234"
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "claude-sessions", native), 0700); err != nil {
		t.Fatal(err)
	}
	if err := saveTeamClaudeTitle(home, native, "Hook title"); err != nil {
		t.Fatal(err)
	}
	for _, custom := range []string{" al-999999999999 ", " al-123456781234 ", native, "   "} {
		got := resolveClaudeSessionName(home, native, peer, custom)
		if got.Name != "Hook title" || got.Source != "claude" || got.ExactName != "Hook title" {
			t.Errorf("custom title %q did not fall back to the verified Hook title: %+v", custom, got)
		}
	}
}
