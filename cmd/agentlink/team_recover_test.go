package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamRecoverIsReadOnlyAndPrintsSafeJSON(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174101"
	const projectID = "123e4567-e89b-42d3-a456-426614174102"
	const messageID = "123e4567-e89b-42d3-a456-426614174103"
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	writeClaudeTeamIdentity(t, home, nativeID, "private-secret")
	calls := 0
	withTeamCLIFakes(t, home, func(_ context.Context, gotHome string, req team.Request) (team.Response, error) {
		calls++
		if gotHome != home || req.Op != "recover" || req.Project != "" || req.Cursor != "0" || req.Limit != 8 || req.Native != nativeID || req.Secret != "private-secret" {
			t.Fatalf("recover request leaked or changed its scope: home=%q req=%#v", gotHome, req)
		}
		return team.Response{Project: projectID, Cursor: "19", Messages: []team.Message{{ID: messageID, From: "@sender", To: "@self", Route: "center", State: "UNKNOWN", Text: "PRIVATE MESSAGE BODY", UnknownReason: "ACK_TIMEOUT"}}}, nil
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "recover"}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("recover service calls = %d, want 1 and no whoami", calls)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(stdout.String()), &result); err != nil {
		t.Fatalf("recover output is not JSON: %v: %s", err, stdout.String())
	}
	if result["project"] != projectID || result["cursor"] != "19" {
		t.Fatalf("recover envelope = %#v", result)
	}
	messages, ok := result["messages"].([]any)
	if !ok || len(messages) != 1 {
		t.Fatalf("messages = %#v", result["messages"])
	}
	message := messages[0].(map[string]any)
	if message["id"] != messageID || message["guidance"] == "" || message["unknown_reason"] != "ACK_TIMEOUT" {
		t.Fatalf("safe recovery message = %#v", message)
	}
	if _, exists := message["text"]; exists || strings.Contains(stdout.String(), "PRIVATE MESSAGE BODY") || strings.Contains(stdout.String(), "private-secret") {
		t.Fatalf("recover output leaked private data: %s", stdout.String())
	}
}

func TestQueuedRecoveryGuidanceRestrictsManualInspection(t *testing.T) {
	id := "123e4567-e89b-42d3-a456-426614174199"
	centerBody := true
	guidance := teamRecoveryGuidance("center", "QUEUED", &centerBody, id, "claude", "READY")
	for _, required := range []string{"Claude recipient session", "original ID", "Claude Channel", "confirmed offline", "explicitly authorizes", "single-item", "body available", "still QUEUED", "unprocessed", "first", "not a successful Channel notification"} {
		if !strings.Contains(guidance, required) {
			t.Errorf("center QUEUED guidance omitted %q: %s", required, guidance)
		}
	}
	bodyRead := strings.Index(guidance, "team inbox --id "+id)
	verify := strings.Index(guidance, "verify sender, project, authorization, and saved work")
	statusRecheck := strings.Index(guidance, "then recheck status")
	ack := strings.Index(guidance, "Only if still QUEUED and unprocessed may the recipient ACK")
	if bodyRead < 0 || verify <= bodyRead || statusRecheck <= verify || ack <= statusRecheck {
		t.Fatalf("recovery order must be inbox, evidence, status recheck, then ACK: %s", guidance)
	}
	if !strings.Contains(guidance, "team inbox --id "+id) {
		t.Fatalf("authorized center/QUEUED guidance omitted the exact original-ID read: %s", guidance)
	}
	for _, tc := range []struct {
		name  string
		route string
		state string
		body  *bool
	}{
		{name: "body unavailable", route: "center", state: "QUEUED", body: nil},
		{name: "AGY", route: "agy_sidecar", state: "QUEUED", body: &centerBody},
		{name: "CLAIMED", route: "center", state: "CLAIMED", body: &centerBody},
		{name: "ATTEMPTED", route: "center", state: "ATTEMPTED", body: &centerBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := teamRecoveryGuidance(tc.route, tc.state, tc.body, id, "claude", "READY")
			if strings.Contains(got, "confirmed offline") || strings.Contains(got, "single-item") || strings.Contains(got, "inbox --id") || !strings.Contains(got, "wait") {
				t.Fatalf("manual inspection exception leaked into %s guidance: %s", tc.name, got)
			}
		})
	}
	for _, tc := range []struct{ name, platform, state string }{
		{"non-Claude", "codex", "READY"}, {"handoff", "claude", "HANDOFF"}, {"old service", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := teamRecoveryGuidance("center", "QUEUED", &centerBody, id, tc.platform, tc.state)
			if strings.Contains(got, "confirmed offline") || strings.Contains(got, "team inbox --id") || !strings.Contains(got, "wait") {
				t.Fatalf("special recovery was not gated for %s: %s", tc.name, got)
			}
		})
	}
}

