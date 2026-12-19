package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

// This exercises the CLI against a real isolated Team store while session names
// come only from a temporary Codex index. Native sends stop at the CLI's tool
// instruction; no platform tool or real session is contacted.
func TestTeamNamedSessionFindAndSendIntegration(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	root := t.TempDir()
	teamHome := filepath.Join(root, "team-home")
	if err := os.MkdirAll(teamHome, 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(teamHome, "team.db")
	store, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const (
		claudeMainID   = "11111111-2222-4333-8444-000000000001"
		codexPMID      = "11111111-2222-4333-8444-000000000002"
		codexWriterID  = "11111111-2222-4333-8444-000000000003"
		codexReuseID   = "11111111-2222-4333-8444-000000000004"
		outsidePMID    = "11111111-2222-4333-8444-000000000005"
		claudeTargetID = "11111111-2222-4333-8444-000000000006"
		claudePeer     = "al-111111112222"
		mainSecret     = "temporary-claude-main-secret"
		pmSecret       = "temporary-codex-pm-secret"
		writerSecret   = "temporary-codex-writer-secret"
		reuseSecret    = "temporary-codex-reuse-secret"
		outsideSecret  = "temporary-codex-outside-secret"
		claudeSecret   = "temporary-claude-target-secret"
	)
	main := teamDashboardIdentityReady(t, store, team.Request{
		Op: "create", Project: "R6 named session integration", Platform: "claude",
		Native: claudeMainID, Secret: mainSecret, Alias: "coordinator", Role: "project coordinator",
	})
	pm := teamDashboardIdentityReady(t, store, team.Request{
		Op: "join", Project: main.Project, Platform: "codex", Native: codexPMID,
		Secret: pmSecret, Alias: "planner", Role: "planning",
	})
	writer := teamDashboardIdentityReady(t, store, team.Request{
		Op: "join", Project: main.Project, Platform: "codex", Native: codexWriterID,
		Secret: writerSecret, Alias: "writer", Role: "implementation",
	})
	reuse := teamDashboardIdentityReady(t, store, team.Request{
		Op: "join", Project: main.Project, Platform: "codex", Native: codexReuseID,
		Secret: reuseSecret, Alias: "reuse-target", Role: "planning backup",
	})
	claudeTarget := teamDashboardIdentityReady(t, store, team.Request{
		Op: "join", Project: main.Project, Platform: "claude", Native: claudeTargetID,
		Secret: claudeSecret, Alias: "reviewer", Role: "review", Peer: claudePeer,
	})
	otherProject := teamDashboardIdentityReady(t, store, team.Request{
		Op: "create", Project: "Other isolated project", Platform: "codex", Native: outsidePMID,
		Secret: outsideSecret, Alias: "outside-pm", Role: "outside planning",
	})

	codexHome := filepath.Join(root, "codex-home")
	if err := os.MkdirAll(codexHome, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("CLAUDE_CODE_SESSION_ID", claudeMainID)
	t.Setenv("CODEX_THREAD_ID", "")
	writeTempSessionTitles(t, codexHome, map[string]string{
		codexPMID: "PM", codexWriterID: "Implementation writer", codexReuseID: "Reusable member", outsidePMID: "PM",
	})
	for _, credential := range []struct{ platform, native, secret string }{
		{"claude", claudeMainID, mainSecret}, {"codex", codexPMID, pmSecret},
		{"codex", codexWriterID, writerSecret}, {"codex", codexReuseID, reuseSecret}, {"claude", claudeTargetID, claudeSecret},
	} {
		path, err := teamCredentialPath(teamHome, credential.platform, credential.native)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := writePrivateFile(path, []byte(fmt.Sprintf(`{"secret":%q}`, credential.secret))); err != nil {
			t.Fatal(err)
		}
	}
	queryDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = queryDB.Close() })

	oldCall, oldHome := teamCallCLI, teamHomeCLI
	t.Cleanup(func() { teamCallCLI, teamHomeCLI = oldCall, oldHome })
	var requests []team.Request
	teamCallCLI = func(_ context.Context, home string, req team.Request) (team.Response, error) {
		if home != teamHome {
			t.Fatalf("CLI used unexpected team home %q", home)
		}
		requests = append(requests, req)
		return store.Do(req)
	}
	teamHomeCLI = func() (string, error) { return teamHome, nil }

	run := func(args ...string) (string, error) {
		t.Helper()
		var stdout, stderr strings.Builder
		cli := command{stdout: &stdout, stderr: &stderr, getenv: os.Getenv}
		err := cli.run(context.Background(), append([]string{"team"}, args...))
		if err != nil && stderr.Len() > 0 {
			return stdout.String(), fmt.Errorf("%w: %s", err, stderr.String())
		}
		return stdout.String(), err
	}

	// A Claude caller sees the Codex title in its own validated project roster.
	findJSON, err := run("find", "--query", "PM")
	if err != nil {
		t.Fatalf("find PM from Claude: %v; output=%s", err, findJSON)
	}
	var findResult struct {
		Members []struct {
			ID          string `json:"id"`
			Project     string `json:"project"`
			Alias       string `json:"alias"`
			Platform    string `json:"platform"`
			SessionName string `json:"session_name"`
			NameSource  string `json:"name_source"`
			Main        bool   `json:"main"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(findJSON), &findResult); err != nil {
		t.Fatalf("decode find result %q: %v", findJSON, err)
	}
	if len(findResult.Members) != 1 {
		t.Fatalf("find did not return only this project's non-main PM session: %s", findJSON)
	}
	found := findResult.Members[0]
	if found.ID != pm.Self.ID || found.ID == main.Self.ID || found.Project != main.Project || found.Alias != "planner" || found.Platform != "codex" || found.SessionName != "PM" || found.NameSource != "codex" || found.Main {
		t.Fatalf("find matched the main or a foreign/incorrect session: %+v; output=%s", found, findJSON)
	}

	// A Codex sender to a Codex title target gets a native-tool instruction.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", codexWriterID)
	nativeRequestID := integrationRequestID(t)
	nativeOutput, err := run("send", "--target", "PM", "--text", "same-platform named delivery", "--id", nativeRequestID)
	if err != nil {
		t.Fatalf("same-platform named send: %v; output=%s", err, nativeOutput)
	}
	var nativePayload map[string]any
	if err := json.Unmarshal([]byte(nativeOutput), &nativePayload); err != nil {
		t.Fatalf("decode native tool request %q: %v", nativeOutput, err)
	}
	if nativePayload["native_tool"] != "mcp__codex_app__send_message_to_thread" || nativePayload["threadId"] != codexPMID {
		t.Fatalf("same-platform name did not produce a Codex native tool request for PM: %s", nativeOutput)
	}

	// The Claude sender is cross-platform; the addressed Codex member receives it
	// in the project center inbox.
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", claudeMainID)
	centerRequestID := integrationRequestID(t)
	centerOutput, err := run("send", "--target", "PM", "--text", "cross-platform named delivery", "--id", centerRequestID)
	if err != nil {
		t.Fatalf("cross-platform named send: %v; output=%s", err, centerOutput)
	}
	var centerResponse team.Response
	if err := json.Unmarshal([]byte(centerOutput), &centerResponse); err != nil {
		t.Fatalf("decode center send response %q: %v", centerOutput, err)
	}
	if centerResponse.Route != "center" || centerResponse.State != "QUEUED" {
		t.Fatalf("cross-platform name route = %+v, want center/QUEUED", centerResponse)
	}
	inbox, err := store.Do(team.Request{Op: "inbox", Project: main.Project, Platform: "codex", Native: codexPMID, Secret: pmSecret})
	if err != nil {
		t.Fatal(err)
	}
	var received *team.Message
	for i := range inbox.Messages {
		if inbox.Messages[i].ID == centerResponse.ID {
			received = &inbox.Messages[i]
			break
		}
	}
	if received == nil || received.To != "planner" || received.Route != "center" || received.Text != "cross-platform named delivery" {
		t.Fatalf("named cross-platform message reached wrong inbox: %+v", inbox.Messages)
	}

	var verifiedPeer string
	if err := queryDB.QueryRow(`SELECT peer FROM members WHERE id=? AND project=?`, claudeTarget.Self.ID, main.Project).Scan(&verifiedPeer); err != nil {
		t.Fatalf("read verified Claude peer from isolated fixture: %v", err)
	}
	if verifiedPeer != claudePeer || !verifiedClaudeLaunchName(claudeTargetID, verifiedPeer) {
		t.Fatalf("Claude target did not retain its verified native startup peer: peer=%q member=%+v", verifiedPeer, claudeTarget.Self)
	}
	// Codex to Claude uses the verified native startup name but crosses
	// platforms, so the selected Claude member gets a center inbox message.
	t.Setenv("CODEX_THREAD_ID", codexWriterID)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	codexToClaudeID := integrationRequestID(t)
	codexToClaude, err := run("send", "--target", claudePeer, "--text", "Codex to Claude startup-name delivery", "--id", codexToClaudeID)
	if err != nil {
		t.Fatalf("Codex-to-Claude named send: %v; output=%s", err, codexToClaude)
	}
	var codexToClaudeResponse team.Response
	if err := json.Unmarshal([]byte(codexToClaude), &codexToClaudeResponse); err != nil {
		t.Fatalf("decode Codex-to-Claude response %q: %v", codexToClaude, err)
	}
	if codexToClaudeResponse.Route != "center" || codexToClaudeResponse.State != "QUEUED" {
		t.Fatalf("Codex-to-Claude startup-name route = %+v, want center/QUEUED", codexToClaudeResponse)
	}
	claudeInbox, err := store.Do(team.Request{Op: "inbox", Project: main.Project, Platform: "claude", Native: claudeTargetID, Secret: claudeSecret})
	if err != nil {
		t.Fatal(err)
	}
	if got := integrationFindInboxMessage(claudeInbox.Messages, codexToClaudeResponse.ID); got == nil || got.To != "reviewer" || got.Route != "center" || got.Text != "Codex to Claude startup-name delivery" {
		t.Fatalf("Codex-to-Claude message missed selected Claude inbox: %+v", claudeInbox.Messages)
	}

	// Claude to Claude now defaults to center/claude_channel so independent
	// terminals do not stall in CLAIMED waiting for manual team result.
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", claudeMainID)
	claudeCenterID := integrationRequestID(t)
	claudeCenterOut, err := run("send", "--target", claudePeer, "--text", "Claude center channel startup-name delivery", "--id", claudeCenterID)
	if err != nil {
		t.Fatalf("Claude-to-Claude default center send: %v; output=%s", err, claudeCenterOut)
	}
	var centerResp team.Response
	if err := json.Unmarshal([]byte(claudeCenterOut), &centerResp); err != nil {
		t.Fatalf("decode Claude default center response %q: %v", claudeCenterOut, err)
	}
	var centerMailTarget, centerMailAddress, centerMailRoute, centerMailMethod, centerMailState string
	if err := queryDB.QueryRow(`SELECT target_id,target_address,route,delivery_method,state FROM mail_messages WHERE project=? AND sender_id=? AND request_id=?`, main.Project, main.Self.ID, claudeCenterID).
		Scan(&centerMailTarget, &centerMailAddress, &centerMailRoute, &centerMailMethod, &centerMailState); err != nil {
		t.Fatalf("read Claude default center route: %v", err)
	}
	if centerMailTarget != claudeTarget.Self.ID || centerMailAddress != "@reviewer" || centerMailRoute != "center" || centerMailMethod != "claude_channel" || centerMailState != "QUEUED" {
		t.Fatalf("Claude default send did not use center/claude_channel: target=%s address=%s route=%s method=%s state=%s", centerMailTarget, centerMailAddress, centerMailRoute, centerMailMethod, centerMailState)
	}

	// Explicit --native-tool=true also routes Claude-to-Claude via center/claude_channel.
	claudeToClaudeID := integrationRequestID(t)
	claudeToClaude, err := run("send", "--native-tool=true", "--target", claudePeer, "--text", "Claude native startup-name delivery", "--id", claudeToClaudeID)
	if err != nil {
		t.Fatalf("Claude-to-Claude --native-tool=true send: %v; output=%s", err, claudeToClaude)
	}
	var claudeResp team.Response
	if err := json.Unmarshal([]byte(claudeToClaude), &claudeResp); err != nil {
		t.Fatalf("decode Claude --native-tool=true center response %q: %v", claudeToClaude, err)
	}
	if claudeResp.Route != "center" || claudeResp.State != "QUEUED" {
		t.Fatalf("Claude --native-tool=true send did not return center/QUEUED: %+v", claudeResp)
	}
	var claudeMailID, claudeMailTarget, claudeMailAddress, claudeMailRoute, claudeMailMethod, claudeMailState string
	if err := queryDB.QueryRow(`SELECT id,target_id,target_address,route,delivery_method,state FROM mail_messages WHERE project=? AND sender_id=? AND request_id=?`, main.Project, main.Self.ID, claudeToClaudeID).
		Scan(&claudeMailID, &claudeMailTarget, &claudeMailAddress, &claudeMailRoute, &claudeMailMethod, &claudeMailState); err != nil {
		t.Fatalf("read Claude --native-tool=true route: %v", err)
	}
	if claudeMailTarget != claudeTarget.Self.ID || claudeMailAddress != "@reviewer" || claudeMailRoute != "center" || claudeMailMethod != "claude_channel" || claudeMailState != "QUEUED" {
		t.Fatalf("Claude --native-tool=true message did not use center/claude_channel: id=%s target=%s address=%s route=%s method=%s state=%s", claudeMailID, claudeMailTarget, claudeMailAddress, claudeMailRoute, claudeMailMethod, claudeMailState)
	}
	claudeInbox, err = store.Do(team.Request{Op: "inbox", Project: main.Project, Platform: "claude", Native: claudeTargetID, Secret: claudeSecret})
	if err != nil {
		t.Fatal(err)
	}
	if got := integrationFindInboxMessage(claudeInbox.Messages, claudeMailID); got == nil || got.To != "reviewer" || got.Route != "center" || got.State != "QUEUED" {
		t.Fatalf("Claude --native-tool=true message was not retained for the selected member: %+v", claudeInbox.Messages)
	}

	// The service idempotency key must remain bound to the original resolved
	// member after a rename frees PM for another member.
	t.Setenv("CODEX_THREAD_ID", codexWriterID)
	reusedID := integrationRequestID(t)
	if _, err := run("send", "--target", "PM", "--text", "request bound to original PM", "--id", reusedID); err != nil {
		t.Fatalf("initial request-id send to PM: %v", err)
	}
	var originalMessageID, originalTargetID string
	if err := queryDB.QueryRow(`SELECT id,target_id FROM mail_messages WHERE project=? AND request_id=?`, main.Project, reusedID).Scan(&originalMessageID, &originalTargetID); err != nil {
		t.Fatalf("read first named request: %v", err)
	}
	if originalTargetID != pm.Self.ID {
		t.Fatalf("initial title send targeted %q, want PM member %q", originalTargetID, pm.Self.ID)
	}
	writeTempSessionTitles(t, codexHome, map[string]string{
		codexPMID: "PM renamed", codexWriterID: "Implementation writer", codexReuseID: "PM", outsidePMID: "PM",
	})
	beforeCount := integrationMessageCount(t, queryDB, main.Project)
	if _, err := run("send", "--target", "PM", "--text", "request bound to original PM", "--id", reusedID); err == nil {
		t.Fatal("reused request ID was redirected to the member who took the old title")
	}
	if got := integrationMessageCount(t, queryDB, main.Project); got != beforeCount {
		t.Fatalf("name reuse created a second message: before=%d after=%d", beforeCount, got)
	}
	var replayTarget string
	if err := queryDB.QueryRow(`SELECT target_id FROM mail_messages WHERE id=?`, originalMessageID).Scan(&replayTarget); err != nil || replayTarget != pm.Self.ID {
		t.Fatalf("old request no longer points to original member: target=%q err=%v", replayTarget, err)
	}

	// Duplicate full names fail before resolve; an otherwise matching name in a
	// different project is not visible to this caller.
	writeTempSessionTitles(t, codexHome, map[string]string{
		codexPMID: "PM", codexWriterID: "Implementation writer", codexReuseID: "PM", outsidePMID: "PM",
	})
	resolveCalls := countResolveRequests(requests)
	if output, err := run("send", "--target", "PM", "--text", "ambiguous title must stop", "--id", integrationRequestID(t)); err == nil {
		t.Fatalf("ambiguous title send succeeded: %s", output)
	}
	if got := countResolveRequests(requests); got != resolveCalls {
		t.Fatalf("ambiguous title reached server resolve: before=%d after=%d", resolveCalls, got)
	}
	duplicateFind, err := run("find", "--query", "PM")
	var duplicateResult teamNamedResponse
	if decodeErr := json.Unmarshal([]byte(duplicateFind), &duplicateResult); decodeErr != nil {
		t.Fatalf("decode duplicate find output: %v; output=%s", decodeErr, duplicateFind)
	}
	if err != nil || len(duplicateResult.Members) != 2 {
		t.Fatalf("same-project duplicate lookup or project isolation failed: output=%s err=%v", duplicateFind, err)
	}
	seenDuplicate := map[string]bool{}
	for _, member := range duplicateResult.Members {
		if member.Project != main.Project || member.SessionName != "PM" || member.NameSource != "codex" {
			t.Fatalf("duplicate lookup included a non-project or non-PM member: %+v", member)
		}
		seenDuplicate[member.Alias] = true
	}
	if !seenDuplicate["planner"] || !seenDuplicate["reuse-target"] {
		t.Fatalf("duplicate lookup missed current project candidates: %+v", duplicateResult.Members)
	}

	writeTempSessionTitles(t, codexHome, map[string]string{
		codexPMID: "Renamed target", codexWriterID: "Implementation writer", codexReuseID: "Reusable member", outsidePMID: "PM",
	})
	noMatchFind, err := run("find", "--query", "PM")
	if err != nil {
		t.Fatalf("empty project-local title search: %v; output=%s", err, noMatchFind)
	}
	var noMatchResult teamNamedResponse
	if err := json.Unmarshal([]byte(noMatchFind), &noMatchResult); err != nil {
		t.Fatalf("decode empty project-local find output: %v; output=%s", err, noMatchFind)
	}
	if len(noMatchResult.Members) != 0 {
		t.Fatalf("find leaked a same-named session from another project: %+v", noMatchResult.Members)
	}
	resolveCalls = countResolveRequests(requests)
	beforeCount = integrationMessageCount(t, queryDB, main.Project)
	if output, err := run("send", "--target", "PM", "--text", "no project-local match", "--id", integrationRequestID(t)); err == nil {
		t.Fatalf("cross-project-only title send succeeded: %s", output)
	}
	if countResolveRequests(requests) != resolveCalls || integrationMessageCount(t, queryDB, main.Project) != beforeCount {
		t.Fatal("missing project-local title reached resolve or created a message")
	}

	// Keep compiler-visible fixture assertions explicit: all targets were ready,
	// and the foreign title belongs to a distinct project.
	if writer.Self.State != "READY" || reuse.Self.State != "READY" || otherProject.Project == main.Project {
		t.Fatalf("invalid integration fixture: writer=%+v reuse=%+v foreign=%+v", writer, reuse, otherProject)
	}
}

func writeTempSessionTitles(t *testing.T, codexHome string, titles map[string]string) {
	t.Helper()
	var lines []byte
	for id, name := range titles {
		line, err := json.Marshal(map[string]string{"id": id, "thread_name": name, "updated_at": time.Now().UTC().Format(time.RFC3339Nano)})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(append(lines, line...), '\n')
	}
	if err := os.WriteFile(filepath.Join(codexHome, "session_index.jsonl"), lines, 0600); err != nil {
		t.Fatal(err)
	}
}

func integrationRequestID(t *testing.T) string {
	t.Helper()
	id, err := newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func integrationMessageCount(t *testing.T, db *sql.DB, project string) int {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=?`, project).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func integrationFindInboxMessage(messages []team.Message, id string) *team.Message {
	for i := range messages {
		if messages[i].ID == id {
			return &messages[i]
		}
	}
	return nil
}

func countResolveRequests(requests []team.Request) int {
	count := 0
	for _, req := range requests {
		if req.Op == "resolve" {
			count++
		}
	}
	return count
}
