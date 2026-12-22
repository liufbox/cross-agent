//go:build windows

package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlink/internal/team"
)

func agyBackgroundFixture(t *testing.T) (*teamDispatch, team.Request, team.Request) {
	t.Helper()
	d, _, target, sent := agyReleaseFixture(t)
	e := d.agy[target.Native]
	e.idleAt = time.Time{}
	e.busy = true
	// Keep default off inside this fixture until each test records background
	// evidence and explicitly toggles ON, matching the original HINT test flow.
	e.busyNotifyExplicit = true
	e.busyNotifyOff = true
	return d, target, sent
}

func agyBackgroundEvent(t *testing.T, d *teamDispatch, target team.Request, state, reason string, pre bool) team.Response {
	t.Helper()
	e := d.agy[target.Native]
	at := time.Now().UnixNano()
	for at <= e.eventAt {
		time.Sleep(time.Millisecond)
		at = time.Now().UnixNano()
	}
	out, err := d.handle(context.Background(), team.Request{Op: "agy-event", Platform: target.Platform, Native: target.Native, Secret: target.Secret, State: state, Reason: reason, BusyNotify: pre, EventAt: at})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func agyBackgroundEvidence(t *testing.T, d *teamDispatch, target team.Request) {
	t.Helper()
	agyBackgroundEvent(t, d, target, "BUSY", "", true)
	out := agyBackgroundEvent(t, d, target, "BUSY", agyBackgroundStopReason, false)
	if out.BusyNoticeID != "" || !d.agy[target.Native].backgroundStop {
		t.Fatalf("background Stop was not recorded separately: %+v", out)
	}
}

func agyBackgroundEnable(t *testing.T, d *teamDispatch, target team.Request, state string) {
	t.Helper()
	out, err := d.handle(context.Background(), team.Request{Op: "busy-notify", Platform: target.Platform, Native: target.Native, Secret: target.Secret, State: state})
	if err != nil || out.State != state {
		t.Fatalf("busy-notify %s: %+v %v", state, out, err)
	}
}

func agyBackgroundCheck(target team.Request, hint team.Response) team.Request {
	return team.Request{Op: "agy-hint-check", Secret: "test-secret", Native: target.Native, ID: hint.ID, Attempt: hint.Attempt}
}

func TestAGYBackgroundStopEvidenceRequiresTrustedPre(t *testing.T) {
	t.Run("normal Stop false", func(t *testing.T) {
		d, target, sent := agyBackgroundFixture(t)
		agyBackgroundEvidence(t, d, target)
		agyBackgroundEnable(t, d, target, "ON")
		out, err := d.agyClaimWithHints(true)
		if err != nil || out.State != "HINT" || out.ID != sent.ID || out.Peer != target.Native || out.Attempt == "" {
			t.Fatalf("valid background hint=%+v err=%v", out, err)
		}
	})
	for _, test := range []struct {
		name string
		run  func(*testing.T, *teamDispatch, team.Request)
	}{
		{"no preceding root PreInvocation", func(t *testing.T, d *teamDispatch, target team.Request) {
			agyBackgroundEvent(t, d, target, "BUSY", agyBackgroundStopReason, false)
		}},
		{"foreground activity revokes evidence", func(t *testing.T, d *teamDispatch, target team.Request) {
			agyBackgroundEvidence(t, d, target)
			agyBackgroundEvent(t, d, target, "BUSY", "", true)
		}},
		{"ordinary BUSY is not evidence", func(t *testing.T, d *teamDispatch, target team.Request) {
			agyBackgroundEvent(t, d, target, "BUSY", "", false)
		}},
		{"expired PreInvocation", func(t *testing.T, d *teamDispatch, target team.Request) {
			agyBackgroundEvent(t, d, target, "BUSY", "", true)
			d.agy[target.Native].eventAt = time.Now().Add(-16 * time.Minute).UnixNano()
			agyBackgroundEvent(t, d, target, "BUSY", agyBackgroundStopReason, false)
		}},
		{"error Stop", func(t *testing.T, d *teamDispatch, target team.Request) {
			agyBackgroundEvent(t, d, target, "BUSY", "", true)
			agyBackgroundEvent(t, d, target, "UNKNOWN", "", false)
		}},
		{"normal idle revokes evidence", func(t *testing.T, d *teamDispatch, target team.Request) {
			agyBackgroundEvidence(t, d, target)
			agyBackgroundEvent(t, d, target, "IDLE", "", false)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			d, target, _ := agyBackgroundFixture(t)
			test.run(t, d, target)
			if d.agy[target.Native].backgroundStop {
				t.Fatal("rejected event retained background evidence")
			}
			agyBackgroundEnable(t, d, target, "ON")
			out, err := d.agyClaimWithHints(true)
			if test.name == "normal idle revokes evidence" {
				if err != nil || out.State != "CLAIMED" || out.ID == "" {
					t.Fatalf("idle fallback did not retain ordinary delivery: %+v %v", out, err)
				}
			} else if err != nil || out.ID != "" {
				t.Fatalf("rejected evidence produced dispatch=%+v err=%v", out, err)
			}
		})
	}
	t.Run("stale event invalidates evidence", func(t *testing.T) {
		d, target, _ := agyBackgroundFixture(t)
		agyBackgroundEvidence(t, d, target)
		e := d.agy[target.Native]
		_, err := d.handle(context.Background(), team.Request{Op: "agy-event", Platform: target.Platform, Native: target.Native, Secret: target.Secret, State: "BUSY", Reason: agyBackgroundStopReason, EventAt: e.eventAt})
		if err == nil || e.backgroundStop || e.hint != nil {
			t.Fatalf("stale event retained evidence: %+v err=%v", e, err)
		}
	})
}

func TestAGYBackgroundSingleHintSameIDAndGuardedImmediatePull(t *testing.T) {
	d, target, sent := agyBackgroundFixture(t)
	agyBackgroundEvidence(t, d, target)
	agyBackgroundEnable(t, d, target, "ON")
	if old, err := d.agyClaimWithHints(false); err != nil || old.ID != "" {
		t.Fatalf("old Sidecar received a hint: %+v %v", old, err)
	}
	hint, err := d.agyClaimWithHints(true)
	if err != nil || hint.State != "HINT" || hint.ID != sent.ID || len(hint.Messages) != 0 || hint.Challenge != "" {
		t.Fatalf("hint=%+v err=%v", hint, err)
	}
	guard, acquired, err := tryAGYHintGuard(d.home, target.Native)
	if err != nil || !acquired || guard == nil {
		t.Fatalf("actual hint guard: acquired=%v err=%v", acquired, err)
	}
	defer guard.close()
	check, err := d.handle(context.Background(), agyBackgroundCheck(target, hint))
	if err != nil || check.State != "START" {
		t.Fatalf("hint check=%+v err=%v", check, err)
	}
	e := d.agy[target.Native]
	if e.busyNoticeID != sent.ID || e.busyPullID != sent.ID || e.flight != nil {
		t.Fatalf("hint consumed a business flight or wrong ID: %+v", e)
	}
	if id, state, err := d.s.AGYQueueHead(context.Background(), e.member.ID); err != nil || id != sent.ID || state != "QUEUED" {
		t.Fatalf("hint changed receipt state: id=%q state=%q err=%v", id, state, err)
	}
	if _, err := d.handle(context.Background(), agyBackgroundCheck(target, hint)); err == nil {
		t.Fatal("duplicate hint callback started twice")
	}
	e.idleAt = time.Now()
	if ordinary, err := d.agyClaim(); err != nil || ordinary.ID != "" {
		t.Fatalf("ordinary dispatch crossed active hint guard: %+v %v", ordinary, err)
	}
	e.idleAt = time.Time{}
	if claimGuard, ok, err := tryAGYClaimGuard(d.home, target.Native); err != nil || !ok {
		t.Fatalf("hint guard blocked the independent pull guard: ok=%v err=%v", ok, err)
	} else {
		claimGuard.close()
	}
	pull := team.Request{Op: "pull-id", Platform: target.Platform, Native: target.Native, Secret: target.Secret, ID: sent.ID}
	type pullResult struct {
		out team.Response
		err error
	}
	result := make(chan pullResult, 1)
	go func() {
		out, err := d.handle(context.Background(), pull)
		result <- pullResult{out, err}
	}()
	select {
	case got := <-result:
		if got.err != nil || got.out.State != "ATTEMPTED" || got.out.ID != sent.ID || len(got.out.Messages) != 0 {
			t.Fatalf("pull during native callback=%+v err=%v", got.out, got.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("same-ID pull blocked behind the native hint callback")
	}
	if e.busyPullID != "" {
		t.Fatal("successful same-ID pull retained replay eligibility")
	}
	if late, err := d.handle(context.Background(), pull); err != nil || late.State != "BLOCKED" || late.ID != "" {
		t.Fatalf("late same-ID pull=%+v err=%v", late, err)
	}
	guard.close()
	if again, err := d.agyClaimWithHints(true); err != nil || again.ID != "" {
		t.Fatalf("sent or uncertain hint was emitted again: %+v %v", again, err)
	}
}

func TestAGYBackgroundSuccessfulPullInvalidatesRootEvidence(t *testing.T) {
	pulledNext := func(t *testing.T) (*teamDispatch, team.Request, team.Response) {
		t.Helper()
		d, target, sent := agyBackgroundFixture(t)
		agyBackgroundEvidence(t, d, target)
		agyBackgroundEnable(t, d, target, "ON")
		hint, err := d.agyClaimWithHints(true)
		if err != nil || hint.State != "HINT" {
			t.Fatalf("initial hint=%+v err=%v", hint, err)
		}
		if out, err := d.handle(context.Background(), agyBackgroundCheck(target, hint)); err != nil || out.State != "START" {
			t.Fatalf("initial hint check=%+v err=%v", out, err)
		}
		secondRequest := team.Request{Op: "send", Platform: "codex", Native: "release-master", Secret: "a-secret", Project: target.Project,
			Target: "@worker", Route: "agy_sidecar", Query: d.agy[target.Native].member.ID, Text: "second payload"}
		secondRequest.ID, err = newTeamMessageID()
		if err != nil {
			t.Fatal(err)
		}
		second, err := d.handle(context.Background(), secondRequest)
		if err != nil || second.ID == "" || second.ID == sent.ID {
			t.Fatalf("second message=%+v err=%v", second, err)
		}
		// The original root evidence is fourteen minutes old when the pull succeeds.
		d.agy[target.Native].eventAt = time.Now().Add(-14 * time.Minute).UnixNano()
		pull := team.Request{Op: "pull-id", Platform: target.Platform, Native: target.Native, Secret: target.Secret, ID: sent.ID}
		if out, err := d.handle(context.Background(), pull); err != nil || out.State != "ATTEMPTED" || out.ID != sent.ID {
			t.Fatalf("conditional pull=%+v err=%v", out, err)
		}
		for _, operation := range []string{"inbox", "ack", "consume"} {
			receipt := team.Request{Op: operation, Platform: target.Platform, Native: target.Native, Secret: target.Secret, Project: target.Project, ID: sent.ID}
			if out, err := d.handle(context.Background(), receipt); err != nil {
				t.Fatalf("%s after pull=%+v err=%v", operation, out, err)
			}
		}
		if id, state, err := d.s.AGYQueueHead(context.Background(), d.agy[target.Native].member.ID); err != nil || id != second.ID || state != "QUEUED" {
			t.Fatalf("next queue head=%q state=%q err=%v", id, state, err)
		}
		return d, target, second
	}

	t.Run("next queue head cannot reuse pulled Stop", func(t *testing.T) {
		d, target, second := pulledNext(t)
		if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
			t.Fatalf("next head reused evidence from before pull: %+v err=%v", out, err)
		}
		e := d.agy[target.Native]
		if e.rootPre || e.backgroundStop {
			t.Fatalf("successful pull retained root evidence: %+v", e)
		}
		// Positive control: record a genuinely new root PreInvocation and Stop while
		// OFF so the existing Hook does not consume the number, then enable the Sidecar.
		agyBackgroundEnable(t, d, target, "OFF")
		agyBackgroundEvidence(t, d, target)
		agyBackgroundEnable(t, d, target, "ON")
		if out, err := d.agyClaimWithHints(true); err != nil || out.State != "HINT" || out.ID != second.ID {
			t.Fatalf("fresh evidence did not hint next head: %+v err=%v", out, err)
		}
	})

	t.Run("pull timestamp cannot refresh sixteen minute PreInvocation", func(t *testing.T) {
		d, target, second := pulledNext(t)
		e := d.agy[target.Native]
		// Two more minutes elapsed after the pull; the original PreInvocation is now
		// sixteen minutes old even though the pull-refreshed event is only two minutes old.
		e.eventAt = time.Now().Add(-2 * time.Minute).UnixNano()
		agyBackgroundEvent(t, d, target, "BUSY", agyBackgroundStopReason, false)
		if e.backgroundStop {
			t.Fatal("Stop without a new PreInvocation reused evidence from before pull")
		}
		if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
			t.Fatalf("expired original PreInvocation hinted %q: %+v err=%v", second.ID, out, err)
		}
	})
}

func TestAGYBackgroundCancellationLifecycleAndFinalChecks(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T, *teamDispatch, team.Request) *teamDispatch
	}{
		{"new activity", func(t *testing.T, d *teamDispatch, target team.Request) *teamDispatch {
			agyBackgroundEvent(t, d, target, "BUSY", "", false)
			return d
		}},
		{"disabled", func(t *testing.T, d *teamDispatch, target team.Request) *teamDispatch {
			agyBackgroundEnable(t, d, target, "OFF")
			return d
		}},
		{"restart", func(t *testing.T, d *teamDispatch, target team.Request) *teamDispatch {
			return newTeamDispatch(d.home, d.s)
		}},
		{"rebind", func(t *testing.T, d *teamDispatch, target team.Request) *teamDispatch {
			_, err := d.handle(context.Background(), team.Request{Op: "join", Platform: target.Platform, Native: target.Native, Secret: target.Secret, Alias: "worker", Project: target.Project})
			if err != nil {
				t.Fatal(err)
			}
			return d
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			d, target, sent := agyBackgroundFixture(t)
			agyBackgroundEvidence(t, d, target)
			agyBackgroundEnable(t, d, target, "ON")
			hint, err := d.agyClaimWithHints(true)
			if err != nil || hint.State != "HINT" {
				t.Fatal(hint, err)
			}
			current := test.run(t, d, target)
			if _, err := current.handle(context.Background(), agyBackgroundCheck(target, hint)); err == nil {
				t.Fatal("invalidated unstarted hint was authorized")
			}
			if e := d.agy[target.Native]; e != nil && (e.busyNoticeID == sent.ID || e.busyPullID == sent.ID) {
				t.Fatalf("pre-send cancellation consumed the number: %+v", e)
			}
		})
	}
	t.Run("durable exit", func(t *testing.T) {
		d, target, _ := agyBackgroundFixture(t)
		agyBackgroundEvidence(t, d, target)
		agyBackgroundEnable(t, d, target, "ON")
		hint, err := d.agyClaimWithHints(true)
		if err != nil || hint.State != "HINT" {
			t.Fatal(hint, err)
		}
		identity := team.Request{Op: "leave", Platform: target.Platform, Native: target.Native, Secret: target.Secret}
		preview, err := d.handle(context.Background(), identity)
		if err != nil {
			t.Fatal(err)
		}
		identity.Project, identity.ID, identity.State, identity.Limit = target.Project, d.agy[target.Native].member.ID, "transfer", int(preview.Version)
		if out, err := d.handle(context.Background(), identity); err != nil || out.State != "LEFT" || d.agy[target.Native] != nil {
			t.Fatalf("exit=%+v err=%v endpoint=%+v", out, err, d.agy[target.Native])
		}
		if _, err := d.handle(context.Background(), agyBackgroundCheck(target, hint)); err == nil {
			t.Fatal("exited binding authorized its old hint")
		}
		if again, err := d.agyClaimWithHints(true); err != nil || again.ID != "" {
			t.Fatalf("exit selected another hint: %+v %v", again, err)
		}
	})
	t.Run("durable HANDOFF", func(t *testing.T) {
		d, target, sent := agyBackgroundFixture(t)
		agyBackgroundEvidence(t, d, target)
		agyBackgroundEnable(t, d, target, "ON")
		hint, err := d.agyClaimWithHints(true)
		if err != nil || hint.State != "HINT" {
			t.Fatal(hint, err)
		}
		identity := team.Request{Op: "leave", Platform: target.Platform, Native: target.Native, Secret: target.Secret}
		preview, err := d.handle(context.Background(), identity)
		if err != nil {
			t.Fatal(err)
		}
		identity.Project, identity.ID, identity.State, identity.Limit = target.Project, d.agy[target.Native].member.ID, "begin", int(preview.Version)
		if out, err := d.handle(context.Background(), identity); err != nil || out.State != "HANDOFF" {
			t.Fatalf("begin HANDOFF=%+v %v", out, err)
		}
		out, err := d.handle(context.Background(), agyBackgroundCheck(target, hint))
		if err != nil || out.State != "CANCELLED" || d.agy[target.Native].busyNoticeID == sent.ID {
			t.Fatalf("HANDOFF hint=%+v err=%v", out, err)
		}
		if again, err := d.agyClaimWithHints(true); err != nil || again.ID != "" {
			t.Fatalf("HANDOFF selected another hint: %+v %v", again, err)
		}
	})
	for _, test := range []struct {
		name string
		run  func(*testing.T, *teamDispatch, team.Request)
	}{
		{"ordinary flight", func(t *testing.T, d *teamDispatch, target team.Request) {
			d.agy[target.Native].flight = &agyFlight{deadline: time.Now().Add(time.Minute)}
		}},
		{"ordinary native guard", func(t *testing.T, d *teamDispatch, target team.Request) {
			guard, ok, err := tryAGYClaimGuard(d.home, target.Native)
			if err != nil || !ok {
				t.Fatal(err)
			}
			t.Cleanup(guard.close)
		}},
		{"expired evidence", func(t *testing.T, d *teamDispatch, target team.Request) {
			e := d.agy[target.Native]
			e.eventAt = time.Now().Add(-16 * time.Minute).UnixNano()
			e.hint.eventAt = e.eventAt
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			d, target, sent := agyBackgroundFixture(t)
			agyBackgroundEvidence(t, d, target)
			agyBackgroundEnable(t, d, target, "ON")
			hint, err := d.agyClaimWithHints(true)
			if err != nil {
				t.Fatal(err)
			}
			test.run(t, d, target)
			out, err := d.handle(context.Background(), agyBackgroundCheck(target, hint))
			if err != nil || out.State != "CANCELLED" || d.agy[target.Native].busyNoticeID == sent.ID || d.agy[target.Native].busyPullID == sent.ID {
				t.Fatalf("final guard check=%+v err=%v endpoint=%+v", out, err, d.agy[target.Native])
			}
		})
	}
}