func TestTeamRecoverRejectsUnrelatedAndExplicitInvalidOptions(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174111"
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
		{"team", "recover", "--state", "ACKED"},
		{"team", "recover", "--state", ""},
		{"team", "recover", "--text", "secret"},
		{"team", "recover", "--confirm"},
		{"team", "recover", "--limit", "0"},
		{"team", "recover", "--limit", "17"},
		{"team", "recover", "--cursor", "-1"},
		{"team", "recover", "--cursor", "x"},
	} {
		if err := c.run(context.Background(), args); err == nil {
			t.Fatalf("accepted invalid recover arguments: %#v", args)
		}
	}
	if calls != 0 {
		t.Fatalf("invalid recover options reached service %d times", calls)
	}
}

func TestRecoverUnknownReminder(t *testing.T) {
	const project = "123e4567-e89b-42d3-a456-426614174122"
	const id = "123e4567-e89b-42d3-a456-426614174111"
	const native = "123e4567-e89b-42d3-a456-426614174110"
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	writeClaudeTeamIdentity(t, home, native, "test-private")
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return native
		}
		return ""
	}}
	count := 0
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, q team.Request) (team.Response, error) {
		count++
		if q.Op != "recover" || q.Platform != "claude" || q.Native != native {
			t.Fatal("unexpected request")
		}
		if count == 1 {
			if q.State != "UNKNOWN" || q.Limit != 3 || q.Cursor != "0" {
				t.Fatal("filter not applied")
			}
			return team.Response{Project: project, UnknownID: id, Messages: []team.Message{{ID: id, State: "UNKNOWN", Route: "agy_sidecar", Text: "hidden-body", UnknownReason: "AGY_CALL_UNKNOWN"}}}, nil
		}
		if q.State != "" || q.Limit != 8 || q.Project != project {
			t.Fatal("changed automatic recovery")
		}
		if count == 3 {
			return team.Response{Project: project, UnknownID: "invalid id; untrusted"}, nil
		}
		return team.Response{Project: project, UnknownID: id}, nil
	})
	if err := c.run(context.Background(), []string{"team", "recover", "--state", "UNKNOWN", "--limit", "3"}); err != nil {
		t.Fatal(err)
	}
	if out := stdout.String(); !strings.Contains(out, "AGY_CALL_UNKNOWN") || !strings.Contains(out, "team status --id "+id) || strings.Contains(out, "hidden-body") {
		t.Fatal(out)
	}
	for _, want := range []bool{true, false} {
		stdout.Reset()
		if err := c.printTeamCallWithRecovery(context.Background(), home, team.Request{Platform: "claude", Native: native}, team.Response{Project: project, State: "READY"}); err != nil {
			t.Fatal(err)
		}
		var result struct {
			State    string
			Recovery struct {
				Available bool
				Unknown   *unknownReminder
			}
		}
		if err := json.Unmarshal([]byte(stdout.String()), &result); err != nil {
			t.Fatal(err)
		}
		if result.State != "READY" || result.Recovery.Available != want || (result.Recovery.Unknown != nil) != want || strings.Contains(stdout.String(), "untrusted") {
			t.Fatal(stdout.String())
		}
		if want && result.Recovery.Unknown.ID != id {
			t.Fatal("lost exact ID")
		}
	}
	if count != 3 {
		t.Fatal("extra service calls")
	}
}

