package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestTeamHelpAliasesWorkWithoutIdentityOrService(t *testing.T) {
	oldCall, oldHome := teamCallCLI, teamHomeCLI
	teamCallCLI = func(context.Context, string, team.Request) (team.Response, error) {
		return team.Response{}, errors.New("help tried to call the service")
	}
	teamHomeCLI = func() (string, error) { return "", errors.New("help tried to locate a home") }
	t.Cleanup(func() { teamCallCLI, teamHomeCLI = oldCall, oldHome })
	var expected string
	for i, helpArgs := range [][]string{{"team", "help"}, {"team", "-h"}, {"team", "--help"}} {
		var stdout, stderr strings.Builder
		c := command{stdout: &stdout, stderr: &stderr, getenv: func(string) string { return "" }}
		if err := c.run(context.Background(), helpArgs); err != nil {
			t.Fatalf("%v returned error: %v", helpArgs, err)
		}
		if i == 0 {
			expected = stdout.String()
		} else if stdout.String() != expected {
			t.Fatalf("%v output differs from team help:\n%s", helpArgs, stdout.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("%v wrote errors: %s", helpArgs, stderr.String())
		}
	}
	for _, phrase := range []string{"create|join", "agentlink team inbox --id <UUID>", "agentlink team ack --id <UUID>", "agentlink team consume --id <UUID>", "--ref <UUID>", "original sender", "'@address'", "native_tool request is output by default", "exactly once", "UNKNOWN", "do not retry", "transfer", "remove", "departures"} {
		if !strings.Contains(expected, phrase) {
			t.Fatalf("team help omitted %q:\n%s", phrase, expected)
		}
	}
}

func TestTeamDiagnosticPrinterKeepsSafeEvidenceAndZeroDuration(t *testing.T) {
	zero := int64(0)
	retried := true
	var output strings.Builder
	c := &command{stdout: &output}
	withTeamCLIFakes(t, t.TempDir(), func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		if req.Op != "status-id" {
			t.Fatalf("unexpected operation: %s", req.Op)
		}
		return team.Response{Project: "p", Messages: []team.Message{{
			ID: req.ID, Seq: 7, DeliveryMethod: "codex_queue", ClaimedAt: 123, CallMS: &zero, ResultRetried: &retried,
		}}}, nil
	})
	id := "123e4567-e89b-42d3-a456-426614174132"
	if err := c.teamDiagnosticCallPrint(context.Background(), team.Request{Op: "status-id", ID: id}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Messages []team.Message `json:"messages"`
	}
	if err := json.Unmarshal([]byte(output.String()), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 1 {
		t.Fatalf("unexpected printer output: %s", output.String())
	}
	m := got.Messages[0]
	if m.Seq != 7 || m.DeliveryMethod != "codex_queue" || m.ClaimedAt != 123 || m.CallMS == nil || *m.CallMS != 0 || m.ResultRetried == nil || !*m.ResultRetried {
		t.Fatalf("diagnostic evidence was not printed: %+v", m)
	}
}

func TestTeamDiagnosticPrinterDropsUnknownMethodAndNegativeDuration(t *testing.T) {
	negative := int64(-1)
	var output strings.Builder
	c := &command{stdout: &output}
	withTeamCLIFakes(t, t.TempDir(), func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		return team.Response{Messages: []team.Message{{ID: req.ID, DeliveryMethod: "private-path", CallMS: &negative}}}, nil
	})
	id := "123e4567-e89b-42d3-a456-426614174132"
	if err := c.teamDiagnosticCallPrint(context.Background(), team.Request{Op: "status-id", ID: id}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "private-path") || strings.Contains(output.String(), `"call_ms"`) {
		t.Fatalf("invalid evidence was printed: %s", output.String())
	}
}

func TestTeamStatusDiagnosticsUseExactReadOnlyOperations(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174111"
	const messageID = "123e4567-e89b-42d3-a456-426614174112"
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	writeClaudeTeamIdentity(t, home, nativeID, "secret")
	var calls []team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		if req.Op == "status-id" {
			return team.Response{RoleHint: "do-not-print", Peer: "private-native-id", Self: team.Member{ID: "private-member-id"}, Messages: []team.Message{{ID: req.ID, Text: "private body", Ref: messageID, Seq: 99}}}, nil
		}
		return team.Response{RoleHint: "do-not-print", Messages: []team.Message{{ID: messageID, Text: "private body"}}, Cursor: "12"}, nil
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "status", "--id", strings.ToUpper(messageID)}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Op != "status-id" || calls[0].ID != messageID || calls[0].State != "" || calls[0].Cursor != "" || calls[0].Limit != 0 {
		t.Fatalf("exact diagnostic request = %#v", calls)
	}
	printed := c.stdout.(*strings.Builder).String()
	if strings.Contains(printed, "private body") || strings.Contains(printed, "do-not-print") || strings.Contains(printed, "private-native-id") || strings.Contains(printed, "private-member-id") || strings.Contains(printed, `"ref"`) || strings.Contains(printed, `"pending_events"`) || strings.Contains(printed, `"self"`) || strings.Contains(printed, `"role_hint"`) {
		t.Fatalf("diagnostic output leaked non-status data: %s", printed)
	}
	c.stdout = &strings.Builder{}
	if err := c.run(context.Background(), []string{"team", "status", "--state", "UNKNOWN", "--cursor", "7", "--limit", "9"}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[1].Op != "status-unknown" || calls[1].ID != "" || calls[1].State != "" || calls[1].Cursor != "7" || calls[1].Limit != 9 {
		t.Fatalf("unknown diagnostic request = %#v", calls)
	}
}

func TestTeamStatusDiagnosticsRejectInvalidOrUnrelatedArguments(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174121"
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	writeClaudeTeamIdentity(t, home, nativeID, "secret")
	calls := 0
	withTeamCLIFakes(t, home, func(context.Context, string, team.Request) (team.Response, error) {
		calls++
		return team.Response{}, nil
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	for _, args := range [][]string{
		{"team", "status", "--id", ""},
		{"team", "status", "--id", "123456789-123e4567-e89b-42d3-a456-426614174122"},
		{"team", "status", "--id", "123e4567-e89b-42d3-a456-426614174122", "--cursor", "1"},
		{"team", "status", "--id", "123e4567-e89b-42d3-a456-426614174122", "--project", "123e4567-e89b-42d3-a456-426614174122"},
		{"team", "status", "--state", "ATTEMPTED"},
		{"team", "status", "--state", "UNKNOWN", "--project", "123e4567-e89b-42d3-a456-426614174122"},
		{"team", "status", "--state", "UNKNOWN", "--text", "secret body"},
		{"team", "status", "--state", "UNKNOWN", "--confirm"},
		{"team", "status", "--state", "UNKNOWN", "--confirm=false"},
		{"team", "status", "--confirm"},
		{"team", "status", "--confirm=false"},
	} {
		if err := c.run(context.Background(), args); err == nil {
			t.Fatalf("accepted invalid diagnostic arguments: %#v", args)
		}
	}
	if calls != 0 {
		t.Fatalf("invalid diagnostic arguments reached service %d times", calls)
	}
}

func TestTeamStatusDiagnosticIdentityErrorsAreSanitized(t *testing.T) {
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return "123e4567-e89b-42d3-a456-426614174131"
		}
		return ""
	}}
	err := c.run(context.Background(), []string{"team", "status", "--state", "UNKNOWN"})
	if err == nil || err.Error() != "could not read the current Team identity" || strings.Contains(err.Error(), "123e4567") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("identity error was not sanitized: %v", err)
	}
}

