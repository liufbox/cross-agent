package native

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type message struct {
	ID       string `json:"id"`
	Binding  string `json:"binding"`
	NativeID string `json:"native_id"`
	Text     string `json:"text"`
}

type result struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type pollEvent struct {
	message *message
	err     error
	ack     chan struct{}
}

type retryablePollError struct{ err error }

func (e *retryablePollError) Error() string { return e.err.Error() }
func (e *retryablePollError) Unwrap() error { return e.err }

var uuidPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Run connects one native endpoint to the local broker until ctx is cancelled.
func Run(ctx context.Context, mode, baseURL, token, binding, exe string) error {
	if mode == "claude" {
		return RunIO(ctx, mode, baseURL, token, binding, exe, os.Stdin, os.Stdout)
	}
	client, endpoint, err := newClient(baseURL)
	if err != nil {
		return err
	}
	if token == "" || mode == "claude" && binding == "" {
		return errors.New("token is required and Claude requires a binding")
	}
	if mode != "codex" && mode != "antigravity" {
		return errors.New("unsupported native mode")
	}
	if mode == "codex" {
		if !filepath.IsAbs(exe) {
			return errors.New("codex executable must be an absolute path")
		}
	} else if exe != "" && !filepath.IsAbs(exe) {
		return errors.New("antigravity executable must be an absolute path")
	}
	pollDelay := 250 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		msg, empty, err := next(ctx, client, endpoint, token, mode, "")
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var retryable *retryablePollError
			if errors.As(err, &retryable) {
				if pause(ctx, pollDelay) != nil {
					return nil
				}
				pollDelay = nextPollDelay(pollDelay)
				continue
			}
			return err
		}
		pollDelay = 250 * time.Millisecond
		if empty {
			if err := pause(ctx, 250*time.Millisecond); err != nil {
				return nil
			}
			continue
		}
		state := "UNKNOWN"
		invokeTimeout := 30 * time.Second
		if mode == "codex" {
			invokeTimeout = 120 * time.Second
		}
		invokeCtx, stop := context.WithTimeout(ctx, invokeTimeout)
		invokeErr := invoke(invokeCtx, mode, exe, msg)
		stop()
		if invokeErr == nil {
			state = "ATTEMPTED"
		}
		resultCtx := ctx
		finish := func() {}
		if ctx.Err() != nil {
			resultCtx, finish = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		}
		if err := postResult(resultCtx, client, endpoint, token, msg.ID, state); err != nil {
			finish()
			return err
		}
		finish()
	}
}

// RunIO runs Claude's minimal MCP stdio channel. It is exported within the
// package API so the protocol can be exercised with in-memory streams.
func RunIO(ctx context.Context, mode, baseURL, token, binding, exe string, stdin io.Reader, stdout io.Writer) error {
	if mode != "claude" {
		return errors.New("stdio transport is only supported for claude")
	}
	if binding == "" || token == "" {
		return errors.New("token and binding are required")
	}
	client, endpoint, err := newClient(baseURL)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	input := make(chan []byte)
	inputErr := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdin)
		scanner.Buffer(make([]byte, 4096), 4*1024*1024)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			select {
			case input <- line:
			case <-ctx.Done():
				inputErr <- ctx.Err()
				return
			}
		}
		inputErr <- scanner.Err()
	}()
	events := make(chan pollEvent)
	initialized := false
	pollStarted := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-inputErr:
			if err != nil {
				return errors.New("could not read MCP input")
			}
			return nil
		case ev := <-events:
			if ev.err != nil {
				return ev.err
			}
			msg := ev.message
			if err := writeRPC(stdout, map[string]any{
				"jsonrpc": "2.0", "method": "notifications/claude/channel",
				"params": map[string]string{"content": msg.Text},
			}); err != nil {
				_ = postResultAfterCancel(ctx, client, endpoint, token, msg.ID, "UNKNOWN")
				return errors.New("could not write MCP channel notification")
			}
			if err := postResultAfterCancel(ctx, client, endpoint, token, msg.ID, "ATTEMPTED"); err != nil {
				return err
			}
			close(ev.ack)
		case line := <-input:
			var req rpcRequest
			if err := json.Unmarshal(line, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
				continue
			}
			switch req.Method {
			case "initialize":
				var params struct {
					ProtocolVersion string `json:"protocolVersion"`
				}
				_ = json.Unmarshal(req.Params, &params)
				if params.ProtocolVersion == "" {
					params.ProtocolVersion = "2024-11-05"
				}
				response := map[string]any{"protocolVersion": params.ProtocolVersion, "capabilities": map[string]any{"experimental": map[string]any{"claude/channel": map[string]any{}}}, "serverInfo": map[string]string{"name": "agentlink-channel", "version": "0.1.0"}}
				if err := writeRPC(stdout, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": response}); err != nil {
					return errors.New("could not write MCP response")
				}
				initialized = true
			case "notifications/initialized":
				if initialized && !pollStarted {
					pollStarted = true
					go pollClaude(ctx, client, endpoint, token, binding, events)
				}
			case "ping":
				if len(req.ID) > 0 {
					if err := writeRPC(stdout, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}}); err != nil {
						return errors.New("could not write MCP response")
					}
				}
			case "tools/list":
				if len(req.ID) > 0 {
					if err := writeRPC(stdout, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": []any{}}}); err != nil {
						return errors.New("could not write MCP response")
					}
				}
			default:
				if len(req.ID) > 0 {
					if err := writeRPC(stdout, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "Method not found"}}); err != nil {
						return errors.New("could not write MCP response")
					}
				}
			}
		}
	}
}

