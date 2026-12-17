//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestAGYImmediatePendingGrantWorksWhileBusyAndVerifyClearsIdle(t *testing.T) {
	d, _, member, _ := agyReleaseFixture(t)
	const native = "123e4567-e89b-42d3-a456-426614174131"
	join := team.Request{Op: "agy-join-now", Platform: "antigravity", Native: native, Project: member.Project, Alias: "fast", Secret: "fast-secret"}
	if out, err := d.handle(context.Background(), join); err != nil || out.Self.State != "PENDING" {
		t.Fatalf("fast join: %+v %v", out, err)
	}
	e := d.agy[native]
	if e.verifyNowUntil.IsZero() || !e.verifyNowUntil.After(time.Now()) {
		t.Fatal("fast authorization window was not armed")
	}
	e.idleAt = time.Time{}
	e.busy = true
	for id, other := range d.agy {
		if id != native {
			other.idleAt = time.Time{}
			other.busy = true
		}
	}
	f, err := d.agyClaim()
	if err != nil || f.Peer != native || f.ID == "" || !e.flight.fast {
		t.Fatalf("fast claim while BUSY: %+v %v", f, err)
	}
	e.eventAt++ // Ordinary BUSY activity during the quick path is permitted.
	check := team.Request{Op: "agy-check", Secret: "test-secret", Native: native, ID: f.ID, Attempt: f.Attempt}
	if out, err := d.handle(context.Background(), check); err != nil || out.State != "START" {
		t.Fatalf("fast check: %+v %v", out, err)
	}
	read := join
	read.Op, read.ID = "inbox", f.ID
	challenge, err := d.handle(context.Background(), read)
	if err != nil || challenge.Challenge == "" {
		t.Fatal("fast challenge could not be read")
	}
	preVerifyEventAt := e.eventAt
	verify := join
	verify.Op, verify.ID, verify.Challenge = "verify", "", challenge.Challenge
	if out, err := d.handle(context.Background(), verify); err != nil || out.Self.State != "READY" {
		t.Fatalf("fast verify: %+v %v", out, err)
	}
	if !e.idleAt.IsZero() {
		t.Fatal("verification inherited pre-verification activity as IDLE")
	}
	if e.eventAt <= preVerifyEventAt {
		t.Fatal("verification did not advance the activity watermark")
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "agy-event", Platform: "antigravity", Native: native, Secret: join.Secret, EventAt: preVerifyEventAt, State: "IDLE"}); err == nil {
		t.Fatal("pre-verification STOP signal was accepted after verification")
	}
	if !e.idleAt.IsZero() {
		t.Fatal("stale pre-verification STOP established IDLE")
	}
}

func TestAGYFastRejoinReplacesUnstartedControlPlaceholder(t *testing.T) {
	d, _, master, _ := agyReleaseFixture(t)
	const native = "123e4567-e89b-42d3-a456-426614174137"
	join := team.Request{Op: "join", Platform: "antigravity", Native: native, Project: master.Project, Alias: "quick-rejoin", Secret: "quick-rejoin-secret"}
	if out, err := d.handle(context.Background(), join); err != nil || out.Self.State != "PENDING" {
		t.Fatalf("initial join: %+v %v", out, err)
	}
	d.agy[native].idleAt = time.Now()
	for id, other := range d.agy {
		if id != native {
			other.idleAt = time.Time{}
		}
	}
	old, err := d.agyClaim()
	if err != nil || old.ID == "" || old.Peer != native {
		t.Fatalf("initial control claim: %+v %v", old, err)
	}

	join.Op = "agy-join-now"
	if out, err := d.handle(context.Background(), join); err != nil || out.Self.State != "PENDING" {
		t.Fatalf("fast rejoin: %+v %v", out, err)
	}
	oldCheck := team.Request{Op: "agy-check", Secret: "test-secret", Native: native, ID: old.ID, Attempt: old.Attempt}
	if _, err := d.handle(context.Background(), oldCheck); err == nil {
		t.Fatal("old unstarted control check remained valid after fast rejoin")
	}
	if _, err := d.s.Do(team.Request{Op: "inbox", Platform: "antigravity", Native: native, Secret: join.Secret, ID: old.ID}); err == nil {
		t.Fatal("old challenge remained fetchable after fast rejoin")
	}
	current, err := d.agyClaim()
	if err != nil || current.ID == "" || current.ID == old.ID || current.Peer != native {
		t.Fatalf("fresh fast control claim: %+v %v", current, err)
	}
}