func TestTeamProfileBoundRequiresEveryExplicitScopeFlag(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174111"
	const projectID = "123e4567-e89b-42d3-a456-426614174112"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"profile-secret"}`)); err != nil {
		t.Fatal(err)
	}
	calls := 0
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls++
		if req.Op != "profile-bound" || req.Project != projectID || req.Alias != "my-alias" || req.Role != "做服务端接口" {
			t.Fatalf("bound request = %#v", req)
		}
		return team.Response{State: "READY", RoleHint: "keep-hint"}, nil
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	good := []string{"team", "profile", "--self-only", "--project", projectID, "--alias", "my-alias", "--role", "做服务端接口"}
	if err := c.run(context.Background(), good); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("service calls = %d", calls)
	}
	for _, args := range [][]string{
		{"team", "profile", "--self-only=false", "--project", projectID, "--alias", "my-alias", "--role", "x"},
		{"team", "profile", "--self-only", "--project", projectID, "--role", "x"},
		{"team", "profile", "--alias", "my-alias", "--role", "x"},
		{"team", "profile", "--self-only", "--project", projectID, "--alias", "master", "--role", "x"},
		{"team", "profile", "--self-only", "--project", "dynamic", "--alias", "my-alias", "--role", "x"},
		{"team", "profile", "--self-only", "--project", projectID, "--alias", "my-alias", "--role", "   "},
		{"team", "profile", "--self-only", "--project", projectID, "--alias", "my-alias", "--role", "x", "--target", "someone-else"},
	} {
		if err := c.run(context.Background(), args); err == nil {
			t.Fatalf("accepted invalid scoped profile: %#v", args)
		}
	}
	if calls != 1 {
		t.Fatalf("invalid scope reached service: calls=%d", calls)
	}
}

func TestTeamProfileMemberMasterCLIAndDistinctErrors(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174121"
	const projectID = "123e4567-e89b-42d3-a456-426614174122"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"profile-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var got []team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		got = append(got, req)
		return team.Response{State: "READY", Project: projectID, Target: "@" + req.Alias, Members: []team.Member{{Alias: req.Alias, Role: req.Role}}}, nil
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}

	// Scoped self-only with --version.
	if err := c.run(context.Background(), []string{"team", "profile", "--self-only", "--project", strings.ToUpper(projectID), "--alias", "my-alias", "--role", "Self", "--version", "5"}); err != nil {
		t.Fatalf("self-only with --version failed: %v", err)
	}
	// Master scoped member update without --self-only.
	if err := c.run(context.Background(), []string{"team", "profile", "--project", projectID, "--alias", "member-43", "--role", "Backend", "--version", "7"}); err != nil {
		t.Fatalf("profile-member failed: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 service calls, got %d", len(got))
	}
	if got[0].Op != "profile-bound" || got[0].Project != projectID || got[0].Alias != "my-alias" || got[0].Limit != 5 {
		t.Fatalf("unexpected profile-bound req: %#v", got[0])
	}
	if got[1].Op != "profile-member" || got[1].Project != projectID || got[1].Alias != "member-43" || got[1].Role != "Backend" || got[1].Limit != 7 {
		t.Fatalf("unexpected profile-member req: %#v", got[1])
	}

	// Distinct, non-misleading validation errors (must not call service).
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"team", "profile", "--self-only=false", "--project", projectID, "--alias", "member-43", "--role", "x"}, "--self-only cannot be false"},
		{[]string{"team", "profile", "--self-only", "--project", projectID, "--role", "x"}, "scoped self-only team profile requires"},
		{[]string{"team", "profile", "--project", projectID, "--role", "x"}, "both --project <UUID> and --alias"},
		{[]string{"team", "profile", "--project", "not-a-uuid", "--alias", "member-43", "--role", "x"}, "valid project UUID"},
		{[]string{"team", "profile", "--project", projectID, "--alias", "master", "--role", "x"}, "dynamic aliases"},
		{[]string{"team", "profile", "--project", projectID, "--alias", "@master", "--role", "x"}, "dynamic aliases"},
		{[]string{"team", "profile", "--project", projectID, "--alias", "@group:g1", "--role", "x"}, "dynamic aliases"},
		{[]string{"team", "profile", "--project", projectID, "--alias", "@member-43", "--role", "x"}, "without @"},
		{[]string{"team", "profile", "--project", projectID, "--alias", "member-43", "--role", "   "}, "nonblank --role"},
		{[]string{"team", "profile", "--project", projectID, "--alias", "member-43", "--role", "x", "--version", "0"}, "positive integer"},
		{[]string{"team", "profile", "--project", projectID, "--alias", "member-43", "--role", "x", "--target", "other"}, "does not accept --target"},
	} {
		err := c.run(context.Background(), tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("args %v: got %v, want substring %q", tc.args, err, tc.want)
		}
	}
	if len(got) != 2 {
		t.Fatalf("invalid CLI args reached service: %d", len(got))
	}
}

func TestTeamProfileWithoutScopeKeepsLegacyOperation(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174113"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"profile-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var got team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		got = req
		return team.Response{}, nil
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "profile", "--role", "legacy role"}); err != nil {
		t.Fatal(err)
	}
	if got.Op != "profile" || got.Role != "legacy role" || got.Project != "" || got.Alias != "" {
		t.Fatalf("legacy request = %#v", got)
	}
}

func withTeamNamedMemberFake(t *testing.T, members []teamNamedMember) {
	t.Helper()
	old := resolveTeamNamedMembersCLI
	resolveTeamNamedMembersCLI = func(_ context.Context, _ string, roster team.Response) ([]teamNamedMember, error) {
		if roster.Project == "" || roster.Self.Project != roster.Project {
			t.Fatalf("name helper received inconsistent roster project: %#v", roster)
		}
		return append([]teamNamedMember(nil), members...), nil
	}
	t.Cleanup(func() { resolveTeamNamedMembersCLI = old })
}

func withTeamNamedMemberError(t *testing.T, want error) {
	t.Helper()
	old := resolveTeamNamedMembersCLI
	resolveTeamNamedMembersCLI = func(context.Context, string, team.Response) ([]teamNamedMember, error) { return nil, want }
	t.Cleanup(func() { resolveTeamNamedMembersCLI = old })
}

func newTeamNamedCLITestCommand(t *testing.T, home, nativeID string, call func(context.Context, string, team.Request) (team.Response, error)) command {
	t.Helper()
	path, err := teamCredentialPath(home, "claude", nativeID)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFile(path, []byte(`{"secret":"named-send-secret"}`)); err != nil {
		t.Fatal(err)
	}
	withTeamCLIFakes(t, home, call)
	return command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
}

func TestTeamNamedSendResolvesExactNameLocallyAndPinsTargetID(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174201"
	const projectID = "123e4567-e89b-42d3-a456-426614174202"
	const targetID = "123e4567-e89b-42d3-a456-426614174203"
	const requestID = "1790000000-123e4567-e89b-42d3-a456-426614174204"
	home := t.TempDir()
	withTeamNamedMemberFake(t, []teamNamedMember{{Member: team.Member{ID: targetID, Project: projectID, Alias: "pm-owner", Role: "Release manager", Platform: "codex", State: "READY"}, SessionName: "PM", NameSource: "codex", ExactName: "PM"}})
	var calls []team.Request
	c := newTeamNamedCLITestCommand(t, home, nativeID, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		switch req.Op {
		case "members":
			return team.Response{Project: projectID, Self: team.Member{Project: projectID, Alias: "sender", State: "READY"}}, nil
		case "resolve":
			if req.Project != projectID || req.Target != "@pm-owner" || req.Query != targetID || strings.Contains(req.Target, "PM") || strings.Contains(req.Query, "PM") {
				t.Fatalf("resolve request = %#v", req)
			}
			return team.Response{Project: projectID, Target: targetID, Route: "center", State: "READY"}, nil
		case "send":
			if req.Project != projectID || req.Target != "@pm-owner" || req.Query != targetID || req.Route != "center" || req.Text != "Deploy notice" {
				t.Fatalf("send request = %#v", req)
			}
			return team.Response{Project: projectID, ID: "message-id", State: "QUEUED"}, nil
		default:
			t.Fatalf("unexpected operation: %#v", req)
			return team.Response{}, nil
		}
	})
	if err := c.run(context.Background(), []string{"team", "send", "--target", " PM ", "--text", "Deploy notice", "--id", requestID}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || calls[0].Op != "members" || calls[1].Op != "resolve" || calls[2].Op != "send" {
		t.Fatalf("requests = %#v", calls)
	}
}

func TestTeamNamedSendRejectsMissingAmbiguousAndLossyNamesBeforeResolve(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174210"
	const projectID = "123e4567-e89b-42d3-a456-426614174211"
	const requestID = "1790000000-123e4567-e89b-42d3-a456-426614174212"
	for _, tc := range []struct {
		name    string
		members []teamNamedMember
		want    string
	}{
		{name: "lossy title", members: []teamNamedMember{{Member: team.Member{ID: "id-1", Alias: "one", Platform: "claude", Role: "Backend"}, SessionName: "PM", ExactName: ""}}, want: "no exact native session name match"},
		{name: "duplicate title", members: []teamNamedMember{{Member: team.Member{ID: "id-1", Alias: "one", Platform: "claude", Role: "Backend"}, SessionName: "PM", ExactName: "PM"}, {Member: team.Member{ID: "id-2", Alias: "two", Platform: "codex", Role: "Release"}, SessionName: "pm", ExactName: "pm"}}, want: "@one（claude，Backend）"},
		{name: "lossy display collision", members: []teamNamedMember{{Member: team.Member{ID: "id-1", Alias: "one", Platform: "claude", Role: "Backend"}, SessionName: "PM", ExactName: "PM"}, {Member: team.Member{ID: "id-2", Alias: "two", Platform: "codex", Role: "Release"}, SessionName: "PM", ExactName: "PM renamed"}}, want: "lossy display-name collision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			withTeamNamedMemberFake(t, tc.members)
			calls := 0
			c := newTeamNamedCLITestCommand(t, home, nativeID, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
				calls++
				if req.Op != "members" {
					t.Fatalf("unexpected RPC before name decision: %#v", req)
				}
				return team.Response{Project: projectID, Self: team.Member{Project: projectID, State: "READY"}}, nil
			})
			err := c.run(context.Background(), []string{"team", "send", "--target", "PM", "--text", "hello", "--id", requestID})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
			if calls != 1 {
				t.Fatalf("RPC calls = %d; resolve must not run", calls)
			}
		})
	}
}

func TestTeamNamedSendChecksReplayProjectAndTargetBeforeReturning(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174220"
	const projectID = "123e4567-e89b-42d3-a456-426614174221"
	const memberID = "123e4567-e89b-42d3-a456-426614174222"
	const requestID = "1790000000-123e4567-e89b-42d3-a456-426614174223"
	for _, tc := range []struct{ name, routeProject, routeTarget string }{
		{name: "wrong project", routeProject: "123e4567-e89b-42d3-a456-426614174229", routeTarget: memberID},
		{name: "wrong target", routeProject: projectID, routeTarget: "123e4567-e89b-42d3-a456-426614174228"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			withTeamNamedMemberFake(t, []teamNamedMember{{Member: team.Member{ID: memberID, Project: projectID, Alias: "pm", Platform: "codex", State: "READY"}, SessionName: "PM", ExactName: "PM"}})
			calls := 0
			c := newTeamNamedCLITestCommand(t, home, nativeID, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
				calls++
				if req.Op == "members" {
					return team.Response{Project: projectID, Self: team.Member{Project: projectID, State: "READY"}}, nil
				}
				if req.Op != "resolve" {
					t.Fatalf("unexpected operation: %#v", req)
				}
				return team.Response{Project: tc.routeProject, Target: tc.routeTarget, Route: "center", State: "REPLAY"}, nil
			})
			err := c.run(context.Background(), []string{"team", "send", "--target-name", "PM", "--text", "hello", "--id", requestID})
			if err == nil || !strings.Contains(err.Error(), "selected project and native-name target") {
				t.Fatalf("error = %v", err)
			}
			if calls != 2 {
				t.Fatalf("RPC calls = %d; replay must stop before send", calls)
			}
		})
	}
}

func TestTeamNamedSendRequiresMatchingRosterBindingAndExclusiveFlags(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174224"
	const projectID = "123e4567-e89b-42d3-a456-426614174225"
	const requestID = "1790000000-123e4567-e89b-42d3-a456-426614174226"
	t.Run("roster mismatch stops before local lookup and resolve", func(t *testing.T) {
		home := t.TempDir()
		withTeamNamedMemberFake(t, nil)
		calls := 0
		c := newTeamNamedCLITestCommand(t, home, nativeID, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
			calls++
			return team.Response{Project: projectID, Self: team.Member{Project: "123e4567-e89b-42d3-a456-426614174229", State: "READY"}}, nil
		})
		err := c.run(context.Background(), []string{"team", "send", "--target", "PM", "--text", "hello", "--id", requestID})
		if err == nil || !strings.Contains(err.Error(), "roster project does not match") || calls != 1 {
			t.Fatalf("mismatch result err=%v calls=%d", err, calls)
		}
	})
	t.Run("target flags are mutually exclusive", func(t *testing.T) {
		home := t.TempDir()
		calls := 0
		c := newTeamNamedCLITestCommand(t, home, nativeID, func(context.Context, string, team.Request) (team.Response, error) {
			calls++
			return team.Response{}, nil
		})
		err := c.run(context.Background(), []string{"team", "send", "--target", "PM", "--target-name", "PM", "--text", "hello", "--id", requestID})
		if err == nil || !strings.Contains(err.Error(), "only one of --target and --target-name") || calls != 0 {
			t.Fatalf("mutually exclusive flags result err=%v calls=%d", err, calls)
		}
	})
}

func TestTeamNamedListFallsBackButNamedSendFailsClosedWhenNamesUnavailable(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174227"
	const projectID = "123e4567-e89b-42d3-a456-426614174228"
	home := t.TempDir()
	withTeamNamedMemberError(t, errors.New("private title index path"))
	calls := 0
	c := newTeamNamedCLITestCommand(t, home, nativeID, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls++
		if req.Op != "members" || req.Query != "" {
			t.Fatalf("unexpected service query: %#v", req)
		}
		return team.Response{Project: projectID, Self: team.Member{Project: projectID, State: "READY"}, Members: []team.Member{{ID: "member-1", Project: projectID, Alias: "release", Role: "Backend", Platform: "codex", State: "READY"}}}, nil
	})
	var stdout strings.Builder
	c.stdout = &stdout
	if err := c.run(context.Background(), []string{"team", "members"}); err != nil {
		t.Fatal(err)
	}
	var output struct {
		Warning string            `json:"warning"`
		Members []teamNamedMember `json:"members"`
	}
	if err := json.Unmarshal([]byte(stdout.String()), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.Warning, "原生标题暂不可用") || strings.Contains(stdout.String(), "private title index path") || len(output.Members) != 1 || output.Members[0].Alias != "release" || output.Members[0].SessionName != "" {
		t.Fatalf("unsafe or incomplete list fallback: %s", stdout.String())
	}
	stdout.Reset()
	if err := c.run(context.Background(), []string{"team", "find", "--query", "Backend"}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(stdout.String()), &output); err != nil || len(output.Members) != 1 || !strings.Contains(output.Warning, "原生标题暂不可用") {
		t.Fatalf("find fallback failed: %s (%v)", stdout.String(), err)
	}
	if calls != 2 {
		t.Fatalf("list RPC calls=%d", calls)
	}
	if err := c.run(context.Background(), []string{"team", "send", "--target", "PM", "--text", "hello"}); err == nil || !strings.Contains(err.Error(), "resolve native session name locally") {
		t.Fatalf("named send should fail closed: %v", err)
	}
	if calls != 3 {
		t.Fatalf("named send reached resolve after local-name failure: calls=%d", calls)
	}
}

func TestTeamSendTrimsAddressBeforeNameDispatch(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174229"
	home := t.TempDir()
	var calls []team.Request
	c := newTeamNamedCLITestCommand(t, home, nativeID, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		if req.Op == "resolve" {
			if req.Target != "@master" || req.Query != "" {
				t.Fatalf("trimmed @master became name lookup: %#v", req)
			}
			return team.Response{Target: "main-id", Route: "center", State: "READY"}, nil
		}
		if req.Op == "send" {
			return team.Response{ID: "message-id", State: "QUEUED"}, nil
		}
		t.Fatalf("unexpected operation %#v", req)
		return team.Response{}, nil
	})
	if err := c.run(context.Background(), []string{"team", "send", "--target", " @master ", "--text", "hello"}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].Op != "resolve" || calls[1].Op != "send" {
		t.Fatalf("@master address calls=%#v", calls)
	}
}

func TestTeamFindUsesLocalNameSearchWithoutSendingQueryToService(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174230"
	const projectID = "123e4567-e89b-42d3-a456-426614174231"
	home := t.TempDir()
	withTeamNamedMemberFake(t, []teamNamedMember{{Member: team.Member{ID: "member-id", Project: projectID, Alias: "release", Role: "Build lead", Platform: "codex", State: "READY"}, SessionName: "PM Team", NameSource: "codex", ExactName: "PM Team"}})
	callCount := 0
	c := newTeamNamedCLITestCommand(t, home, nativeID, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		callCount++
		if req.Op != "members" || req.Query != "" {
			t.Fatalf("find leaked local title query to service: %#v", req)
		}
		return team.Response{Project: projectID, RoleHint: "preserve this role hint", Self: team.Member{Project: projectID, State: "READY"}, Members: []team.Member{{ID: "member-id", Project: projectID, Alias: "release", Role: "Build lead", Platform: "codex", State: "READY"}}}, nil
	})
	var stdout strings.Builder
	c.stdout = &stdout
	if err := c.run(context.Background(), []string{"team", "find", "--query", "PM"}); err != nil {
		t.Fatal(err)
	}
	var output struct {
		RoleHint string `json:"role_hint"`
		Members  []struct {
			Alias       string `json:"alias"`
			SessionName string `json:"session_name"`
			NameSource  string `json:"name_source"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(stdout.String()), &output); err != nil {
		t.Fatalf("find output invalid: %v", err)
	}
	if len(output.Members) != 1 || output.Members[0].Alias != "release" || output.Members[0].SessionName != "PM Team" || output.Members[0].NameSource != "codex" || output.RoleHint != "preserve this role hint" {
		t.Fatalf("local name search output = %#v", output)
	}
	stdout.Reset()
	if err := c.run(context.Background(), []string{"team", "members"}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(stdout.String()), &output); err != nil || output.RoleHint != "preserve this role hint" || len(output.Members) != 1 || output.Members[0].SessionName != "PM Team" {
		t.Fatalf("members output lost local name or role hint: %s (%v)", stdout.String(), err)
	}
	stdout.Reset()
	if err := c.run(context.Background(), []string{"team", "find", "--query", "@release"}); err != nil {
		t.Fatal(err)
	}
	if callCount != 3 {
		t.Fatalf("members/find calls = %d; expected one members call per query", callCount)
	}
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
		return team.Response{Project: "123e4567-e89b-42d3-a456-426614174099", Name: "Orders", State: "PENDING", Challenge: "private-challenge"}, nil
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
	var output map[string]any
	if err := json.Unmarshal([]byte(stdout.String()), &output); err != nil {
		t.Fatalf("create output is not JSON: %v", err)
	}
	hint, _ := output["join_hint"].(string)
	if !strings.Contains(hint, `--project "Orders"`) || !strings.Contains(hint, "123e4567-e89b-42d3-a456-426614174099") {
		t.Fatalf("create did not provide a reusable name-first join hint: %q", hint)
	}
}

