package native

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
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

	"agentlink/internal/probe"
)

const integrationAdmin = "integration-admin-secret"

type integrationBinding struct {
	ID       string `json:"binding"`
	Token    string `json:"token"`
	Project  string `json:"project"`
	NativeID string `json:"native_id"`
}

func TestBrokerAdaptersDeliverAndAcknowledgeIdentityScopedProbes(t *testing.T) {
	probeHandler := probe.New(integrationAdmin)
	var cancelMu sync.Mutex
	resultPosted := false
	nextAfterResult := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/next" {
			cancelMu.Lock()
			if resultPosted {
				resultPosted = false
				select {
				case nextAfterResult <- struct{}{}:
				default:
				}
			}
			cancelMu.Unlock()
		}
		if r.URL.Path == "/v1/result" {
			cancelMu.Lock()
			resultPosted = true
			cancelMu.Unlock()
		}
		probeHandler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	baseURL := "http://127.0.0.1" + srv.Listener.Addr().String()[strings.LastIndex(srv.Listener.Addr().String(), ":"):]

	platforms := []string{"codex", "antigravity", "claude"}
	bindings := map[string][]integrationBinding{}
	projectID := randomIntegrationUUID(t)
	for _, platform := range platforms {
		for i := 0; i < 2; i++ {
			nativeID := randomIntegrationUUID(t)
			var b integrationBinding
			if err := integrationRequest(t, srv.URL, "POST", "/v1/bind", integrationAdmin, map[string]string{
				"project": projectID, "platform": platform, "native_id": nativeID,
			}, &b); err != nil {
				t.Fatalf("bind %s session: %v", platform, err)
			}
			if b.ID == "" || b.Token == "" || b.NativeID != nativeID {
				t.Fatalf("bad %s binding: %+v", platform, b)
			}
			b.Project = projectID
			bindings[platform] = append(bindings[platform], b)
		}
	}
	challenges := map[string][]string{}
	for _, b := range bindings["claude"] {
		challenges["claude"] = append(challenges["claude"], createIntegrationChallenge(t, srv.URL, b))
	}

	adapterTokens := map[string]string{}
	for _, platform := range []string{"codex", "antigravity"} {
		var a struct {
			Token string `json:"token"`
		}
		if err := integrationRequest(t, srv.URL, "POST", "/v1/adapter", integrationAdmin, map[string]string{"platform": platform}, &a); err != nil {
			t.Fatalf("create %s adapter: %v", platform, err)
		}
		adapterTokens[platform] = a.Token
	}
	for _, b := range bindings["claude"] {
		var a struct {
			Token string `json:"token"`
		}
		if err := integrationRequest(t, srv.URL, "POST", "/v1/adapter", integrationAdmin, map[string]string{"platform": "claude", "binding": b.ID}, &a); err != nil {
			t.Fatalf("create Claude adapter: %v", err)
		}
		adapterTokens["claude/"+b.ID] = a.Token
	}

	for _, platform := range platforms {
		order := []int{0, 1}
		if platform == "claude" {
			order = []int{1, 0}
		}
		for _, i := range order {
			b := bindings[platform][i]
			challenge := ""
			if platform == "claude" {
				challenge = challenges[platform][i]
			} else {
				challenge = createIntegrationChallenge(t, srv.URL, b)
			}

			start := time.Now()
			switch platform {
			case "codex", "antigravity":
				argsFile := filepath.Join(t.TempDir(), "native-args.json")
				exe := helperPath(t, argsFile, "")
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				errCh := make(chan error, 1)
				go func() { errCh <- Run(ctx, platform, baseURL, adapterTokens[platform], "", exe) }()
				select {
				case <-nextAfterResult:
					cancel()
				case <-ctx.Done():
					t.Fatalf("%s adapter did not complete a delivery", platform)
				}
				err := <-errCh
				cancel()
				if err != nil {
					t.Fatalf("Run(%s): %v", platform, err)
				}
				data, err := os.ReadFile(argsFile)
				if err != nil {
					t.Fatalf("read %s substitute args: %v", platform, err)
				}
				var args []string
				if err := json.Unmarshal(data, &args); err != nil {
					t.Fatalf("decode substitute args: %v", err)
				}
				if platform == "codex" {
					if len(args) != 5 || args[0] != "queue" || args[1] != "--thread" || args[2] != b.NativeID || args[3] != "--message" || !strings.Contains(args[4], challenge) {
						t.Fatalf("Codex substitute args do not carry target UUID and challenge: %#v", args)
					}
				} else {
					if len(args) != 3 || args[0] != "send-message" || args[1] != b.NativeID || !strings.Contains(args[2], challenge) {
						t.Fatalf("Antigravity substitute args do not carry target UUID and challenge: %#v", args)
					}
				}
			case "claude":
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				inR, inW := io.Pipe()
				var out bytes.Buffer
				finished := make(chan error, 1)
				go func() {
					finished <- RunIO(ctx, "claude", baseURL, adapterTokens["claude/"+b.ID], b.ID, "", inR, &out)
				}()
				_, _ = fmt.Fprintln(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`)
				_, _ = fmt.Fprintln(inW, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
				select {
				case <-nextAfterResult:
					cancel()
				case <-ctx.Done():
					_ = inW.Close()
					t.Fatal("Claude channel did not complete a delivery")
				}
				if err := <-finished; err != nil {
					t.Fatalf("RunIO(claude): %v", err)
				}
				cancel()
				_ = inW.Close()
				_ = inR.Close()
				var notifications []map[string]any
				scanner := bufio.NewScanner(bytes.NewReader(out.Bytes()))
				for scanner.Scan() {
					var msg map[string]any
					if json.Unmarshal(scanner.Bytes(), &msg) == nil && msg["method"] == "notifications/claude/channel" {
						notifications = append(notifications, msg)
					}
				}
				if len(notifications) != 1 {
					t.Fatalf("Claude binding %s got %d channel notifications, output=%q", b.ID, len(notifications), out.String())
				}
				params, _ := json.Marshal(notifications[0]["params"])
				if !bytes.Contains(params, []byte(challenge)) || bytes.Contains(params, []byte(bindings["claude"][1-i].NativeID)) {
					t.Fatalf("Claude notification did not isolate its challenge: %s", params)
				}
			}
			dispatchLatency := time.Since(start)
			t.Logf("%s session %d: dispatch %s", platform, i+1, dispatchLatency)

			// A peer cannot spend the target's challenge; the intended session can.
			peer := bindings[platform][1-i]
			if platform == "antigravity" {
				if status, err := tryAntigravityAck(t, srv.URL, adapterTokens[platform], peer, challenge); err != nil || status != http.StatusConflict {
					t.Fatalf("Antigravity sibling %s accepted another session's challenge", peer.ID)
				}
				if status, err := tryAntigravityAck(t, srv.URL, adapterTokens[platform], b, challenge); err != nil || status != http.StatusOK {
					t.Fatalf("Antigravity target ACK: %v", err)
				}
			} else {
				if status, err := trySessionAck(srv.URL, peer, platform, challenge); err != nil || status != http.StatusConflict {
					t.Fatalf("%s sibling %s accepted another session's challenge", platform, peer.ID)
				}
				if status, err := trySessionAck(srv.URL, b, platform, challenge); err != nil || status != http.StatusOK {
					t.Fatalf("%s target ACK: %v", platform, err)
				}
			}
		}
	}
}

func trySessionAck(base string, b integrationBinding, platform, challenge string) (int, error) {
	return integrationStatus(base, "/v1/ack", b.Token, map[string]string{"binding": b.ID, "project": b.Project, "platform": platform, "native_id": b.NativeID, "challenge": challenge})
}

func tryAntigravityAck(t *testing.T, base, adapterToken string, b integrationBinding, challenge string) (int, error) {
	t.Helper()
	var ticket struct {
		Ticket string `json:"ticket"`
	}
	if err := integrationRequest(t, base, "POST", "/v1/ticket", adapterToken, map[string]string{"native_id": b.NativeID, "op": "ack", "call_id": "ack-" + b.ID + "-" + challenge[:8]}, &ticket); err != nil {
		return 0, err
	}
	return integrationStatus(base, "/v1/ack", b.Token, map[string]string{"binding": b.ID, "project": b.Project, "platform": "antigravity", "native_id": "", "ticket": ticket.Ticket, "challenge": challenge})
}

func createIntegrationChallenge(t *testing.T, base string, b integrationBinding) string {
	t.Helper()
	var result struct {
		Challenge string `json:"challenge"`
	}
	if err := integrationRequest(t, base, "POST", "/v1/challenge", integrationAdmin, map[string]string{"binding": b.ID}, &result); err != nil {
		t.Fatalf("create challenge for %s: %v", b.ID, err)
	}
	if result.Challenge == "" {
		t.Fatalf("empty challenge for %s", b.ID)
	}
	return result.Challenge
}

func integrationRequest(t *testing.T, base, method, path, token string, body any, out any) error {
	if t != nil {
		t.Helper()
	}
	data, _ := json.Marshal(body)
	req, err := http.NewRequest(method, base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		payload, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, payload)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func integrationStatus(base, path, token string, body any) (int, error) {
	data, _ := json.Marshal(body)
	req, err := http.NewRequest("POST", base+path, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func randomIntegrationUUID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	s := hex.EncodeToString(b)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}