func TestAGYBackgroundOrdinaryPriorityAndOldCombinations(t *testing.T) {
	for _, capability := range []string{"", agyHintCapability} {
		d, target, sent := agyBackgroundFixture(t)
		agyBackgroundEvidence(t, d, target)
		agyBackgroundEnable(t, d, target, "ON")
		d.agy[target.Native].idleAt = time.Now()
		out, err := d.agyTransport(context.Background(), team.Request{Op: "agy-wait", Secret: "test-secret", State: capability})
		if err != nil || out.State != "CLAIMED" || out.ID != sent.ID || out.Peer != target.Native {
			t.Fatalf("capability %q ordinary claim=%+v err=%v", capability, out, err)
		}
	}

	home := t.TempDir()
	oldCall := teamCallCLI
	t.Cleanup(func() { teamCallCLI = oldCall })
	calls := 0
	teamCallCLI = func(_ context.Context, _ string, r team.Request) (team.Response, error) {
		calls++
		switch r.Op {
		case "agy-wait":
			if r.State != agyHintCapability {
				t.Fatalf("new Sidecar did not declare capability: %+v", r)
			}
			return team.Response{State: "CLAIMED", ID: "123e4567-e89b-42d3-a456-426614174092", Attempt: "ordinary-attempt", Peer: agyDeliveryTestNative}, nil
		case "agy-check":
			if _, ok, err := tryAGYGuard(home, r.Native); err != nil || ok {
				t.Fatalf("ordinary CLAIMED lost its original guard: ok=%v err=%v", ok, err)
			}
			return team.Response{State: "CANCELLED"}, nil
		default:
			t.Fatalf("unexpected old-service operation %s", r.Op)
			return team.Response{}, nil
		}
	}
	if err := agyDelivery(context.Background(), home, "test-secret", filepath.Join(home, "agentlink.exe"), "unused"); err != nil || calls != 2 {
		t.Fatalf("new Sidecar could not consume old CLAIMED: calls=%d err=%v", calls, err)
	}
}