func TestRecoverUnknownReminderIncludesLatestAndCount(t *testing.T) {
	const project = "123e4567-e89b-42d3-a456-426614174122"
	const oldest = "123e4567-e89b-42d3-a456-426614174111"
	const latest = "123e4567-e89b-42d3-a456-426614174119"
	const native = "123e4567-e89b-42d3-a456-426614174110"
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	writeClaudeTeamIdentity(t, home, native, "test-private")

	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return native
		}
		return ""
	}}
	call := 0
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, q team.Request) (team.Response, error) {
		call++
		if call == 2 {
			return team.Response{Project: project, UnknownID: oldest, LatestUnknownID: "bad id; inject", UnknownCount: 2}, nil
		}
		return team.Response{Project: project, UnknownID: oldest, LatestUnknownID: latest, UnknownCount: 3}, nil
	})
	if err := c.printTeamCallWithRecovery(context.Background(), home, team.Request{Platform: "claude", Native: native}, team.Response{Project: project, State: "READY"}); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Recovery struct {
			Available bool
			Unknown   *unknownReminder
		}
	}
	if err := json.Unmarshal([]byte(stdout.String()), &result); err != nil {
		t.Fatal(err)
	}
	u := result.Recovery.Unknown
	if !result.Recovery.Available || u == nil || u.ID != oldest || u.LatestID != latest || u.Count != 3 ||
		u.LatestCheck != "agentlink team status --id "+latest || !strings.Contains(u.Guidance, latest) {
		t.Fatalf("unexpected reminder=%+v raw=%s", u, stdout.String())
	}

	stdout.Reset()
	if err := c.printTeamCallWithRecovery(context.Background(), home, team.Request{Platform: "claude", Native: native}, team.Response{Project: project, State: "READY"}); err != nil {
		t.Fatal(err)
	}
	var badRes struct {
		Recovery struct {
			Available bool
			Unknown   *unknownReminder
		}
	}
	if err := json.Unmarshal([]byte(stdout.String()), &badRes); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String(), "inject") || badRes.Recovery.Available || badRes.Recovery.Unknown != nil {
		t.Fatalf("invalid latest_unknown_id was not rejected: %s", stdout.String())
	}

	var recBuf strings.Builder
	if err := printTeamRecovery(&recBuf, team.Response{Project: project, UnknownID: oldest, LatestUnknownID: "bad id; inject", UnknownCount: 2}); err == nil {
		t.Fatal("printTeamRecovery accepted invalid latest_unknown_id")
	}
	if err := printTeamRecovery(&recBuf, team.Response{Project: project, UnknownID: oldest, LatestUnknownID: latest, UnknownCount: 3}); err != nil {
		t.Fatal(err)
	}
	var recOut struct {
		Unknown *unknownReminder `json:"unknown"`
	}
	if err := json.Unmarshal([]byte(recBuf.String()), &recOut); err != nil {
		t.Fatal(err)
	}
	if recOut.Unknown == nil || recOut.Unknown.LatestID != latest || recOut.Unknown.Count != 3 {
		t.Fatalf("printTeamRecovery missing latest_id/count: %s", recBuf.String())
	}
}

func TestTeamRecoverEmptyPageUsesEmptyArrayAndNeedsRunningService(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174121"
	const projectID = "123e4567-e89b-42d3-a456-426614174122"
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	writeClaudeTeamIdentity(t, home, nativeID, "secret")
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		return team.Response{Project: projectID}, nil
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CLAUDE_CODE_SESSION_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "recover", "--limit", "1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.stdout.(*strings.Builder).String(), `"messages": []`) || !strings.Contains(c.stdout.(*strings.Builder).String(), `"cursor": ""`) {
		t.Fatalf("empty page shape = %s", c.stdout.(*strings.Builder).String())
	}
	missing := filepath.Join(t.TempDir(), "team")
	if err := os.MkdirAll(missing, 0700); err != nil {
		t.Fatal(err)
	}
	_, err := teamCall(context.Background(), missing, team.Request{Op: "recover"})
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("recover missing-service error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(missing, teamDiscoveryName)); !os.IsNotExist(statErr) {
		t.Fatalf("recover started or created service discovery: %v", statErr)
	}
}

