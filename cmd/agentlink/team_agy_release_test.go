//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentlink/internal/team"
)

func agyReleaseFixture(t *testing.T) (*teamDispatch, team.Request, team.Request, team.Request) {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, agySidecarKey), []byte(`{"secret":"test-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	d := newTeamDispatch(home, st)
	a := team.Request{Platform: "codex", Native: "release-master", Secret: "a-secret", Alias: "lead", Op: "create", Project: "release-test"}
	made, err := d.s.Do(a)
	if err != nil {
		t.Fatal(err)
	}
	a.Project = made.Project
	a.Op, a.Challenge = "verify", made.Challenge
	if out, err := d.handle(context.Background(), a); err != nil || out.Self.State != "READY" {
		t.Fatalf("verify master: %+v %v", out, err)
	}
	a.Op, a.Challenge = "", ""
	b := team.Request{Platform: "antigravity", Native: "123e4567-e89b-42d3-a456-426614174111", Secret: "b-secret", Alias: "worker", Op: "join", Project: made.Project}
	if _, err := d.handle(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	d.agy[b.Native].idleAt = time.Now()
	control, err := d.agyClaim()
	if err != nil || control.ID == "" {
		t.Fatalf("claim control: %+v %v", control, err)
	}
	check := team.Request{Op: "agy-check", Secret: "test-secret", Native: b.Native, ID: control.ID, Attempt: control.Attempt}
	if out, err := d.handle(context.Background(), check); err != nil || out.State != "START" {
		t.Fatalf("control start: %+v %v", out, err)
	}
	b.Op, b.ID = "inbox", control.ID
	challenge, err := d.handle(context.Background(), b)
	if err != nil || challenge.Challenge == "" {
		t.Fatalf("read challenge: %+v %v", challenge, err)
	}
	b.Op, b.ID, b.Challenge = "verify", "", challenge.Challenge
	if out, err := d.handle(context.Background(), b); err != nil || out.Self.State != "READY" {
		t.Fatalf("verify: %+v %v", out, err)
	}
	ms := int64(1)
	check.Op, check.CallMS, check.State = "agy-finish", &ms, "ATTEMPTED"
	if _, err := d.handle(context.Background(), check); err != nil {
		t.Fatal(err)
	}
	a.Op, a.Target = "resolve", "@worker"
	route, err := d.handle(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	a.Op, a.Text, a.Route, a.Query = "send", "payload", route.Route, route.Target
	a.ID, err = newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	sent, err := d.handle(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	d.agy[b.Native].idleAt = time.Now()
	return d, a, b, team.Request{Op: "agy-wait", Secret: "test-secret", Native: b.Native, ID: sent.ID}
}

func TestAGYDeliveryBusyGuardReleasesOnceWithoutCallingAgentAPI(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, agySidecarKey), []byte(`{"secret":"test-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	guard, ok, err := tryAGYGuard(home, agyDeliveryTestNative)
	if err != nil || !ok {
		t.Fatalf("reserve competing guard: %v %v", ok, err)
	}
	defer guard.close()
	old := teamCallCLI
	t.Cleanup(func() { teamCallCLI = old })
	checks, releases := 0, 0
	teamCallCLI = func(_ context.Context, _ string, r team.Request) (team.Response, error) {
		switch r.Op {
		case "agy-wait":
			return team.Response{State: "CLAIMED", ID: "123e4567-e89b-42d3-a456-426614174098", Attempt: "123e4567-e89b-42d3-a456-426614174099", Peer: agyDeliveryTestNative}, nil
		case "agy-release":
			releases++
			if r.ID != "123e4567-e89b-42d3-a456-426614174098" || r.Attempt != "123e4567-e89b-42d3-a456-426614174099" || r.Native != agyDeliveryTestNative {
				t.Fatal("release identity mismatch")
			}
			return team.Response{State: "RELEASED", ID: r.ID, Attempt: r.Attempt, Peer: r.Native}, nil
		case "agy-check", "agy-finish":
			checks++
			return team.Response{}, errors.New("must not call after local guard conflict")
		default:
			t.Fatalf("unexpected op %s", r.Op)
			return team.Response{}, nil
		}
	}
	if err := agyDelivery(context.Background(), home, "test-secret", filepath.Join(home, "agentlink.exe"), filepath.Join(home, "missing-agentapi.exe")); err != nil {
		t.Fatalf("busy release was reported as delivery failure: %v", err)
	}
	if releases != 1 || checks != 0 {
		t.Fatalf("release calls=%d downstream calls=%d", releases, checks)
	}
}

func TestAGYDeliveryBusyReleaseResponseLossIsNotRetried(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, agySidecarKey), []byte(`{"secret":"test-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	guard, ok, err := tryAGYGuard(home, agyDeliveryTestNative)
	if err != nil || !ok {
		t.Fatalf("reserve competing guard: %v %v", ok, err)
	}
	defer guard.close()
	old := teamCallCLI
	t.Cleanup(func() { teamCallCLI = old })
	releases, downstream := 0, 0
	teamCallCLI = func(_ context.Context, _ string, r team.Request) (team.Response, error) {
		switch r.Op {
		case "agy-wait":
			return team.Response{State: "CLAIMED", ID: "123e4567-e89b-42d3-a456-426614174100", Attempt: "123e4567-e89b-42d3-a456-426614174101", Peer: agyDeliveryTestNative}, nil
		case "agy-release":
			releases++
			return team.Response{}, errors.New("simulated lost response")
		default:
			downstream++
			return team.Response{}, errors.New("must not continue after uncertain release")
		}
	}
	if err := agyDelivery(context.Background(), home, "test-secret", filepath.Join(home, "agentlink.exe"), "unused"); err == nil {
		t.Fatal("lost release response was accepted")
	}
	if releases != 1 || downstream != 0 {
		t.Fatalf("release calls=%d downstream calls=%d", releases, downstream)
	}
}

func TestAGYReleaseRequeuesSameIDAndRejectsOldOrStartedAttempt(t *testing.T) {
	d, _, b, _ := agyReleaseFixture(t)
	first, err := d.agyClaim()
	if err != nil || first.ID == "" {
		t.Fatalf("claim: %+v %v", first, err)
	}
	release := team.Request{Op: "agy-release", Secret: "test-secret", Native: b.Native, ID: first.ID, Attempt: first.Attempt}
	if _, err := d.handle(context.Background(), release); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, err := d.handle(context.Background(), release); err == nil {
		t.Fatal("old release was accepted twice")
	}
	d.agy[b.Native].idleAt = time.Now()
	second, err := d.agyClaim()
	if err != nil || second.ID != first.ID || second.Attempt == first.Attempt {
		t.Fatalf("reclaim changed id or reused attempt: first=%+v second=%+v err=%v", first, second, err)
	}
	grant := team.Request{Op: "agy-check", Secret: "test-secret", Native: b.Native, ID: second.ID, Attempt: second.Attempt}
	if out, err := d.handle(context.Background(), grant); err != nil || out.State != "START" {
		t.Fatalf("start: %+v %v", out, err)
	}
	startedRelease := team.Request{Op: "agy-release", Secret: "test-secret", Native: b.Native, ID: second.ID, Attempt: second.Attempt, State: "ATTEMPTED", CallMS: new(int64)}
	if _, err := d.handle(context.Background(), startedRelease); err == nil {
		t.Fatal("started attempt was released")
	}
	if e := d.agy[b.Native]; e == nil || e.flight == nil || !e.flight.started {
		t.Fatal("rejected release discarded the started flight")
	}
}

func TestAGYCheckAndReleaseAreMutuallyExclusive(t *testing.T) {
	d, _, b, _ := agyReleaseFixture(t)
	f, err := d.agyClaim()
	if err != nil {
		t.Fatal(err)
	}
	reqCheck := team.Request{Op: "agy-check", Secret: "test-secret", Native: b.Native, ID: f.ID, Attempt: f.Attempt}
	reqRelease := reqCheck
	reqRelease.Op = "agy-release"
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, r := range []team.Request{reqCheck, reqRelease} {
		r := r
		go func() { <-start; _, err := d.handle(context.Background(), r); results <- err }()
	}
	close(start)
	e1, e2 := <-results, <-results
	if (e1 == nil) == (e2 == nil) {
		t.Fatalf("expected exactly one of check/release to win, errors=%v / %v", e1, e2)
	}
}

func TestAGYDeliveryRejectsMismatchedReleaseEcho(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, agySidecarKey), []byte(`{"secret":"test-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	g, ok, err := tryAGYGuard(home, agyDeliveryTestNative)
	if err != nil || !ok {
		t.Fatalf("guard: %v %v", ok, err)
	}
	defer g.close()
	old := teamCallCLI
	t.Cleanup(func() { teamCallCLI = old })
	downstream := 0
	teamCallCLI = func(_ context.Context, _ string, r team.Request) (team.Response, error) {
		if r.Op == "agy-wait" {
			return team.Response{State: "CLAIMED", ID: "123e4567-e89b-42d3-a456-426614174120", Attempt: "123e4567-e89b-42d3-a456-426614174121", Peer: agyDeliveryTestNative}, nil
		}
		if r.Op == "agy-release" {
			return team.Response{State: "RELEASED", ID: r.ID, Attempt: "wrong", Peer: r.Native}, nil
		}
		downstream++
		return team.Response{}, errors.New("unexpected downstream request")
	}
	if err := agyDelivery(context.Background(), home, "test-secret", filepath.Join(home, "agentlink.exe"), "unused"); err == nil {
		t.Fatal("mismatched release echo accepted")
	}
	if downstream != 0 {
		t.Fatalf("downstream calls=%d", downstream)
	}
}

func TestAGYReleaseControlGetsFreshChallengeID(t *testing.T) {
	d, _, b, _ := agyReleaseFixture(t)
	const pendingNative = "123e4567-e89b-42d3-a456-426614174122"
	pendingReq := team.Request{Op: "join", Platform: "antigravity", Native: pendingNative, Project: b.Project, Alias: "pending", Secret: "pending-secret"}
	joined, err := d.handle(context.Background(), pendingReq)
	if err != nil || joined.Self.State != "PENDING" {
		t.Fatalf("join pending: %+v %v", joined, err)
	}
	e := d.agy[pendingNative]
	e.idleAt = time.Now()
	d.agy[b.Native].idleAt = time.Time{}
	first, err := d.agyClaim()
	if err != nil || first.Peer != pendingNative || first.ID == "" {
		t.Fatalf("control claim: %+v %v", first, err)
	}
	r := team.Request{Op: "agy-release", Secret: "test-secret", Native: pendingNative, ID: first.ID, Attempt: first.Attempt}
	if _, err := d.handle(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	pendingReq.Op, pendingReq.ID = "inbox", first.ID
	if old, err := d.handle(context.Background(), pendingReq); err == nil || len(old.Messages) != 0 || old.Challenge != "" {
		t.Fatal("released challenge lookup was not rejected")
	}
	e.idleAt = time.Now()
	second, err := d.agyClaim()
	if err != nil || second.Peer != pendingNative || second.ID == "" || second.ID == first.ID {
		t.Fatalf("control retry did not create fresh challenge: first=%+v second=%+v err=%v", first, second, err)
	}
	if err := d.s.CancelAGYChallenge(e.member.ID, pendingNative, first.ID); err == nil {
		t.Fatal("old pointer cancelled replacement challenge")
	}
	if current, err := d.s.AGYGrantCurrent(e.member.ID, pendingNative, second.ID, second.Attempt, true); err != nil || !current {
		t.Fatalf("old cancellation damaged new challenge: current=%v err=%v", current, err)
	}
	check := team.Request{Op: "agy-check", Secret: "test-secret", Native: pendingNative, ID: second.ID, Attempt: second.Attempt}
	e.eventAt++
	if out, err := d.handle(context.Background(), check); err != nil || out.State != "CANCELLED" {
		t.Fatalf("stale control check: %+v %v", out, err)
	}
	pendingReq.Op, pendingReq.ID = "inbox", second.ID
	if old, err := d.handle(context.Background(), pendingReq); err == nil || len(old.Messages) != 0 || old.Challenge != "" {
		t.Fatal("cancelled challenge lookup was not rejected")
	}
	e.idleAt = time.Now()
	third, err := d.agyClaim()
	if err != nil || third.ID == "" || third.ID == second.ID {
		t.Fatalf("cancelled check did not issue new pointer: %+v %v", third, err)
	}
	pendingReq.Op, pendingReq.ID = "inbox", third.ID
	read, err := d.handle(context.Background(), pendingReq)
	if err != nil || read.Challenge == "" {
		t.Fatal("current pending challenge could not be fetched")
	}
	if err := d.s.CancelAGYChallenge(e.member.ID, pendingNative, third.ID); err == nil {
		t.Fatal("fetched control challenge was cancelled")
	}
	pendingReq.Op, pendingReq.ID, pendingReq.Challenge = "verify", "", read.Challenge
	verified, err := d.handle(context.Background(), pendingReq)
	if err != nil || verified.Self.State != "READY" {
		t.Fatal("fetched challenge stopped working after rejected cancellation")
	}
}

func TestAGYReleaseRejectsUnauthenticatedExpiredRestartAndReadGrant(t *testing.T) {
	for _, mode := range []string{"unauthorized", "expired", "restart", "read"} {
		t.Run(mode, func(t *testing.T) {
			d, _, b, _ := agyReleaseFixture(t)
			f, err := d.agyClaim()
			if err != nil {
				t.Fatal(err)
			}
			r := team.Request{Op: "agy-release", Secret: "test-secret", Native: b.Native, ID: f.ID, Attempt: f.Attempt}
			switch mode {
			case "unauthorized":
				r.Secret = "wrong"
			case "expired":
				d.agy[b.Native].flight.deadline = time.Now().Add(-time.Second)
			case "restart":
				d = newTeamDispatch(d.home, d.s)
			case "read":
				b.Op, b.ID = "inbox", f.ID
				if _, err := d.handle(context.Background(), b); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := d.handle(context.Background(), r); err == nil {
				t.Fatalf("%s release accepted", mode)
			}
		})
	}
}

func TestAGYReleaseReadClearsFlightAndAllowsNextAfterAckAndIdle(t *testing.T) {
	d, a, b, _ := agyReleaseFixture(t)
	send := func(body string) string {
		a.Op, a.Target, a.Text, a.Route, a.Query = "send", "@worker", body, "agy_sidecar", d.agy[b.Native].member.ID
		a.ID, _ = newTeamMessageID()
		out, err := d.handle(context.Background(), a)
		if err != nil {
			t.Fatal(err)
		}
		return out.ID
	}
	queued := send("second queued")
	f, err := d.agyClaim()
	if err != nil {
		t.Fatal(err)
	}
	b.Op, b.ID = "inbox", f.ID
	if _, err := d.handle(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	e := d.agy[b.Native]
	e.eventAt++
	e.idleAt = time.Now()
	r := team.Request{Op: "agy-release", Secret: "test-secret", Native: b.Native, ID: f.ID, Attempt: f.Attempt}
	if _, err := d.handle(context.Background(), r); err == nil {
		t.Fatal("read grant release unexpectedly succeeded")
	}
	if e.flight != nil || e.idleAt.IsZero() {
		t.Fatal("stale release retained flight or discarded fresh activity")
	}
	b.Op = "ack"
	if _, err := d.handle(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	e.idleAt = time.Now()
	next, err := d.agyClaim()
	if err != nil || next.ID != queued {
		t.Fatalf("ACK+fresh idle did not claim next message: %+v %v", next, err)
	}
}

func TestAGYCheckRequiresMoreThanSixtySixSeconds(t *testing.T) {
	for _, control := range []bool{false, true} {
		for _, ms := range []int{65010, 65500, 65800, 65999, 66000, 70000} {
			remaining := time.Duration(ms) * time.Millisecond
			t.Run(fmt.Sprintf("control=%v/%dms", control, ms), func(t *testing.T) {
				d, _, b, _ := agyReleaseFixture(t)
				native := b.Native
				if control {
					d.agy[b.Native].idleAt = time.Time{}
					native = "123e4567-e89b-42d3-a456-426614174123"
					if _, err := d.handle(context.Background(), team.Request{Op: "join", Platform: "antigravity", Native: native, Project: b.Project, Alias: "pending", Secret: "pending-secret"}); err != nil {
						t.Fatal(err)
					}
					d.agy[native].idleAt = time.Now()
				}
				f, err := d.agyClaim()
				if err != nil || f.ID == "" || f.Peer != native {
					t.Fatalf("claim: %+v %v", f, err)
				}
				e := d.agy[native]
				e.flight.deadline = time.Now().Add(remaining)
				r := team.Request{Op: "agy-check", Secret: "test-secret", Native: native, ID: f.ID, Attempt: f.Attempt}
				out, err := d.handle(context.Background(), r)
				if err != nil {
					t.Fatal(err)
				}
				if ms <= 66000 {
					if out.State != "CANCELLED" || e.flight != nil {
						t.Fatalf("remaining %dms not cancelled cleanly: %+v", ms, out)
					}
					if control {
						pending := team.Request{Op: "inbox", Platform: "antigravity", Native: native, Project: b.Project, Alias: "pending", Secret: "pending-secret", ID: f.ID}
						if old, err := d.handle(context.Background(), pending); err == nil || old.Challenge != "" {
							t.Fatal("cancelled old control number remained fetchable")
						}
					}
					e.idleAt = time.Now()
					again, err := d.agyClaim()
					if err != nil || again.Peer != native || again.Attempt == f.Attempt {
						t.Fatalf("cancel did not re-claim with new attempt: %+v %v", again, err)
					}
					if control && again.ID == f.ID {
						t.Fatal("control retry reused cancelled challenge number")
					}
					if !control && again.ID != f.ID {
						t.Fatal("business retry changed original message ID")
					}
				} else if out.State != "START" || e.flight == nil || !e.flight.started {
					t.Fatalf("remaining %dms did not START: %+v", ms, out)
				}
			})
		}
	}
}