func TestAGYBackgroundOrdinaryFinalCheckYieldsToHintGuard(t *testing.T) {
	d, target, sent := agyBackgroundFixture(t)
	d.agy[target.Native].idleAt = time.Now()
	claim, err := d.agyClaim()
	if err != nil || claim.State != "CLAIMED" || claim.ID != sent.ID {
		t.Fatalf("ordinary claim=%+v err=%v", claim, err)
	}
	guard, acquired, err := tryAGYHintGuard(d.home, target.Native)
	if err != nil || !acquired {
		t.Fatalf("hint guard: acquired=%v err=%v", acquired, err)
	}
	defer guard.close()
	check, err := d.handle(context.Background(), team.Request{Op: "agy-check", Secret: "test-secret", Native: target.Native, ID: claim.ID, Attempt: claim.Attempt})
	if err != nil || check.State != "CANCELLED" || d.agy[target.Native].flight != nil {
		t.Fatalf("ordinary final check crossed hint guard: %+v err=%v", check, err)
	}
	if id, state, err := d.s.AGYQueueHead(context.Background(), d.agy[target.Native].member.ID); err != nil || id != sent.ID || state != "QUEUED" {
		t.Fatalf("cancelled ordinary flight was not restored: id=%q state=%q err=%v", id, state, err)
	}
}