func newClient(baseURL string) (*http.Client, string, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, "", errors.New("broker URL must use http://127.0.0.1 with an explicit port")
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return nil, "", errors.New("broker URL must use loopback")
	}
	return &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, strings.TrimRight(baseURL, "/"), nil
}

func next(ctx context.Context, client *http.Client, endpoint, token, mode, binding string) (*message, bool, error) {
	body, _ := json.Marshal(map[string]string{"platform": mode, "binding": binding})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v1/next", bytes.NewReader(body))
	if err != nil {
		return nil, false, errors.New("could not create broker request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, &retryablePollError{err: errors.New("broker poll failed")}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return nil, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return nil, false, &retryablePollError{err: errors.New("broker poll returned a temporary failure")}
		}
		return nil, false, errors.New("broker poll returned an unexpected status")
	}
	var msg message
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&msg); err != nil || msg.ID == "" || msg.Binding == "" || binding != "" && msg.Binding != binding || msg.Text == "" {
		return nil, false, errors.New("broker returned an invalid message")
	}
	return &msg, false, nil
}

func postResult(ctx context.Context, client *http.Client, endpoint, token, id, state string) error {
	body, _ := json.Marshal(result{ID: id, State: state})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v1/result", bytes.NewReader(body))
	if err != nil {
		return errors.New("could not create result request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("broker result update failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("broker result update returned an unexpected status")
	}
	return nil
}

func postResultAfterCancel(ctx context.Context, client *http.Client, endpoint, token, id, state string) error {
	if ctx.Err() == nil {
		return postResult(ctx, client, endpoint, token, id, state)
	}
	resultCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return postResult(resultCtx, client, endpoint, token, id, state)
}

func invoke(ctx context.Context, mode, exe string, msg *message) error {
	var cmd *exec.Cmd
	switch mode {
	case "codex":
		if !uuidPattern.MatchString(msg.NativeID) {
			return errors.New("invalid Codex thread ID")
		}
		cmd = exec.CommandContext(ctx, exe, "queue", "--thread", msg.NativeID, "--message", msg.Text)
	case "antigravity":
		if !uuidPattern.MatchString(msg.NativeID) {
			return errors.New("invalid Antigravity conversation ID")
		}
		program := exe
		if program == "" {
			program = "agentapi"
		}
		cmd = exec.CommandContext(ctx, program, "send-message", msg.NativeID, msg.Text)
	default:
		return errors.New("unsupported native mode")
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return errors.New("native invocation failed")
	}
	if mode == "codex" && stderr.Len() != 0 {
		return errors.New("Codex reported a warning")
	}
	return nil
}

func pollClaude(ctx context.Context, client *http.Client, endpoint, token, binding string, events chan<- pollEvent) {
	pollDelay := 250 * time.Millisecond
	for {
		msg, empty, err := next(ctx, client, endpoint, token, "claude", binding)
		if err != nil {
			var retryable *retryablePollError
			if errors.As(err, &retryable) {
				if pause(ctx, pollDelay) != nil {
					return
				}
				pollDelay = nextPollDelay(pollDelay)
				continue
			}
			if ctx.Err() == nil {
				select {
				case events <- pollEvent{err: err}:
				case <-ctx.Done():
				}
			}
			return
		}
		pollDelay = 250 * time.Millisecond
		if empty {
			if pause(ctx, 250*time.Millisecond) != nil {
				return
			}
			continue
		}
		ev := pollEvent{message: msg, ack: make(chan struct{})}
		select {
		case events <- ev:
		case <-ctx.Done():
			return
		}
		select {
		case <-ev.ack:
		case <-ctx.Done():
			return
		}
	}
}

func nextPollDelay(current time.Duration) time.Duration {
	if current >= 5*time.Second {
		return 10 * time.Second
	}
	return current * 2
}

func writeRPC(w io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if _, err := w.Write(append(data, '\n')); err != nil {
		return err
	}
	return nil
}

func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
