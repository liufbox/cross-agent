package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func startTestChannel(t *testing.T, home, nativeID string) (*bytes.Buffer, *os.File, *bufio.Reader, chan error, context.CancelFunc) {
	t.Helper()
	oldStdin := os.Stdin
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW := io.Pipe()
	os.Stdin = inR
	t.Cleanup(func() {
		os.Stdin = oldStdin
		_ = inR.Close()
		_ = inW.Close()
		_ = outR.Close()
		_ = outW.Close()
	})
	stderr := &bytes.Buffer{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	c := &command{stdout: outW, stderr: stderr}
	done := make(chan error, 1)
	go func() {
		done <- c.teamChannel(ctx, home, []string{"--session", nativeID})
		_ = outW.Close()
	}()
	return stderr, inW, bufio.NewReader(outR), done, cancel
}

func readRPCByID(t *testing.T, r *bufio.Reader, wantID string) rpcEnvelope {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatalf("failed reading RPC response for id=%s: %v", wantID, err)
		}
		var env rpcEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			t.Fatalf("invalid JSON from channel: %q (%v)", string(line), err)
		}
		if env.Method == "notifications/claude/channel" {
			continue
		}
		if strings.TrimSpace(string(env.ID)) == wantID {
			return env
		}
	}
	t.Fatalf("timed out waiting for RPC response id=%s", wantID)
	return rpcEnvelope{}
}

func sendRPC(t *testing.T, w io.Writer, msg string) {
	t.Helper()
	if _, err := io.WriteString(w, msg+"\n"); err != nil {
		t.Fatalf("failed writing RPC message: %v", err)
	}
}

