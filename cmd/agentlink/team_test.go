package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentlink/internal/team"
)

func withTeamCLIFakes(t *testing.T, home string, call func(context.Context, string, team.Request) (team.Response, error)) {
	t.Helper()
	oldCall, oldHome := teamCallCLI, teamHomeCLI
	oldDesktop, oldRun := teamDesktopCodexCLI, teamRunCodex
	teamCallCLI = call
	teamHomeCLI = func() (string, error) { return home, nil }
	teamDesktopCodexCLI = func(context.Context) (string, error) { return "codex.exe", nil }
	teamRunCodex = func(context.Context, string, string, string) error { return nil }
	t.Cleanup(func() {
		teamCallCLI, teamHomeCLI = oldCall, oldHome
		teamDesktopCodexCLI, teamRunCodex = oldDesktop, oldRun
	})
}

func TestTeamCreatePersistsCredentialBeforeCallAndHidesChallenge(t *testing.T) {
	home := t.TempDir()
	nativeID := "123e4567-e89b-42d3-a456-426614174001"
	var got team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, gotHome string, req team.Request) (team.Response, error) {
		got = req
		if gotHome != home {
			t.Fatalf("home = %q", gotHome)
		}
		path, _ := teamCredentialPath(home, "claude", nativeID)
		var cred teamCredential
		if err := readLimitedJSONFile(path, &cred, true); err != nil || cred.Secret != req.Secret {
			t.Fatalf("credential was not persisted before call: %v", err)
		}
		return team.Response{Project: "project-uuid", State: "PENDING", Challenge: "private-challenge"}, nil
	})
	var stdout, stderr strings.Builder
	c := command{stdout: &stdout, stderr: &stderr, getenv: func(key string) string {
		switch key {
		case "CLAUDE_CODE_SESSION_ID":
			return nativeID
		case "AGENTLINK_CLAUDE_PEER":
			return "al-1234567890ab"
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "create", "--project", "orders", "--alias", "orders", "--role", "API"}); err != nil {
		t.Fatal(err)
	}
	if got.Op != "create" || got.Project != "orders" || got.Platform != "claude" || got.Native != nativeID || got.Secret == "" || got.Peer != "al-1234567890ab" {
		t.Fatalf("request = %#v", got)
	}
	if strings.Contains(stdout.String()+stderr.String(), got.Secret) || strings.Contains(stdout.String(), "private-challenge") {
		t.Fatal("team create leaked credential or challenge")
	}
}

func TestTeamSendNativeResolvesWithoutBodyAndSendsDigestOnly(t *testing.T) {
	home := t.TempDir()
	nativeID := "123e4567-e89b-42d3-a456-426614174002"
	path, _ := teamCredentialPath(home, "codex", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
		t.Fatal(err)
	}
	body := "private message body"
	var calls []team.Request
	var directPeer, directBody string
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		switch req.Op {
		case "resolve":
			return team.Response{Target: "member-id", Peer: "123e4567-e89b-42d3-a456-426614174003", Route: "native", Self: team.Member{Alias: "@sender"}}, nil
		case "send":
			return team.Response{ID: "server-message-id", Peer: "123e4567-e89b-42d3-a456-426614174003", State: "CLAIMED"}, nil
		case "result":
			return team.Response{ID: req.ID, State: req.State}, nil
		default:
			t.Fatalf("unexpected op %q", req.Op)
			return team.Response{}, nil
		}
	})
	teamRunCodex = func(_ context.Context, _ string, peer, message string) error {
		directPeer, directBody = peer, message
		return nil
	}
	t.Cleanup(func() { teamRunCodex = runTeamCodex })
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CODEX_THREAD_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", body}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || calls[0].Op != "resolve" || calls[1].Op != "send" || calls[2].Op != "result" {
		t.Fatalf("calls = %#v", calls)
	}
	digest := sha256.Sum256([]byte(body))
	if calls[0].Text != "" || calls[0].Digest != "" || calls[1].Text != "" || calls[1].Digest != hex.EncodeToString(digest[:]) {
		t.Fatalf("native route leaked body or omitted digest: resolve=%#v send=%#v", calls[0], calls[1])
	}
	if calls[1].Target != "@peer" || calls[1].Query != "member-id" {
		t.Fatalf("native send lost the requested alias or expected target ID: %#v", calls[1])
	}
	if directPeer == "" || directBody == "" || !strings.Contains(directBody, body) || !strings.Contains(directBody, "server-message-id") || !strings.Contains(directBody, "@sender") {
		t.Fatalf("direct send did not include resolved peer and durable ID: peer=%q body=%q", directPeer, directBody)
	}
	var output map[string]any
	if err := json.Unmarshal([]byte(stdout.String()), &output); err != nil || output["state"] != "ATTEMPTED" {
		t.Fatalf("result output = %q, err=%v", stdout.String(), err)
	}
}

func TestTeamSendCenterCarriesBodyAndReplayDoesNotSendAgain(t *testing.T) {
	home := t.TempDir()
	nativeID := "123e4567-e89b-42d3-a456-426614174004"
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var sends int
	var gotRef string
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		if req.Op == "resolve" {
			return team.Response{Target: "member", Route: "center"}, nil
		}
		sends++
		gotRef = req.Ref
		if req.Text != "hello" {
			t.Fatalf("center send text = %q", req.Text)
		}
		return team.Response{ID: req.ID, State: "REPLAY"}, nil
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", "hello", "--ref", "123e4567-e89b-42d3-a456-426614174099"}); err != nil {
		t.Fatal(err)
	}
	if sends != 1 {
		t.Fatalf("center send calls = %d", sends)
	}
	if gotRef != "123e4567-e89b-42d3-a456-426614174099" || strings.TrimSpace(stdout.String()) == "" {
		t.Fatalf("center send lost upstream UUID: ref=%q output=%q", gotRef, stdout.String())
	}
}

func TestTeamIdentityDoesNotCrossPlatformOrNativeSession(t *testing.T) {
	home := t.TempDir()
	claudeID := "123e4567-e89b-42d3-a456-426614174005"
	codexID := "123e4567-e89b-42d3-a456-426614174006"
	path, _ := teamCredentialPath(home, "claude", claudeID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"secret":"claude-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := teamIdentity(home, "codex", claudeID); err == nil {
		t.Fatal("platform-mismatched identity unexpectedly reused credential")
	}
	if _, err := teamIdentity(home, "claude", codexID); err == nil {
		t.Fatal("native-session-mismatched identity unexpectedly reused credential")
	}
}

func TestTeamRuntimeIdentityRejectsStaleCodexWhenClaudeIsPresent(t *testing.T) {
	c := command{getenv: func(key string) string {
		switch key {
		case "CLAUDE_CODE_SESSION_ID":
			return "123e4567-e89b-42d3-a456-426614174007"
		case "CODEX_THREAD_ID":
			return "123e4567-e89b-42d3-a456-426614174008"
		default:
			return ""
		}
	}}
	if _, _, err := c.teamRuntimeIdentity("codex"); err == nil {
		t.Fatal("explicit Codex selection accepted while a Claude runtime ID is present")
	}
}