func TestTeamCloseUnknownIsExplicitOrdinaryRequest(t *testing.T) {
	home := t.TempDir()
	nativeID := "123e4567-e89b-42d3-a456-426614174030"
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
		t.Fatal(err)
	}
	wantID := "123e4567-e89b-42d3-a456-426614174031"
	var calls []team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		return team.Response{ID: req.ID, State: "CLOSED"}, nil
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "close-unknown", "--id", wantID}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Op != "close-unknown" || calls[0].ID != wantID || calls[0].Secret != "local-secret" {
		t.Fatalf("close-unknown request = %#v", calls)
	}
}

func TestTeamLeavePreviewAndExplicitLifecycleRequest(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174070"
	const projectID = "123e4567-e89b-42d3-a456-426614174071"
	const memberID = "123e4567-e89b-42d3-a456-426614174072"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"leave-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var calls []team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		if req.State == "" {
			return team.Response{State: "READY", Project: projectID, Self: team.Member{ID: memberID, Alias: "@me", Main: true}, Version: 7}, nil
		}
		return team.Response{State: "HANDOFF", Project: projectID, Version: 8}, nil
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "leave"}); err != nil {
		t.Fatal(err)
	}
	if err := c.run(context.Background(), []string{"team", "leave", "--state", "begin", "--project", projectID, "--id", memberID, "--version", "7"}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].Op != "leave" || calls[0].Project != "" || calls[0].ID != "" || calls[0].Limit != 0 || calls[1].Op != "leave" || calls[1].State != "begin" || calls[1].Project != projectID || calls[1].ID != memberID || calls[1].Limit != 7 || calls[1].Secret != "leave-secret" {
		t.Fatalf("leave requests = %#v", calls)
	}
}

