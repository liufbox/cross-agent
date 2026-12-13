package native

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testUUID = "123e4567-e89b-42d3-a456-426614174000"

func TestMain(m *testing.M) {
	if os.Getenv("NATIVE_HELPER") == "1" {
		if os.Getenv("NATIVE_BLOCK") == "1" {
			time.Sleep(5 * time.Minute)
			os.Exit(0)
		}
		args := os.Args[1:]
		if path := os.Getenv("NATIVE_ARGS_FILE"); path != "" {
			data, _ := json.Marshal(args)
			_ = os.WriteFile(path, data, 0600)
		}
		if stderr := os.Getenv("NATIVE_STDERR"); stderr != "" {
			fmt.Fprint(os.Stderr, stderr)
		}
		if os.Getenv("NATIVE_FAIL") == "1" {
			os.Exit(7)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func helperPath(t *testing.T, argsFile, stderr string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NATIVE_HELPER", "1")
	t.Setenv("NATIVE_ARGS_FILE", argsFile)
	t.Setenv("NATIVE_STDERR", stderr)
	t.Setenv("NATIVE_FAIL", "")
	return exe
}

func TestCodexUsesExplicitExecutableAndIndependentArgs(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.json")
	exe := helperPath(t, argsFile, "")
	text := "line one\nline two; $(not shell)"
	gotResult := runNativeOnce(t, "codex", exe, testUUID, text, "bind-1")
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	var gotArgs []string
	if err := json.Unmarshal(data, &gotArgs); err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"queue", "--thread", testUUID, "--message", text}
	if fmt.Sprint(gotArgs) != fmt.Sprint(wantArgs) {
		t.Fatalf("args = %#v, want %#v", gotArgs, wantArgs)
	}
	if gotResult["state"] != "ATTEMPTED" || gotResult["id"] != "m-1" {
		t.Fatalf("result = %#v", gotResult)
	}
}

func TestCodexInvocationHonorsContextCancellation(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.json")
	exe := helperPath(t, argsFile, "")
	t.Setenv("NATIVE_BLOCK", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := invoke(ctx, "codex", exe, &message{NativeID: testUUID, Text: "blocked"})
	if err == nil {
		t.Fatal("blocked Codex invocation unexpectedly succeeded")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Codex cancellation took %s", elapsed)
	}
}

func TestAntigravityUsesExplicitArgsAndEmptyMachineBinding(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.json")
	exe := helperPath(t, argsFile, "")
	text := "message with spaces; $(not shell)"
	gotResult := runNativeOnce(t, "antigravity", exe, testUUID, text, "bind-1")
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	var gotArgs []string
	if err := json.Unmarshal(data, &gotArgs); err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"send-message", testUUID, text}
	if fmt.Sprint(gotArgs) != fmt.Sprint(wantArgs) {
		t.Fatalf("args = %#v, want %#v", gotArgs, wantArgs)
	}
	if gotResult["state"] != "ATTEMPTED" {
		t.Fatalf("result = %#v", gotResult)
	}
}

func TestCodexStderrWarningAndProcessFailureAreUnknown(t *testing.T) {
	for _, tc := range []struct{ name, stderr string }{{"warning", "warning"}, {"failure", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			argsFile := filepath.Join(t.TempDir(), "args.json")
			helperPath(t, argsFile, tc.stderr)
			if tc.name == "failure" {
				t.Setenv("NATIVE_FAIL", "1")
			}
			got := runNativeOnce(t, "codex", mustHelperPath(t), testUUID, "body", "bind-1")
			if got["state"] != "UNKNOWN" {
				t.Fatalf("result = %#v", got)
			}
		})
	}
}

func TestRejectsRemoteURLMissingCodexExeAndInvalidUUID(t *testing.T) {
	if err := Run(context.Background(), "antigravity", "http://example.com:80", "secret", "", ""); err == nil {
		t.Fatal("accepted remote broker URL")
	}
	if err := Run(context.Background(), "codex", "http://127.0.0.1:1", "secret", "", ""); err == nil {
		t.Fatal("accepted missing explicit Codex executable")
	}
	if err := invoke(context.Background(), "codex", "unused", &message{NativeID: "not-a-uuid"}); err == nil {
		t.Fatal("accepted invalid Codex thread UUID")
	}
	if err := invoke(context.Background(), "antigravity", "unused", &message{NativeID: "not-a-uuid"}); err == nil {
		t.Fatal("accepted invalid Antigravity conversation UUID")
	}
}

func TestCancelsLongPollWithoutBusyRetry(t *testing.T) {
	var mu sync.Mutex
	count := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		count++
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	_ = Run(ctx, "antigravity", srv.URL, "secret", "", "")
	mu.Lock()
	defer mu.Unlock()
	if count > 3 {
		t.Fatalf("busy polled %d times", count)
	}
}

func TestRunRetriesTransientNextFailuresAndReportsOneDelivery(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args.json")
	exe := helperPath(t, argsFile, "")
	var mu sync.Mutex
	nextCount := 0
	var gotResult map[string]string
	ctx, cancel := context.WithCancel(context.Background())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/next":
			mu.Lock()
			nextCount++
			count := nextCount
			mu.Unlock()
			if count == 1 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Errorf("hijack /next request: %v", err)
					return
				}
				_ = conn.Close()
				return
			}
			if count == 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if count == 3 {
				_ = json.NewEncoder(w).Encode(map[string]string{"id": "m-retry", "binding": "b-retry", "native_id": testUUID, "text": "retry challenge"})
				return
			}
			w.WriteHeader(http.StatusNoContent)
			cancel()
		case "/v1/result":
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&gotResult)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	if err := Run(ctx, "codex", srv.URL, "adapter-secret", "", exe); err != nil {
		t.Fatalf("Run: %v", err)
	}
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	if err := json.Unmarshal(data, &args); err != nil {
		t.Fatal(err)
	}
	if want := []string{"queue", "--thread", testUUID, "--message", "retry challenge"}; fmt.Sprint(args) != fmt.Sprint(want) {
		t.Fatalf("native invocation args = %#v, want %#v", args, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if nextCount != 4 || gotResult["id"] != "m-retry" || gotResult["state"] != "ATTEMPTED" {
		t.Fatalf("next count=%d result=%#v", nextCount, gotResult)
	}
}

func TestNextUnauthorizedIsNotRetried(t *testing.T) {
	var count int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/next" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		count++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	if err := Run(context.Background(), "antigravity", srv.URL, "bad-token", "", ""); err == nil {
		t.Fatal("expected unauthorized poll error")
	}
	if count != 1 {
		t.Fatalf("unauthorized /next was retried %d times", count)
	}
}