func TestAGYBackgroundHookDedupAndNativeEventDecoding(t *testing.T) {
	d, target, sent := agyBackgroundFixture(t)
	agyBackgroundEnable(t, d, target, "ON")
	pre := agyBackgroundEvent(t, d, target, "BUSY", "", true)
	if pre.BusyNoticeID != sent.ID || d.agy[target.Native].busyNoticeID != sent.ID {
		t.Fatalf("existing Hook notice changed: %+v", pre)
	}
	agyBackgroundEvent(t, d, target, "BUSY", agyBackgroundStopReason, false)
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("Hook and Sidecar did not share dedup: %+v %v", out, err)
	}
	if duplicate := agyBackgroundEvent(t, d, target, "BUSY", "", true); duplicate.BusyNoticeID != "" {
		t.Fatalf("duplicate Hook emitted a second notice: %+v", duplicate)
	}
	pull := team.Request{Op: "pull-id", Platform: target.Platform, Native: target.Native, Secret: target.Secret, ID: sent.ID}
	if out, err := d.handle(context.Background(), pull); err != nil || out.State != "ATTEMPTED" {
		t.Fatalf("existing Hook conditional pull regressed: %+v %v", out, err)
	}

	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	credentialPath, err := teamCredentialPath(home, target.Platform, target.Native)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(credentialPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialPath, []byte(`{"secret":"`+target.Secret+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	oldCall := teamCallCLI
	t.Cleanup(func() { teamCallCLI = oldCall })
	calls := 0
	teamCallCLI = func(_ context.Context, _ string, r team.Request) (team.Response, error) {
		calls++
		if r.Op != "agy-event" || r.State != "BUSY" || r.Reason != agyBackgroundStopReason || r.BusyNotify {
			t.Fatalf("decoded background Stop request=%+v", r)
		}
		return team.Response{State: "RECORDED"}, nil
	}
	var output bytes.Buffer
	cli := command{stdout: &output}
	input := `{"hookEventName":"Stop","conversationId":"` + target.Native + `","rootConversationId":"` + target.Native + `","fullyIdle":false,"terminationReason":"NO_TOOL_CALL"}`
	if err := cli.agyEvent(context.Background(), strings.NewReader(input)); err != nil || output.String() != "{\"decision\":\"stop\"}\n" || calls != 1 {
		t.Fatalf("Stop injected or failed: output=%q calls=%d err=%v", output.String(), calls, err)
	}
	output.Reset()
	child := `{"hookEventName":"Stop","conversationId":"123e4567-e89b-42d3-a456-426614174198","rootConversationId":"` + target.Native + `","fullyIdle":false,"terminationReason":"NO_TOOL_CALL"}`
	if err := cli.agyEvent(context.Background(), strings.NewReader(child)); err != nil || output.String() != "{\"decision\":\"stop\"}\n" || calls != 1 {
		t.Fatalf("subagent reached Team: output=%q calls=%d err=%v", output.String(), calls, err)
	}
}

func TestAGYBackgroundFailureThenIdleFallback(t *testing.T) {
	d, target, sent := agyBackgroundFixture(t)
	agyBackgroundEvidence(t, d, target)
	agyBackgroundEnable(t, d, target, "ON")
	hint, err := d.agyClaimWithHints(true)
	if err != nil {
		t.Fatal(err)
	}
	guard, acquired, err := tryAGYHintGuard(d.home, target.Native)
	if err != nil || !acquired {
		t.Fatal(err)
	}
	if out, err := d.handle(context.Background(), agyBackgroundCheck(target, hint)); err != nil || out.State != "START" {
		t.Fatal(out, err)
	}
	// Simulate a lost native result: no pull, no finish and no state transition.
	guard.close()
	if id, state, err := d.s.AGYQueueHead(context.Background(), d.agy[target.Native].member.ID); err != nil || id != sent.ID || state != "QUEUED" {
		t.Fatalf("failed hint changed business state: %q %q %v", id, state, err)
	}
	agyBackgroundEvent(t, d, target, "IDLE", "", false)
	out, err := d.agyClaim()
	if err != nil || out.State != "CLAIMED" || out.ID != sent.ID {
		t.Fatalf("idle fallback after failed hint=%+v err=%v", out, err)
	}
}

func TestAGYBackgroundConcurrentFinalCheckAndPointer(t *testing.T) {
	d, target, sent := agyBackgroundFixture(t)
	agyBackgroundEvidence(t, d, target)
	agyBackgroundEnable(t, d, target, "ON")
	hint, err := d.agyClaimWithHints(true)
	if err != nil {
		t.Fatal(err)
	}
	const contenders = 8
	var wait sync.WaitGroup
	starts := make(chan int, contenders)
	for i := 0; i < contenders; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			out, err := d.handle(context.Background(), agyBackgroundCheck(target, hint))
			if err == nil && out.State == "START" {
				starts <- 1
			} else {
				starts <- 0
			}
		}()
	}
	wait.Wait()
	close(starts)
	total := 0
	for started := range starts {
		total += started
	}
	if total != 1 || d.agy[target.Native].busyNoticeID != sent.ID || d.agy[target.Native].busyPullID != sent.ID {
		t.Fatalf("concurrent final checks started %d times", total)
	}
	pointer, err := agyPullPointer(filepath.Join(t.TempDir(), "path with 'space", "agentlink.exe"), sent.ID)
	if err != nil || strings.ContainsAny(pointer, "\r\n") || !strings.HasSuffix(pointer, " team pull --id "+sent.ID) || strings.Contains(pointer, "inbox") || strings.Contains(pointer, "payload") || strings.Contains(pointer, "challenge") || !strings.Contains(pointer, "''space") {
		t.Fatalf("unsafe hint pointer %q err=%v", pointer, err)
	}
}