func TestAGYImmediateVerifyExpiryCancelsBeforeStart(t *testing.T) {
	d, _, member, _ := agyReleaseFixture(t)
	const native = "123e4567-e89b-42d3-a456-426614174132"
	join := team.Request{Op: "agy-join-now", Platform: "antigravity", Native: native, Project: member.Project, Alias: "fast", Secret: "fast-secret"}
	if _, err := d.handle(context.Background(), join); err != nil {
		t.Fatal(err)
	}
	e := d.agy[native]
	e.idleAt = time.Time{}
	for id, other := range d.agy {
		if id != native {
			other.idleAt = time.Time{}
			other.busy = true
		}
	}
	f, err := d.agyClaim()
	if err != nil || f.Peer != native {
		t.Fatalf("claim: %+v %v", f, err)
	}
	e.flight.fastDeadline = time.Now().Add(-time.Millisecond)
	out, err := d.handle(context.Background(), team.Request{Op: "agy-check", Secret: "test-secret", Native: native, ID: f.ID, Attempt: f.Attempt})
	if err != nil || out.State != "CANCELLED" || e.flight != nil {
		t.Fatalf("expired quick grant was not cancelled: %+v %v", out, err)
	}
}

func TestTeamVerifyNowWireAndPullCLI(t *testing.T) {
	home := t.TempDir()
	native := "123e4567-e89b-42d3-a456-426614174133"
	credentialPath, err := teamCredentialPath(home, "antigravity", native)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(credentialPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialPath, []byte(`{"secret":"test-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	oldHome, oldCall := teamHomeCLI, teamCallCLI
	teamHomeCLI = func() (string, error) { return home, nil }
	defer func() { teamHomeCLI, teamCallCLI = oldHome, oldCall }()
	var seen []team.Request
	teamCallCLI = func(_ context.Context, _ string, r team.Request) (team.Response, error) {
		seen = append(seen, r)
		return team.Response{Project: "p", State: "PENDING", Self: team.Member{Platform: "antigravity", State: "PENDING"}}, nil
	}
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(k string) string {
		if k == "ANTIGRAVITY_CONVERSATION_ID" || k == "ANTIGRAVITY_ROOT_CONVERSATION_ID" {
			return native
		}
		return ""
	}}
	if err := c.team(context.Background(), []string{"join", "--verify-now", "--project", "p"}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].Op != "agy-join-now" || seen[0].Platform != "antigravity" {
		t.Fatalf("verify-now wire request: %+v", seen)
	}
	seen = nil
	if err := c.team(context.Background(), []string{"pull"}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].Op != "pull" || seen[0].Native != native {
		t.Fatalf("pull request: %+v", seen)
	}
}

func TestAGYPullRecoveryGuidanceRequiresCompleteEvidence(t *testing.T) {
	id := "123e4567-e89b-42d3-a456-426614174134"
	available := true
	var out strings.Builder
	response := team.Response{Project: "p", RecipientPlatform: "antigravity", RecipientState: "READY", Messages: []team.Message{{ID: id, Route: "agy_sidecar", State: "ATTEMPTED", BodyAvailable: &available, DeliveryMethod: "agy_pull"}}}
	if err := printTeamRecovery(&out, response); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"agy_pull", "inbox --id " + id, "team ack --id " + id, "team consume --id " + id} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("explicit recovery missing %q: %s", want, out.String())
		}
	}
	for _, tc := range []struct {
		route, state, platform, recipient string
		body                              *bool
	}{{"agy_sidecar", "ATTEMPTED", "codex", "READY", &available}, {"center", "ATTEMPTED", "antigravity", "READY", &available}, {"agy_sidecar", "QUEUED", "antigravity", "READY", &available}, {"agy_sidecar", "ATTEMPTED", "antigravity", "READY", nil}} {
		var buf strings.Builder
		m := team.Message{ID: id, Route: tc.route, State: tc.state, DeliveryMethod: "agy_pull", BodyAvailable: tc.body}
		r := team.Response{Project: "p", RecipientPlatform: tc.platform, RecipientState: tc.recipient, Messages: []team.Message{m}}
		if err := printTeamRecovery(&buf, r); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(buf.String(), "team pull") || strings.Contains(buf.String(), "本人 READY Antigravity 会话可按原编号") {
			t.Fatalf("incomplete evidence got pull guidance: %+v %s", tc, buf.String())
		}
	}
}

func TestAutomaticAGYPullRecoveryGuidance(t *testing.T) {
	id := "123e4567-e89b-42d3-a456-426614174135"
	project := "123e4567-e89b-42d3-a456-426614174136"
	available := true
	message := team.Message{ID: id, Route: "agy_sidecar", State: "ATTEMPTED", BodyAvailable: &available, DeliveryMethod: "agy_pull"}
	oldCall, oldHome := teamCallCLI, teamHomeCLI
	defer func() { teamCallCLI, teamHomeCLI = oldCall, oldHome }()
	teamHomeCLI = func() (string, error) { return t.TempDir(), nil }
	teamCallCLI = func(_ context.Context, _ string, r team.Request) (team.Response, error) {
		if r.Op != "recover" {
			t.Fatalf("unexpected recovery request %s", r.Op)
		}
		return team.Response{Project: project, RecipientPlatform: "antigravity", RecipientState: "READY", Messages: []team.Message{message}}, nil
	}
	var out strings.Builder
	c := command{stdout: &out}
	if err := c.printTeamCallWithRecovery(context.Background(), t.TempDir(), team.Request{Platform: "antigravity", Native: "native", Secret: "secret"}, team.Response{Project: project, Self: team.Member{Project: project, State: "READY"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "agy_pull") || !strings.Contains(out.String(), "team ack --id "+id) || !strings.Contains(out.String(), "team consume --id "+id) {
		t.Fatalf("automatic recovery omitted pull lifecycle: %s", out.String())
	}
	for _, tc := range []struct {
		name string
		edit func(*team.Message, *team.Response)
	}{{"missing body evidence", func(m *team.Message, _ *team.Response) { m.BodyAvailable = nil }}, {"wrong route", func(m *team.Message, _ *team.Response) { m.Route = "center" }}, {"wrong state", func(m *team.Message, _ *team.Response) { m.State = "QUEUED" }}, {"wrong platform", func(_ *team.Message, r *team.Response) { r.RecipientPlatform = "codex" }}, {"not ready", func(_ *team.Message, r *team.Response) { r.RecipientState = "PENDING" }}} {
		t.Run(tc.name, func(t *testing.T) {
			message = team.Message{ID: id, Route: "agy_sidecar", State: "ATTEMPTED", BodyAvailable: &available, DeliveryMethod: "agy_pull"}
			response := team.Response{Project: project, RecipientPlatform: "antigravity", RecipientState: "READY"}
			tc.edit(&message, &response)
			teamCallCLI = func(_ context.Context, _ string, r team.Request) (team.Response, error) {
				if r.Op != "recover" {
					t.Fatalf("unexpected recovery request %s", r.Op)
				}
				response.Messages = []team.Message{message}
				return response, nil
			}
			var buf strings.Builder
			sub := command{stdout: &buf}
			if err := sub.printTeamCallWithRecovery(context.Background(), t.TempDir(), team.Request{Platform: "antigravity", Native: "native", Secret: "secret"}, team.Response{Project: project, Self: team.Member{Project: project, State: "READY"}}); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(buf.String(), "team ack --id") || strings.Contains(buf.String(), "team consume --id") {
				t.Fatalf("incomplete evidence received pull recovery steps: %s", buf.String())
			}
		})
	}
}