func TestTeamChannelMCPInitializeToolsAndCalls(t *testing.T) {
	const (
		nativeID  = "123e4567-e89b-42d3-a456-426614174401"
		projectID = "123e4567-e89b-42d3-a456-426614174402"
		msgID     = "123e4567-e89b-42d3-a456-426614174403"
	)
	home := t.TempDir()
	writeClaudeTeamIdentity(t, home, nativeID, "chan-secret")
	acked := false
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		if req.Secret != "chan-secret" || req.Native != nativeID || req.Platform != "claude" {
			t.Fatalf("unexpected identity forwarded: %+v", req)
		}
		switch req.Op {
		case "whoami":
			return team.Response{Project: projectID, Self: team.Member{Project: projectID, Platform: "claude", State: "READY", Alias: "member-c"}}, nil
		case "wait":
			time.Sleep(50 * time.Millisecond)
			return team.Response{Project: projectID}, nil
		case "inbox":
			if req.ID != "" {
				if req.ID != msgID {
					t.Fatalf("unexpected inbox id: %q", req.ID)
				}
				return team.Response{
					Project:          projectID,
					RecipientChecked: true,
					Messages:         []team.Message{{ID: msgID, From: "pm", To: "member-c", Route: "center", State: "ATTEMPTED", Text: "hello world"}},
				}, nil
			}
			return team.Response{
				Project:  projectID,
				Cursor:   "10",
				Messages: []team.Message{{ID: msgID, From: "pm", To: "member-c", Route: "center", State: "ATTEMPTED"}},
			}, nil
		case "recover":
			if req.State != "UNKNOWN" {
				t.Fatalf("expected UNKNOWN filter, got %q", req.State)
			}
			avail := true
			return team.Response{
				Project:           projectID,
				RecipientPlatform: "claude",
				RecipientState:    "READY",
				Cursor:            "0",
				Messages:          []team.Message{{ID: msgID, From: "pm", To: "member-c", Route: "center", State: "UNKNOWN", BodyAvailable: &avail}},
			}, nil
		case "ack":
			if req.ID != msgID {
				t.Fatalf("unexpected ack id: %q", req.ID)
			}
			disp := "first"
			if acked {
				disp = "already_acked"
			}
			acked = true
			return team.Response{Project: projectID, ID: msgID, State: "ACKED", Disposition: disp}, nil
		case "consume":
			if req.ID != msgID {
				t.Fatalf("unexpected consume id: %q", req.ID)
			}
			return team.Response{Project: projectID, ID: msgID, State: "CONSUMED"}, nil
		default:
			t.Fatalf("unexpected op: %q", req.Op)
			return team.Response{}, nil
		}
	})

	_, inW, outR, done, cancel := startTestChannel(t, home, nativeID)
	defer cancel()

	// 1. initialize
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	initEnv := readRPCByID(t, outR, "1")
	if initEnv.Error != nil {
		t.Fatalf("initialize error: %+v", initEnv.Error)
	}
	var initRes struct {
		Capabilities struct {
			Tools        map[string]any `json:"tools"`
			Experimental struct {
				Channel map[string]any `json:"claude/channel"`
			} `json:"experimental"`
		} `json:"capabilities"`
		ServerInfo struct {
			Version string `json:"version"`
		} `json:"serverInfo"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(initEnv.Result, &initRes); err != nil {
		t.Fatal(err)
	}
	if initRes.Capabilities.Tools == nil || initRes.Capabilities.Experimental.Channel == nil || initRes.ServerInfo.Version != "0.2.0" {
		t.Fatalf("unexpected initialize result: %s", string(initEnv.Result))
	}
	exeSelf, _ := os.Executable()
	if !strings.Contains(initRes.Instructions, "team whoami") || !strings.Contains(initRes.Instructions, "leave") || !strings.Contains(initRes.Instructions, "inbox_batch") || (exeSelf != "" && !strings.Contains(initRes.Instructions, exeSelf) && !strings.Contains(initRes.Instructions, "agentlink")) {
		t.Fatalf("unexpected initialize instructions: %q", initRes.Instructions)
	}

	// 2. tools/list
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	listEnv := readRPCByID(t, outR, "2")
	var listRes struct {
		Tools []struct {
			Name        string `json:"name"`
			Annotations struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(listEnv.Result, &listRes); err != nil {
		t.Fatal(err)
	}
	gotTools := map[string]bool{}
	for _, tool := range listRes.Tools {
		gotTools[tool.Name] = tool.Annotations.ReadOnlyHint
	}
	if len(gotTools) != 6 || !gotTools["inbox"] || !gotTools["inbox_batch"] || !gotTools["recover_list"] || gotTools["ack"] || gotTools["ack_batch"] || gotTools["consume"] {
		t.Fatalf("unexpected tools/list readOnlyHint map: %+v", gotTools)
	}

	// 3. inbox by id
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"inbox","arguments":{"id":"`+msgID+`"}}}`)
	inboxByID := readRPCByID(t, outR, "3")
	var inboxRes struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(inboxByID.Result, &inboxRes); err != nil {
		t.Fatal(err)
	}
	if inboxRes.IsError || len(inboxRes.Content) != 1 || !strings.Contains(inboxRes.Content[0].Text, "hello world") || !strings.Contains(inboxRes.Content[0].Text, `"recipient_checked": true`) {
		t.Fatalf("unexpected inbox(id) result: %s", string(inboxByID.Result))
	}

	// 4. inbox list
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"inbox","arguments":{"cursor":"0","limit":4}}}`)
	inboxList := readRPCByID(t, outR, "4")
	if !strings.Contains(string(inboxList.Result), `"isError":false`) || !strings.Contains(string(inboxList.Result), msgID) {
		t.Fatalf("unexpected inbox(list) result: %s", string(inboxList.Result))
	}

	// 5. recover_list(state="UNKNOWN")
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"recover_list","arguments":{"state":"UNKNOWN"}}}`)
	recEnv := readRPCByID(t, outR, "5")
	if !strings.Contains(string(recEnv.Result), `"isError":false`) || !strings.Contains(string(recEnv.Result), "UNKNOWN") {
		t.Fatalf("unexpected recover_list result: %s", string(recEnv.Result))
	}

	// 6. ack (first then already_acked)
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"ack","arguments":{"id":"`+msgID+`"}}}`)
	ack1 := readRPCByID(t, outR, "6")
	if !strings.Contains(string(ack1.Result), `"isError":false`) || !strings.Contains(string(ack1.Result), `disposition\": \"first\"`) {
		t.Fatalf("unexpected first ack result: %s", string(ack1.Result))
	}
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"ack","arguments":{"id":"`+msgID+`"}}}`)
	ack2 := readRPCByID(t, outR, "7")
	if !strings.Contains(string(ack2.Result), `"isError":false`) || !strings.Contains(string(ack2.Result), `already_acked`) {
		t.Fatalf("unexpected second ack result: %s", string(ack2.Result))
	}

	// 7. consume
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"consume","arguments":{"id":"`+msgID+`"}}}`)
	conEnv := readRPCByID(t, outR, "8")
	if !strings.Contains(string(conEnv.Result), `"isError":false`) || !strings.Contains(string(conEnv.Result), "CONSUMED") {
		t.Fatalf("unexpected consume result: %s", string(conEnv.Result))
	}

	// 8. invalid UUID -> isError: true
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"ack","arguments":{"id":"not-a-uuid"}}}`)
	badUUID := readRPCByID(t, outR, "9")
	if badUUID.Error != nil || !strings.Contains(string(badUUID.Result), `"isError":true`) {
		t.Fatalf("expected isError:true for invalid UUID, got: err=%+v result=%s", badUUID.Error, string(badUUID.Result))
	}

	// 9. unknown tool -> -32602
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"shell_exec","arguments":{}}}`)
	badTool := readRPCByID(t, outR, "10")
	if badTool.Error == nil || badTool.Error.Code != -32602 {
		t.Fatalf("expected -32602 for unknown tool, got: %+v", badTool.Error)
	}

	// 10. unknown method -> -32601
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":11,"method":"resources/list"}`)
	badMethod := readRPCByID(t, outR, "11")
	if badMethod.Error == nil || badMethod.Error.Code != -32601 {
		t.Fatalf("expected -32601 for unknown method, got: %+v", badMethod.Error)
	}

	// 11. reject identity spoofing field in arguments
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"inbox","arguments":{"id":"`+msgID+`","secret":"evil"}}}`)
	spoof := readRPCByID(t, outR, "12")
	if !strings.Contains(string(spoof.Result), `"isError":true`) {
		t.Fatalf("expected strict argument rejection for unknown field, got: %s", string(spoof.Result))
	}

	cancel()
	<-done
}

func TestTeamChannelMCPAckHealsSuspectBreaker(t *testing.T) {
	home, s, d, project, claudeNative, codexNative := setupClaudeSilentDropFixture(t)
	now := time.Now()
	d.now = func() time.Time { return now }

	m1 := sendToPM(t, d, codexNative, "mcp1")
	m2 := sendToPM(t, d, codexNative, "mcp2")

	for _, id := range []string{m1, m2} {
		waitResp, err := d.handle(context.Background(), team.Request{Op: "wait", Platform: "claude", Native: claudeNative, Secret: "sec-c", ChannelVersion: teamChannelVersion, ChannelInstance: "inst-mcp"})
		if err != nil || len(waitResp.Messages) != 1 || waitResp.Messages[0].ID != id {
			t.Fatalf("expected claimed message %s, got err=%v resp=%+v", id, err, waitResp)
		}
		if _, err := s.Do(team.Request{Op: "result", Platform: "claude", Native: claudeNative, Secret: "sec-c", ID: id, State: "ATTEMPTED"}); err != nil {
			t.Fatal(err)
		}
	}

	who, err := s.Do(team.Request{Op: "whoami", Platform: "claude", Native: claudeNative, Secret: "sec-c"})
	if err != nil {
		t.Fatal(err)
	}
	d.recordChannelState(who, teamChannelVersion, true, 2)
	pres, err := d.dashboardPresence()
	if err != nil {
		t.Fatal(err)
	}
	pmSuspect := false
	for _, p := range pres.Presence {
		if p.Project == project && p.Alias == "pm" && p.ChannelSuspect {
			pmSuspect = true
		}
	}
	if !pmSuspect {
		t.Fatalf("expected suspect breaker to be active for pm before MCP ack, presence=%+v", pres.Presence)
	}

	writeClaudeTeamIdentity(t, home, claudeNative, "sec-c")
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		return d.handle(context.Background(), req)
	})

	_, inW, outR, done, cancel := startTestChannel(t, home, claudeNative)
	defer cancel()
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ack","arguments":{"id":"`+m1+`"}}}`)
	ackEnv := readRPCByID(t, outR, "1")
	if !strings.Contains(string(ackEnv.Result), `"isError":false`) || !strings.Contains(string(ackEnv.Result), "ACKED") {
		t.Fatalf("expected MCP ack to succeed, got: %s", string(ackEnv.Result))
	}
	presAfter, err := d.dashboardPresence()
	if err != nil {
		t.Fatal(err)
	}
	foundHealed := false
	for _, p := range presAfter.Presence {
		if p.Project == project && p.Alias == "pm" && !p.ChannelSuspect {
			foundHealed = true
		}
	}
	if !foundHealed {
		t.Fatalf("expected MCP ack to clear CLAUDE_CHANNEL_SUSPECT, presence=%+v", presAfter.Presence)
	}
	cancel()
	<-done
}