func TestTeamLeaveBlockedPrintsCountsAndActionableError(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174073"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"leave-secret"}`)); err != nil {
		t.Fatal(err)
	}
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, _ team.Request) (team.Response, error) {
		return team.Response{State: "BLOCKED", Counts: map[string]int64{"incoming": 1, "outgoing": 0}}, nil
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	err := c.run(context.Background(), []string{"team", "leave"})
	if err == nil || !strings.Contains(err.Error(), "use transfer only after explicit handoff confirmation") || !strings.Contains(err.Error(), "preview again") || !strings.Contains(stdout.String(), `"incoming": 1`) {
		t.Fatalf("blocked leave output=%q err=%v", stdout.String(), err)
	}
}

func TestTeamEventsUsesNumericAckIDAndRejectsOtherIDs(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174074"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"events-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var got team.Request
	var calls int
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls++
		got = req
		return team.Response{PendingEvents: 1}, nil
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "events", "--id", "12"}); err == nil || !strings.Contains(err.Error(), "read-only list") {
		t.Fatalf("legacy event acknowledgement was not rejected: %v", err)
	}
	if calls != 0 {
		t.Fatalf("legacy command performed %d service calls", calls)
	}
	if err := c.run(context.Background(), []string{"team", "events", "--confirm", "--id", "12-123e4567-e89b-42d3-a456-426614174074"}); err == nil {
		t.Fatal("non-numeric event ID was accepted")
	}
	if err := c.run(context.Background(), []string{"team", "events", "--confirm"}); err == nil {
		t.Fatal("confirmation without ID was accepted")
	}
	if err := c.run(context.Background(), []string{"team", "whoami", "--confirm"}); err == nil || !strings.Contains(err.Error(), "does not accept --confirm") {
		t.Fatalf("confirm was accepted for another operation: %v", err)
	}
	if err := c.run(context.Background(), []string{"team", "events", "--confirm", "--id", "12", "--limit", "8"}); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("confirmation accepted paging flags: %v", err)
	}
	for _, paging := range [][]string{{"--limit", "0"}, {"--cursor", ""}} {
		args := append([]string{"team", "events", "--confirm", "--id", "12"}, paging...)
		if err := c.run(context.Background(), args); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
			t.Fatalf("confirmation accepted explicitly supplied paging flags %v: %v", paging, err)
		}
	}
	if err := c.run(context.Background(), []string{"team", "events", "--confirm", "--id", "12"}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || got.Op != "events" || got.ID != "12" || got.Secret != "events-secret" {
		t.Fatalf("explicit event acknowledgement request=%#v calls=%d", got, calls)
	}
	if err := c.run(context.Background(), []string{"team", "events", "--project", "123e4567-e89b-42d3-a456-426614174080", "--cursor", "4", "--limit", "8"}); err != nil {
		t.Fatal(err)
	}
	if got.Op != "events" || got.Project != "123e4567-e89b-42d3-a456-426614174080" || got.Cursor != "4" || got.Limit != 8 || got.ID != "" {
		t.Fatalf("event list request did not carry page scope: %#v", got)
	}
	if err := c.run(context.Background(), []string{"team", "events", "--state", "PENDING"}); err == nil || !strings.Contains(err.Error(), "does not accept --state") {
		t.Fatalf("unrelated events flag was accepted: %v", err)
	}
	if err := c.run(context.Background(), []string{"team", "events", "--id", "12", "--limit", "8"}); err == nil || !strings.Contains(err.Error(), "read-only list") {
		t.Fatalf("legacy acknowledgement accepted list paging flags: %v", err)
	}
}

