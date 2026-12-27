//go:build windows

package main

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamAGYRuntimeAndPointer(t *testing.T) {
	const native = "123e4567-e89b-42d3-a456-426614174060"
	env := map[string]string{"ANTIGRAVITY_CONVERSATION_ID": native, "ANTIGRAVITY_ROOT_CONVERSATION_ID": strings.ToUpper(native)}
	c := command{getenv: func(k string) string { return env[k] }}
	if p, n, err := c.teamRuntimeIdentity(""); err != nil || p != "antigravity" || n != native {
		t.Fatal("missing identity", err)
	}
	for k, v := range map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "not-an-id", "ANTIGRAVITY_ROOT_CONVERSATION_ID": native[:35] + "1", "CLAUDE_CODE_SESSION_ID": native, "CODEX_THREAD_ID": native} {
		old := env[k]
		env[k] = v
		if _, _, err := c.teamRuntimeIdentity(""); err == nil {
			t.Errorf("accepted conflicting %s", k)
		}
		env[k] = old
	}
	delete(env, "ANTIGRAVITY_ROOT_CONVERSATION_ID")
	if _, _, err := c.teamRuntimeIdentity("antigravity"); err == nil {
		t.Fatal("missing root accepted")
	}
	exe := filepath.Join(t.TempDir(), "path with 'space", "agentlink.exe")
	s, err := agyPointer(exe, native)
	if err != nil || strings.ContainsAny(s, "\r\n") || !strings.HasSuffix(s, " team inbox --id "+native) || !strings.Contains(s, "''space") {
		t.Fatalf("unexpected pointer %q %v", s, err)
	}
	if _, err := agyPointer(exe, native+"\nextra"); err == nil {
		t.Fatal("extra text accepted")
	}
}
func TestTeamAGYChallengeAndOrderedDelivery(t *testing.T) {
	home := t.TempDir()
	st, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	d := newTeamDispatch(home, st)
	ctx := context.Background()
	call := func(r team.Request) team.Response {
		t.Helper()
		out, err := d.handle(ctx, r)
		if err != nil {
			t.Fatalf("%s failed: %v", r.Op, err)
		}
		return out
	}
	reject := func(r team.Request) {
		t.Helper()
		if _, err := d.handle(ctx, r); err == nil {
			t.Fatalf("accepted invalid %s", r.Op)
		}
	}
	key, err := teamCredentialAt(filepath.Join(home, agySidecarKey))
	if err != nil {
		t.Fatal(err)
	}
	grant := func(o team.Response) team.Request {
		return team.Request{Op: "agy-check", Secret: key.Secret, Native: o.Peer, ID: o.ID, Attempt: o.Attempt}
	}
	finish := func(q team.Request) {
		t.Helper()
		ms := int64(7)
		q.Op = "agy-finish"
		q.CallMS = &ms
		q.State = "ATTEMPTED"
		call(q)
	}
	finishUnknown := func(q team.Request) {
		t.Helper()
		ms := int64(7)
		q.Op = "agy-finish"
		q.CallMS = &ms
		q.State = "UNKNOWN"
		call(q)
	}
	next := func() team.Response {
		t.Helper()
		o, err := d.agyClaim()
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	signal := func(r team.Request, state string) {
		t.Helper()
		r.Op = "agy-event"
		r.State = state
		// Consecutive simulated hook processes must have distinct clock samples.
		for r.EventAt <= d.agy[r.Native].eventAt {
			r.EventAt = time.Now().UnixNano()
		}
		call(r)
	}
	a := team.Request{Platform: "antigravity", Native: "123e4567-e89b-42d3-a456-426614174060", Secret: "a", Alias: "one", Project: "AGY", Op: "create"}
	b := team.Request{Platform: "antigravity", Native: "123e4567-e89b-42d3-a456-426614174061", Secret: "b", Alias: "two", Op: "join"}
	made := call(a)
	if made.Challenge != "" || made.Self.State != "PENDING" || next().ID != "" {
		t.Fatal("unexpected pending output or early delivery")
	}
	a.Project = made.Project
	b.Project = made.Project
	if got := call(b); got.Challenge != "" || got.Self.State != "PENDING" {
		t.Fatal("join leaked challenge")
	}
	reject(team.Request{Op: "agy-wait", Secret: "not-the-sidecar"})
	signal(b, "IDLE")
	stale := grant(next())
	call(b)
	if call(stale).State != "CANCELLED" {
		t.Fatal("stale control pointer authorized")
	}
	for _, r := range []team.Request{a, b} {
		signal(r, "IDLE")
		o := next()
		if o.ID == "" || o.Peer != r.Native || o.Challenge != "" || len(o.Messages) != 0 {
			t.Fatal("challenge not privately addressed")
		}
		q := grant(o)
		if call(q).State != "START" {
			t.Fatal("no grant")
		}
		reject(q)
		if r.Native == b.Native {
			finishUnknown(q)
		} else {
			finish(q)
		}
		other := b
		if r.Native == b.Native {
			other = a
		}
		other.Op = "inbox"
		other.ID = o.ID
		if v, e := d.handle(ctx, other); e == nil && (v.Challenge != "" || len(v.Messages) > 0) {
			t.Fatal("wrong recipient saw challenge")
		}
		r.Op = "inbox"
		reject(r)
		finishAfterVerify := false
		if r.Native == b.Native {
			if next().ID != "" {
				t.Fatal("uncertain control notification was resent")
			}
			session := b
			status := session
			status.Op = "whoami"
			if call(status).Self.State != "PENDING" {
				t.Fatal("uncertain control notification made member READY")
			}
			signal(session, "BUSY")
			signal(session, "IDLE")
			if next().ID != "" {
				t.Fatal("uncertain control notification retried after idle")
			}
			session.Op = "join"
			if call(session).Self.State != "PENDING" {
				t.Fatal("rejoin did not preserve pending state")
			}
			signal(session, "IDLE")
			renewed := next()
			if renewed.ID == "" || renewed.ID == o.ID {
				t.Fatal("rejoin did not issue a new control ID")
			}
			q = grant(renewed)
			if call(q).State != "START" {
				t.Fatal("new control notification was not granted")
			}
			oldInbox := session
			oldInbox.Op = "inbox"
			oldInbox.ID = o.ID
			reject(oldInbox)
			o = renewed
			finishAfterVerify = true
		}
		r.ID = o.ID
		signal(r, "BUSY")
		challenge := call(r).Challenge
		if challenge == "" || challenge == o.ID {
			t.Fatal("invalid challenge response")
		}
		r.Op = "verify"
		r.Challenge = challenge
		r.ID = ""
		if call(r).Self.State != "READY" {
			t.Fatal("challenge failed")
		}
		if finishAfterVerify {
			finish(q)
			status := b
			status.Op = "whoami"
			if call(status).Self.State != "READY" {
				t.Fatal("late control finish reverted an already-verified member")
			}
		}
		signal(r, "IDLE")
	}
	sameAgentResolve := a
	sameAgentResolve.Op = "resolve"
	sameAgentResolve.Target = "@two"
	if _, err := d.handle(ctx, sameAgentResolve); err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), b.Native) {
		t.Fatalf("same-platform AGY resolve was not refused with native conversation_id: %v", err)
	}
	sender := team.Request{Project: made.Project, Platform: "codex", Native: "123e4567-e89b-42d3-a456-426614174069", Secret: "s", Alias: "codex-sender", Op: "join"}
	joinedSender, err := st.Do(sender)
	if err != nil {
		t.Fatalf("join codex sender: %v", err)
	}
	verifySender := sender
	verifySender.Op = "verify"
	verifySender.Challenge = joinedSender.Challenge
	call(verifySender)
	send := func(body string) string {
		r := sender
		r.Op = "resolve"
		r.Target = "@two"
		target := call(r)
		if target.Route != "agy_sidecar" || target.Peer != "" {
			t.Fatal("wrong route")
		}
		r.Op = "send"
		r.Text = body
		r.Route = target.Route
		r.Query = target.Target
		id, err := newTeamMessageID()
		if err != nil {
			t.Fatal(err)
		}
		r.ID = id
		return call(r).ID
	}
	first, second := send("first"), send("second")
	d.agy[b.Native].idleAt = time.Now().Add(-30 * time.Minute)
	if !d.agy[b.Native].idle(time.Now()) {
		t.Fatal("30 minute idle should remain eligible for delivery")
	}
	d.agy[b.Native].idleAt = time.Now().Add(-(agyIdleTTL + time.Minute))
	if next().ID != "" {
		t.Fatal("expired idle admitted a new delivery")
	}
	signal(b, "BUSY")
	signal(b, "IDLE")
	q := grant(next())
	if q.ID != first {
		t.Fatal("unexpected queue order")
	}
	signal(b, "BUSY")
	if call(q).State != "CANCELLED" || next().ID != "" {
		t.Fatal("did not revoke stale grant")
	}
	signal(b, "IDLE")
	q = grant(next())
	if q.ID != first || call(q).State != "START" {
		t.Fatal("missing first")
	}
	finish(q)
	b.Op = "inbox"
	b.ID = first
	signal(b, "BUSY")
	if got := call(b); !got.RecipientChecked || len(got.Messages) != 1 || got.Messages[0].Text != "first" {
		t.Fatal("missing body")
	}
	b.Op = "ack"
	if call(b).Disposition != "first" || call(b).Disposition != "already_acked" {
		t.Fatal("ack dedup failed")
	}
	if next().ID != "" {
		t.Fatal("ack cannot mean idle")
	}
	b.Op = "inbox"
	if call(b).RecipientChecked {
		t.Fatal("acknowledged item treated as a new delivery")
	}
	b.Op = "consume"
	call(b)
	signal(b, "IDLE")
	q = grant(next())
	if q.ID != second || call(q).State != "START" {
		t.Fatal("missing follow-up")
	}
	signal(b, "BUSY")
	signal(b, "IDLE")
	if next().ID != "" {
		t.Fatal("started second call during outstanding attempt")
	}
	finish(q)
	if next().ID != "" {
		t.Fatal("unacknowledged item was resent")
	}
	b.ID = second
	for _, op := range []string{"inbox", "ack", "consume"} {
		b.Op = op
		call(b)
	}
	// A message consumed before the Sidecar wakes is no longer a queue head.
	signal(b, "BUSY")
	signal(b, "IDLE")
	consumed := send("consumed before claim")
	preClaim := grant(next())
	if preClaim.ID != consumed || call(preClaim).State != "START" {
		t.Fatal("missing delivery to consume before follow-up claim")
	}
	finish(preClaim)
	b.ID = consumed
	for _, op := range []string{"inbox", "ack", "consume"} {
		b.Op = op
		call(b)
	}
	if next().ID != "" {
		t.Fatal("already-consumed queue head was claimed")
	}
	for _, readOnly := range []bool{true, false} {
		signal(b, "BUSY")
		signal(b, "IDLE")
		b.ID = send("recovered before dispatch")
		q = grant(next())
		if q.ID != b.ID {
			t.Fatal("missing recovery claim")
		}
		b.Op = "inbox"
		call(b)
		if !readOnly {
			b.Op = "ack"
			call(b)
			b.Op = "consume"
			call(b)
		}
		if call(q).State != "CANCELLED" || d.agy[b.Native].flight != nil {
			t.Fatal("recovered message still notified")
		}
		if readOnly {
			b.Op = "ack"
			call(b)
			b.Op = "consume"
			call(b)
		}
	}
	signal(b, "BUSY")
	signal(b, "IDLE")
	signal(b, "UNKNOWN")
	pendingEvidence := send("pending fresh evidence")
	if next().ID != "" {
		t.Fatal("incomplete signal preserved idle")
	}
	if !strings.Contains(pendingRoleHint("antigravity", false), "当前工作可继续") || safeTeamReason("AGY_CALL_UNKNOWN") == "" {
		t.Fatal("lost pending or recovery advice")
	}
	// UNKNOWN blocks later work until the sender explicitly closes it.
	signal(b, "BUSY")
	signal(b, "IDLE")
	unknownID, followID := pendingEvidence, send("must remain behind unknown")
	q = grant(next())
	if q.ID != unknownID || call(q).State != "START" {
		t.Fatal("unknown test did not claim queue head")
	}
	finishUnknown(q)
	signal(b, "BUSY")
	signal(b, "IDLE")
	if next().ID != "" {
		t.Fatal("open UNKNOWN did not block the next queue item")
	}
	sender.Op, sender.ID = "close-unknown", unknownID
	if closed := call(sender); closed.State != "CLOSED_UNKNOWN" {
		t.Fatalf("sender close-unknown state=%s", closed.State)
	}
	lateMS := int64(99)
	q.Op, q.CallMS, q.State = "agy-finish", &lateMS, "ATTEMPTED"
	if _, err := d.handle(ctx, q); err == nil {
		t.Fatal("late AGY finish was accepted after explicit close")
	}
	b.Op, b.ID = "ack", unknownID
	if late := call(b); late.State != "CLOSED_UNKNOWN" || late.Disposition != "closed" {
		t.Fatalf("late recipient acknowledgment changed核销: state=%s disposition=%s", late.State, late.Disposition)
	}
	signal(b, "BUSY")
	signal(b, "IDLE")
	q = grant(next())
	if q.ID != followID {
		t.Fatalf("close-unknown did not release queue: got %s want %s", q.ID, followID)
	}
}

