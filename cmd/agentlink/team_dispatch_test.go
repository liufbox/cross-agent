package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentlink/internal/team"
)

func TestTeamDispatchKeepsChallengePrivateAndSessionScoped(t *testing.T) {
	s, err := team.Open(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(t.TempDir(), s)

	created, err := d.handle(context.Background(), team.Request{Op: "create", Project: "Orders", Platform: "codex", Native: "codex-session", Secret: "secret", Alias: "master"})
	if err != nil {
		t.Fatal(err)
	}
	if created.Challenge != "" {
		t.Fatal("challenge leaked to create caller")
	}
	challenge := d.takeChallenge("codex", "codex-session")
	if challenge == "" || d.takeChallenge("claude", "codex-session") != "" || d.takeChallenge("codex", "another-session") != "" {
		t.Fatal("challenge was missing or visible to another native identity")
	}
	if d.takeChallenge("codex", "codex-session") != "" {
		t.Fatal("challenge was not one-time")
	}
}

func TestTeamDispatchChallengePromptUsesShellSpecificAbsoluteExecutable(t *testing.T) {
	challenge := "random-value"
	got := teamChallengePrompt("claude", challenge)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(exe) || !strings.HasSuffix(got, " team verify --challenge "+challenge) || !strings.Contains(got, filepath.Base(exe)) || strings.Contains(got, `\`) {
		t.Fatalf("challenge prompt does not call the absolute agentlink executable: %q", got)
	}
	if strings.Contains(shellQuote("agent's path"), "agent's path'") {
		t.Fatal("POSIX shell quote did not escape apostrophe")
	}
}

func TestTeamDispatchWaitIsClaudeOnly(t *testing.T) {
	s, err := team.Open(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(t.TempDir(), s)
	if _, err := d.handle(context.Background(), team.Request{Op: "wait", Platform: "codex", Native: "untrusted", Secret: "secret"}); err == nil {
		t.Fatal("Codex was allowed to use Claude wait polling")
	}
}