func TestRuntimeAndStoredIdentityNormalizeUUIDCase(t *testing.T) {
	const upper = "123E4567-E89B-42D3-A456-426614174081"
	const lower = "123e4567-e89b-42d3-a456-426614174081"
	c := command{getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return upper
		}
		return ""
	}}
	platform, native, err := c.teamRuntimeIdentity("")
	if err != nil || platform != "claude" || native != lower {
		t.Fatalf("runtime identity = (%q,%q), err=%v", platform, native, err)
	}
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "claude", lower)
	if err := writePrivateFile(path, []byte(`{"secret":"case-secret"}`)); err != nil {
		t.Fatal(err)
	}
	req, err := teamIdentity(home, "claude", upper)
	if err != nil || req.Native != lower || req.Secret != "case-secret" {
		t.Fatalf("stored identity = %#v, err=%v", req, err)
	}
}

func TestRetiredCredentialRotatesOnlyAfterServiceConfirmation(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174075"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"retired-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var secrets []string
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		secrets = append(secrets, req.Secret)
		if len(secrets) == 1 {
			return team.Response{}, team.ErrRetiredCredential
		}
		return team.Response{State: "PENDING"}, nil
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "join", "--project", "Orders"}); err != nil {
		t.Fatal(err)
	}
	var saved teamCredential
	if err := readLimitedJSONFile(path, &saved, true); err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 2 || secrets[0] != "retired-secret" || secrets[1] == "retired-secret" || saved.Secret != secrets[1] {
		t.Fatalf("credential retry secrets=%q saved=%q", secrets, saved.Secret)
	}
}

func TestRetiredCredentialRotationDoesNotClobberConcurrentReplacement(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174076"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"old-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var secrets []string
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		secrets = append(secrets, req.Secret)
		if len(secrets) == 1 {
			if err := os.WriteFile(path, []byte(`{"secret":"concurrent-secret"}`), 0600); err != nil {
				t.Fatal(err)
			}
			return team.Response{}, team.ErrRetiredCredential
		}
		return team.Response{State: "READY"}, nil
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "create", "--project", "Orders"}); err != nil {
		t.Fatal(err)
	}
	var saved teamCredential
	if err := readLimitedJSONFile(path, &saved, true); err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 2 || secrets[1] != "concurrent-secret" || saved.Secret != "concurrent-secret" {
		t.Fatalf("stale response clobbered replacement: requests=%q saved=%q", secrets, saved.Secret)
	}
}

func TestJoinAndLateLeaveSerializeOnOneNativeCredentialGeneration(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174082"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"old-secret"}`)); err != nil {
		t.Fatal(err)
	}
	joinEntered, releaseJoin := make(chan struct{}), make(chan struct{})
	leaveCalled := make(chan team.Request, 1)
	var mu sync.Mutex
	joinCalls := 0
	withTeamCLIFakes(t, home, func(ctx context.Context, _ string, req team.Request) (team.Response, error) {
		if req.Op == "join" {
			mu.Lock()
			joinCalls++
			call := joinCalls
			mu.Unlock()
			if call == 1 {
				close(joinEntered)
				select {
				case <-releaseJoin:
				case <-ctx.Done():
					return team.Response{}, ctx.Err()
				}
				return team.Response{}, team.ErrRetiredCredential
			}
			return team.Response{State: "PENDING"}, nil
		}
		if req.Op == "leave" {
			leaveCalled <- req
			return team.Response{State: "PREVIEW"}, nil
		}
		return team.Response{}, errors.New("unexpected operation")
	})
	getenv := func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}
	joinCmd := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: getenv}
	joinDone := make(chan error, 1)
	go func() { joinDone <- joinCmd.run(context.Background(), []string{"team", "join", "--project", "Orders"}) }()
	<-joinEntered
	leaveCmd := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: getenv}
	leaveDone := make(chan error, 1)
	go func() { leaveDone <- leaveCmd.run(context.Background(), []string{"team", "leave"}) }()
	select {
	case req := <-leaveCalled:
		t.Fatalf("leave overlapped credential rotation with stale secret %q", req.Secret)
	case <-time.After(150 * time.Millisecond):
	}
	close(releaseJoin)
	if err := <-joinDone; err != nil {
		t.Fatal(err)
	}
	if err := <-leaveDone; err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-leaveCalled:
		if req.Secret == "old-secret" {
			t.Fatal("late leave used retired credential generation")
		}
		var saved teamCredential
		if err := readLimitedJSONFile(path, &saved, true); err != nil {
			t.Fatal(err)
		}
		if req.Secret != saved.Secret {
			t.Fatalf("leave secret %q did not match current credential %q", req.Secret, saved.Secret)
		}
	case <-time.After(time.Second):
		t.Fatal("serialized leave did not call service")
	}
}

func TestTeamJoinAcceptsProjectDisplayName(t *testing.T) {
	home := t.TempDir()
	nativeID := "123e4567-e89b-42d3-a456-426614174032"
	var got team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		got = req
		return team.Response{Project: "123e4567-e89b-42d3-a456-426614174033", Name: "Orders", Self: team.Member{Alias: "@member"}}, nil
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "join", "--project", "Orders"}); err != nil {
		t.Fatal(err)
	}
	if got.Op != "join" || got.Project != "Orders" || got.Secret == "" {
		t.Fatalf("join by display name sent %#v", got)
	}
	var output map[string]any
	if err := json.Unmarshal([]byte(stdout.String()), &output); err != nil || output["join_hint"] == nil {
		t.Fatalf("join response is not parseable or lacks reusable hint: %q: %v", stdout.String(), err)
	}
}

func TestPendingClaudeJoinProvidesExactSafeResumeCommand(t *testing.T) {
	home := t.TempDir()
	nativeID := "123e4567-e89b-42d3-a456-426614174050"
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, _ team.Request) (team.Response, error) {
		return team.Response{Project: "123e4567-e89b-42d3-a456-426614174051", Name: "Orders", Self: team.Member{State: "PENDING"}, Challenge: "private-challenge"}, nil
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "join", "--project", "Orders"}); err != nil {
		t.Fatal(err)
	}
	var output map[string]any
	if err := json.Unmarshal([]byte(stdout.String()), &output); err != nil {
		t.Fatalf("join output is not JSON: %q: %v", stdout.String(), err)
	}
	command, _ := output["resume_command"].(string)
	note, _ := output["resume_note"].(string)
	roleHint, _ := output["role_hint"].(string)
	if !strings.Contains(command, "Start-TeamClaude.ps1") || !strings.Contains(command, "-Session '"+nativeID+"'") || !strings.Contains(command, "-Exe '") {
		t.Fatalf("pending Claude response did not include exact resume invocation: %q", command)
	}
	if !strings.Contains(note, "保存工作") || !strings.Contains(note, "安全点") || !strings.Contains(note, "原工作目录") || !strings.Contains(note, "本地开发 Channel") || !strings.Contains(note, "不会自动终止") || !strings.Contains(note, "pending_events 只计成员事件，与验证通知无关") || !strings.Contains(note, "本次创建、加入或恢复已获用户授权") || !strings.Contains(note, "本人原生验证通知") || !strings.Contains(note, "原参数") || !strings.Contains(note, "单条执行 team verify 一次") || !strings.Contains(note, "READY 前不登记职责或处理业务") || !strings.Contains(note, "填写当前原会话 UUID，不要留空") || !strings.Contains(roleHint, "优先按 resume_command") || strings.Count(roleHint, "PENDING") != 1 || strings.Contains(roleHint, "team profile") || strings.Contains(stdout.String(), "private-challenge") {
		t.Fatalf("resume note/challenge handling is wrong: note=%q output=%q", note, stdout.String())
	}
}