func TestTeamCenterResultRetryIsSingleAndUsesOnlyRetryTimestamp(t *testing.T) {
	const projectID = "123e4567-e89b-42d3-a456-426614174131"
	const messageID = "123e4567-e89b-42d3-a456-426614174132"
	callMS := int64(0)
	first := team.Request{Op: "result", Project: projectID, ID: messageID, State: "ATTEMPTED", CallMS: &callMS}
	var calls []team.Request
	recordTeamCenterResult(context.Background(), first, time.Now().Unix(), "codex_queue", func(req team.Request) (team.Response, error) {
		calls = append(calls, req)
		switch req.Op {
		case "result":
			if req.Project != projectID || req.ResultAt != 0 || req.CallMS == nil || *req.CallMS != 0 {
				t.Fatalf("first result fields = %#v", req)
			}
			return team.Response{}, errors.New("private storage detail")
		case "status-id":
			return team.Response{Project: projectID, Messages: []team.Message{{ID: messageID, Route: "center", State: "CLAIMED", ClaimUntil: time.Now().Add(time.Minute).Unix()}}}, nil
		case "result-retry":
			if req.Project != projectID || req.ResultAt <= 0 || req.CallMS == nil || *req.CallMS != 0 {
				t.Fatalf("retry fields = %#v", req)
			}
			return team.Response{Project: projectID, ID: messageID, State: "ATTEMPTED"}, nil
		default:
			t.Fatalf("unexpected result helper call: %#v", req)
			return team.Response{}, nil
		}
	})
	if len(calls) != 3 || calls[0].Op != "result" || calls[1].Op != "status-id" || calls[2].Op != "result-retry" {
		t.Fatalf("result retry sequence = %#v", calls)
	}
}

func TestTeamCenterResultRetryStopsAfterAckOrCancellation(t *testing.T) {
	const projectID = "123e4567-e89b-42d3-a456-426614174141"
	const messageID = "123e4567-e89b-42d3-a456-426614174142"
	first := team.Request{Op: "result", Project: projectID, ID: messageID, State: "UNKNOWN"}
	calls := 0
	recordTeamCenterResult(context.Background(), first, time.Now().Unix(), "claude_channel", func(req team.Request) (team.Response, error) {
		calls++
		if req.Op == "result" {
			return team.Response{}, errors.New("failure")
		}
		return team.Response{Project: projectID, Messages: []team.Message{{ID: messageID, Route: "center", State: "ACKED", ClaimUntil: time.Now().Add(time.Minute).Unix()}}}, nil
	})
	if calls != 2 {
		t.Fatalf("ACKED status triggered an unsafe retry: %d calls", calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls = 0
	recordTeamCenterResult(ctx, first, time.Now().Unix(), "claude_channel", func(req team.Request) (team.Response, error) {
		calls++
		cancel()
		return team.Response{}, errors.New("failure")
	})
	if calls != 1 {
		t.Fatalf("canceled retry sequence called service %d times", calls)
	}
}

func TestTeamCenterResultRetryStopsOnQueryFailureExpiredAndLostResponse(t *testing.T) {
	const projectID = "123e4567-e89b-42d3-a456-426614174151"
	const messageID = "123e4567-e89b-42d3-a456-426614174152"
	for _, tc := range []struct {
		name      string
		status    team.Response
		statusErr bool
		retryErr  bool
		wantCalls int
	}{
		{name: "status query failure", statusErr: true, wantCalls: 2},
		{name: "expired claim", status: team.Response{Project: projectID, Messages: []team.Message{{ID: messageID, Route: "center", State: "CLAIMED", ClaimUntil: time.Now().Add(-time.Second).Unix()}}}, wantCalls: 2},
		{name: "retry response lost", status: team.Response{Project: projectID, Messages: []team.Message{{ID: messageID, Route: "center", State: "CLAIMED", ClaimUntil: time.Now().Add(time.Minute).Unix()}}}, retryErr: true, wantCalls: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			result := team.Request{Op: "result", Project: projectID, ID: messageID, State: "UNKNOWN", Reason: "CODEX_QUEUE_TIMEOUT"}
			recordTeamCenterResult(context.Background(), result, time.Now().Unix(), "codex_queue", func(req team.Request) (team.Response, error) {
				calls++
				switch req.Op {
				case "result":
					if req.ResultAt != 0 {
						t.Fatalf("first UNKNOWN result carried result_at: %#v", req)
					}
					return team.Response{}, errors.New("result acknowledgement lost")
				case "status-id":
					if tc.statusErr {
						return team.Response{}, errors.New("private query detail")
					}
					return tc.status, nil
				case "result-retry":
					if req.State != "UNKNOWN" || req.Reason != "CODEX_QUEUE_TIMEOUT" || req.ResultAt == 0 {
						t.Fatalf("UNKNOWN retry fields = %#v", req)
					}
					if tc.retryErr {
						return team.Response{}, errors.New("committed but response lost")
					}
					return team.Response{}, nil
				default:
					t.Fatalf("unexpected request %q", req.Op)
					return team.Response{}, nil
				}
			})
			if calls != tc.wantCalls {
				t.Fatalf("calls=%d, want %d", calls, tc.wantCalls)
			}
		})
	}
}

func TestTeamRecoverOldServiceFailsWithoutStartingService(t *testing.T) {
	home := t.TempDir()
	const secret = "service-secret"
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var request team.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode handshake: %v", err)
			return
		}
		_ = json.NewEncoder(w).Encode(team.Response{Challenge: teamHandshakeServerMAC(secret, request.Challenge), Version: teamProtocolVersion - 1})
	}))
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")
	discoveryPath := filepath.Join(home, teamDiscoveryName)
	data, _ := json.Marshal(teamDiscovery{Address: address, Secret: secret})
	if err := os.WriteFile(discoveryPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, err := teamCall(context.Background(), home, team.Request{Op: "recover"})
	if !errors.Is(err, errTeamIncompatible) {
		t.Fatalf("recover did not explicitly reject old service: %v", err)
	}
	if requests != 1 {
		t.Fatalf("old service was started/retried %d times", requests)
	}
	if _, statErr := os.Stat(discoveryPath); statErr != nil {
		t.Fatalf("read-only recover changed service discovery: %v", statErr)
	}
}