func TestAGYColdStartHintAfter60sSingleShot(t *testing.T) {
	d, _, target, sent := agyReleaseFixture(t)
	// Simulate service restart where endpoint has no lifecycle event recorded.
	delete(d.agy, target.Native)
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("fresh QUEUED (<60s) must not trigger cold-start hint: %+v err=%v", out, err)
	}
	// Age message beyond 60s and confirm default-ON triggers exactly one HINT.
	rawDB, err := sql.Open("sqlite", filepath.Join(d.home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`UPDATE mail_messages SET created_at=? WHERE id=?`, time.Now().Add(-70*time.Second).Unix(), sent.ID); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTLINK_AGY_BUSY_NOTIFY", "0")
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("env-disabled cold-start emitted hint: %+v err=%v", out, err)
	}
	t.Setenv("AGENTLINK_AGY_BUSY_NOTIFY", "")
	hint, err := d.agyClaimWithHints(true)
	if err != nil || hint.State != "HINT" || hint.ID != sent.ID || hint.Peer != target.Native {
		t.Fatalf("cold-start hint=%+v err=%v", hint, err)
	}
	e := d.agy[target.Native]
	if e == nil || e.eventAt != 0 || !e.idleAt.IsZero() || e.busy {
		t.Fatalf("cold-start fabricated presence: %+v", e)
	}
	check, err := d.handle(context.Background(), agyBackgroundCheck(target, hint))
	if err != nil || check.State != "START" {
		t.Fatalf("cold-start check=%+v err=%v", check, err)
	}
	if again, err := d.agyClaimWithHints(true); err != nil || again.ID != "" {
		t.Fatalf("cold-start hint repeated for same ID: %+v err=%v", again, err)
	}
	pull := team.Request{Op: "pull-id", Platform: target.Platform, Native: target.Native, Secret: target.Secret, ID: sent.ID}
	if out, err := d.handle(context.Background(), pull); err != nil || out.State != "ATTEMPTED" || out.ID != sent.ID {
		t.Fatalf("conditional pull after cold-start hint=%+v err=%v", out, err)
	}
}

