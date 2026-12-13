package probe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const project = "123e4567-e89b-12d3-a456-426614174000"
const native1 = "123e4567-e89b-12d3-a456-426614174001"
const native2 = "123e4567-e89b-12d3-a456-426614174002"

type harness struct {
	t        *testing.T
	h        http.Handler
	tokens   map[string]string
	bindings map[string]identity
}

type identity struct{ token, platform, native string }

func newHarness(t *testing.T) *harness {
	return &harness{t: t, h: New("admin-secret"), tokens: map[string]string{}, bindings: map[string]identity{}}
}
func (x *harness) call(method, path, token string, body any) *httptest.ResponseRecorder {
	x.t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(method, path, bytes.NewReader(b))
	r.Host = "127.0.0.1"
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	return w
}
func (x *harness) bind(platform, native string) string {
	x.t.Helper()
	w := x.call("POST", "/v1/bind", "admin-secret", map[string]any{"project": project, "platform": platform, "native_id": native})
	if w.Code != 200 {
		x.t.Fatalf("bind: %d %s", w.Code, w.Body)
	}
	var v struct{ Binding, Token string }
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		x.t.Fatal(err)
	}
	x.tokens[v.Binding] = v.Token
	x.bindings[v.Binding] = identity{v.Token, platform, native}
	return v.Binding
}
func (x *harness) session(binding, op string, payload map[string]any) *httptest.ResponseRecorder {
	i := x.bindings[binding]
	payload["binding"] = binding
	payload["project"] = project
	payload["platform"] = i.platform
	if native, exists := payload["native_id"]; !exists {
		payload["native_id"] = i.native
	} else if native == nil {
		delete(payload, "native_id")
	}
	return x.call("POST", "/v1/"+op, i.token, payload)
}
func decodeID(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var v struct{ ID string }
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v.ID
}

func TestChallengeWrongIdentityDoesNotConsumeAndExpires(t *testing.T) {
	x := newHarness(t)
	a := x.bind("codex", native1)
	b := x.bind("claude", native2)
	w := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": a})
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	var ch struct{ Challenge string }
	_ = json.Unmarshal(w.Body.Bytes(), &ch)
	wrong := x.session(b, "ack", map[string]any{"challenge": ch.Challenge})
	if wrong.Code < 400 {
		t.Fatalf("wrong identity accepted: %d", wrong.Code)
	}
	ok := x.session(a, "ack", map[string]any{"challenge": ch.Challenge})
	if ok.Code != 200 {
		t.Fatalf("challenge consumed by wrong identity: %d %s", ok.Code, ok.Body)
	}
	w = x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": a})
	_ = json.Unmarshal(w.Body.Bytes(), &ch)
	if err := testExpire(x.h, ch.Challenge); err != nil {
		t.Fatal(err)
	}
	tooLate := x.session(a, "ack", map[string]any{"challenge": ch.Challenge})
	if tooLate.Code < 400 {
		t.Fatal("expired challenge accepted")
	}
}

func TestBindingNativeIdentityUniqueAndMainSwitches(t *testing.T) {
	x := newHarness(t)
	a := x.bind("codex", native1)
	dup := x.call("POST", "/v1/bind", "admin-secret", map[string]any{"project": project, "platform": "codex", "native_id": native1})
	if dup.Code < 400 {
		t.Fatal("duplicate native identity bound")
	}
	ch := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": a})
	var v struct{ Challenge string }
	_ = json.Unmarshal(ch.Body.Bytes(), &v)
	if r := x.session(a, "ack", map[string]any{"challenge": v.Challenge}); r.Code != 200 {
		t.Fatal(r.Code, r.Body)
	}
	main := x.call("POST", "/v1/main", "admin-secret", map[string]string{"binding": a})
	if main.Code != 200 {
		t.Fatal(main.Code, main.Body)
	}
	if r := x.session(a, "status", map[string]any{}); r.Code != 200 {
		t.Fatal(r.Code, r.Body)
	}
}

