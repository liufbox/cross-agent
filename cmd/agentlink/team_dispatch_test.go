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

func TestTeamDispatchChallengeIsBoundToCredentialAndOldVerifyCannotClearNewOne(t *testing.T) {
	d := newTeamDispatch(t.TempDir(), nil)
	d.putChallengeFor("codex", "same-native", "new-challenge", "new-secret")
	if got := d.challengeFor("codex", "same-native", "old-secret"); got != "" {
		t.Fatalf("old credential read challenge %q", got)
	}
	d.clearChallengeFor("codex", "same-native", "old-secret", "old-challenge")
	if got := d.challengeFor("codex", "same-native", "new-secret"); got != "new-challenge" {
		t.Fatalf("old verify removed new challenge: %q", got)
	}
	if got := d.takeChallengeFor("codex", "same-native", "old-secret"); got != "" {
		t.Fatalf("old credential consumed challenge %q", got)
	}
	if got := d.takeChallengeFor("codex", "same-native", "new-secret"); got != "new-challenge" || d.challengeFor("codex", "same-native", "new-secret") != "" {
		t.Fatalf("new challenge was not one-time: %q", got)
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

func TestTeamChannelMessagePromptCarriesOnlyMessageIDAndSafeLookupSteps(t *testing.T) {
	const messageID = "123e4567-e89b-42d3-a456-426614174060"
	got, err := teamChannelMessagePrompt(messageID)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(exe) || !strings.Contains(got, shellQuote(filepath.ToSlash(exe))+" team inbox --id "+shellQuote(messageID)) {
		t.Fatalf("channel prompt does not use the absolute CLI path and exact message ID: %q", got)
	}
	for _, phrase := range []string{"this session's native identity", "returned message ID exactly matches", "if it is missing or mismatched, stop", "team ack --id " + messageID, "save the required follow-up", "team consume --id " + messageID, "Do not consume it just because it arrived"} {
		if !strings.Contains(got, phrase) {
			t.Fatalf("channel prompt omitted %q: %q", phrase, got)
		}
	}
	for _, private := range []string{"private body", "@private-sender", "PRIVATE_TOKEN"} {
		if strings.Contains(got, private) {
			t.Fatalf("channel prompt exposed message data: %q", got)
		}
	}
	if _, err := teamChannelMessagePrompt("not-a-uuid"); err == nil {
		t.Fatal("invalid message ID was accepted")
	}
}

func TestTeamDispatchRediscoversMissingCodexExecutable(t *testing.T) {
	dir := t.TempDir()
	newExe := filepath.Join(dir, "codex.exe")
	if err := os.WriteFile(newExe, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	oldDesktop := teamDesktopCodexCLI
	calls := 0
	teamDesktopCodexCLI = func(context.Context) (string, error) {
		calls++
		return newExe, nil
	}
	t.Cleanup(func() { teamDesktopCodexCLI = oldDesktop })
	d := &teamDispatch{codexExe: filepath.Join(dir, "removed-package", "codex.exe")}
	got, err := d.codexExecutable(context.Background())
	if err != nil || got != newExe || calls != 1 || d.codexExe != newExe {
		t.Fatalf("stale Codex path not refreshed: got=%q cached=%q calls=%d err=%v", got, d.codexExe, calls, err)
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

func TestTeamWithdrawAndRejoinChallengeIsolation(t *testing.T) {
	h := t.TempDir()
	s, err := team.Open(filepath.Join(h, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(h, s)
	ctx := context.Background()
	main, err := d.handle(ctx, team.Request{Op: "create", Project: "lab", Platform: "codex", Native: "creator", Secret: "one"})
	if err != nil {
		t.Fatal(err)
	}
	member := team.Request{Op: "join", Project: main.Project, Alias: "review", Platform: "codex", Native: "123E4567-E89B-42D3-A456-426614174003", Secret: "old"}
	first, err := d.handle(ctx, member)
	if err != nil {
		t.Fatal(err)
	}
	member.Native = strings.ToLower(member.Native)
	old := d.challengeFor(member.Platform, member.Native, member.Secret)
	if old == "" {
		t.Fatal("missing challenge")
	}
	withdraw := member
	withdraw.Op, withdraw.State, withdraw.Limit, withdraw.ID = "leave", "withdraw", int(first.Version), first.Self.ID
	if _, err = d.handle(ctx, withdraw); err != nil {
		t.Fatal(err)
	}
	if d.challengeFor(member.Platform, member.Native, member.Secret) != "" {
		t.Fatal("challenge survived withdrawal")
	}
	next := member
	next.Secret = "new"
	if _, err = d.handle(ctx, next); err != nil {
		t.Fatal(err)
	}
	if d.claimCodexChallenge(member, old) {
		t.Fatal("old dispatch claimed a replacement's challenge")
	}
	fresh := d.challengeFor(next.Platform, next.Native, next.Secret)
	if fresh == old || !d.claimCodexChallenge(next, fresh) {
		t.Fatal("replacement could not claim own challenge")
	}
}