func TestAGYStaleBusyOver15mAllowsSingleHintAndSkipsRestore(t *testing.T) {
	d, _, target, sent := agyReleaseFixture(t)
	rawDB, err := sql.Open("sqlite", filepath.Join(d.home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`UPDATE mail_messages SET created_at=? WHERE id=?`, time.Now().Add(-70*time.Second).Unix(), sent.ID); err != nil {
		t.Fatal(err)
	}
	// Active BUSY (< 15m) must suppress the 60s fallback hint.
	e := d.agy[target.Native]
	e.idleAt = time.Time{}
	e.busy = true
	e.eventAt = time.Now().Add(-14 * time.Minute).UnixNano()
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("active BUSY (<15m) emitted fallback hint: %+v err=%v", out, err)
	}
	// Stale BUSY (> 15m) must not be restored on restart.
	e.eventAt = time.Now().Add(-16 * time.Minute).UnixNano()
	d.bindingMu.Lock()
	d.saveAGYIdleStateLocked()
	d.bindingMu.Unlock()
	restarted := newTeamDispatch(d.home, d.s)
	if restored := restarted.agy[target.Native]; restored != nil && restored.busy {
		t.Fatalf("stale BUSY (>15m) was restored across restart: %+v", restored)
	}
	// In-memory stale BUSY (> 15m) allows one bounded HINT without fabricating IDLE.
	hint, err := d.agyClaimWithHints(true)
	if err != nil || hint.State != "HINT" || hint.ID != sent.ID || hint.Peer != target.Native {
		t.Fatalf("stale BUSY hint=%+v err=%v", hint, err)
	}
	if !e.idleAt.IsZero() {
		t.Fatalf("stale BUSY hint fabricated IDLE: %+v", e)
	}
	check, err := d.handle(context.Background(), agyBackgroundCheck(target, hint))
	if err != nil || check.State != "START" {
		t.Fatalf("stale BUSY hint check=%+v err=%v", check, err)
	}
	if again, err := d.agyClaimWithHints(true); err != nil || again.ID != "" {
		t.Fatalf("stale BUSY hint repeated for same ID: %+v err=%v", again, err)
	}
}

func TestAGYBusyNoticeCooldownAllowsRenotifyAndBackgroundHintAfter180s(t *testing.T) {
	d, target, first := agyBackgroundFixture(t)
	e := d.agy[target.Native]
	agyBackgroundEnable(t, d, target, "ON")
	secondReq := team.Request{
		Op: "send", Platform: "codex", Native: "release-master", Secret: "a-secret", Project: target.Project,
		Target: "@worker", Route: "agy_sidecar", Query: e.member.ID, Text: "second payload",
	}
	var err error
	secondReq.ID, err = newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	if second, err := d.handle(context.Background(), secondReq); err != nil || second.ID == "" {
		t.Fatalf("second send=%+v err=%v", second, err)
	}

	pre := agyBackgroundEvent(t, d, target, "BUSY", "", true)
	if pre.BusyNoticeID != first.ID || pre.QueuedRemaining != 2 {
		t.Fatalf("initial PreInvocation=%+v want notice=%s queued=2", pre, first.ID)
	}
	if dup := agyBackgroundEvent(t, d, target, "BUSY", "", true); dup.BusyNoticeID != "" {
		t.Fatalf("duplicate PreInvocation within cooldown emitted=%+v", dup)
	}
	agyBackgroundEvent(t, d, target, "BUSY", agyBackgroundStopReason, false)
	if earlyHint, err := d.agyClaimWithHints(true); err != nil || earlyHint.ID != "" {
		t.Fatalf("background Stop within cooldown emitted=%+v err=%v", earlyHint, err)
	}

	// Expire the notice cooldown: Stop(fullyIdle=false) must now emit a HINT.
	e.busyNoticeAt = time.Now().Add(-agyBusyNoticeCooldown - time.Second)
	hint, err := d.agyClaimWithHints(true)
	if err != nil || hint.State != "HINT" || hint.ID != first.ID {
		t.Fatalf("background HINT after cooldown=%+v err=%v", hint, err)
	}
	if check, err := d.handle(context.Background(), agyBackgroundCheck(target, hint)); err != nil || check.State != "START" {
		t.Fatalf("background hint check after cooldown=%+v err=%v", check, err)
	}

	// Expire cooldown again: PreInvocation must be able to re-remind with count=2.
	e.busyNoticeAt = time.Now().Add(-agyBusyNoticeCooldown - time.Second)
	rePre := agyBackgroundEvent(t, d, target, "BUSY", "", true)
	if rePre.BusyNoticeID != first.ID || rePre.QueuedRemaining != 2 {
		t.Fatalf("re-notify PreInvocation after cooldown=%+v want notice=%s queued=2", rePre, first.ID)
	}

	// Pulling head clears notice dedup and reports remaining=1.
	pulled, err := d.handle(context.Background(), team.Request{Op: "pull-id", Platform: target.Platform, Native: target.Native, Secret: target.Secret, ID: first.ID})
	if err != nil || pulled.State != "ATTEMPTED" || pulled.ID != first.ID || pulled.QueuedRemaining != 1 {
		t.Fatalf("pull after re-notify=%+v err=%v", pulled, err)
	}
	if e.busyNoticeID != "" || !e.busyNoticeAt.IsZero() {
		t.Fatalf("pull did not clear busyNotice state: id=%q at=%v", e.busyNoticeID, e.busyNoticeAt)
	}
}

