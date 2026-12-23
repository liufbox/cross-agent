package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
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
	}
	if err := json.Unmarshal(initEnv.Result, &initRes); err != nil {
		t.Fatal(err)
	}
	if initRes.Capabilities.Tools == nil || initRes.Capabilities.Experimental.Channel == nil || initRes.ServerInfo.Version != "0.2.0" {
		t.Fatalf("unexpected initialize result: %s", string(initEnv.Result))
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
	if len(gotTools) != 4 || !gotTools["inbox"] || !gotTools["recover_list"] || gotTools["ack"] || gotTools["consume"] {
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
