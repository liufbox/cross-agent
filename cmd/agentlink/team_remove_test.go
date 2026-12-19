package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentlink/internal/team"
)

func TestFirstCodexJoinCreatesCredentialInEmptyHome(t *testing.T) {
	home := t.TempDir()
	const nativeID = "123e4567-e89b-42d3-a456-426614174140"
	const projectID = "123e4567-e89b-42d3-a456-426614174141"
	var request team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		request = req
		return team.Response{Project: projectID, Name: "Orders", Self: team.Member{State: "READY"}}, nil
	})
	var stdout strings.Builder
	command := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CODEX_THREAD_ID" {
			return nativeID
		}
		return ""
	}}
	if err := command.run(context.Background(), []string{"team", "join", "--project", projectID}); err != nil {
		t.Fatal(err)
	}
	credentialPath, err := teamCredentialPath(home, "codex", nativeID)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := readTeamCredentialForTest(credentialPath)
	if err != nil {
		t.Fatal(err)
	}
	if request.Platform != "codex" || request.Native != nativeID || request.Secret == "" || request.Secret != credential || request.Project != projectID {
		t.Fatalf("first Codex join request=%+v", request)
	}
}

func readTeamCredentialForTest(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var credential teamCredential
	if err := json.Unmarshal(data, &credential); err != nil {
		return "", err
	}
	return credential.Secret, nil
}

func TestTeamRemoveCLIUsesStubApprovalAndCancelDoesNotCallService(t *testing.T) {
	home := t.TempDir()
	const nativeID = "123e4567-e89b-42d3-a456-426614174142"
	const projectID = "123e4567-e89b-42d3-a456-426614174143"
	const memberID = "123e4567-e89b-42d3-a456-426614174144"
	credentialPath, err := teamCredentialPath(home, "codex", nativeID)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFile(credentialPath, []byte(`{"secret":"member-secret"}`)); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFile(filepath.Join(home, teamMainAdminName), []byte("admin-secret\n")); err != nil {
		t.Fatal(err)
	}
	var calls []team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		if req.ID == "" {
			return team.Response{Project: projectID, State: "PREVIEW", Target: memberID, Version: 7}, nil
		}
		return team.Response{Project: projectID, State: "LEFT", Target: memberID, Version: 8}, nil
	})
	oldConfirm := teamConfirmRemoveCLI
	confirmCalls := 0
	teamConfirmRemoveCLI = func(project, target, id string, version int) error {
		confirmCalls++
		if project != projectID || target != "@worker" || id != memberID || version != 7 {
			t.Fatalf("confirmation arguments=%q %q %q %d", project, target, id, version)
		}
		return nil
	}
	t.Cleanup(func() { teamConfirmRemoveCLI = oldConfirm })
	command := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CODEX_THREAD_ID" {
			return nativeID
		}
		return ""
	}}
	if err := command.run(context.Background(), []string{"team", "remove", "--project", projectID, "--target", "@worker"}); err != nil {
		t.Fatal(err)
	}
	if confirmCalls != 0 || len(calls) != 1 || calls[0].AdminSecret != "" {
		t.Fatalf("preview required approval or admin key: calls=%+v confirmations=%d", calls, confirmCalls)
	}
	if err := command.run(context.Background(), []string{"team", "remove", "--project", projectID, "--target", "@worker", "--id", memberID, "--version", "7"}); err != nil {
		t.Fatal(err)
	}
	if confirmCalls != 1 || len(calls) != 2 || calls[1].AdminSecret != "admin-secret" || calls[1].Secret != "member-secret" {
		t.Fatalf("confirmed removal credentials=%+v confirmations=%d", calls, confirmCalls)
	}
	teamConfirmRemoveCLI = func(string, string, string, int) error { return errors.New("cancelled by test stub") }
	if err := command.run(context.Background(), []string{"team", "remove", "--project", projectID, "--target", "@worker", "--id", memberID, "--version", "7"}); err == nil || !strings.Contains(err.Error(), "cancelled by test stub") {
		t.Fatalf("stub cancellation=%v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("cancelled removal reached service: %+v", calls)
	}

	if err := command.run(context.Background(), []string{"team", "departures", "--project", projectID, "--id", memberID, "--cursor", "2", "--limit", "1"}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || calls[2].Op != "departures" || calls[2].Cursor != "2" || calls[2].Limit != 1 || calls[2].AdminSecret != "" {
		t.Fatalf("departures request=%+v", calls)
	}
}

func TestTeamRemoveHTTPRequiresAdminAndCurrentMain(t *testing.T) {
	store, worker := serverRegistry(t)
	defer store.Close()
	dispatch := newTeamDispatch(t.TempDir(), store)
	handler := teamAdminHandler(store, "admin-only", dispatch.handle)
	preview := team.Request{Op: "remove", Project: worker.Project, Target: "@worker", Platform: "codex", Native: "master-native", Secret: "master-secret"}
	previewResponse, err := handler(context.Background(), preview)
	if err != nil || previewResponse.State != "PREVIEW" || previewResponse.Target != worker.ID {
		t.Fatalf("HTTP remove preview=%+v %v", previewResponse, err)
	}
	actual := preview
	actual.ID, actual.Limit, actual.AdminSecret = worker.ID, int(previewResponse.Version), "admin-only"
	for name, invalid := range map[string]team.Request{
		"wrong admin": func() team.Request { request := actual; request.AdminSecret = "wrong"; return request }(),
		"not main": func() team.Request {
			request := actual
			request.Platform, request.Native, request.Secret = "claude", "worker-native", "member-secret"
			return request
		}(),
		"extra field":   func() team.Request { request := actual; request.Text = "approval=true"; return request }(),
		"stale version": func() team.Request { request := actual; request.Limit++; return request }(),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := handler(context.Background(), invalid); err == nil {
				t.Fatal("invalid removal was accepted")
			}
		})
	}
	dispatch.putChallengeFor("claude", "worker-native", "one-time-test-challenge", "member-secret")
	dispatch.recordPresence(team.Response{Project: worker.Project, Self: worker}, false)
	removed, err := handler(context.Background(), actual)
	if err != nil || removed.State != "LEFT" {
		t.Fatalf("HTTP removal=%+v %v", removed, err)
	}
	if challenge := dispatch.peekChallenge("claude", "worker-native"); challenge != "" {
		t.Fatal("removed binding retained its challenge")
	}
	if _, err := store.Do(team.Request{Op: "whoami", Project: worker.Project, Platform: "claude", Native: "worker-native", Secret: "member-secret"}); err == nil {
		t.Fatal("removed member credential still authenticates")
	}
	encoded, err := json.Marshal(removed)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"worker-native", "master-secret", "member-secret", "admin-only", "one-time-test-challenge"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("removal response leaked %q: %s", private, encoded)
		}
	}
}