func TestConversationRoundTripRolesProjectAndForkIsolation(t *testing.T) {
	x := newHarness(t)
	main := x.bind("codex", native1)
	work := x.bind("claude", native2)
	for _, b := range []string{main, work} {
		w := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": b})
		var c struct{ Challenge string }
		_ = json.Unmarshal(w.Body.Bytes(), &c)
		if r := x.session(b, "ack", map[string]any{"challenge": c.Challenge}); r.Code != 200 {
			t.Fatal(r.Code, r.Body)
		}
	}
	if r := x.call("POST", "/v1/main", "admin-secret", map[string]string{"binding": main}); r.Code != 200 {
		t.Fatal(r.Code, r.Body)
	}
	send := x.session(main, "send", map[string]any{"target": work, "text": "do harmless test"})
	if send.Code != 200 {
		t.Fatal(send.Code, send.Body)
	}
	task := decodeID(t, send)
	// Work can only respond to the actual upstream message.
	taskAck := x.session(work, "ack", map[string]any{"ref": task})
	if taskAck.Code != 200 {
		t.Fatal(taskAck.Code, taskAck.Body)
	}
	taskAsk := x.session(work, "ask", map[string]any{"target": main, "text": "question", "ref": task})
	if taskAsk.Code != 200 {
		t.Fatal(taskAsk.Code, taskAsk.Body)
	}
	ask := decodeID(t, taskAsk)
	wrongRef := x.session(main, "reply", map[string]any{"target": work, "text": "answer", "ref": task})
	if wrongRef.Code < 400 {
		t.Fatal("reply accepted wrong upstream ref")
	}
	reply := x.session(main, "reply", map[string]any{"target": work, "text": "answer", "ref": ask})
	if reply.Code != 200 {
		t.Fatal(reply.Code, reply.Body)
	}
	replyID := decodeID(t, reply)
	report := x.session(work, "report", map[string]any{"target": main, "text": "done", "ref": replyID})
	if report.Code != 200 {
		t.Fatal(report.Code, report.Body)
	}
	reportID := decodeID(t, report)
	accept := x.session(main, "accept", map[string]any{"target": work, "text": "accepted", "ref": reportID})
	if accept.Code != 200 {
		t.Fatal(accept.Code, accept.Body)
	}
	fork := x.session(main, "status", map[string]any{})
	if fork.Code != 200 {
		t.Fatal(fork.Code, fork.Body)
	}
	r := httptest.NewRequest("POST", "/v1/status", strings.NewReader(`{"binding":"`+main+`","project":"`+project+`","platform":"codex","native_id":"`+native2+`"}`))
	r.Host = "127.0.0.1"
	r.Header.Set("Authorization", "Bearer "+x.bindings[main].token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	if w.Code < 400 {
		t.Fatal("fork identity accepted")
	}
}

func TestConcurrentChallengeConsumptionIsExactlyOnce(t *testing.T) {
	x := newHarness(t)
	a := x.bind("codex", native1)
	w := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": a})
	var c struct{ Challenge string }
	_ = json.Unmarshal(w.Body.Bytes(), &c)
	var wg sync.WaitGroup
	codes := make(chan int, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); codes <- x.session(a, "ack", map[string]any{"challenge": c.Challenge}).Code }()
	}
	wg.Wait()
	close(codes)
	success := 0
	for code := range codes {
		if code == 200 {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("successful ACKs=%d; want 1", success)
	}
}