func TestAGYExpiredBackgroundStopFallsThroughToColdStartHint(t *testing.T) {
	d, target, sent := agyBackgroundFixture(t)
	agyBackgroundEvidence(t, d, target)
	agyBackgroundEnable(t, d, target, "ON")
	e := d.agy[target.Native]
	if !e.backgroundStop {
		t.Fatal("expected backgroundStop evidence to be recorded")
	}
	e.eventAt = time.Now().Add(-16 * time.Minute).UnixNano()
	rawDB, err := sql.Open("sqlite", filepath.Join(d.home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`UPDATE mail_messages SET created_at=? WHERE id=?`, time.Now().Add(-70*time.Second).Unix(), sent.ID); err != nil {
		t.Fatal(err)
	}
	hint, err := d.agyClaimWithHints(true)
	if err != nil || hint.State != "HINT" || hint.ID != sent.ID || hint.Peer != target.Native {
		t.Fatalf("expired backgroundStop did not fall through to cold-start HINT: %+v err=%v", hint, err)
	}
	if e.hint == nil || !e.hint.coldStart {
		t.Fatalf("expected coldStart HINT after backgroundStop expired: %+v", e.hint)
	}
	if !e.idleAt.IsZero() {
		t.Fatalf("cold-start fallback fabricated IDLE state: %+v", e)
	}
	check, err := d.handle(context.Background(), agyBackgroundCheck(target, hint))
	if err != nil || check.State != "START" {
		t.Fatalf("cold-start hint check after expired backgroundStop=%+v err=%v", check, err)
	}
}

func TestAGYPreInvocationNotifiesBlockingUnknownHeadAndWhoamiDoesNotFabricateBusy(t *testing.T) {
	d, _, target, first := agyReleaseFixture(t)
	e := d.agy[target.Native]
	e.idleAt = time.Time{}
	e.busy = true
	secondReq := team.Request{
		Op: "send", Platform: "codex", Native: "release-master", Secret: "a-secret", Project: target.Project,
		Target: "@worker", Route: "agy_sidecar", Query: e.member.ID, Text: "blocked payload",
	}
	var err error
	secondReq.ID, err = newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(context.Background(), secondReq); err != nil {
		t.Fatal(err)
	}
	rawDB, err := sql.Open("sqlite", filepath.Join(d.home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='AGY_CALL_UNKNOWN',claim_until=0 WHERE id=?`, first.ID); err != nil {
		t.Fatal(err)
	}

	pre := agyBackgroundEvent(t, d, target, "BUSY", "", true)
	if pre.UnknownID != first.ID || pre.QueuedRemaining != 1 || pre.BusyNoticeID != "" || e.busyPullID != "" {
		t.Fatalf("PreInvocation on UNKNOWN head=%+v busyPullID=%q", pre, e.busyPullID)
	}
	// Duplicate PreInvocation within 180s cooldown must not repeat the warning.
	dup := agyBackgroundEvent(t, d, target, "BUSY", "", true)
	if dup.UnknownID != "" || dup.BusyNoticeID != "" {
		t.Fatalf("duplicate PreInvocation on UNKNOWN head emitted=%+v", dup)
	}

	// Verify agyEvent injects the bounded systemMessage with status/inbox recovery commands.
	oldCall := teamCallCLI
	t.Cleanup(func() { teamCallCLI = oldCall })
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	credPath, err := teamCredentialPath(home, "antigravity", target.Native)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFile(credPath, []byte(`{"secret":"`+target.Secret+`"}`)); err != nil {
		t.Fatal(err)
	}
	teamCallCLI = func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		return team.Response{State: "RECORDED", UnknownID: first.ID, QueuedRemaining: 1}, nil
	}
	var hookOut bytes.Buffer
	cli := &command{stdout: &hookOut, stderr: &bytes.Buffer{}}
	preJSON := `{"HookEventName":"PreInvocation","ConversationID":"` + target.Native + `","RootConversationID":"` + target.Native + `"}`
	if err := cli.agyEvent(context.Background(), strings.NewReader(preJSON)); err != nil {
		t.Fatal(err)
	}
	out := hookOut.String()
	if !strings.Contains(out, "team status --id "+first.ID) || !strings.Contains(out, "team inbox --id "+first.ID) || !strings.Contains(out, "UNKNOWN") || strings.Contains(out, "blocked payload") {
		t.Fatalf("unexpected PreInvocation UNKNOWN hook output: %s", out)
	}

	// whoami on an untracked READY AGY member after restart must NOT fabricate 15m BUSY.
	delete(d.agy, target.Native)
	if _, err := d.handle(context.Background(), team.Request{Op: "whoami", Platform: target.Platform, Native: target.Native, Secret: target.Secret}); err != nil {
		t.Fatal(err)
	}
	restored := d.agy[target.Native]
	if restored == nil || restored.busy || restored.eventAt != 0 || !restored.idleAt.IsZero() {
		t.Fatalf("whoami fabricated presence on untracked READY AGY member: %+v", restored)
	}
}

func TestAGYIdleUnknownHeadBoundedRecovery(t *testing.T) {
	d, _, target, first := agyReleaseFixture(t)
	e := d.agy[target.Native]
	e.idleAt = time.Now().Add(-2 * time.Minute)
	e.busy = false
	rawDB, err := sql.Open("sqlite", filepath.Join(d.home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()

	now := time.Now().Unix()
	if _, err := rawDB.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='AGY_CALL_UNKNOWN',unknown_at=?,claim_until=0 WHERE id=?`, now-120, first.ID); err != nil {
		t.Fatal(err)
	}

	// 1. IDLE + UNKNOWN head with 0 QUEUED behind it must NOT emit a hint.
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("expected no hint with 0 queued behind UNKNOWN, got %+v err=%v", out, err)
	}

	// Enqueue one message behind the UNKNOWN head.
	secondReq := team.Request{
		Op: "send", Platform: "codex", Native: "release-master", Secret: "a-secret", Project: target.Project,
		Target: "@worker", Route: "agy_sidecar", Query: e.member.ID, Text: "blocked behind unknown",
	}
	secondReq.ID, err = newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(context.Background(), secondReq); err != nil {
		t.Fatal(err)
	}

	// 2. Within 60s grace after unknown_at -> must NOT emit hint.
	if _, err := rawDB.Exec(`UPDATE mail_messages SET unknown_at=? WHERE id=?`, now-10, first.ID); err != nil {
		t.Fatal(err)
	}
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("expected grace delay suppression, got %+v err=%v", out, err)
	}

	// Past grace delay, but within 180s busyNoticeActive cooldown -> must NOT emit hint.
	if _, err := rawDB.Exec(`UPDATE mail_messages SET unknown_at=? WHERE id=?`, now-120, first.ID); err != nil {
		t.Fatal(err)
	}
	e.busyNoticeID = first.ID
	e.busyNoticeAt = time.Now()
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("expected busyNotice cooldown suppression, got %+v err=%v", out, err)
	}
	e.busyNoticeID = ""
	e.busyNoticeAt = time.Time{}

	// 3. busy-notify OFF -> must NOT emit hint.
	e.busyNotifyExplicit = true
	e.busyNotifyOff = true
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("expected busy-notify OFF suppression, got %+v err=%v", out, err)
	}
	e.busyNotifyOff = false

	// 4. Eligible -> emits HINT with UnknownID == ID.
	hint, err := d.agyClaimWithHints(true)
	if err != nil || hint.State != "HINT" || hint.ID != first.ID || hint.UnknownID != first.ID || hint.Peer != target.Native {
		t.Fatalf("expected IDLE UNKNOWN HINT, got %+v err=%v", hint, err)
	}

	// Mismatched UnknownID must be rejected by agyHintDeliveryForSidecar.
	badHint := hint
	badHint.UnknownID = "00000000-0000-4000-8000-000000000000"
	if err := agyHintDeliveryForSidecar(context.Background(), d.home, "sec", `F:\agentlink.exe`, "agentapi", badHint, "", 0); err == nil {
		t.Fatal("agyHintDeliveryForSidecar accepted mismatched UnknownID")
	}

	// 5. Hint check grants START, increments count to 1, sets busyPullID & busyNotice, keeps idleAt intact.
	savedIdle := e.idleAt
	check, err := d.handle(context.Background(), agyBackgroundCheck(target, hint))
	if err != nil || check.State != "START" {
		t.Fatalf("expected START on idle unknown hint check, got %+v err=%v", check, err)
	}
	if e.idleUnknownHintID != first.ID || e.idleUnknownHintNum != 1 || e.busyPullID != first.ID || e.busyNoticeID != first.ID || !e.idleAt.Equal(savedIdle) {
		t.Fatalf("unexpected endpoint state after START: id=%q num=%d pull=%q notice=%q idleAt=%v", e.idleUnknownHintID, e.idleUnknownHintNum, e.busyPullID, e.busyNoticeID, e.idleAt)
	}

	// 6. Legacy sidecar pull-id on UNKNOWN head gets BLOCKED + clears busyPullID.
	pullResp, err := d.handle(context.Background(), team.Request{Op: "pull-id", Platform: target.Platform, Native: target.Native, Secret: target.Secret, ID: first.ID})
	if err != nil || pullResp.State != "BLOCKED" || pullResp.UnknownID != first.ID || pullResp.QueuedRemaining != 1 || e.busyPullID != "" {
		t.Fatalf("legacy pull-id on UNKNOWN head=%+v busyPullID=%q err=%v", pullResp, e.busyPullID, err)
	}

	// 7. Within 30m cooldown -> no 2nd hint.
	e.busyNoticeID = ""
	e.busyNoticeAt = time.Time{}
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("expected 30m cooldown suppression, got %+v err=%v", out, err)
	}

	// 8. After 30m cooldown -> 2nd hint emitted & eventAt advance cancels it.
	e.idleUnknownHintAt = time.Now().Add(-31 * time.Minute)
	hint2, err := d.agyClaimWithHints(true)
	if err != nil || hint2.State != "HINT" || hint2.UnknownID != first.ID {
		t.Fatalf("expected 2nd IDLE UNKNOWN HINT after cooldown, got %+v err=%v", hint2, err)
	}
	e.eventAt++
	cancelled, err := d.handle(context.Background(), agyBackgroundCheck(target, hint2))
	if err != nil || cancelled.State != "CANCELLED" {
		t.Fatalf("expected CANCELLED after eventAt advance, got %+v err=%v", cancelled, err)
	}

	// Re-claim 2nd hint cleanly and confirm START reaches cap=2.
	hint2b, err := d.agyClaimWithHints(true)
	if err != nil || hint2b.State != "HINT" || hint2b.UnknownID != first.ID {
		t.Fatalf("expected re-issued 2nd HINT, got %+v err=%v", hint2b, err)
	}
	check2, err := d.handle(context.Background(), agyBackgroundCheck(target, hint2b))
	if err != nil || check2.State != "START" || e.idleUnknownHintNum != 2 {
		t.Fatalf("expected 2nd START reaching cap=2, got %+v num=%d err=%v", check2, e.idleUnknownHintNum, err)
	}

	// 9. Even past 30m cooldown, cap=2 permanently suppresses further hints for this head ID.
	e.busyNoticeID = ""
	e.busyNoticeAt = time.Time{}
	e.idleUnknownHintAt = time.Now().Add(-2 * time.Hour)
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("expected cap=2 permanent suppression, got %+v err=%v", out, err)
	}

	// 10. agyJoined resets the idleUnknownHint counter.
	d.agyJoined(target.Native, e.member)
	if e.idleUnknownHintID != "" || e.idleUnknownHintNum != 0 || !e.idleUnknownHintAt.IsZero() {
		t.Fatalf("agyJoined did not reset idleUnknownHint state: id=%q num=%d at=%v", e.idleUnknownHintID, e.idleUnknownHintNum, e.idleUnknownHintAt)
	}
}