func TestTeamChannelMCPConsumeBatch(t *testing.T) {
	const (
		nativeID  = "123e4567-e89b-42d3-a456-426614174501"
		projectID = "123e4567-e89b-42d3-a456-426614174502"
		msg1      = "123e4567-e89b-42d3-a456-426614174511"
		msg2      = "123e4567-e89b-42d3-a456-426614174512"
		msgFail1  = "123e4567-e89b-42d3-a456-426614174513"
		msgFail2  = "123e4567-e89b-42d3-a456-426614174514"
	)
	home := t.TempDir()
	writeClaudeTeamIdentity(t, home, nativeID, "batch-secret")
	var calledIDs []string
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		switch req.Op {
		case "whoami":
			return team.Response{Project: projectID, Self: team.Member{Project: projectID, Platform: "claude", State: "READY", Alias: "member-c"}}, nil
		case "wait":
			time.Sleep(50 * time.Millisecond)
			return team.Response{Project: projectID}, nil
		case "consume":
			calledIDs = append(calledIDs, req.ID)
			if req.ID == msgFail1 || req.ID == msgFail2 {
				return team.Response{}, errors.New("not acked")
			}
			return team.Response{Project: projectID, ID: req.ID, State: "CONSUMED"}, nil
		default:
			t.Fatalf("unexpected op: %q", req.Op)
			return team.Response{}, nil
		}
	})

	_, inW, outR, done, cancel := startTestChannel(t, home, nativeID)
	defer cancel()

	// Verify consume schema has optional id/ids and no required.
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	listEnv := readRPCByID(t, outR, "1")
	var listRes struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(listEnv.Result, &listRes); err != nil {
		t.Fatal(err)
	}
	foundConsume := false
	for _, tool := range listRes.Tools {
		if tool.Name != "consume" {
			continue
		}
		foundConsume = true
		if _, hasReq := tool.InputSchema["required"]; hasReq {
			t.Fatalf("consume inputSchema must not have required: %+v", tool.InputSchema)
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		idsProp, ok := props["ids"].(map[string]any)
		if !ok || idsProp["type"] != "array" || idsProp["minItems"] != float64(1) || idsProp["maxItems"] != float64(16) {
			t.Fatalf("unexpected consume ids schema: %+v", tool.InputSchema)
		}
		if _, ok := props["id"].(map[string]any); !ok {
			t.Fatalf("missing consume id schema: %+v", tool.InputSchema)
		}
	}
	if !foundConsume {
		t.Fatal("consume tool missing from tools/list")
	}

	decodeToolPayload := func(env rpcEnvelope) (bool, string) {
		t.Helper()
		if env.Error != nil {
			t.Fatalf("unexpected RPC error: %+v", env.Error)
		}
		var res struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(env.Result, &res); err != nil {
			t.Fatalf("decode tool result: %v", err)
		}
		if len(res.Content) != 1 {
			t.Fatalf("expected 1 content item, got %+v", res.Content)
		}
		return res.IsError, res.Content[0].Text
	}

	// All-ok (including uppercase + surrounding whitespace normalization).
	calledIDs = nil
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"consume","arguments":{"ids":[" `+strings.ToUpper(msg1)+` ","`+msg2+`"]}}}`)
	isErr, text := decodeToolPayload(readRPCByID(t, outR, "2"))
	if isErr {
		t.Fatalf("expected all-ok batch consume isError=false, got text=%s", text)
	}
	var allOK batchConsumeResult
	if err := json.Unmarshal([]byte(text), &allOK); err != nil {
		t.Fatalf("decode batch result: %v (%s)", err, text)
	}
	if allOK.Project != projectID || allOK.Consumed != 2 || allOK.Failed != 0 || len(allOK.Results) != 2 {
		t.Fatalf("unexpected all-ok result: %+v", allOK)
	}
	if !allOK.Results[0].OK || allOK.Results[0].ID != msg1 || allOK.Results[0].State != "CONSUMED" ||
		!allOK.Results[1].OK || allOK.Results[1].ID != msg2 || allOK.Results[1].State != "CONSUMED" {
		t.Fatalf("unexpected all-ok items: %+v", allOK.Results)
	}
	if len(calledIDs) != 2 || calledIDs[0] != msg1 || calledIDs[1] != msg2 {
		t.Fatalf("unexpected call order: %+v", calledIDs)
	}

	// Partial failure -> isError: false with structured per-ID results.
	calledIDs = nil
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"consume","arguments":{"ids":["`+msg1+`","`+msgFail1+`"]}}}`)
	isErr, text = decodeToolPayload(readRPCByID(t, outR, "3"))
	if isErr {
		t.Fatalf("expected partial batch consume isError=false, got text=%s", text)
	}
	var partial batchConsumeResult
	if err := json.Unmarshal([]byte(text), &partial); err != nil {
		t.Fatalf("decode partial result: %v (%s)", err, text)
	}
	if partial.Project != projectID || partial.Consumed != 1 || partial.Failed != 1 || len(partial.Results) != 2 {
		t.Fatalf("unexpected partial result: %+v", partial)
	}
	if !partial.Results[0].OK || partial.Results[1].OK || !strings.Contains(partial.Results[1].Error, "not acked") {
		t.Fatalf("unexpected partial items: %+v", partial.Results)
	}

	// All-failed -> isError: true with structured per-ID results.
	calledIDs = nil
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"consume","arguments":{"ids":["`+msgFail1+`","`+msgFail2+`"]}}}`)
	isErr, text = decodeToolPayload(readRPCByID(t, outR, "4"))
	if !isErr {
		t.Fatalf("expected all-failed batch consume isError=true, got text=%s", text)
	}
	var allFail batchConsumeResult
	if err := json.Unmarshal([]byte(text), &allFail); err != nil {
		t.Fatalf("decode all-failed result: %v (%s)", err, text)
	}
	if allFail.Consumed != 0 || allFail.Failed != 2 || len(allFail.Results) != 2 || allFail.Results[0].OK || allFail.Results[1].OK {
		t.Fatalf("unexpected all-failed result: %+v", allFail)
	}

	// Validation errors must fail before any server consume call.
	var seventeen []string
	for i := 1; i <= 17; i++ {
		seventeen = append(seventeen, fmt.Sprintf("123e4567-e89b-42d3-a456-42661417%04x", i))
	}
	seventeenJSON, err := json.Marshal(seventeen)
	if err != nil {
		t.Fatal(err)
	}
	invalidCases := []struct {
		name string
		args string
	}{
		{"duplicate", `{"ids":["` + msg1 + `","` + strings.ToUpper(msg1) + `"]}`},
		{"invalid_uuid", `{"ids":["` + msg1 + `","not-a-uuid"]}`},
		{"too_many", `{"ids":` + string(seventeenJSON) + `}`},
		{"both_id_and_ids", `{"id":"` + msg1 + `","ids":["` + msg2 + `"]}`},
		{"neither", `{}`},
		{"empty_ids", `{"ids":[]}`},
	}
	for i, tc := range invalidCases {
		calledIDs = nil
		rpcID := fmt.Sprintf("%d", 10+i)
		sendRPC(t, inW, `{"jsonrpc":"2.0","id":`+rpcID+`,"method":"tools/call","params":{"name":"consume","arguments":`+tc.args+`}}`)
		isErr, text = decodeToolPayload(readRPCByID(t, outR, rpcID))
		if !isErr {
			t.Fatalf("case %s: expected isError=true, got text=%s", tc.name, text)
		}
		if len(calledIDs) != 0 {
			t.Fatalf("case %s: expected no server consume calls, got %+v", tc.name, calledIDs)
		}
	}

	cancel()
	<-done
}

func TestEnsureClaudeChannelMCPPermissions(t *testing.T) {
	const session = "123e4567-e89b-42d3-a456-426614174601"
	home := t.TempDir()
	sessionDir := filepath.Join(home, "claude-sessions", session)
	settingsPath := filepath.Join(sessionDir, "settings.json")

	// Missing file -> ignored silently, nothing created.
	ensureClaudeChannelMCPPermissions(home, session)
	if _, err := os.Stat(settingsPath); !os.IsNotExist(err) {
		t.Fatalf("expected missing settings.json to be untouched, stat err=%v", err)
	}

	// Corrupt JSON -> ignored silently, contents preserved.
	if err := os.MkdirAll(sessionDir, 0700); err != nil {
		t.Fatal(err)
	}
	corrupt := []byte("{not valid json")
	if err := os.WriteFile(settingsPath, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	ensureClaudeChannelMCPPermissions(home, session)
	gotCorrupt, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotCorrupt, corrupt) {
		t.Fatalf("expected corrupt JSON untouched, got %q", string(gotCorrupt))
	}

	// Valid settings with hooks, custom keys, and one existing allow entry -> adds missing 4 tools preserving everything.
	initial := `{
  "hooks": {
    "PreToolUse": [{"matcher": "Bash"}]
  },
  "customKey": "keep-me",
  "permissions": {
    "allow": ["Bash(ls:*)", "mcp__agentlink__inbox"],
    "deny": ["Read(.env)"]
  }
}
`
	if err := os.WriteFile(settingsPath, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	ensureClaudeChannelMCPPermissions(home, strings.ToUpper(session))
	updatedBytes, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(updatedBytes) == 0 || updatedBytes[len(updatedBytes)-1] != '\n' {
		t.Fatalf("expected trailing newline in updated settings.json: %q", string(updatedBytes))
	}
	var updated map[string]any
	if err := json.Unmarshal(updatedBytes, &updated); err != nil {
		t.Fatalf("updated settings.json invalid JSON: %v", err)
	}
	if updated["customKey"] != "keep-me" {
		t.Fatalf("customKey lost: %+v", updated)
	}
	if _, ok := updated["hooks"].(map[string]any); !ok {
		t.Fatalf("hooks lost: %+v", updated)
	}
	perms, ok := updated["permissions"].(map[string]any)
	if !ok {
		t.Fatalf("permissions missing: %+v", updated)
	}
	if deny, ok := perms["deny"].([]any); !ok || len(deny) != 1 || deny[0] != "Read(.env)" {
		t.Fatalf("permissions.deny not preserved: %+v", perms)
	}
	allowRaw, ok := perms["allow"].([]any)
	if !ok {
		t.Fatalf("permissions.allow missing: %+v", perms)
	}
	wantAllow := []string{
		"Bash(ls:*)",
		"mcp__agentlink__inbox",
		"mcp__agentlink__inbox_batch",
		"mcp__agentlink__recover_list",
		"mcp__agentlink__ack",
		"mcp__agentlink__ack_batch",
		"mcp__agentlink__consume",
	}
	if len(allowRaw) != len(wantAllow) {
		t.Fatalf("expected allow=%v, got %v", wantAllow, allowRaw)
	}
	for i, want := range wantAllow {
		if allowRaw[i] != want {
			t.Fatalf("allow[%d]=%v, want %q", i, allowRaw[i], want)
		}
	}

	// Idempotent no-op: calling again must not rewrite the file (mtime and contents unchanged).
	infoBefore, err := os.Stat(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(settingsPath, past, past); err != nil {
		t.Fatal(err)
	}
	infoBefore, err = os.Stat(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	ensureClaudeChannelMCPPermissions(home, session)
	infoAfter, err := os.Stat(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	afterBytes, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !infoAfter.ModTime().Equal(infoBefore.ModTime()) || !bytes.Equal(afterBytes, updatedBytes) {
		t.Fatalf("expected idempotent no-op without rewriting file: before=%v after=%v", infoBefore.ModTime(), infoAfter.ModTime())
	}
}

func TestTeamCLIConsumeBatch(t *testing.T) {
	const (
		nativeID  = "123e4567-e89b-42d3-a456-426614174701"
		projectID = "123e4567-e89b-42d3-a456-426614174702"
		msg1      = "123e4567-e89b-42d3-a456-426614174711"
		msg2      = "123e4567-e89b-42d3-a456-426614174712"
		msgFail   = "123e4567-e89b-42d3-a456-426614174713"
	)
	home := t.TempDir()
	writeClaudeTeamIdentity(t, home, nativeID, "cli-batch-secret")
	var calledIDs []string
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		if req.Op == "recover" {
			return team.Response{Project: projectID}, nil
		}
		if req.Op != "consume" {
			t.Fatalf("unexpected op: %q", req.Op)
		}
		calledIDs = append(calledIDs, req.ID)
		if req.ID == msgFail {
			return team.Response{}, errors.New("consume rejected")
		}
		return team.Response{Project: projectID, ID: req.ID, State: "CONSUMED"}, nil
	})
	runCLI := func(args ...string) (string, error) {
		var stdout, stderr bytes.Buffer
		c := &command{
			stdout: &stdout,
			stderr: &stderr,
			getenv: func(k string) string {
				if k == "CLAUDE_CODE_SESSION_ID" {
					return nativeID
				}
				return ""
			},
		}
		err := c.team(context.Background(), args)
		return stdout.String(), err
	}

	// Validation errors.
	var seventeen []string
	for i := 1; i <= 17; i++ {
		seventeen = append(seventeen, fmt.Sprintf("123e4567-e89b-42d3-a456-42661417%04x", i))
	}
	validationCases := [][]string{
		{"ack", "--ids", msg1},
		{"consume", "--id", msg1, "--ids", msg2},
		{"consume", "--ids", msg1 + "," + strings.ToUpper(msg1)},
		{"consume", "--ids", msg1 + ",not-a-uuid"},
		{"consume", "--ids", strings.Join(seventeen, ",")},
		{"consume", "--ids", ""},
	}
	for _, args := range validationCases {
		calledIDs = nil
		if _, err := runCLI(args...); err == nil {
			t.Fatalf("expected validation error for %v", args)
		}
		if len(calledIDs) != 0 {
			t.Fatalf("expected no consume calls for invalid args %v, got %v", args, calledIDs)
		}
	}

	// All-ok sequential execution.
	calledIDs = nil
	out, err := runCLI("consume", "--ids", " "+strings.ToUpper(msg1)+" , "+msg2+" ")
	if err != nil {
		t.Fatalf("expected all-ok batch CLI consume to succeed, got %v (out=%s)", err, out)
	}
	var allOK batchConsumeResult
	if err := json.Unmarshal([]byte(out), &allOK); err != nil {
		t.Fatalf("invalid JSON output: %v (%s)", err, out)
	}
	if allOK.Project != projectID || allOK.Consumed != 2 || allOK.Failed != 0 || len(allOK.Results) != 2 {
		t.Fatalf("unexpected all-ok CLI result: %+v", allOK)
	}
	if len(calledIDs) != 2 || calledIDs[0] != msg1 || calledIDs[1] != msg2 {
		t.Fatalf("unexpected sequential order: %v", calledIDs)
	}

	// Partial failure prints JSON and returns error.
	calledIDs = nil
	out, err = runCLI("consume", "--ids", msg1+","+msgFail)
	if err == nil {
		t.Fatalf("expected error on partial failure, out=%s", out)
	}
	var partial batchConsumeResult
	if err := json.Unmarshal([]byte(out), &partial); err != nil {
		t.Fatalf("invalid JSON output on partial failure: %v (%s)", err, out)
	}
	if partial.Project != projectID || partial.Consumed != 1 || partial.Failed != 1 || len(partial.Results) != 2 {
		t.Fatalf("unexpected partial CLI result: %+v", partial)
	}
	if !partial.Results[0].OK || partial.Results[1].OK || !strings.Contains(partial.Results[1].Error, "consume rejected") {
		t.Fatalf("unexpected partial CLI items: %+v", partial.Results)
	}

	// Single --id preserves exact existing response shape.
	calledIDs = nil
	out, err = runCLI("consume", "--id", msg1)
	if err != nil {
		t.Fatalf("expected single consume to succeed, got %v", err)
	}
	if strings.Contains(out, `"results"`) || !strings.Contains(out, `"CONSUMED"`) || !strings.Contains(out, msg1) {
		t.Fatalf("unexpected single consume output: %s", out)
	}
}

func TestTeamChannelMCPInboxAndAckBatch(t *testing.T) {
	home, s, d, project, claudeNative, codexNative := setupClaudeSilentDropFixture(t)
	now := time.Now()
	d.now = func() time.Time { return now }

	m1 := sendToPM(t, d, codexNative, "batch-1")
	m2 := sendToPM(t, d, codexNative, "batch-2")
	m3 := sendToPM(t, d, codexNative, "batch-3")
	missingID := "99999999-9999-4999-8999-999999999998"

	for i, id := range []string{m1, m2, m3} {
		if i < 2 {
			waitResp, err := d.handle(context.Background(), team.Request{Op: "wait", Platform: "claude", Native: claudeNative, Secret: "sec-c", ChannelVersion: teamChannelVersion, ChannelInstance: "inst-batch"})
			if err != nil || len(waitResp.Messages) != 1 || waitResp.Messages[0].ID != id {
				t.Fatalf("expected claimed %s, got err=%v resp=%+v", id, err, waitResp)
			}
		} else {
			// Bypass suspect breaker on the 3rd message so we can verify unacked_attempted reminder.
			nextResp, err := s.Do(team.Request{Op: "next", Platform: "claude", Native: claudeNative, Secret: "sec-c"})
			if err != nil || nextResp.ID != id {
				t.Fatalf("expected next %s, got err=%v resp=%+v", id, err, nextResp)
			}
		}
		if _, err := s.Do(team.Request{Op: "result", Platform: "claude", Native: claudeNative, Secret: "sec-c", ID: id, State: "ATTEMPTED"}); err != nil {
			t.Fatal(err)
		}
	}

	who, err := s.Do(team.Request{Op: "whoami", Platform: "claude", Native: claudeNative, Secret: "sec-c"})
	if err != nil {
		t.Fatal(err)
	}
	d.recordChannelState(who, teamChannelVersion, true, 2)

	writeClaudeTeamIdentity(t, home, claudeNative, "sec-c")
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		return d.handle(context.Background(), req)
	})

	_, inW, outR, done, cancel := startTestChannel(t, home, claudeNative)
	defer cancel()

	// inbox_batch with 2 valid + 1 missing ID.
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"inbox_batch","arguments":{"ids":["`+m1+`","`+m2+`","`+missingID+`"]}}}`)
	ibEnv := readRPCByID(t, outR, "1")
	var ibWrap struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(ibEnv.Result, &ibWrap); err != nil {
		t.Fatal(err)
	}
	if ibWrap.IsError || len(ibWrap.Content) != 1 {
		t.Fatalf("unexpected inbox_batch envelope: %s", string(ibEnv.Result))
	}
	var ibRes batchInboxResult
	if err := json.Unmarshal([]byte(ibWrap.Content[0].Text), &ibRes); err != nil {
		t.Fatal(err)
	}
	if ibRes.Count != 3 || !ibRes.Results[0].OK || !ibRes.Results[0].RecipientChecked || ibRes.Results[2].OK {
		t.Fatalf("unexpected inbox_batch payload: %+v", ibRes)
	}
	if ibRes.MasterHint == "" {
		t.Fatalf("expected non-empty master_hint on inbox_batch for master, got %+v", ibRes)
	}

	// ack_batch for m1, m2 (leaving m3 ATTEMPTED) + missingID -> partial ok, isError=false, heals suspect breaker, mentions m3.
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ack_batch","arguments":{"ids":["`+m1+`","`+m2+`","`+missingID+`"]}}}`)
	abEnv := readRPCByID(t, outR, "2")
	var abWrap struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(abEnv.Result, &abWrap); err != nil {
		t.Fatal(err)
	}
	if abWrap.IsError || len(abWrap.Content) != 1 {
		t.Fatalf("unexpected ack_batch envelope: %s", string(abEnv.Result))
	}
	var abRes batchAckResult
	if err := json.Unmarshal([]byte(abWrap.Content[0].Text), &abRes); err != nil {
		t.Fatal(err)
	}
	if abRes.Acked != 2 || abRes.Failed != 1 || abRes.UnackedAttemptedCount != 1 || len(abRes.UnackedAttemptedIDs) != 1 || abRes.UnackedAttemptedIDs[0] != m3 {
		t.Fatalf("unexpected ack_batch payload: %+v", abRes)
	}
	if !strings.Contains(abRes.AckGuidance, m3) {
		t.Fatalf("expected ack_guidance to remind about unacked ATTEMPTED %s, got %q", m3, abRes.AckGuidance)
	}

	// Verify suspect breaker was healed by ack_batch.
	presAfter, err := d.dashboardPresence()
	if err != nil {
		t.Fatal(err)
	}
	healed := false
	for _, p := range presAfter.Presence {
		if p.Project == project && p.Alias == "pm" && !p.ChannelSuspect {
			healed = true
		}
	}
	if !healed {
		t.Fatalf("expected ack_batch to clear CLAUDE_CHANNEL_SUSPECT, presence=%+v", presAfter.Presence)
	}

	// Validation: inbox_batch rejects 9 IDs with isError=true.
	var nine []string
	for i := 1; i <= 9; i++ {
		nine = append(nine, fmt.Sprintf("123e4567-e89b-42d3-a456-42661417%04x", i))
	}
	nineJSON, _ := json.Marshal(nine)
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"inbox_batch","arguments":{"ids":`+string(nineJSON)+`}}}`)
	badEnv := readRPCByID(t, outR, "3")
	if !strings.Contains(string(badEnv.Result), `"isError":true`) {
		t.Fatalf("expected isError:true for 9 inbox_batch IDs, got %s", string(badEnv.Result))
	}

	// All-failed ack_batch -> isError:true.
	sendRPC(t, inW, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"ack_batch","arguments":{"ids":["`+missingID+`"]}}}`)
	failEnv := readRPCByID(t, outR, "4")
	if !strings.Contains(string(failEnv.Result), `"isError":true`) {
		t.Fatalf("expected isError:true for all-failed ack_batch, got %s", string(failEnv.Result))
	}

	cancel()
	<-done
}