func TestAdapterClaimAndResultAreScoped(t *testing.T) {
	x := newHarness(t)
	m := x.bind("codex", native1)
	w := x.bind("claude", native2)
	for _, b := range []string{m, w} {
		z := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": b})
		var c struct{ Challenge string }
		_ = json.Unmarshal(z.Body.Bytes(), &c)
		if r := x.session(b, "ack", map[string]any{"challenge": c.Challenge}); r.Code != 200 {
			t.Fatal(r.Code)
		}
	}
	_ = x.call("POST", "/v1/main", "admin-secret", map[string]string{"binding": m})
	s := x.session(m, "send", map[string]any{"target": w, "text": "test"})
	id := decodeID(t, s)
	aw := x.call("POST", "/v1/adapter", "admin-secret", map[string]any{"platform": "claude", "binding": w})
	var av struct{ Token string }
	_ = json.Unmarshal(aw.Body.Bytes(), &av)
	claimed := x.call("POST", "/v1/next", av.Token, map[string]any{"platform": "claude", "binding": w})
	if claimed.Code != 200 {
		t.Fatal(claimed.Code, claimed.Body)
	}
	var msg struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(claimed.Body.Bytes(), &msg)
	if msg.ID != id {
		t.Fatalf("claimed %q want %q", msg.ID, id)
	}
	result := x.call("POST", "/v1/result", av.Token, map[string]string{"id": id, "state": "ATTEMPTED"})
	if result.Code != 200 {
		t.Fatal(result.Code, result.Body)
	}
	other := x.call("POST", "/v1/result", av.Token, map[string]string{"id": "unknown", "state": "UNKNOWN"})
	if other.Code < 400 {
		t.Fatal("adapter reported out-of-scope message")
	}
}

func TestAntigravityTicketBindsNativeIdentityOperationAndIsOneUse(t *testing.T) {
	x := newHarness(t)
	agy := x.bind("antigravity", native1)
	other := x.bind("antigravity", native2)
	ch := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": agy})
	var cv struct{ Challenge string }
	_ = json.Unmarshal(ch.Body.Bytes(), &cv)
	adapter := x.call("POST", "/v1/adapter", "admin-secret", map[string]any{"platform": "antigravity"})
	var av struct{ Token string }
	_ = json.Unmarshal(adapter.Body.Bytes(), &av)
	issue := func(callID, op string) *httptest.ResponseRecorder {
		return x.call("POST", "/v1/ticket", av.Token, map[string]string{"native_id": native1, "op": op, "call_id": callID, "model": "test-model"})
	}
	tw := issue("call-1", "ack")
	if tw.Code != 200 {
		t.Fatal(tw.Code, tw.Body)
	}
	var tv struct{ Ticket string }
	_ = json.Unmarshal(tw.Body.Bytes(), &tv)
	// Ticket identity is authoritative for this call; the supplied native ID can be absent.
	statusTicket := issue("call-status", "status")
	var sv struct{ Ticket string }
	_ = json.Unmarshal(statusTicket.Body.Bytes(), &sv)
	badOp := x.session(agy, "ack", map[string]any{"challenge": cv.Challenge, "ticket": sv.Ticket})
	if badOp.Code < 400 {
		t.Fatal("ticket for different operation accepted")
	}
	wrongBinding := x.session(other, "ack", map[string]any{"challenge": cv.Challenge, "ticket": tv.Ticket})
	if wrongBinding.Code < 400 {
		t.Fatal("ticket accepted for different binding")
	}
	payload := map[string]any{"challenge": cv.Challenge, "ticket": tv.Ticket, "native_id": ""}
	ok := x.session(agy, "ack", payload)
	if ok.Code != 200 {
		t.Fatal(ok.Code, ok.Body)
	}
	replay := x.session(agy, "ack", payload)
	if replay.Code < 400 {
		t.Fatal("ticket replay accepted")
	}
	// A repeated hook call ID returns the same ticket, never a second capability.
	first := issue("call-2", "status")
	var one, two struct{ Ticket string }
	_ = json.Unmarshal(first.Body.Bytes(), &one)
	again := issue("call-2", "status")
	_ = json.Unmarshal(again.Body.Bytes(), &two)
	if one.Ticket == "" || one.Ticket != two.Ticket {
		t.Fatal("call id did not deduplicate")
	}
}