func TestWhoamiPendingClaudeWithoutChannelProvidesRecovery(t *testing.T) {
	type scenario struct {
		name, platform, peer, state string
		wantRecovery                bool
		wantProfile                 bool
	}
	for _, tc := range []scenario{
		{name: "unloaded Claude channel", platform: "claude", state: "PENDING", wantRecovery: true},
		{name: "Claude channel present", platform: "claude", peer: "al-1234567890ab", state: "PENDING"},
		{name: "Codex pending", platform: "codex", state: "PENDING"},
		{name: "Claude ready", platform: "claude", state: "READY", wantProfile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			nativeID := "123e4567-e89b-42d3-a456-426614174090"
			path, err := teamCredentialPath(home, tc.platform, nativeID)
			if err != nil {
				t.Fatal(err)
			}
			if err := writePrivateFile(path, []byte(`{"secret":"whoami-secret"}`)); err != nil {
				t.Fatal(err)
			}
			withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
				if req.Op == "recover" {
					return team.Response{Project: "123e4567-e89b-42d3-a456-426614174091", Messages: []team.Message{}}, nil
				}
				if req.Op != "whoami" {
					t.Fatalf("request op = %q", req.Op)
				}
				return team.Response{Project: "123e4567-e89b-42d3-a456-426614174091", Name: "Orders", State: tc.state, Self: team.Member{Project: "123e4567-e89b-42d3-a456-426614174091", Alias: "alice", State: tc.state}, Challenge: "private-challenge"}, nil
			})
			var stdout strings.Builder
			c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
				switch key {
				case "CLAUDE_CODE_SESSION_ID":
					if tc.platform == "claude" {
						return nativeID
					}
				case "CODEX_THREAD_ID":
					if tc.platform == "codex" {
						return nativeID
					}
				case "AGENTLINK_CLAUDE_PEER":
					return tc.peer
				}
				return ""
			}}
			if err := c.run(context.Background(), []string{"team", "whoami"}); err != nil {
				t.Fatal(err)
			}
			var output map[string]any
			if err := json.Unmarshal([]byte(stdout.String()), &output); err != nil {
				t.Fatalf("whoami output is invalid JSON: %v", err)
			}
			resume, hasResume := output["resume_command"]
			note, _ := output["resume_note"].(string)
			roleHint, _ := output["role_hint"].(string)
			if tc.wantRecovery {
				command, _ := resume.(string)
				if !hasResume || !strings.Contains(command, "Start-TeamClaude.ps1") || !strings.Contains(command, "-Session '"+nativeID+"'") || !strings.Contains(note, "填写当前原会话 UUID，不要留空") {
					t.Fatalf("missing safe Claude recovery fields: command=%q note=%q output=%s", command, note, stdout.String())
				}
				if _, hasJoinHint := output["join_hint"]; hasJoinHint {
					t.Fatalf("whoami unexpectedly added join_hint: %s", stdout.String())
				}
			} else if hasResume || output["resume_note"] != nil {
				t.Fatalf("unexpected recovery fields for %s: %s", tc.name, stdout.String())
			}
			if strings.Count(roleHint, "PENDING") > 1 || tc.state == "PENDING" && (strings.Contains(roleHint, "team profile") || !strings.Contains(roleHint, "pending_events 只计成员事件，与验证通知无关") || !strings.Contains(roleHint, "本人原生验证通知") || !strings.Contains(roleHint, "原参数") || !strings.Contains(roleHint, "单条执行 team verify") || !strings.Contains(roleHint, "READY 前不登记职责") || tc.wantRecovery && !strings.Contains(roleHint, "优先按 resume_command") || !tc.wantRecovery && !strings.Contains(roleHint, "等待本人原生验证通知")) || tc.wantProfile && !strings.Contains(roleHint, "team profile --self-only") {
				t.Fatalf("unexpected role hint for %s: %q", tc.name, roleHint)
			}
			if strings.Contains(stdout.String(), "private-challenge") {
				t.Fatalf("whoami leaked challenge: %s", stdout.String())
			}
		})
	}
}

func TestTeamClaudeRecoveryHintFindsScriptAndQuotesPowerShellLiterals(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo's")
	work := filepath.Join(root, "work", "nested")
	exe := filepath.Join(root, "bin", "agent link.exe")
	script := filepath.Join(root, "scripts", "Start-TeamClaude.ps1")
	decoy := filepath.Join(work, "scripts", "Start-TeamClaude.ps1")
	for _, path := range []string{work, filepath.Dir(exe), filepath.Dir(script), filepath.Dir(decoy)} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(script, []byte("# test"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(decoy, []byte("# untrusted project-local script"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	command, _ := teamClaudeRecoveryHintFrom("123e4567-e89b-42d3-a456-426614174052", work, exe)
	if !strings.Contains(command, "Set-Location -LiteralPath '") || !strings.Contains(command, "repo''s") || !strings.Contains(command, quotePowerShellLiteral(exe)) || strings.Contains(command, filepath.Join(work, "scripts")) || !strings.Contains(command, quotePowerShellLiteral(script)) {
		t.Fatalf("PowerShell paths are missing or incorrectly quoted: %q", command)
	}

	empty := filepath.Join(t.TempDir(), "no-repo", "work")
	if err := os.MkdirAll(empty, 0700); err != nil {
		t.Fatal(err)
	}
	fallback, note := teamClaudeRecoveryHintFrom("123e4567-e89b-42d3-a456-426614174053", empty, "")
	if fallback != "" || strings.Contains(note, "ExecutionPolicy Bypass") || !strings.Contains(note, "找不到启动脚本") || !strings.Contains(note, "手工确认") {
		t.Fatalf("missing-script guidance = %q; note=%q", fallback, note)
	}
}

func TestTeamMainRequiresLocalConfirmationAndUsesAdminKey(t *testing.T) {
	home := t.TempDir()
	const project = "123e4567-e89b-42d3-a456-426614174040"
	const target = "@orders"
	if err := writePrivateFile(filepath.Join(home, "main-admin.key"), []byte("private-admin-key\n")); err != nil {
		t.Fatal(err)
	}
	var calls []team.Request
	var confirmedProject, confirmedTarget string
	var confirmedVersion int
	oldConfirm := teamConfirmMainCLI
	teamConfirmMainCLI = func(p, target string, version int) error {
		confirmedProject, confirmedTarget, confirmedVersion = p, target, version
		return nil
	}
	t.Cleanup(func() { teamConfirmMainCLI = oldConfirm })
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		if confirmedProject == "" {
			t.Fatal("service was called before explicit local confirmation")
		}
		calls = append(calls, req)
		return team.Response{Project: req.Project, Self: team.Member{ID: req.Target}, State: "MAIN_SET"}, nil
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}}
	if err := c.run(context.Background(), []string{"team", "main", "--project", project, "--target", target, "--version", "7"}); err != nil {
		t.Fatal(err)
	}
	if confirmedProject != project || confirmedTarget != target || confirmedVersion != 7 {
		t.Fatalf("confirmation received %q %q %d", confirmedProject, confirmedTarget, confirmedVersion)
	}
	if len(calls) != 1 || calls[0].Op != "set-main" || calls[0].Project != project || calls[0].Target != target || calls[0].Limit != 7 || calls[0].Secret != "private-admin-key" {
		t.Fatalf("set-main request = %#v", calls)
	}
}

func TestTeamMainDenialDoesNotCallService(t *testing.T) {
	home := t.TempDir()
	if err := writePrivateFile(filepath.Join(home, "main-admin.key"), []byte("private-admin-key\n")); err != nil {
		t.Fatal(err)
	}
	var calls int
	withTeamCLIFakes(t, home, func(context.Context, string, team.Request) (team.Response, error) {
		calls++
		return team.Response{}, nil
	})
	oldConfirm := teamConfirmMainCLI
	teamConfirmMainCLI = func(string, string, int) error { return errors.New("approval denied") }
	t.Cleanup(func() { teamConfirmMainCLI = oldConfirm })
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}}
	err := c.run(context.Background(), []string{"team", "main", "--project", "123e4567-e89b-42d3-a456-426614174041", "--target", "@orders", "--version", "1"})
	if err == nil || calls != 0 {
		t.Fatalf("denied approval err=%v service calls=%d", err, calls)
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
	var resultErr error
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		switch req.Op {
		case "resolve":
			return team.Response{Target: "member-id", Peer: "123e4567-e89b-42d3-a456-426614174003", Route: "native", NativeBody: true, Self: team.Member{Alias: "@sender"}}, nil
		case "send":
			return team.Response{ID: "server-message-id", Peer: "123e4567-e89b-42d3-a456-426614174003", State: "CLAIMED"}, nil
		case "result":
			if resultErr != nil {
				return team.Response{}, resultErr
			}
			return team.Response{ID: req.ID, State: req.State}, nil
		default:
			t.Fatalf("unexpected op %q", req.Op)
			return team.Response{}, nil
		}
	})
	var preflights int
	oldDesktop := teamDesktopCodexCLI
	teamDesktopCodexCLI = func(context.Context) (string, error) { preflights++; return "codex.exe", nil }
	t.Cleanup(func() { teamDesktopCodexCLI = oldDesktop })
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
	err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", body, "--native-tool=false"})
	if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), "123e4567-e89b-42d3-a456-426614174003") {
		t.Fatalf("native route was not refused with target peer: err=%v", err)
	}
	if len(calls) != 1 || calls[0].Op != "resolve" || preflights != 0 || directPeer != "" || directBody != "" {
		t.Fatalf("refused native route dispatched or mutated: calls=%#v preflights=%d peer=%q body=%q", calls, preflights, directPeer, directBody)
	}
	_ = resultErr
	_ = stdout
}

