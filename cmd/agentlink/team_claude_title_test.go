package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveAndReadTeamClaudeTitle(t *testing.T) {
	home := t.TempDir()
	id := "12345678-1234-4234-8234-123456789abc"
	dir := filepath.Join(home, "claude-sessions", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := saveTeamClaudeTitle(home, id, "  订单\n API  "); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeTitle(home, id); got != "订单 API" {
		t.Fatalf("title = %q", got)
	}
	if _, exact := readTeamClaudeTitleWithExactness(home, id); exact {
		t.Fatal("lossily cleaned Claude title was marked exact")
	}
	path := filepath.Join(dir, "title.json")
	if err := saveTeamClaudeTitle(home, id, "订单 API"); err != nil {
		t.Fatal(err)
	}
	if _, exact := readTeamClaudeTitleWithExactness(home, id); !exact {
		t.Fatal("lossless Claude title was not marked exact")
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveTeamClaudeTitle(home, id, "订单 API"); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("unchanged title was rewritten")
	}
	if err := saveTeamClaudeTitle(home, id, ""); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeTitle(home, id); got != "" {
		t.Fatalf("cleared title = %q", got)
	}
}

func TestReadLegacyClaudeTitleIsNotDirectlyExact(t *testing.T) {
	home := t.TempDir()
	id := "12345678-1234-4234-8234-123456789abd"
	dir := filepath.Join(home, "claude-sessions", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data := `{"session_id":"` + id + `","title":"PM"}`
	if err := os.WriteFile(filepath.Join(dir, "title.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if title, exact := readTeamClaudeTitleWithExactness(home, id); title != "PM" || exact {
		t.Fatalf("legacy title = %q exact=%t; want display only", title, exact)
	}
}

func TestSaveTeamClaudeTitleOverwritesOversizedOldFileWithinBound(t *testing.T) {
	home := t.TempDir()
	id := "12345678-1234-4234-8234-123456789abc"
	dir := filepath.Join(home, "claude-sessions", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "title.json")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", (1<<20)+100)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveTeamClaudeTitle(home, id, "bounded"); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeTitle(home, id); got != "bounded" {
		t.Fatalf("title after replacing oversized file = %q", got)
	}
}

func TestSaveTeamClaudeTitleRejectsUnexpectedPaths(t *testing.T) {
	home := t.TempDir()
	id := "12345678-1234-4234-8234-123456789abc"
	if err := saveTeamClaudeTitle(home, id, "ignored"); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeTitle(home, id); got != "" {
		t.Fatalf("unexpected title = %q", got)
	}
	link := filepath.Join(home, "claude-sessions")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := saveTeamClaudeTitle(home, id, "ignored"); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeTitleHookRequiresExpectedEventAndSession(t *testing.T) {
	home := t.TempDir()
	id := "12345678-1234-4234-8234-123456789abc"
	dir := filepath.Join(home, "claude-sessions", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		`{"hook_event_name":"SessionStart","session_id":"12345678-1234-4234-8234-123456789abc","session_title":"right"}`,
		`{"hook_event_name":"UserPromptSubmit","session_id":"12345678-1234-4234-8234-123456789abc","session_title":"right again","prompt":"must not persist"}`,
	} {
		if err := processTeamClaudeTitle(strings.NewReader(input), home, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := processTeamClaudeTitle(strings.NewReader(`{"hook_event_name":"Stop","session_id":"12345678-1234-4234-8234-123456789abc","session_title":"wrong event"}`), home, id); err != nil {
		t.Fatal(err)
	}
	if err := processTeamClaudeTitle(strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"12345678-1234-4234-8234-123456789abd","session_title":"wrong session"}`), home, id); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeTitle(home, id); got != "right again" {
		t.Fatalf("title = %q", got)
	}
	if err := processTeamClaudeTitle(strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"12345678-1234-4234-8234-123456789abc"}`), home, id); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeTitle(home, id); got != "right again" {
		t.Fatalf("missing prompt title cleared previous title: %q", got)
	}
	if err := processTeamClaudeTitle(strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"12345678-1234-4234-8234-123456789abc"}`), home, id); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeTitle(home, id); got != "" {
		t.Fatalf("missing SessionStart title kept stale title: %q", got)
	}
	if err := processTeamClaudeTitle(strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"12345678-1234-4234-8234-123456789abc","session_title":"restored"}`), home, id); err != nil {
		t.Fatal(err)
	}
	if err := processTeamClaudeTitle(strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"12345678-1234-4234-8234-123456789abc","session_title":""}`), home, id); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeTitle(home, id); got != "" {
		t.Fatalf("explicit empty prompt title was not cleared: %q", got)
	}
	if err := processTeamClaudeTitle(strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"12345678-1234-4234-8234-123456789abc","session_title":"PM"}`), home, id); err != nil {
		t.Fatal(err)
	}
	if err := processTeamClaudeTitle(strings.NewReader(`{"hook_event_name":"SessionStart","session_id":"12345678-1234-4234-8234-123456789abc","session_title":"al-123456781234"}`), home, id); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeTitle(home, id); got != "PM" {
		t.Fatalf("SessionStart launch code overwrote readable title: %q", got)
	}
	if err := saveTeamClaudeTitle(home, id, "safe"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mustRead(t, filepath.Join(dir, "title.json"))), "safe") {
		t.Fatal("title was not stored")
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
