package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("AGENTLINK_SERVE_HELPER") == "1" {
		c := command{stdout: os.Stdout, stderr: os.Stderr}
		if err := c.run(context.Background(), os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestServePersistsAndRestoresStateAcrossKilledProcess(t *testing.T) {
	dir := t.TempDir()
	adminPath := filepath.Join(dir, "admin.token")
	statePath := filepath.Join(dir, "probe.state")
	addr1 := freeLoopbackAddr(t)
	addr2 := freeLoopbackAddr(t)
	addr3 := freeLoopbackAddr(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	first, firstOutput, firstDone := startServeProcess(t, exe, addr1, adminPath, statePath, false)
	t.Cleanup(func() {
		if first.ProcessState == nil {
			_ = first.Process.Kill()
			<-firstDone
		}
	})
	waitServeReady(t, first, firstDone, addr1)
	adminBefore, err := os.ReadFile(adminPath)
	if err != nil {
		t.Fatal(err)
	}
	adminToken := strings.TrimSpace(string(adminBefore))
	projectID := "123e4567-e89b-42d3-a456-426614174000"
	nativeID := "123e4567-e89b-42d3-a456-426614174001"
	postJSON(t, addr1, "/v1/bind", adminToken, map[string]string{"project": projectID, "platform": "codex", "native_id": nativeID}, http.StatusOK)

	conflict, conflictOutput, conflictDone := startServeProcess(t, exe, addr2, adminPath, statePath, true)
	select {
	case err := <-conflictDone:
		if err == nil {
			t.Fatal("second serve process unexpectedly acquired the same state lock")
		}
	case <-time.After(5 * time.Second):
		_ = conflict.Process.Kill()
		t.Fatal("conflicting serve process did not exit")
	}
	if !strings.Contains(conflictOutput.String(), "already in use or cannot be locked") {
		t.Fatalf("second process failed for unexpected reason: %s", conflictOutput.String())
	}
	if strings.Contains(conflictOutput.String(), adminToken) {
		t.Fatal("conflicting serve process printed the admin token")
	}
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-firstDone
	if strings.Contains(firstOutput.String(), adminToken) {
		t.Fatal("serve process printed the admin token")
	}
	adminAfterKill, err := os.ReadFile(adminPath)
	if err != nil || string(adminAfterKill) != string(adminBefore) {
		t.Fatalf("admin credential changed after process exit: %q, err=%v", adminAfterKill, err)
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("persistent state file missing after process exit: %v", err)
	}

	restored, restoredOutput, restoredDone := startServeProcess(t, exe, addr3, adminPath, statePath, true)
	t.Cleanup(func() {
		if restored.ProcessState == nil {
			_ = restored.Process.Kill()
			<-restoredDone
		}
	})
	waitServeReady(t, restored, restoredDone, addr3)
	adminAfterRestore, err := os.ReadFile(adminPath)
	if err != nil || string(adminAfterRestore) != string(adminBefore) {
		t.Fatalf("restore changed admin credential: %q, err=%v", adminAfterRestore, err)
	}
	response := postJSON(t, addr3, "/v1/inspect", adminToken, map[string]string{"project": projectID}, http.StatusOK)
	if !bytes.Contains(response, []byte(nativeID)) {
		t.Fatalf("restored state did not retain its binding: %s", response)
	}
	if strings.Contains(restoredOutput.String(), adminToken) {
		t.Fatal("restore process printed the admin token")
	}
}

func TestServeRestoreRequiresStateFile(t *testing.T) {
	c := command{stderr: &strings.Builder{}}
	err := c.run(context.Background(), []string{"serve", "--admin-file", filepath.Join(t.TempDir(), "admin"), "--restore"})
	if err == nil || !strings.Contains(err.Error(), "--restore requires --state-file") {
		t.Fatalf("restore without state file error = %v", err)
	}
}

func TestServeFailedRestoreDoesNotChangeCredentialOrState(t *testing.T) {
	dir := t.TempDir()
	adminPath := filepath.Join(dir, "admin.token")
	statePath := filepath.Join(dir, "probe.state")
	adminBefore := []byte("original-admin-token\n")
	stateBefore := []byte("not a valid snapshot")
	if err := os.WriteFile(adminPath, adminBefore, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, stateBefore, 0600); err != nil {
		t.Fatal(err)
	}
	c := command{stderr: &strings.Builder{}}
	err := c.run(context.Background(), []string{"serve", "--addr", freeLoopbackAddr(t), "--admin-file", adminPath, "--state-file", statePath, "--restore"})
	if err == nil {
		t.Fatal("expected malformed persistent state to fail restoration")
	}
	adminAfter, adminErr := os.ReadFile(adminPath)
	stateAfter, stateErr := os.ReadFile(statePath)
	if adminErr != nil || string(adminAfter) != string(adminBefore) {
		t.Fatalf("failed restore changed admin credential: %q, err=%v", adminAfter, adminErr)
	}
	if stateErr != nil || string(stateAfter) != string(stateBefore) {
		t.Fatalf("failed restore changed state file: %q, err=%v", stateAfter, stateErr)
	}
}

func startServeProcess(t *testing.T, exe, addr, adminPath, statePath string, restore bool) (*exec.Cmd, *bytes.Buffer, <-chan error) {
	t.Helper()
	args := []string{"serve", "--addr", addr, "--admin-file", adminPath, "--state-file", statePath}
	if restore {
		args = append(args, "--restore")
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), "AGENTLINK_SERVE_HELPER=1")
	output := &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	return cmd, output, done
}

func waitServeReady(t *testing.T, cmd *exec.Cmd, done <-chan error, addr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		select {
		case processErr := <-done:
			t.Fatalf("serve process exited before listening: %v", processErr)
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	t.Fatalf("serve did not listen on %s", addr)
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func postJSON(t *testing.T, addr, path, token string, body any, wantStatus int) []byte {
	t.Helper()
	data, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	response, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s: status=%d, want=%d body=%s", req.Method, path, resp.StatusCode, wantStatus, response)
	}
	return response
}

func TestBindStoresSecretAndDoesNotPrintIt(t *testing.T) {
	const secret = "private-session-token"
	var gotAuthorization string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthorization = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/bind" || r.Method != http.MethodPost {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"binding":"b-1","token":"` + secret + `","project":"P","platform":"codex","native_id":"00000000-0000-0000-0000-000000000001"}`))
	}))
	defer srv.Close()

	outPath := filepath.Join(t.TempDir(), "binding.json")
	adminPath := filepath.Join(t.TempDir(), "admin")
	if err := os.WriteFile(adminPath, []byte("admin-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	c := command{baseURL: srv.URL, stdout: &stdout, stderr: &stderr, getenv: func(string) string { return "" }}
	err := c.run(context.Background(), []string{"bind", "--admin-file", adminPath, "--project", "P", "--platform", "codex", "--native-id", "00000000-0000-0000-0000-000000000001", "--out", outPath})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuthorization != "Bearer admin-token" {
		t.Fatalf("authorization = %q", gotAuthorization)
	}
	if gotBody["project"] != "P" || gotBody["native_id"] == nil {
		t.Fatalf("body = %#v", gotBody)
	}
	if strings.Contains(stdout.String()+stderr.String(), secret) {
		t.Fatal("secret was printed")
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), secret) {
		t.Fatalf("binding file lacks token: %s", data)
	}
	if err := os.WriteFile(outPath, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.run(context.Background(), []string{"bind", "--admin-file", adminPath, "--project", "P", "--platform", "codex", "--native-id", "00000000-0000-0000-0000-000000000001", "--out", outPath}); err == nil {
		t.Fatal("expected refusal to overwrite binding file")
	}
}

func TestAGYHookMatchesOnlyCurrentExecutableAndDeniesUnsafeProbe(t *testing.T) {
	const exe = `F:\code\cross-agent\bin\agentlink.exe`
	input := agyHookInput{HookEventName: "PreToolUse", ConversationID: "agy-1", ModelName: "model-x"}
	input.ToolCall.Name, input.ToolCall.ID = "run_command", "call-1"
	input.ToolCall.Args.CommandLine = exe + ` ack --binding-file C:\private\binding.json --challenge c-1`
	c := &command{}
	decision, wantsTicket, err := c.prepareAGYCommand(input, exe)
	if err != nil || !wantsTicket || decision.Decision != "allow" {
		t.Fatalf("valid AGY command rejected: %#v %v", decision, err)
	}
	if !strings.Contains(decision.Overwrite["CommandLine"], "--challenge c-1") {
		t.Fatalf("command changed before ticketing: %#v", decision)
	}
	input.ToolCall.Args.CommandLine = exe + ` ack --binding-file C:\private\binding.json --challenge c-1 & whoami`
	_, wantsTicket, err = c.prepareAGYCommand(input, exe)
	if err == nil || !wantsTicket {
		t.Fatal("shell metacharacter probe must be denied")
	}
	input.ToolCall.Args.CommandLine = exe + ` ack --binding-file C:\private\binding.json --challenge c-1 --ticket prior-ticket`
	_, wantsTicket, err = c.prepareAGYCommand(input, exe)
	if err == nil || !wantsTicket {
		t.Fatal("pre-filled ticket command must be denied")
	}
	input.ToolCall.Args.CommandLine = `C:\other\agentlink.exe ack --binding-file x --challenge c-1`
	decision, wantsTicket, err = c.prepareAGYCommand(input, exe)
	if err != nil || wantsTicket || decision.Decision != "allow" {
		t.Fatalf("unrelated executable should pass through unchanged: %#v %v", decision, err)
	}
}

func TestAGYHookTicketsOnlyMatchingBrokerCommand(t *testing.T) {
	const exe = `F:\code\cross-agent\bin\agentlink.exe`
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/ticket" || r.Header.Get("Authorization") != "Bearer adapter-token" {
			t.Errorf("ticket request = %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ticket":"single-use-123"}`))
	}))
	defer srv.Close()
	input := agyHookInput{HookEventName: "PreToolUse", ConversationID: "agy-native-id", ModelName: "model-real"}
	input.ToolCall.Name, input.ToolCall.ID = "run_command", "tool-call-7"
	input.ToolCall.Args.CommandLine = exe + ` ack --binding-file C:\private\binding.json --challenge c-1`
	c := &command{baseURL: srv.URL}
	decision := c.issueAGYDecision(context.Background(), input, exe, defaultAddr, adapterFile{Token: "adapter-token", Platform: "antigravity"})
	if decision.Decision != "allow" || decision.Overwrite["CommandLine"] != input.ToolCall.Args.CommandLine+" --ticket single-use-123" {
		t.Fatalf("hook decision = %#v", decision)
	}
	if got["native_id"] != "agy-native-id" || got["op"] != "ack" || got["call_id"] != "tool-call-7" || got["model"] != "model-real" {
		t.Fatalf("ticket body = %#v", got)
	}
	for _, key := range []string{"binding", "token", "platform"} {
		if _, ok := got[key]; ok {
			t.Errorf("ticket body must not contain %q: %#v", key, got)
		}
	}

	input.ToolCall.Args.CommandLine = exe + ` ack --binding-file C:\private\binding.json --challenge c-1 --addr 127.0.0.1:17862`
	decision = c.issueAGYDecision(context.Background(), input, exe, defaultAddr, adapterFile{Token: "adapter-token", Platform: "antigravity"})
	if decision.Decision != "deny" {
		t.Fatalf("command routed to a different broker should be denied: %#v", decision)
	}
}

func TestSessionUsesBoundIdentityFromRuntimeAndRejectsMissingIdentity(t *testing.T) {
	var got map[string]any
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/send" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer session-token" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	file := filepath.Join(t.TempDir(), "binding.json")
	if err := os.WriteFile(file, []byte(`{"binding":"b-1","token":"session-token","project":"P","platform":"codex","native_id":"thread-1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"send", "--binding-file", file, "--target", "b-2", "--text", "hello"}
	var stdout, stderr strings.Builder
	c := command{baseURL: srv.URL, stdout: &stdout, stderr: &stderr, getenv: func(k string) string {
		if k == "CODEX_THREAD_ID" {
			return "thread-1"
		}
		return ""
	}}
	if err := c.run(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"binding", "project", "platform", "native_id", "target", "text"} {
		if _, ok := got[key]; !ok {
			t.Errorf("request lacks %q: %#v", key, got)
		}
	}
	c.getenv = func(k string) string {
		if k == "CODEX_THREAD_ID" {
			return "another-thread"
		}
		return ""
	}
	if err := c.run(context.Background(), args); err == nil {
		t.Fatal("mismatched runtime identity must fail closed")
	}
	if calls != 1 {
		t.Fatalf("mismatched identity reached server, calls=%d", calls)
	}
	c.getenv = func(string) string { return "" }
	if err := c.run(context.Background(), args); err == nil {
		t.Fatal("missing runtime identity must fail closed")
	}
}

func TestOrdinaryJSONOutputRedactsCredentials(t *testing.T) {
	var out strings.Builder
	if err := printJSON(&out, []byte(`{"ok":true,"token":"hidden","nested":{"ticket":"hidden-too","value":"visible"}}`)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "hidden") || !strings.Contains(out.String(), "visible") {
		t.Fatalf("unexpected ordinary response: %s", out.String())
	}
}

func TestJoinUsesInvitePlatformIdentityAndWritesSecretPrivately(t *testing.T) {
	const sessionToken = "new-session-secret"
	var hit bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		if r.URL.Path != "/v1/join" || r.Header.Get("Authorization") != "Bearer invite-secret" {
			t.Errorf("join request = %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		if request["native_id"] != "thread-codex" || request["platform"] != "codex" {
			t.Errorf("join body = %#v", request)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"binding":"b-join","token":"` + sessionToken + `","project":"P","platform":"codex","native_id":"thread-codex"}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	invitePath := filepath.Join(dir, "invite.json")
	outPath := filepath.Join(dir, "binding.json")
	if err := os.WriteFile(invitePath, []byte(`{"token":"invite-secret","project":"P","platform":"codex"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	c := command{baseURL: srv.URL, stdout: &stdout, stderr: &stderr, getenv: func(k string) string {
		if k == "CODEX_THREAD_ID" {
			return "thread-codex"
		}
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "wrong-claude-session"
		}
		return ""
	}}
	args := []string{"join", "--invite-file", invitePath, "--out", outPath}
	if err := c.run(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if !hit || strings.TrimSpace(stdout.String()) != "b-join" {
		t.Fatalf("join hit=%v stdout=%q", hit, stdout.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), sessionToken) || strings.Contains(stdout.String()+stderr.String(), "invite-secret") {
		t.Fatal("join leaked credentials")
	}
	data, err := os.ReadFile(outPath)
	if err != nil || !strings.Contains(string(data), sessionToken) {
		t.Fatalf("binding file missing session token: %v", err)
	}

	hit = false
	badOut := filepath.Join(dir, "bad-binding.json")
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "wrong-claude-session"
		}
		return ""
	}
	if err := c.run(context.Background(), []string{"join", "--invite-file", invitePath, "--out", badOut}); err == nil {
		t.Fatal("missing identity for invite's Codex platform must fail")
	}
	if hit {
		t.Fatal("join submitted with a different platform environment")
	}
	if _, err := os.Stat(badOut); !os.IsNotExist(err) {
		t.Fatalf("failed join left output file: %v", err)
	}
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	var secondHit bool
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { secondHit = true }))
	defer dest.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.URL, http.StatusFound)
	}))
	defer srv.Close()
	c := command{baseURL: srv.URL, stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(string) string { return "" }}
	_, err := c.post(context.Background(), "status", "token", map[string]string{})
	if err == nil {
		t.Fatal("expected redirect response to be rejected")
	}
	if secondHit {
		t.Fatal("client followed redirect")
	}
}

func TestLoopbackAddressValidation(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:17861", "127.0.0.1:1"} {
		if err := validateListenAddr(addr); err != nil {
			t.Errorf("validate %q: %v", addr, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:17861", "localhost:17861", "[::1]:17861"} {
		if err := validateListenAddr(addr); err == nil {
			t.Errorf("validate %q accepted", addr)
		}
	}
}