func TestTeamVerifyRunsSafeRecoverySupplement(t *testing.T) {
	const projectID = "123e4567-e89b-42d3-a456-426614174181"
	const messageID = "123e4567-e89b-42d3-a456-426614174182"
	home := t.TempDir()
	var calls []team.Request
	bodyAvailable := true
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		calls = append(calls, req)
		switch req.Op {
		case "verify":
			return team.Response{Project: projectID, State: "READY", Self: team.Member{Project: projectID, State: "READY"}, Challenge: "private-challenge", Peer: "private-peer"}, nil
		case "recover":
			if req.Project != projectID || req.Cursor != "0" || req.Limit != 8 || req.Target != "" || req.ID != "" || req.Text != "" || req.Digest != "" || req.Route != "" || req.Query != "" || req.Ref != "" {
				t.Fatalf("recovery request retained unrelated fields: %#v", req)
			}
			return team.Response{Project: projectID, Messages: []team.Message{{ID: messageID, Route: "center", State: "UNKNOWN", BodyAvailable: &bodyAvailable, Text: "private body"}}}, nil
		default:
			t.Fatalf("unexpected operation %q", req.Op)
			return team.Response{}, nil
		}
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(string) string { return "" }}
	req := team.Request{Op: "verify", Project: projectID, Platform: "codex", Native: "123e4567-e89b-42d3-a456-426614174183", Secret: "secret", Text: "must not carry over", Target: "must not carry over"}
	if err := c.teamCallPrint(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[1].Op != "recover" {
		t.Fatalf("verify recovery calls = %#v", calls)
	}
	output := c.stdout.(*strings.Builder).String()
	if strings.Contains(output, "private-challenge") || strings.Contains(output, "private-peer") || strings.Contains(output, "private body") || strings.Contains(output, "must not carry over") || strings.Contains(output, `"role_hint"`) || strings.Contains(output, "team profile") {
		t.Fatalf("recovery supplement leaked private, unrelated, or imperative hint data: %s", output)
	}
	if !strings.Contains(output, messageID) || !strings.Contains(output, "UNKNOWN") || !strings.Contains(output, "body_available") || !strings.Contains(output, "inbox --id "+messageID) {
		t.Fatalf("recovery supplement omitted safe message guidance: %s", output)
	}
}

