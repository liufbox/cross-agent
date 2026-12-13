package probe

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func openTestProject(t *testing.T, path string, create bool) (*harness, *server) {
	t.Helper()
	h := newHarness(t)
	handler, err := OpenPersistent("admin-secret", path, create)
	if err != nil {
		t.Fatalf("OpenPersistent(create=%v): %v", create, err)
	}
	h.h = handler
	s, ok := handler.(*server)
	if !ok {
		t.Fatalf("persistent handler has type %T", handler)
	}
	return h, s
}

func probeBinding(t *testing.T, x *harness, id string) {
	t.Helper()
	challenge := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": id})
	var value struct {
		Challenge string `json:"challenge"`
	}
	if challenge.Code != http.StatusOK || json.Unmarshal(challenge.Body.Bytes(), &value) != nil || value.Challenge == "" {
		t.Fatalf("challenge %s: %d %s", id, challenge.Code, challenge.Body)
	}
	if ack := x.session(id, "ack", map[string]any{"challenge": value.Challenge}); ack.Code != http.StatusOK {
		t.Fatalf("challenge ACK %s: %d %s", id, ack.Code, ack.Body)
	}
}

func TestPersistentRestartRestoresIdentityRolesInvitationsQueueAndAck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	x, _ := openTestProject(t, path, true)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPersistent("admin-secret", path, true); err == nil {
		t.Fatal("create=true accepted an existing snapshot")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatal("create=true changed an existing snapshot")
	}
	main := x.bind("codex", native1)
	worker := x.bind("claude", native2)
	probeBinding(t, x, main)
	probeBinding(t, x, worker)
	if promoted := x.call("POST", "/v1/main", "admin-secret", map[string]string{"binding": main}); promoted.Code != http.StatusOK {
		t.Fatalf("promote main: %d %s", promoted.Code, promoted.Body)
	}

	invite := x.call("POST", "/v1/invite", "admin-secret", map[string]string{"project": project, "platform": "codex"})
	var invitation struct {
		Token string `json:"token"`
	}
	if invite.Code != http.StatusOK || json.Unmarshal(invite.Body.Bytes(), &invitation) != nil || invitation.Token == "" {
		t.Fatalf("invite: %d %s", invite.Code, invite.Body)
	}
	joined := x.call("POST", "/v1/join", invitation.Token, map[string]string{"project": project, "platform": "codex", "native_id": "123e4567-e89b-12d3-a456-426614174003"})
	var joinedBinding struct {
		Binding string `json:"binding"`
		Token   string `json:"token"`
	}
	if joined.Code != http.StatusOK || json.Unmarshal(joined.Body.Bytes(), &joinedBinding) != nil {
		t.Fatalf("join: %d %s", joined.Code, joined.Body)
	}
	x.bindings[joinedBinding.Binding] = identity{joinedBinding.Token, "codex", "123e4567-e89b-12d3-a456-426614174003"}
	third := joinedBinding.Binding
	probeBinding(t, x, third)

	adapterResponse := x.call("POST", "/v1/adapter", "admin-secret", map[string]string{"platform": "claude", "binding": worker})
	var adapterInfo struct {
		Token string `json:"token"`
	}
	if adapterResponse.Code != http.StatusOK || json.Unmarshal(adapterResponse.Body.Bytes(), &adapterInfo) != nil || adapterInfo.Token == "" {
		t.Fatalf("adapter: %d %s", adapterResponse.Code, adapterResponse.Body)
	}

	sent := x.session(main, "send", map[string]any{"target": worker, "text": "offline work"})
	if sent.Code != http.StatusOK {
		t.Fatalf("send: %d %s", sent.Code, sent.Body)
	}
	id := decodeID(t, sent)
	sentSecond := x.session(main, "send", map[string]any{"target": worker, "text": "second offline work"})
	if sentSecond.Code != http.StatusOK {
		t.Fatalf("second send: %d %s", sentSecond.Code, sentSecond.Body)
	}
	secondID := decodeID(t, sentSecond)
	challenge := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": third})
	var ephemeral struct {
		Challenge string `json:"challenge"`
	}
	_ = json.Unmarshal(challenge.Body.Bytes(), &ephemeral)

	// Reopening retains credentials, role state, adapters, invitation consumption,
	// and the unclaimed queue in its original order; runtime challenges disappear.
	x.h, _ = reopenTestProject(t, path)
	if status := x.session(main, "status", map[string]any{}); status.Code != http.StatusOK {
		t.Fatalf("restored main credential/role: %d %s", status.Code, status.Body)
	}
	if replay := x.call("POST", "/v1/join", invitation.Token, map[string]string{"project": project, "platform": "codex", "native_id": "123e4567-e89b-12d3-a456-426614174004"}); replay.Code < 400 {
		t.Fatal("consumed invitation replayed after restart")
	}
	if oldChallenge := x.session(third, "ack", map[string]any{"challenge": ephemeral.Challenge}); oldChallenge.Code < 400 {
		t.Fatal("ephemeral challenge survived restart")
	}
	claimed := x.call("POST", "/v1/next", adapterInfo.Token, map[string]string{"platform": "claude", "binding": worker})
	var delivery struct {
		ID      string `json:"id"`
		Binding string `json:"binding"`
	}
	if claimed.Code != http.StatusOK || json.Unmarshal(claimed.Body.Bytes(), &delivery) != nil || delivery.ID != id || delivery.Binding != worker {
		t.Fatalf("restored queued delivery: %d %s", claimed.Code, claimed.Body)
	}

	x.h, _ = reopenTestProject(t, path)
	restored, ok := x.h.(*server)
	if !ok {
		t.Fatalf("reopened handler has type %T", x.h)
	}
	if len(restored.queue) != 1 || restored.queue[0].Message.ID != secondID || restored.messages[id] == nil || restored.messages[id].Result != "UNKNOWN" || restored.messages[id].ClaimedBy != adapterInfo.Token {
		t.Fatalf("claimed delivery recovery: queue=%d message=%+v", len(restored.queue), restored.messages[id])
	}
	ack := x.session(worker, "ack", map[string]any{"ref": id})
	if ack.Code != http.StatusOK {
		t.Fatalf("restored worker ACK: %d %s", ack.Code, ack.Body)
	}
	if !restored.messages[id].Acked {
		t.Fatal("restored ACK did not set ACKED")
	}
	claimedSecond := x.call("POST", "/v1/next", adapterInfo.Token, map[string]string{"platform": "claude", "binding": worker})
	var secondDelivery struct {
		ID string `json:"id"`
	}
	if claimedSecond.Code != http.StatusOK || json.Unmarshal(claimedSecond.Body.Bytes(), &secondDelivery) != nil || secondDelivery.ID != secondID {
		t.Fatalf("restored queue order: %d %s", claimedSecond.Code, claimedSecond.Body)
	}
	if ack := x.session(worker, "ack", map[string]any{"ref": secondID}); ack.Code != http.StatusOK {
		t.Fatalf("second restored ACK: %d %s", ack.Code, ack.Body)
	}

	if promoted := x.call("POST", "/v1/main", "admin-secret", map[string]string{"binding": third}); promoted.Code != http.StatusOK {
		t.Fatalf("switch main: %d %s", promoted.Code, promoted.Body)
	}
	x.h, _ = reopenTestProject(t, path)
	if status := x.session(third, "status", map[string]any{}); status.Code != http.StatusOK {
		t.Fatalf("restored new main role: %d %s", status.Code, status.Body)
	}
	if status := x.session(main, "status", map[string]any{}); status.Code < 400 {
		t.Fatal("former main retained main-only status after restart")
	}
	if send := x.session(main, "send", map[string]any{"target": third, "text": "stale main"}); send.Code < 400 {
		t.Fatal("former main retained send permission after restart")
	}
	queuedAck := x.session(third, "send", map[string]any{"target": main, "text": "ack before next"})
	if queuedAck.Code != http.StatusOK {
		t.Fatalf("send for early ACK: %d %s", queuedAck.Code, queuedAck.Body)
	}
	queuedID := decodeID(t, queuedAck)
	if ack := x.session(main, "ack", map[string]any{"ref": queuedID}); ack.Code != http.StatusOK {
		t.Fatalf("ACK before next: %d %s", ack.Code, ack.Body)
	}
	x.h, _ = reopenTestProject(t, path)
	reopened, ok := x.h.(*server)
	if !ok || reopened.messages[queuedID] == nil || !reopened.messages[queuedID].Acked {
		t.Fatal("snapshot after ACK-before-next did not reopen")
	}
	for _, queued := range reopened.queue {
		if queued.Message != nil && queued.Message.ID == queuedID {
			t.Fatal("ACKed unclaimed message remained queued after restart")
		}
	}
}