func TestInvitationsAreProjectScopedOneUseAndAntigravityUsesTicketIdentity(t *testing.T) {
	x := newHarness(t)
	invite := x.call("POST", "/v1/invite", "admin-secret", map[string]any{"project": project, "platform": "codex"})
	var iv struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(invite.Body.Bytes(), &iv)
	wrong := x.call("POST", "/v1/join", iv.Token, map[string]any{"project": "123e4567-e89b-12d3-a456-426614174099", "platform": "codex", "native_id": native1})
	if wrong.Code < 400 {
		t.Fatal("cross-project invitation accepted")
	}
	joined := x.call("POST", "/v1/join", iv.Token, map[string]any{"project": project, "platform": "codex", "native_id": native1})
	if joined.Code != 200 {
		t.Fatal(joined.Code, joined.Body)
	}
	replay := x.call("POST", "/v1/join", iv.Token, map[string]any{"project": project, "platform": "codex", "native_id": native2})
	if replay.Code < 400 {
		t.Fatal("invitation replay accepted")
	}

	agyInvite := x.call("POST", "/v1/invite", "admin-secret", map[string]any{"project": project, "platform": "antigravity"})
	var aiv struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(agyInvite.Body.Bytes(), &aiv)
	adapter := x.call("POST", "/v1/adapter", "admin-secret", map[string]any{"platform": "antigravity"})
	var av struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(adapter.Body.Bytes(), &av)
	ticket := x.call("POST", "/v1/ticket", av.Token, map[string]any{"native_id": native2, "op": "join", "call_id": "join-call"})
	var tv struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(ticket.Body.Bytes(), &tv)
	agyJoin := x.call("POST", "/v1/join", aiv.Token, map[string]any{"project": project, "platform": "antigravity", "ticket": tv.Ticket})
	if agyJoin.Code != 200 {
		t.Fatal(agyJoin.Code, agyJoin.Body)
	}
	var bound struct {
		NativeID string `json:"native_id"`
	}
	_ = json.Unmarshal(agyJoin.Body.Bytes(), &bound)
	if bound.NativeID != native2 {
		t.Fatalf("join used native_id %q; ticket identity %q", bound.NativeID, native2)
	}
	agyReplay := x.call("POST", "/v1/join", aiv.Token, map[string]any{"project": project, "platform": "antigravity", "ticket": tv.Ticket})
	if agyReplay.Code < 400 {
		t.Fatal("Antigravity invitation/ticket replay accepted")
	}
}

func TestPendingAntigravityCanGetChallengeTicketAndClaimedProbeCanReport(t *testing.T) {
	x := newHarness(t)
	binding := x.bind("antigravity", native1)
	challenge := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": binding})
	var cv struct {
		Challenge string `json:"challenge"`
	}
	_ = json.Unmarshal(challenge.Body.Bytes(), &cv)
	adapter := x.call("POST", "/v1/adapter", "admin-secret", map[string]any{"platform": "antigravity"})
	var av struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(adapter.Body.Bytes(), &av)
	claim := x.call("POST", "/v1/next", av.Token, map[string]string{"platform": "antigravity"})
	var msg struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(claim.Body.Bytes(), &msg)
	if claim.Code != 200 {
		t.Fatal(claim.Code, claim.Body)
	}
	tw := x.call("POST", "/v1/ticket", av.Token, map[string]string{"native_id": native1, "op": "ack", "call_id": "pending-ack"})
	var tv struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(tw.Body.Bytes(), &tv)
	ack := x.session(binding, "ack", map[string]any{"challenge": cv.Challenge, "ticket": tv.Ticket, "native_id": ""})
	if ack.Code != 200 {
		t.Fatal(ack.Code, ack.Body)
	}
	result := x.call("POST", "/v1/result", av.Token, map[string]string{"id": msg.ID, "state": "ATTEMPTED"})
	if result.Code != 200 {
		t.Fatalf("claimed probe result after ACK: %d %s", result.Code, result.Body)
	}
}