func TestTeamAutomaticRecoveryTriggersByOperationAndDoesNotBlock(t *testing.T) {
	const projectID = "123e4567-e89b-42d3-a456-426614174191"
	for _, tc := range []struct {
		name       string
		op         string
		state      string
		wantCalls  int
		recoverErr bool
	}{
		{name: "whoami ready", op: "whoami", state: "READY", wantCalls: 2},
		{name: "whoami pending", op: "whoami", state: "PENDING", wantCalls: 1},
		{name: "consume", op: "consume", state: "CONSUMED", wantCalls: 2},
		{name: "verify recovery failure", op: "verify", state: "READY", wantCalls: 2, recoverErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			var calls []team.Request
			withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
				calls = append(calls, req)
				if req.Op == "recover" {
					if req.Project != projectID || req.ID != "" || req.Challenge != "" || req.Peer != "" || req.Target != "" || req.Text != "" || req.Digest != "" || req.Route != "" || req.Query != "" || req.Ref != "" {
						t.Fatalf("recover got private or stale request fields: %#v", req)
					}
					if tc.recoverErr {
						return team.Response{}, errors.New("private recover failure")
					}
					return team.Response{Project: projectID, Messages: []team.Message{}}, nil
				}
				return team.Response{Project: projectID, State: tc.state, Self: team.Member{Project: projectID, State: tc.state}, ID: req.ID, Challenge: "private-challenge", Peer: "private-peer"}, nil
			})
			var stdout strings.Builder
			c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(string) string { return "" }}
			req := team.Request{Op: tc.op, Project: projectID, Platform: "codex", Native: "123e4567-e89b-42d3-a456-426614174192", Secret: "secret", ID: "123e4567-e89b-42d3-a456-426614174193", Challenge: "stale-challenge", Peer: "stale-peer", Text: "stale-text"}
			if err := c.teamCallPrint(context.Background(), req); err != nil {
				t.Fatalf("main operation failed because of recovery: %v", err)
			}
			if len(calls) != tc.wantCalls {
				t.Fatalf("service calls=%#v, want %d", calls, tc.wantCalls)
			}
			output := stdout.String()
			if strings.Contains(output, "private-challenge") || strings.Contains(output, "private-peer") {
				t.Fatalf("response exposed private challenge or peer: %s", output)
			}
			if tc.recoverErr && !strings.Contains(output, "Automatic recovery check failed") {
				t.Fatalf("missing manual recovery guidance after failure: %s", output)
			}
		})
	}
}