func reopenTestProject(t *testing.T, path string) (http.Handler, *server) {
	t.Helper()
	handler, err := OpenPersistent("admin-secret", path, false)
	if err != nil {
		t.Fatalf("reopen persistent project: %v", err)
	}
	s, ok := handler.(*server)
	if !ok {
		t.Fatalf("reopened handler has type %T", handler)
	}
	return handler, s
}

func TestPersistentOpenRejectsMissingCorruptAndWrongAdminSnapshots(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.json")
	if _, err := OpenPersistent("admin-secret", missing, false); err == nil {
		t.Fatal("opened missing snapshot")
	}
	path := filepath.Join(dir, "state.json")
	if _, err := OpenPersistent("admin-secret", path, true); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPersistent("wrong-admin", path, false); err == nil {
		t.Fatal("opened snapshot with wrong administrator")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, []byte("broken")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenPersistent("admin-secret", path, false); err == nil {
		t.Fatal("opened snapshot with trailing corrupt data")
	}
}

func TestPersistentImportsAcknowledgedHistoricalMessageMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	from := binding{ID: "123e4567-e89b-12d3-a456-426614174101", Token: "from-token", Project: project, Platform: "codex", NativeID: native1, State: "MAIN"}
	to := binding{ID: "123e4567-e89b-12d3-a456-426614174102", Token: "to-token", Project: project, Platform: "claude", NativeID: native2, State: "PROBED"}
	state := persistentState{
		Version:     snapshotVersion,
		AdminHash:   adminDigest("admin-secret"),
		Bindings:    []binding{from, to},
		Adapters:    []adapter{},
		Invitations: []invitation{},
		Messages: []message{{
			ID: "123e4567-e89b-12d3-a456-426614174103", Project: project, From: from.ID, To: to.ID, Kind: "SEND", Acked: true,
		}},
		Queue: []string{},
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	handler, err := OpenPersistent("admin-secret", path, false)
	if err != nil {
		t.Fatalf("open ACKed metadata-only history: %v", err)
	}
	s := handler.(*server)
	if len(s.messages) != 1 || !s.messages["123e4567-e89b-12d3-a456-426614174103"].Acked {
		t.Fatal("historical ACKed metadata was not imported")
	}
}

func TestPersistentCommitFailureStopsFurtherSuccessResponses(t *testing.T) {
	x, s := openTestProject(t, filepath.Join(t.TempDir(), "state.json"), true)
	s.mu.Lock()
	s.statePath = filepath.Join(t.TempDir(), "missing-parent", "state.json")
	s.mu.Unlock()
	bind := x.call("POST", "/v1/bind", "admin-secret", map[string]string{"project": project, "platform": "codex", "native_id": native1})
	if bind.Code < 500 {
		t.Fatalf("failed persistence returned success: %d %s", bind.Code, bind.Body)
	}
	for _, request := range []struct {
		path  string
		body  any
		token string
	}{
		{path: "/v1/inspect", body: map[string]string{"project": project}, token: "admin-secret"},
		{path: "/v1/status", body: map[string]any{}, token: ""},
		{path: "/v1/next", body: map[string]string{"platform": "codex"}, token: ""},
	} {
		response := x.call("POST", request.path, request.token, request.body)
		if response.Code < 500 {
			t.Fatalf("handler responded after persistence failure: %s %d %s", request.path, response.Code, response.Body)
		}
	}
}
