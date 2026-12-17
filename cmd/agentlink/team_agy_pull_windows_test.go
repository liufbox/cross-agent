package main

import (
	"context"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestAGYPullExcludesFlightAndSurvivingGuard(t *testing.T) {
	d, _, target, sent := agyReleaseFixture(t)
	req := team.Request{Op: "pull", Platform: target.Platform, Native: target.Native, Secret: target.Secret}
	check := func(want, id string) {
		t.Helper()
		got, err := d.handle(context.Background(), req)
		if err != nil || got.State != want || got.ID != id || len(got.Messages) > 0 || got.Challenge != "" {
			t.Fatalf("pull returned %q id=%q err=%v", got.State, got.ID, err)
		}
	}
	e := d.agy[req.Native]
	e.flight = &agyFlight{started: true, deadline: time.Now().Add(time.Minute)}
	check("BLOCKED", "")
	e.flight.deadline = time.Now().Add(-time.Second)
	guard, ok, err := tryAGYGuard(d.home, req.Native)
	if err != nil || !ok {
		t.Fatal("guard", err)
	}
	defer guard.close()
	check("BLOCKED", "")
	guard.close()
	check("ATTEMPTED", sent.ID)
	if !e.idleAt.IsZero() {
		t.Fatal("pre-pull idle retained")
	}
	check("BLOCKED", "")
	if got, err := d.agyClaim(); err != nil || got.ID != "" {
		t.Fatal("duplicate claim", err)
	}
}

func TestAGYPullRacesDispatch(t *testing.T) {
	d, _, target, sent := agyReleaseFixture(t)
	req := team.Request{Op: "pull", Platform: target.Platform, Native: target.Native, Secret: target.Secret}
	type result struct {
		out team.Response
		err error
	}
	ch := make(chan result, 1)
	go func() { out, err := d.handle(context.Background(), req); ch <- result{out, err} }()
	claim, err := d.agyClaim()
	pull := <-ch
	if err != nil || pull.err != nil {
		t.Fatal(err, pull.err)
	}
	if claim.ID == sent.ID && pull.out.State == "BLOCKED" && pull.out.ID == "" {
		return
	}
	if claim.ID == "" && pull.out.State == "ATTEMPTED" && pull.out.ID == sent.ID {
		return
	}
	t.Fatalf("expected a single winner, dispatch=%q pull=%q state=%q", claim.ID, pull.out.ID, pull.out.State)
}
