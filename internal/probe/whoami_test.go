package probe

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
)

func TestWhoamiRestoresCodexAndClaudeBindingsWithoutChangingRoles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	x, _ := openTestProject(t, path, true)
	main := x.bind("codex", native1)
	worker := x.bind("claude", native2)
	pendingNative := "123e4567-e89b-12d3-a456-426614174003"
	pending := x.bind("claude", pendingNative)
	probeBinding(t, x, main)
	probeBinding(t, x, worker)
	if promoted := x.call("POST", "/v1/main", "admin-secret", map[string]string{"binding": main}); promoted.Code != http.StatusOK {
		t.Fatalf("promote main: %d %s", promoted.Code, promoted.Body)
	}

	x.h, _ = reopenTestProject(t, path)
	for _, want := range []struct {
		binding  string
		project  string
		platform string
		state    string
	}{
		{main, project, "codex", "MAIN"},
		{worker, project, "claude", "PROBED"},
		{pending, project, "claude", "PENDING"},
	} {
		response := x.session(want.binding, "whoami", map[string]any{})
		if response.Code != http.StatusOK {
			t.Fatalf("whoami %s: %d %s", want.binding, response.Code, response.Body)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode whoami: %v", err)
		}
		if len(got) != 4 {
			t.Fatalf("whoami leaked or omitted fields: %s", response.Body)
		}
		for key, value := range map[string]string{"binding": want.binding, "project": want.project, "platform": want.platform, "state": want.state} {
			var actual string
			if err := json.Unmarshal(got[key], &actual); err != nil || actual != value {
				t.Fatalf("whoami %s field %s=%q, want %q (body %s)", want.binding, key, actual, value, response.Body)
			}
		}
		if _, ok := got["native_id"]; ok {
			t.Fatal("whoami exposed native_id")
		}
		if _, ok := got["token"]; ok {
			t.Fatal("whoami exposed token")
		}
	}
	if status := x.session(worker, "status", map[string]any{}); status.Code < 400 {
		t.Fatal("whoami granted worker status access")
	}
	if send := x.session(worker, "send", map[string]any{"target": main, "text": "must remain a worker"}); send.Code < 400 {
		t.Fatal("whoami granted worker send permission")
	}
	if status := x.session(main, "status", map[string]any{}); status.Code != http.StatusOK {
		t.Fatalf("whoami changed main role: %d %s", status.Code, status.Body)
	}
}

func TestWhoamiRejectsForkWrongProjectAndOtherCredentials(t *testing.T) {
	x := newHarness(t)
	main := x.bind("codex", native1)
	worker := x.bind("claude", native2)
	wrongNative := x.session(worker, "whoami", map[string]any{"native_id": native1})
	if wrongNative.Code < 400 {
		t.Fatal("forked native identity was accepted")
	}

	wrongProject := x.call("POST", "/v1/whoami", x.bindings[worker].token, map[string]any{
		"binding": worker, "project": "123e4567-e89b-12d3-a456-426614174099", "platform": "claude", "native_id": native2,
	})
	if wrongProject.Code < 400 {
		t.Fatal("wrong project was accepted")
	}
	wrongPlatform := x.call("POST", "/v1/whoami", x.bindings[worker].token, map[string]any{
		"binding": worker, "project": project, "platform": "codex", "native_id": native2,
	})
	if wrongPlatform.Code < 400 {
		t.Fatal("wrong platform was accepted")
	}
	otherCredential := x.call("POST", "/v1/whoami", x.bindings[main].token, map[string]any{
		"binding": worker, "project": project, "platform": "claude", "native_id": native2,
	})
	if otherCredential.Code < 400 {
		t.Fatal("another binding's credential was accepted")
	}
}

func TestWhoamiDoesNotEnableAntigravityTicketOrSessionOperation(t *testing.T) {
	x := newHarness(t)
	agy := x.bind("antigravity", native1)
	adapter := x.call("POST", "/v1/adapter", "admin-secret", map[string]string{"platform": "antigravity"})
	var info struct {
		Token string `json:"token"`
	}
	if adapter.Code != http.StatusOK || json.Unmarshal(adapter.Body.Bytes(), &info) != nil {
		t.Fatalf("adapter: %d %s", adapter.Code, adapter.Body)
	}
	ticket := x.call("POST", "/v1/ticket", info.Token, map[string]string{"native_id": native1, "op": "whoami", "call_id": "whoami-call"})
	if ticket.Code < 400 {
		t.Fatal("Antigravity received a whoami ticket")
	}
	response := x.session(agy, "whoami", map[string]any{})
	if response.Code < 400 {
		t.Fatal("Antigravity whoami bypassed the native hook ticket flow")
	}
}