func TestTeamCodexNativeRouteSelectsMethodAndMeasuredResult(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174161"
	const targetPeer = "123e4567-e89b-42d3-a456-426614174162"
	const messageID = "123e4567-e89b-42d3-a456-426614174163"
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	path, _ := teamCredentialPath(home, "codex", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"secret"}`)); err != nil {
		t.Fatal(err)
	}
	for _, nativeTool := range []bool{true, false} {
		t.Run(map[bool]string{true: "thread", false: "queue"}[nativeTool], func(t *testing.T) {
			var requests []team.Request
			withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
				requests = append(requests, req)
				switch req.Op {
				case "resolve":
					return team.Response{Target: "member-id", Peer: targetPeer, Route: "native", NativeBody: true, Self: team.Member{Alias: "sender"}}, nil
				case "send":
					return team.Response{ID: messageID, Peer: targetPeer, State: "CLAIMED"}, nil
				case "result":
					return team.Response{ID: messageID, State: "ATTEMPTED"}, nil
				default:
					t.Fatalf("unexpected operation %q", req.Op)
					return team.Response{}, nil
				}
			})
			teamDesktopCodexCLI = func(context.Context) (string, error) { return "codex.exe", nil }
			queueCalls := 0
			teamRunCodex = func(context.Context, string, string, string) error { queueCalls++; return nil }
			t.Cleanup(func() { teamDesktopCodexCLI, teamRunCodex = desktopCodex, runTeamCodex })
			c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
				if key == "CODEX_THREAD_ID" {
					return nativeID
				}
				return ""
			}}
			args := []string{"team", "send", "--target", "@peer", "--text", "body"}
			if !nativeTool {
				args = append(args, "--native-tool=false")
			}
			err := c.run(context.Background(), args)
			if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), targetPeer) {
				t.Fatalf("native route was not refused with target peer: err=%v", err)
			}
			if len(requests) != 1 || requests[0].Op != "resolve" || queueCalls != 0 {
				t.Fatalf("refused native route issued unexpected calls: requests=%#v queue=%d", requests, queueCalls)
			}
		})
	}
}

func TestTeamSendAndAckSurfaceUnknownReminderWithoutLeakingInvalidID(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174201"
	const projectID = "123e4567-e89b-42d3-a456-426614174202"
	const msgID = "123e4567-e89b-42d3-a456-426614174203"
	const latestUnknown = "123e4567-e89b-42d3-a456-426614174209"
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	writeClaudeTeamIdentity(t, home, nativeID, "secret")

	sendResp := team.Response{Project: projectID, ID: msgID, Route: "center", State: "QUEUED", UnknownID: latestUnknown, LatestUnknownID: latestUnknown, UnknownCount: 2}
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		switch req.Op {
		case "resolve":
			return team.Response{Project: projectID, Target: "target-id", Route: "center"}, nil
		case "send":
			return sendResp, nil
		default:
			t.Fatalf("unexpected op %q", req.Op)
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
	if err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", "hello"}); err != nil {
		t.Fatal(err)
	}
	if out := stdout.String(); !strings.Contains(out, latestUnknown) || !strings.Contains(out, "2 unrecovered UNKNOWN") || !strings.Contains(out, "agentlink team status --id "+latestUnknown) || !strings.Contains(out, "recover --state UNKNOWN") {
		t.Fatalf("team send missing UNKNOWN reminder: %s", out)
	}

	// Clean when UnknownCount == 0.
	stdout.Reset()
	sendResp = team.Response{Project: projectID, ID: msgID, Route: "center", State: "QUEUED"}
	if err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", "hello2"}); err != nil {
		t.Fatal(err)
	}
	if out := stdout.String(); strings.Contains(out, "UNKNOWN") || strings.Contains(out, "warning") {
		t.Fatalf("team send emitted unexpected UNKNOWN warning: %s", out)
	}

	// team ack appends reminder when valid UNKNOWN summary exists, skips when invalid or 0.
	for _, tc := range []struct {
		name string
		resp team.Response
		want bool
	}{
		{"with unknown", team.Response{Project: projectID, ID: msgID, State: "ACKED", Disposition: "first", UnknownID: latestUnknown, LatestUnknownID: latestUnknown, UnknownCount: 3}, true},
		{"no unknown", team.Response{Project: projectID, ID: msgID, State: "ACKED", Disposition: "first"}, false},
		{"invalid latest id", team.Response{Project: projectID, ID: msgID, State: "ACKED", Disposition: "first", LatestUnknownID: "bad id; inject", UnknownCount: 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
				return tc.resp, nil
			})
			stdout.Reset()
			if err := c.teamCallPrint(context.Background(), team.Request{Op: "ack", Platform: "claude", Native: nativeID, Secret: "secret", ID: msgID}); err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				AckGuidance string `json:"ack_guidance"`
			}
			if err := json.Unmarshal([]byte(stdout.String()), &decoded); err != nil {
				t.Fatal(err)
			}
			has := strings.Contains(decoded.AckGuidance, "unrecovered UNKNOWN")
			if has != tc.want {
				t.Fatalf("ack_guidance=%q wantReminder=%v", decoded.AckGuidance, tc.want)
			}
			if tc.want && !strings.Contains(decoded.AckGuidance, "agentlink team status --id "+latestUnknown) {
				t.Fatalf("ack_guidance missing direct status command for latest UNKNOWN: %q", decoded.AckGuidance)
			}
			if strings.Contains(stdout.String(), "inject") {
				t.Fatalf("ack output leaked invalid id: %s", stdout.String())
			}
		})
	}
}