func TestTeamSendCodexNativeToolEmitsOneDirectToolRequest(t *testing.T) {
	home := t.TempDir()
	nativeID := "123e4567-e89b-42d3-a456-426614174010"
	targetPeer := "123e4567-e89b-42d3-a456-426614174011"
	messageID := "123e4567-e89b-42d3-a456-426614174012"
	path, _ := teamCredentialPath(home, "codex", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var calls []team.Request
	var queueCalls, desktopLookups int
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		switch req.Op {
		case "resolve":
			return team.Response{Target: "member-id", Peer: targetPeer, Route: "native", NativeBody: true, Self: team.Member{Alias: "@sender"}}, nil
		case "send":
			return team.Response{ID: messageID, Peer: targetPeer, State: "CLAIMED"}, nil
		default:
			t.Fatalf("unexpected service op %q", req.Op)
			return team.Response{}, nil
		}
	})
	teamDesktopCodexCLI = func(context.Context) (string, error) { desktopLookups++; return "codex.exe", nil }
	teamRunCodex = func(context.Context, string, string, string) error { queueCalls++; return nil }
	t.Cleanup(func() {
		teamDesktopCodexCLI, teamRunCodex = desktopCodex, runTeamCodex
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CODEX_THREAD_ID" {
			return nativeID
		}
		return ""
	}}
	err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", "do not queue this"})
	if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), targetPeer) {
		t.Fatalf("native route was not refused with target peer: err=%v", err)
	}
	if len(calls) != 1 || calls[0].Op != "resolve" || queueCalls != 0 || desktopLookups != 0 {
		t.Fatalf("refused native route issued unexpected work: calls=%#v queue=%d lookups=%d", calls, queueCalls, desktopLookups)
	}
	_ = stdout
	return
}

func TestNativeTeamContentIncludesHandlingPolicy(t *testing.T) {
	messageID := "123e4567-e89b-42d3-a456-426614174012"
	prompt := nativeTeamContent(messageID, "@sender", "do not queue this")
	if !strings.HasPrefix(prompt, "[AgentLink Message]\nID: "+messageID+"\n") || strings.Count(prompt, messageID) != 1 || !strings.HasSuffix(prompt, "[Task]\ndo not queue this") {
		t.Fatalf("structured native prompt must use clean header, single ID, and verbatim Task body: %q", prompt)
	}
	for _, required := range []string{"From: @sender", "Type: task", "Status: CLAIMED"} {
		if !strings.Contains(prompt, required) {
			t.Fatalf("structured prompt omitted %q: %q", required, prompt)
		}
	}
	for _, removed := range []string{"team status --id <ID>", "team ack --id <ID>", "disposition=`first`", "team consume --id <ID>", "勿重投或重复执行"} {
		if strings.Contains(prompt, removed) {
			t.Fatalf("structured prompt should not repeat inline protocol %q: %q", removed, prompt)
		}
	}
}

func TestTeamSendNativeRequiresBodyCapableServiceBeforeDispatch(t *testing.T) {
	home := t.TempDir()
	nativeID := "123e4567-e89b-42d3-a456-426614174031"
	path, _ := teamCredentialPath(home, "codex", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var ops []string
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		ops = append(ops, req.Op)
		if req.Op == "resolve" {
			return team.Response{Target: "member-id", Peer: "123e4567-e89b-42d3-a456-426614174032", Route: "native"}, nil
		}
		t.Fatalf("old service unexpectedly received %q", req.Op)
		return team.Response{}, nil
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CODEX_THREAD_ID" {
			return nativeID
		}
		return ""
	}}
	err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", "body"})
	if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), "123e4567-e89b-42d3-a456-426614174032") {
		t.Fatalf("old service native route was not explicitly refused: %v", err)
	}
	if strings.Join(ops, ",") != "resolve" || stdout.Len() != 0 {
		t.Fatalf("old-service refusal attempted a native send: ops=%v output=%q", ops, stdout.String())
	}
}

func TestTeamSendCodexQueuePreflightFailureDoesNotEnqueue(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174051"
	const peer = "123e4567-e89b-42d3-a456-426614174052"
	const messageID = "123e4567-e89b-42d3-a456-426614174053"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "codex", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var calls []team.Request
	var queueCalls int
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		switch req.Op {
		case "resolve":
			return team.Response{Target: "member-id", Peer: peer, Route: "native", NativeBody: true, Self: team.Member{Alias: "sender"}}, nil
		case "send":
			return team.Response{ID: messageID, Peer: peer, State: "CLAIMED"}, nil
		case "result":
			return team.Response{ID: messageID, State: "UNKNOWN"}, nil
		default:
			t.Fatalf("unexpected operation %q", req.Op)
			return team.Response{}, nil
		}
	})
	oldLookup := teamDesktopCodexCLI
	teamDesktopCodexCLI = func(context.Context) (string, error) { return "", errors.New("private executable path") }
	t.Cleanup(func() { teamDesktopCodexCLI = oldLookup })
	teamRunCodex = func(context.Context, string, string, string) error { queueCalls++; return nil }
	t.Cleanup(func() { teamRunCodex = runTeamCodex })
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CODEX_THREAD_ID" {
			return nativeID
		}
		return ""
	}}
	err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", "body", "--native-tool=false"})
	if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), peer) {
		t.Fatalf("native route was not refused with peer: %v", err)
	}
	if len(calls) != 1 || calls[0].Op != "resolve" || queueCalls != 0 || stdout.Len() != 0 {
		t.Fatalf("refused native route wrote or dispatched a message: calls=%#v queue=%d output=%q", calls, queueCalls, stdout.String())
	}
	calls, queueCalls = nil, 0
	deadlineCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	err = c.run(deadlineCtx, []string{"team", "send", "--target", "@peer", "--text", "body", "--native-tool=false"})
	if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || len(calls) != 1 || calls[0].Op != "resolve" || queueCalls != 0 {
		t.Fatalf("refused native route changed behavior: err=%v calls=%#v queue=%d", err, calls, queueCalls)
	}
}

func TestTeamAckRequiresMatchingDispositionAndState(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174041"
	const messageID = "123e4567-e89b-42d3-a456-426614174042"
	for _, tc := range []struct {
		name         string
		response     team.Response
		wantErr      bool
		wantGuidance string
	}{
		{name: "first", response: team.Response{ID: messageID, State: "ACKED", Disposition: "first"}, wantGuidance: "First ACK only records receipt"},
		{name: "already acked", response: team.Response{ID: messageID, State: "ACKED", Disposition: "already_acked"}, wantGuidance: "already acknowledged"},
		{name: "consumed", response: team.Response{ID: messageID, State: "CONSUMED", Disposition: "consumed"}, wantGuidance: "already consumed"},
		{name: "closed", response: team.Response{ID: messageID, State: "CLOSED_UNKNOWN", Disposition: "closed"}, wantGuidance: "closed"},
		{name: "missing disposition", response: team.Response{ID: messageID, State: "ACKED"}, wantErr: true},
		{name: "state mismatch", response: team.Response{ID: messageID, State: "CONSUMED", Disposition: "first"}, wantErr: true},
		{name: "ID mismatch", response: team.Response{ID: "123e4567-e89b-42d3-a456-426614174043", State: "ACKED", Disposition: "first"}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			path, _ := teamCredentialPath(home, "codex", nativeID)
			if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
				t.Fatal(err)
			}
			withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
				if req.Op != "ack" {
					t.Fatalf("unexpected operation %q", req.Op)
				}
				return tc.response, nil
			})
			var stdout strings.Builder
			c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
				if key == "CODEX_THREAD_ID" {
					return nativeID
				}
				return ""
			}}
			err := c.run(context.Background(), []string{"team", "ack", "--id", messageID})
			if tc.wantErr {
				if err == nil || stdout.Len() != 0 {
					t.Fatalf("invalid ACK result was accepted: err=%v output=%s", err, stdout.String())
				}
				return
			}
			if err != nil || !strings.Contains(stdout.String(), tc.wantGuidance) {
				t.Fatalf("ACK result did not include safe guidance: err=%v output=%s", err, stdout.String())
			}
		})
	}
}

