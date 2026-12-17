//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentlink/internal/team"
)

const agyDeliveryTestNative = "123e4567-e89b-42d3-a456-426614174091"

func TestAGYDeliveryLocksBeforeCheckAndReleasesAfterStartFailure(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, agySidecarKey), []byte(`{"secret":"test-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	old := teamCallCLI
	t.Cleanup(func() { teamCallCLI = old })
	checks, finished := 0, 0
	teamCallCLI = func(_ context.Context, _ string, r team.Request) (team.Response, error) {
		switch r.Op {
		case "agy-wait":
			return team.Response{State: "CLAIMED", ID: "123e4567-e89b-42d3-a456-426614174092", Attempt: "attempt", Peer: agyDeliveryTestNative}, nil
		case "agy-check":
			checks++
			if _, ok, err := tryAGYGuard(home, r.Native); err != nil || ok {
				t.Fatalf("agy-check ran without guard: ok=%v err=%v", ok, err)
			}
			return team.Response{State: "START"}, nil
		case "agy-finish":
			finished++
			if r.State != "UNKNOWN" {
				t.Fatalf("failed launch state=%s", r.State)
			}
			return team.Response{State: "RECORDED"}, nil
		default:
			t.Fatalf("unexpected op %s", r.Op)
			return team.Response{}, nil
		}
	}
	err := agyDelivery(context.Background(), home, "test-secret", filepath.Join(home, "agentlink.exe"), filepath.Join(home, "missing-agentapi.exe"))
	if err == nil || checks != 1 || finished != 1 {
		t.Fatalf("delivery err=%v checks=%d finished=%d", err, checks, finished)
	}
	g, ok, err := tryAGYGuard(home, agyDeliveryTestNative)
	if err != nil || !ok {
		t.Fatalf("guard leaked after launch failure: ok=%v err=%v", ok, err)
	}
	g.close()
}

func TestAGYDeliveryCancelledCheckReleasesGuardWithoutLaunch(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, agySidecarKey), []byte(`{"secret":"test-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	old := teamCallCLI
	t.Cleanup(func() { teamCallCLI = old })
	ctx, cancel := context.WithCancel(context.Background())
	checks := 0
	teamCallCLI = func(ctx context.Context, _ string, r team.Request) (team.Response, error) {
		if r.Op == "agy-wait" {
			return team.Response{State: "CLAIMED", ID: "123e4567-e89b-42d3-a456-426614174093", Attempt: "123e4567-e89b-42d3-a456-426614174095", Peer: agyDeliveryTestNative}, nil
		}
		if r.Op == "agy-check" {
			checks++
			if _, ok, err := tryAGYGuard(home, r.Native); err != nil || ok {
				t.Fatalf("check without guard: %v %v", ok, err)
			}
			cancel()
			<-ctx.Done()
			return team.Response{}, ctx.Err()
		}
		t.Fatalf("unexpected op after cancellation: %s", r.Op)
		return team.Response{}, errors.New("unexpected operation")
	}
	if err := agyDelivery(ctx, home, "test-secret", filepath.Join(home, "agentlink.exe"), "unused"); err == nil {
		t.Fatal("cancelled delivery succeeded")
	}
	if checks != 1 {
		t.Fatalf("checks=%d", checks)
	}
	g, ok, err := tryAGYGuard(home, agyDeliveryTestNative)
	if err != nil || !ok {
		t.Fatalf("guard leaked after cancellation: ok=%v err=%v", ok, err)
	}
	g.close()
}

func TestAGYDeliveryRejectsLateStart(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, agySidecarKey), []byte(`{"secret":"test-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	old := teamCallCLI
	t.Cleanup(func() { teamCallCLI = old })
	calls := 0
	teamCallCLI = func(_ context.Context, _ string, r team.Request) (team.Response, error) {
		calls++
		if r.Op == "agy-wait" {
			return team.Response{State: "CLAIMED", ID: "123e4567-e89b-42d3-a456-426614174094", Attempt: "123e4567-e89b-42d3-a456-426614174096", Peer: agyDeliveryTestNative}, nil
		}
		if r.Op == "agy-check" {
			return team.Response{State: "START"}, nil
		}
		t.Fatalf("late START incorrectly proceeded to %s", r.Op)
		return team.Response{}, errors.New("unexpected operation")
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := agyDelivery(ctx, home, "test-secret", filepath.Join(home, "agentlink.exe"), "unused"); err == nil {
		t.Fatal("late START was accepted")
	}
	if calls != 2 {
		t.Fatalf("transport calls=%d", calls)
	}
	g, ok, err := tryAGYGuard(home, agyDeliveryTestNative)
	if err != nil || !ok {
		t.Fatalf("guard leaked after late START: ok=%v err=%v", ok, err)
	}
	g.close()
}

func TestAGYClaimBusyGuardSurvivesSameNativeRejoin(t *testing.T) {
	home := t.TempDir()
	st, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	d := newTeamDispatch(home, st)
	const native = "123e4567-e89b-42d3-a456-426614174097"
	created, err := d.handle(context.Background(), team.Request{Op: "create", Platform: "antigravity", Native: native, Project: "guarded rejoin", Alias: "worker", Secret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	g, ok, err := tryAGYGuard(home, native)
	if err != nil || !ok {
		t.Fatalf("reserve guard: %v %v", ok, err)
	}
	defer g.close()
	joined, err := d.handle(context.Background(), team.Request{Op: "join", Platform: "antigravity", Native: native, Project: created.Project, Alias: "worker", Secret: "secret"})
	if err != nil || joined.Self.State != "PENDING" {
		t.Fatalf("same-native rejoin: %#v %v", joined, err)
	}
	e := d.agy[native]
	if e == nil || !e.challengeDue {
		t.Fatal("rejoin lost pending challenge state")
	}
	e.idleAt = time.Now()
	if out, err := d.agyClaim(); err != nil || out.ID != "" {
		t.Fatalf("occupied placeholder claimed challenge: %#v %v", out, err)
	}
	if e.flight != nil || !e.challengeDue {
		t.Fatal("busy placeholder replaced challenge state")
	}
	g.close()
	out, err := d.agyClaim()
	if err != nil || out.ID == "" || out.Peer != native {
		t.Fatalf("claim after release: %#v %v", out, err)
	}
}