func TestSameProjectThreeCodexSessionsHaveIndependentBindingsAndDelivery(t *testing.T) {
	x := newHarness(t)
	native3 := "123e4567-e89b-12d3-a456-426614174003"
	native4 := "123e4567-e89b-12d3-a456-426614174004"
	join := func(projectID, native string) string {
		t.Helper()
		inv := x.call("POST", "/v1/invite", "admin-secret", map[string]any{"project": projectID, "platform": "codex"})
		var iv struct {
			Token string `json:"token"`
		}
		_ = json.Unmarshal(inv.Body.Bytes(), &iv)
		if inv.Code != 200 || iv.Token == "" {
			t.Fatalf("invite codex: %d %s", inv.Code, inv.Body)
		}
		w := x.call("POST", "/v1/join", iv.Token, map[string]any{"project": projectID, "platform": "codex", "native_id": native})
		if w.Code != 200 {
			t.Fatalf("join codex %s: %d %s", native, w.Code, w.Body)
		}
		var result struct {
			Binding string `json:"binding"`
			Token   string `json:"token"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &result)
		x.tokens[result.Binding] = result.Token
		x.bindings[result.Binding] = identity{result.Token, "codex", native}
		return result.Binding
	}
	main, workerA, workerB := join(project, native1), join(project, native2), join(project, native3)
	for _, id := range []string{main, workerA, workerB} {
		challenge := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": id})
		var cv struct {
			Challenge string `json:"challenge"`
		}
		_ = json.Unmarshal(challenge.Body.Bytes(), &cv)
		ack := x.session(id, "ack", map[string]any{"challenge": cv.Challenge})
		if ack.Code != 200 {
			t.Fatalf("probe %s: %d %s", id, ack.Code, ack.Body)
		}
	}
	setMain := x.call("POST", "/v1/main", "admin-secret", map[string]string{"binding": main})
	if setMain.Code != 200 {
		t.Fatal(setMain.Code, setMain.Body)
	}
	msgA := x.session(main, "send", map[string]any{"target": workerA, "text": "codex session two only"})
	msgB := x.session(main, "send", map[string]any{"target": workerB, "text": "codex session three only"})
	if msgA.Code != 200 || msgB.Code != 200 {
		t.Fatalf("send to distinct members: A=%d B=%d", msgA.Code, msgB.Code)
	}
	idA, idB := decodeID(t, msgA), decodeID(t, msgB)
	if wrong := x.session(workerB, "ack", map[string]any{"ref": idA}); wrong.Code < 400 {
		t.Fatal("sibling session ACKed a different binding's message")
	}
	if right := x.session(workerA, "ack", map[string]any{"ref": idA}); right.Code != 200 {
		t.Fatalf("intended member could not ACK after sibling refusal: %d %s", right.Code, right.Body)
	}
	if right := x.session(workerB, "ack", map[string]any{"ref": idB}); right.Code != 200 {
		t.Fatalf("second member could not ACK own message: %d %s", right.Code, right.Body)
	}
	// Reusing native identity is rejected and does not alter any existing binding.
	dupInvite := x.call("POST", "/v1/invite", "admin-secret", map[string]any{"project": project, "platform": "codex"})
	var iv struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(dupInvite.Body.Bytes(), &iv)
	dup := x.call("POST", "/v1/join", iv.Token, map[string]any{"project": project, "platform": "codex", "native_id": native2})
	if dup.Code < 400 {
		t.Fatal("duplicate Codex native identity joined")
	}
	if status := x.session(main, "status", map[string]any{}); status.Code != 200 {
		t.Fatalf("duplicate join disrupted project: %d %s", status.Code, status.Body)
	}

	otherProject := "123e4567-e89b-12d3-a456-426614174099"
	foreign := join(otherProject, native4)
	if cross := x.session(main, "send", map[string]any{"target": foreign, "text": "must stay in other project"}); cross.Code < 400 {
		t.Fatal("cross-project delivery accepted")
	}
}

func TestSameProjectSupportsThreeSessionsPerPlatform(t *testing.T) {
	x := newHarness(t)
	platforms := []string{"codex", "claude", "antigravity"}
	natives := map[string][]string{
		"codex":       {"223e4567-e89b-42d3-a456-426614174001", "223e4567-e89b-42d3-a456-426614174002", "223e4567-e89b-42d3-a456-426614174003"},
		"claude":      {"323e4567-e89b-42d3-a456-426614174001", "323e4567-e89b-42d3-a456-426614174002", "323e4567-e89b-42d3-a456-426614174003"},
		"antigravity": {"423e4567-e89b-42d3-a456-426614174001", "423e4567-e89b-42d3-a456-426614174002", "423e4567-e89b-42d3-a456-426614174003"},
	}
	agyAdapter := x.call("POST", "/v1/adapter", "admin-secret", map[string]any{"platform": "antigravity"})
	var agy struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(agyAdapter.Body.Bytes(), &agy)
	bindings := map[string][]string{}
	for _, platform := range platforms {
		for i, native := range natives[platform] {
			invite := x.call("POST", "/v1/invite", "admin-secret", map[string]any{"project": project, "platform": platform})
			var iv struct {
				Token string `json:"token"`
			}
			_ = json.Unmarshal(invite.Body.Bytes(), &iv)
			if invite.Code != 200 {
				t.Fatalf("invite %s: %d %s", platform, invite.Code, invite.Body)
			}
			var joined *httptest.ResponseRecorder
			if platform == "antigravity" {
				tw := x.call("POST", "/v1/ticket", agy.Token, map[string]any{"native_id": native, "op": "join", "call_id": "join-" + native})
				var tv struct {
					Ticket string `json:"ticket"`
				}
				_ = json.Unmarshal(tw.Body.Bytes(), &tv)
				// Antigravity learns its native ID from the hook ticket; the join wire omits native_id.
				joined = x.call("POST", "/v1/join", iv.Token, map[string]any{"project": project, "platform": platform, "ticket": tv.Ticket})
			} else {
				joined = x.call("POST", "/v1/join", iv.Token, map[string]any{"project": project, "platform": platform, "native_id": native})
			}
			if joined.Code != 200 {
				t.Fatalf("join %s[%d]: %d %s", platform, i, joined.Code, joined.Body)
			}
			var v struct {
				Binding string `json:"binding"`
				Token   string `json:"token"`
			}
			_ = json.Unmarshal(joined.Body.Bytes(), &v)
			x.tokens[v.Binding] = v.Token
			x.bindings[v.Binding] = identity{v.Token, platform, native}
			bindings[platform] = append(bindings[platform], v.Binding)
		}
	}
	// Each platform's three different native identities can complete independent probes.
	for _, platform := range platforms {
		for _, binding := range bindings[platform] {
			ch := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": binding})
			var cv struct {
				Challenge string `json:"challenge"`
			}
			_ = json.Unmarshal(ch.Body.Bytes(), &cv)
			body := map[string]any{"challenge": cv.Challenge}
			if platform == "antigravity" {
				native := x.bindings[binding].native
				tw := x.call("POST", "/v1/ticket", agy.Token, map[string]any{"native_id": native, "op": "ack", "call_id": "ack-" + native})
				var tv struct {
					Ticket string `json:"ticket"`
				}
				_ = json.Unmarshal(tw.Body.Bytes(), &tv)
				body["ticket"] = tv.Ticket
				body["native_id"] = nil
			}
			ack := x.session(binding, "ack", body)
			if ack.Code != 200 {
				t.Fatalf("challenge ACK %s: %d %s", platform, ack.Code, ack.Body)
			}
		}
	}
	main := bindings["codex"][0]
	if w := x.call("POST", "/v1/main", "admin-secret", map[string]string{"binding": main}); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	messageIDs := map[string]string{}
	for _, platform := range platforms {
		for i, target := range bindings[platform] {
			if target == main {
				continue
			}
			sent := x.session(main, "send", map[string]any{"target": target, "text": "message for " + platform + " session " + string(rune('1'+i))})
			if sent.Code != 200 {
				t.Fatalf("send to %s: %d %s", platform, sent.Code, sent.Body)
			}
			messageIDs[target] = decodeID(t, sent)
		}
	}
	for _, platform := range platforms {
		for _, target := range bindings[platform] {
			if target == main {
				continue
			}
			adapter := x.call("POST", "/v1/adapter", "admin-secret", map[string]any{"platform": platform, "binding": target})
			var av struct {
				Token string `json:"token"`
			}
			_ = json.Unmarshal(adapter.Body.Bytes(), &av)
			claim := x.call("POST", "/v1/next", av.Token, map[string]any{"platform": platform, "binding": target})
			if claim.Code != 200 {
				t.Fatalf("%s adapter for %s: %d %s", platform, target, claim.Code, claim.Body)
			}
			var delivered struct{ ID, Binding, From, Text string }
			_ = json.Unmarshal(claim.Body.Bytes(), &delivered)
			if delivered.ID != messageIDs[target] || delivered.Binding != target || delivered.From != main || !strings.Contains(delivered.Text, "from="+main) {
				t.Fatalf("wrong recipient delivery: target=%s delivery=%+v", target, delivered)
			}
		}
	}
	for _, platform := range platforms {
		list := bindings[platform]
		for _, target := range list {
			if target == main {
				continue
			}
			ackMessage := func(actor, ref, callID string) *httptest.ResponseRecorder {
				body := map[string]any{"ref": ref}
				if platform == "antigravity" {
					native := x.bindings[actor].native
					tw := x.call("POST", "/v1/ticket", agy.Token, map[string]any{"native_id": native, "op": "ack", "call_id": callID})
					var tv struct {
						Ticket string `json:"ticket"`
					}
					_ = json.Unmarshal(tw.Body.Bytes(), &tv)
					body["ticket"], body["native_id"] = tv.Ticket, nil
				}
				return x.session(actor, "ack", body)
			}
			for _, peer := range list {
				if peer == target {
					continue
				}
				if r := ackMessage(peer, messageIDs[target], "wrong-"+target+"-"+peer); r.Code < 400 {
					t.Fatalf("%s peer ACKed another session's message", platform)
				}
				break
			}
			if r := ackMessage(target, messageIDs[target], "right-"+target); r.Code != 200 {
				t.Fatalf("intended %s session ACK: %d %s", platform, r.Code, r.Body)
			}
		}
	}
}

func TestLoopbackOriginAndBodyLimits(t *testing.T) {
	x := newHarness(t)
	r := httptest.NewRequest("POST", "/v1/bind", strings.NewReader(`{}`))
	r.Host = "evil.example"
	r.Header.Set("Authorization", "Bearer admin-secret")
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	if w.Code < 400 {
		t.Fatal("non-loopback Host accepted")
	}
	r = httptest.NewRequest("POST", "/v1/bind", strings.NewReader(`{}`))
	r.Host = "127.0.0.1"
	r.Header.Set("Authorization", "Bearer admin-secret")
	r.Header.Set("Origin", "http://localhost")
	w = httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	if w.Code < 400 {
		t.Fatal("browser Origin accepted")
	}
	r = httptest.NewRequest("POST", "/v1/bind", strings.NewReader(strings.Repeat("x", 33<<10)))
	r.Host = "127.0.0.1"
	r.Header.Set("Authorization", "Bearer admin-secret")
	w = httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	if w.Code < 400 {
		t.Fatal("oversized body accepted")
	}
}

func testExpire(h http.Handler, challenge string) error {
	s, ok := h.(*server)
	if !ok {
		return fmt.Errorf("New handler has type %T, want *server", h)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.challenges[challenge]
	if !ok {
		return fmt.Errorf("challenge not found")
	}
	c.expiresAt = time.Now().Add(-6 * time.Minute)
	return nil
}