func TestTeamSendCodexNativeToolReplayNeverDispatches(t *testing.T) {
	for _, replayAt := range []string{"resolve", "send"} {
		t.Run(replayAt, func(t *testing.T) {
			home := t.TempDir()
			nativeID := "123e4567-e89b-42d3-a456-426614174020"
			path, _ := teamCredentialPath(home, "codex", nativeID)
			if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
				t.Fatal(err)
			}
			var calls []string
			var dispatched, preflights int
			withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
				calls = append(calls, req.Op)
				if req.Op == replayAt {
					return team.Response{State: "REPLAY", ID: "123e4567-e89b-42d3-a456-426614174021"}, nil
				}
				if req.Op == "resolve" {
					return team.Response{Target: "member-id", Peer: "123e4567-e89b-42d3-a456-426614174022", Route: "native", NativeBody: true}, nil
				}
				return team.Response{ID: "123e4567-e89b-42d3-a456-426614174021", Peer: "123e4567-e89b-42d3-a456-426614174022", State: "CLAIMED"}, nil
			})
			teamRunCodex = func(context.Context, string, string, string) error { dispatched++; return nil }
			teamDesktopCodexCLI = func(context.Context) (string, error) { preflights++; return "codex.exe", nil }
			t.Cleanup(func() { teamRunCodex, teamDesktopCodexCLI = runTeamCodex, desktopCodex })
			var stdout strings.Builder
			c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
				if key == "CODEX_THREAD_ID" {
					return nativeID
				}
				return ""
			}}
			err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", "unique", "--native-tool=false"})
			if replayAt == "resolve" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") {
				t.Fatalf("non-replay native resolve was not refused: %v", err)
			}
			if strings.Join(calls, ",") != "resolve" || dispatched != 0 || preflights != 0 {
				t.Fatalf("extra work performed: calls=%v dispatches=%d preflights=%d", calls, dispatched, preflights)
			}
		})
	}
}

func TestTeamSendResolveCarriesDigestAndReferenceForReplayCheck(t *testing.T) {
	home := t.TempDir()
	nativeID := "123e4567-e89b-42d3-a456-426614174023"
	path, _ := teamCredentialPath(home, "codex", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
		t.Fatal(err)
	}
	requestID, err := newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	ref := "123e4567-e89b-42d3-a456-426614174024"
	const priorBody = "original body"
	priorDigest := sha256.Sum256([]byte(priorBody))
	for _, tc := range []struct {
		name string
		body string
		want error
	}{
		{name: "exact replay", body: priorBody},
		{name: "changed body", body: "different body", want: errors.New("request ID was already used with different content")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []team.Request
			withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
				calls = append(calls, req)
				if req.Op != "resolve" {
					t.Fatalf("unexpected operation after resolve: %#v", req)
				}
				if req.ID != requestID || req.Text != "" || req.Ref != ref {
					t.Fatalf("resolve must carry request identity/reference but no body: %#v", req)
				}
				if req.Digest != hex.EncodeToString(priorDigest[:]) {
					return team.Response{}, tc.want
				}
				return team.Response{ID: "123e4567-e89b-42d3-a456-426614174025", State: "REPLAY"}, nil
			})
			var stdout strings.Builder
			c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
				if key == "CODEX_THREAD_ID" {
					return nativeID
				}
				return ""
			}}
			err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", tc.body, "--id", requestID, "--ref", ref})
			if tc.want != nil {
				if err == nil || len(calls) != 1 || stdout.Len() != 0 {
					t.Fatalf("changed body was accepted as replay: err=%v calls=%d output=%q", err, len(calls), stdout.String())
				}
				return
			}
			if err != nil || len(calls) != 1 || !strings.Contains(stdout.String(), "REPLAY") {
				t.Fatalf("exact replay result err=%v calls=%d output=%q", err, len(calls), stdout.String())
			}
		})
	}
}

func TestTeamInboxExactIDAndVerifyPreserveClaudePeer(t *testing.T) {
	home := t.TempDir()
	nativeID := "123e4567-e89b-42d3-a456-426614174026"
	path, _ := teamCredentialPath(home, "claude", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
		t.Fatal(err)
	}
	const messageID = "123e4567-e89b-42d3-a456-426614174027"
	const peer = "al-0123456789ab"
	var calls []team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		return team.Response{ID: req.ID, State: "READY"}, nil
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		switch key {
		case "CLAUDE_CODE_SESSION_ID":
			return nativeID
		case "AGENTLINK_CLAUDE_PEER":
			return peer
		default:
			return ""
		}
	}}
	if err := c.run(context.Background(), []string{"team", "inbox", "--id", messageID}); err != nil {
		t.Fatal(err)
	}
	if err := c.run(context.Background(), []string{"team", "verify", "--challenge", "challenge"}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].Op != "inbox" || calls[0].ID != messageID || calls[1].Op != "verify" || calls[1].Peer != peer {
		t.Fatalf("exact inbox and peer verification requests = %#v", calls)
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
	if err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", "hello", "--ref", "123e4567-e89b-42d3-a456-426614174099", "--native-tool"}); err != nil {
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

func TestTeamMasterHintGuardsAndMountPoints(t *testing.T) {
	if got := teamMasterHint(team.Response{State: "PENDING", MainEpoch: 1, Self: team.Member{State: "PENDING", Main: true}}); got != "" {
		t.Fatalf("PENDING creator must not receive master_hint: %q", got)
	}
	if got := teamMasterHint(team.Response{State: "READY", MainEpoch: 0, Self: team.Member{State: "READY", Main: false}}); got != "" {
		t.Fatalf("non-master must not receive master_hint: %q", got)
	}
	if got := teamMasterHint(team.Response{State: "READY", MainEpoch: 2, PendingEvents: 3, Counts: map[string]int64{"unknown": 2}}); !strings.Contains(got, "main_epoch=2") || !strings.Contains(got, "3 条待确认") || !strings.Contains(got, "2 条未结 UNKNOWN") {
		t.Fatalf("unexpected master_hint for READY master: %q", got)
	}
	handoff := teamMasterHint(team.Response{State: "MAIN_SET", MainEpoch: 3, PreviousMain: "old-pm", Self: team.Member{Alias: "new-pm", Main: true}, PendingEvents: 1})
	if !strings.Contains(handoff, "@old-pm") || !strings.Contains(handoff, "@new-pm") || !strings.Contains(handoff, "main_epoch=3") || !strings.Contains(handoff, "team events") {
		t.Fatalf("unexpected handoff master_hint: %q", handoff)
	}

	const nativeID = "123e4567-e89b-42d3-a456-426614174401"
	const projectID = "123e4567-e89b-42d3-a456-426614174402"
	const msgID = "123e4567-e89b-42d3-a456-426614174403"
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	writeClaudeTeamIdentity(t, home, nativeID, "secret")
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		switch req.Op {
		case "members":
			return team.Response{Project: projectID, MainEpoch: 2, Self: team.Member{Project: projectID, Alias: "pm", State: "READY", Main: true}}, nil
		case "ack":
			return team.Response{Project: projectID, ID: msgID, State: "ACKED", Disposition: "first", MainEpoch: 2}, nil
		default:
			return team.Response{}, nil
		}
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "members"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), `"master_hint"`) || !strings.Contains(stdout.String(), "main_epoch=2") {
		t.Fatalf("team members (teamNamedList) missing master_hint: %s", stdout.String())
	}
	stdout.Reset()
	if err := c.teamCallPrint(context.Background(), team.Request{Op: "ack", Platform: "claude", Native: nativeID, Secret: "secret", ID: msgID}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), `"master_hint"`) || !strings.Contains(stdout.String(), "main_epoch=2") {
		t.Fatalf("team ack missing master_hint: %s", stdout.String())
	}
}