func TestClaudeNextUnauthorizedIsNotRetried(t *testing.T) {
	var count int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/next" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		count++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	inR, inW := io.Pipe()
	defer inR.Close()
	go func() {
		_, _ = fmt.Fprintln(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
		_, _ = fmt.Fprintln(inW, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	}()
	err := RunIO(ctx, "claude", srv.URL, "bad-token", "claude-binding", "", inR, &strings.Builder{})
	_ = inW.Close()
	if err == nil {
		t.Fatal("expected unauthorized poll error")
	}
	if count != 1 {
		t.Fatalf("unauthorized Claude /next was retried %d times", count)
	}
}

func TestClaudeChannelRetriesTemporaryNextFailure(t *testing.T) {
	var nextCount int
	var gotResult map[string]string
	ctx, cancel := context.WithCancel(context.Background())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/next":
			nextCount++
			switch nextCount {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
			case 2:
				_ = json.NewEncoder(w).Encode(map[string]string{"id": "m-claude-retry", "binding": "claude-binding", "native_id": "claude-native", "text": "retry Claude notification"})
			default:
				w.WriteHeader(http.StatusNoContent)
				cancel()
			}
		case "/v1/result":
			_ = json.NewDecoder(r.Body).Decode(&gotResult)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	inR, inW := io.Pipe()
	defer inR.Close()
	go func() {
		_, _ = fmt.Fprintln(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
		_, _ = fmt.Fprintln(inW, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	}()
	var out strings.Builder
	if err := RunIO(ctx, "claude", srv.URL, "claude-token", "claude-binding", "", inR, &out); err != nil {
		t.Fatalf("RunIO: %v", err)
	}
	_ = inW.Close()
	if nextCount != 3 || gotResult["id"] != "m-claude-retry" || gotResult["state"] != "ATTEMPTED" || !strings.Contains(out.String(), "retry Claude notification") {
		t.Fatalf("next count=%d result=%#v output=%q", nextCount, gotResult, out.String())
	}
}

func TestClaudeChannelHandshakeAndMessageNotification(t *testing.T) {
	var resultMu sync.Mutex
	var gotResult map[string]any
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var nextCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/next":
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["platform"] != "claude" || req["binding"] != "b-claude" {
				t.Errorf("bad poll request: %#v", req)
			}
			nextCount++
			if nextCount == 1 {
				_ = json.NewEncoder(w).Encode(map[string]string{"id": "m-claude", "binding": "b-claude", "native_id": "native-claude", "text": "hello channel"})
				return
			}
			w.WriteHeader(http.StatusNoContent)
			go func() { time.Sleep(50 * time.Millisecond); cancel() }()
		case "/v1/result":
			resultMu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&gotResult)
			resultMu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	inR, inW := io.Pipe()
	defer inR.Close()
	go func() {
		for _, line := range []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		} {
			_, _ = fmt.Fprintln(inW, line)
		}
	}()
	var out strings.Builder
	if err := RunIO(ctx, "claude", srv.URL, "secret", "b-claude", "", inR, &out); err != nil {
		t.Fatalf("RunIO: %v", err)
	}
	_ = inW.Close()

	var messages []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var msg map[string]any
		if json.Unmarshal([]byte(line), &msg) == nil {
			messages = append(messages, msg)
		}
	}
	var init, notification map[string]any
	for _, msg := range messages {
		if msg["id"] == float64(1) {
			init = msg
		}
		if msg["method"] == "notifications/claude/channel" {
			notification = msg
		}
	}
	if init == nil || notification == nil {
		t.Fatalf("missing initialize response or channel notification: %q", out.String())
	}
	resultBytes, _ := json.Marshal(init["result"])
	if !strings.Contains(string(resultBytes), `"claude/channel":{}`) {
		t.Fatalf("missing claude/channel capability: %s", resultBytes)
	}
	params, _ := json.Marshal(notification["params"])
	if !strings.Contains(string(params), `"content":"hello channel"`) {
		t.Fatalf("bad channel params: %s", params)
	}
	resultMu.Lock()
	defer resultMu.Unlock()
	if gotResult == nil || gotResult["state"] != "ATTEMPTED" {
		t.Fatalf("result = %#v", gotResult)
	}
}

func TestClaudeRequiresBindingAndRejectsMismatchedMessage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := RunIO(ctx, "claude", "http://127.0.0.1:1", "secret", "", "", strings.NewReader(""), &strings.Builder{}); err == nil {
		t.Fatal("expected empty binding error")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/next" {
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "m-wrong", "binding": "other-binding", "native_id": "n", "text": "must not arrive"})
		}
	}))
	defer srv.Close()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	inR, inW := io.Pipe()
	defer inR.Close()
	go func() {
		_, _ = fmt.Fprintln(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`)
		_, _ = fmt.Fprintln(inW, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	}()
	var out strings.Builder
	err := RunIO(ctx2, "claude", srv.URL, "secret", "expected-binding", "", inR, &out)
	_ = inW.Close()
	if err == nil || strings.Contains(out.String(), "must not arrive") {
		t.Fatalf("mismatched binding accepted; err=%v output=%q", err, out.String())
	}
}

func runNativeOnce(t *testing.T, mode, exe, nativeID, text, messageBinding string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var count int
	resultCh := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer adapter-secret" {
			t.Errorf("missing bearer token")
		}
		switch r.URL.Path {
		case "/v1/next":
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["platform"] != mode || req["binding"] != "" {
				t.Errorf("poll request = %#v", req)
			}
			count++
			if count == 1 {
				_ = json.NewEncoder(w).Encode(map[string]string{"id": "m-1", "binding": messageBinding, "native_id": nativeID, "text": text})
				return
			}
			w.WriteHeader(http.StatusNoContent)
			go func() { time.Sleep(50 * time.Millisecond); cancel() }()
		case "/v1/result":
			var got map[string]any
			_ = json.NewDecoder(r.Body).Decode(&got)
			select {
			case resultCh <- got:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	if err := Run(ctx, mode, srv.URL, "adapter-secret", "", exe); err != nil {
		t.Fatalf("Run: %v", err)
	}
	select {
	case got := <-resultCh:
		return got
	default:
		t.Fatal("no result was posted")
		return nil
	}
}

func mustHelperPath(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}