func TestTeamAGYClaimIsolatesStaleBindings(t *testing.T) {
	home := t.TempDir()
	st, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	d := newTeamDispatch(home, st)
	stale := map[string]string{"PENDING": "123e4567-e89b-42d3-a456-426614174064", "READY": "123e4567-e89b-42d3-a456-426614174065"}
	for state, native := range stale {
		d.agy[native] = &agyEndpoint{
			member:       team.Member{ID: "missing-" + state, State: state},
			challengeDue: state == "PENDING", idleAt: time.Now(),
		}
	}
	if out, err := d.agyClaim(); err == nil || out.ID != "" {
		t.Fatal("failed scan must report the claim error")
	}
	const native = "123e4567-e89b-42d3-a456-426614174063"
	r := team.Request{Op: "create", Platform: "antigravity", Native: native, Project: "Isolation", Alias: "recipient", Secret: "test"}
	if _, err := d.handle(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	d.agy[native].idleAt = time.Now()
	out, err := d.agyClaim()
	if err != nil || out.Peer != native || out.ID == "" {
		t.Fatalf("healthy recipient blocked by stale bindings: %v", err)
	}
	if retry, err := d.agyClaim(); err == nil || retry.ID != "" {
		t.Fatal("outstanding grant was repeated or stale binding errors were lost")
	}
	for _, native := range stale {
		if d.agy[native].flight != nil {
			t.Fatal("stale binding received a grant")
		}
	}
}

func TestAGYIndependentPresence(t *testing.T) {
	projects := []team.DashboardProject{{Project: "test", Members: []team.DashboardMember{
		{Platform: "antigravity", State: "READY", Alias: "a", LastActivity: 999},
		{Platform: "antigravity", State: "PENDING", Alias: "b"},
		{Platform: "codex", State: "READY", Alias: "c"},
	}}}
	applyTeamDashboardPresence(projects, []team.Presence{{AGYState: "SIDECAR", LastChannel: 996}}, 1000)
	m := projects[0].Members
	if m[0].SessionStatus != "UNKNOWN" || m[0].LastChannel != 996 || m[1].SessionStatus != "PENDING" || m[1].LastChannel != 996 || m[2].LastChannel != 0 {
		t.Fatal("shared poll misidentified as activity")
	}
}

func TestTeamAGYIgnoresSubagentsAndUnregistered(t *testing.T) {
	t.Setenv("AGENTLINK_HOME", t.TempDir())
	c := command{stdout: io.Discard}
	for _, v := range []string{`{"hookEventName":"Stop","conversationId":"123e4567-e89b-42d3-a456-426614174060","rootConversationId":"123e4567-e89b-42d3-a456-426614174061","fullyIdle":true}`, `{"hookEventName":"PreInvocation","conversationId":"123e4567-e89b-42d3-a456-426614174060","rootConversationId":"123e4567-e89b-42d3-a456-426614174060"}`} {
		if err := c.agyEvent(context.Background(), strings.NewReader(v)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTeamAGYRestartRequiresFreshBusyIdle(t *testing.T) {
	home := t.TempDir()
	st, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	d := newTeamDispatch(home, st)
	ctx := context.Background()
	call := func(dispatch *teamDispatch, r team.Request) team.Response {
		t.Helper()
		out, err := dispatch.handle(ctx, r)
		if err != nil {
			t.Fatalf("%s/%s failed: %v", r.Op, r.Native, err)
		}
		return out
	}
	const native = "123e4567-e89b-42d3-a456-426614174061"
	const senderNative = "123e4567-e89b-42d3-a456-426614174062"
	agy := team.Request{Platform: "antigravity", Native: native, Secret: "restart-test", Alias: "restart", Project: "AGY", Op: "create"}
	created := call(d, agy)
	if created.Self.State != "PENDING" {
		t.Fatal("expected pending test member")
	}
	agy.Project = created.Project
	cred, err := teamCredentialAt(filepath.Join(home, agySidecarKey))
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"BUSY", "IDLE"} {
		sendAGYRestartSignal(t, d, agy, state, call)
	}
	control, err := d.agyClaim()
	if err != nil || control.ID == "" {
		t.Fatalf("claim initial challenge: %v", err)
	}
	grant := team.Request{Op: "agy-check", Secret: cred.Secret, Native: native, ID: control.ID, Attempt: control.Attempt}
	if got := call(d, grant); got.State != "START" {
		t.Fatalf("challenge grant: %s", got.State)
	}
	ms := int64(1)
	grant.Op, grant.CallMS, grant.State = "agy-finish", &ms, "ATTEMPTED"
	call(d, grant)
	sendAGYRestartSignal(t, d, agy, "BUSY", call)
	agy.Op, agy.ID = "inbox", control.ID
	challenge := call(d, agy).Challenge
	if challenge == "" {
		t.Fatal("missing verification challenge")
	}
	agy.Op, agy.ID, agy.Challenge = "verify", "", challenge
	if got := call(d, agy); got.Self.State != "READY" {
		t.Fatalf("verification state: %s", got.Self.State)
	}
	sendAGYRestartSignal(t, d, agy, "IDLE", call)
	sendAGYRestartSignal(t, d, agy, "BUSY", call)
	if d.agy[native] == nil || !d.agy[native].busy {
		t.Fatal("old scheduler was not busy before the restart scenario")
	}
	// A second verified member queues work for the Antigravity recipient.
	sender := team.Request{Platform: "codex", Native: senderNative, Secret: "restart-sender", Alias: "sender", Project: created.Project, Op: "join"}
	senderMade := call(d, sender)
	if senderMade.Self.State != "PENDING" {
		t.Fatal("expected pending sender")
	}
	sender.Challenge = d.peekChallenge("codex", senderNative)
	sender.Op = "verify"
	if got := call(d, sender); got.Self.State != "READY" {
		t.Fatalf("sender verification state: %s", got.Self.State)
	}
	sender.Op, sender.Target = "resolve", "@restart"
	route := call(d, sender)
	sender.Op, sender.Text, sender.Route, sender.Query = "send", "restart delivery", route.Route, route.Target
	sender.ID, err = newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	queued := call(d, sender)
	if got, err := d.agyClaim(); err != nil || got.ID != "" {
		t.Fatalf("busy old scheduler claimed queued work: id=%s err=%v", got.ID, err)
	}

	// Restart preserves the last known BUSY state so queued mail is not pushed mid-turn.
	restarted := newTeamDispatch(home, st)
	if got, err := restarted.agyClaim(); err != nil || got.ID != "" {
		t.Fatalf("restarted BUSY endpoint dispatched: id=%s err=%v", got.ID, err)
	}
	// A fresh Stop/IDLE after restart can establish IDLE directly without waiting for a prior BUSY.
	sendAGYRestartSignal(t, restarted, agy, "IDLE", call)
	// Restart from persisted IDLE recovers immediately without needing any new Hook signal.
	restartedIdle := newTeamDispatch(home, st)
	claimed, err := restartedIdle.agyClaim()
	if err != nil || claimed.ID != queued.ID {
		t.Fatalf("persisted IDLE after restart did not release queue: got %s want %s err=%v", claimed.ID, queued.ID, err)
	}
}

func TestAGYSidecarSingleActiveFencingAndFailureEviction(t *testing.T) {
	d, _, target, sent := agyReleaseFixture(t)
	d.agy[target.Native].idleAt = time.Now()
	now := time.Now().UnixNano()
	const cred = "test-secret"
	// Newer sidecar takes the lease and fences both an older SidecarID and a legacy empty-ID caller.
	older := team.Request{Op: "agy-wait", Secret: cred, SidecarID: "old-sidecar", SidecarStarted: now - 10_000}
	newer := team.Request{Op: "agy-wait", Secret: cred, SidecarID: "new-sidecar", SidecarStarted: now}
	legacy := team.Request{Op: "agy-wait", Secret: cred}
	claimed, err := d.agyTransport(context.Background(), newer)
	if err != nil || claimed.ID != sent.ID {
		t.Fatalf("newer sidecar claim=%+v err=%v", claimed, err)
	}
	if _, err := d.agyTransport(context.Background(), older); err == nil || !strings.Contains(err.Error(), "superseded Sidecar") {
		t.Fatalf("older sidecar was not fenced: %v", err)
	}
	if _, err := d.agyTransport(context.Background(), legacy); err == nil || !strings.Contains(err.Error(), "superseded Sidecar") {
		t.Fatalf("legacy empty-ID sidecar was not fenced: %v", err)
	}
	// Start and report UNKNOWN twice -> lease is cleared so a healthy replacement can take over.
	check := team.Request{Op: "agy-check", Secret: cred, Native: target.Native, ID: claimed.ID, Attempt: claimed.Attempt, SidecarID: newer.SidecarID, SidecarStarted: newer.SidecarStarted}
	if out, err := d.agyTransport(context.Background(), check); err != nil || out.State != "START" {
		t.Fatalf("check=%+v err=%v", out, err)
	}
	ms := int64(50)
	finish := check
	finish.Op, finish.CallMS, finish.State = "agy-finish", &ms, "UNKNOWN"
	if _, err := d.agyTransport(context.Background(), finish); err != nil {
		t.Fatalf("first finish=%v", err)
	}
	d.bindingMu.Lock()
	d.agySidecarFails = 1
	d.bindingMu.Unlock()
	if _, err := d.agyTransport(context.Background(), finish); err == nil {
		t.Fatal("reused finished attempt succeeded")
	}
	// Verify two consecutive UNKNOWN finishes clear agySidecarSeen.
	d.bindingMu.Lock()
	d.agy[target.Native].flight = &agyFlight{id: "ctrl-2", attempt: "att-2", sidecarID: newer.SidecarID, control: true, started: true, deadline: time.Now().Add(time.Minute)}
	d.agySidecarID = newer.SidecarID
	d.agySidecarSeen = time.Now()
	d.agySidecarFails = 1
	d.bindingMu.Unlock()
	finish.ID, finish.Attempt = "ctrl-2", "att-2"
	if _, err := d.agyTransport(context.Background(), finish); err != nil {
		t.Fatalf("second finish err=%v", err)
	}
	d.bindingMu.Lock()
	evicted := d.agySidecarSeen.IsZero()
	d.bindingMu.Unlock()
	if !evicted {
		t.Fatal("two consecutive UNKNOWN results did not clear the sidecar lease")
	}
}

func sendAGYRestartSignal(t *testing.T, d *teamDispatch, r team.Request, state string, call func(*teamDispatch, team.Request) team.Response) {
	t.Helper()
	r.Op, r.State = "agy-event", state
	r.EventAt = time.Now().UnixNano()
	if e := d.agy[r.Native]; e != nil && r.EventAt <= e.eventAt {
		for r.EventAt <= e.eventAt {
			time.Sleep(time.Microsecond)
			r.EventAt = time.Now().UnixNano()
		}
	}
	if r.EventAt > time.Now().UnixNano() {
		t.Fatal("test activity timestamp is in the future")
	}
	if got := call(d, r); got.State != "RECORDED" {
		t.Fatalf("%s signal state: %s", state, got.State)
	}
}
