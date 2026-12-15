package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamDispatchPresenceRequiresReadySuccessfulClientOperations(t *testing.T) {
	s, err := team.Open(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(t.TempDir(), s)

	created, err := d.handle(context.Background(), team.Request{Op: "create", Project: "Presence", Platform: "codex", Native: "codex-presence", Secret: "secret", Alias: "builder"})
	if err != nil || created.Self.State != "PENDING" {
		t.Fatalf("create: response=%#v err=%v", created, err)
	}
	if got, err := d.handle(context.Background(), team.Request{Op: "dashboard-presence"}); err != nil || len(got.Presence) != 0 {
		t.Fatalf("pending create appeared in presence: %#v, %v", got, err)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "whoami", Project: created.Project, Platform: "codex", Native: "codex-presence", Secret: "wrong"}); err == nil {
		t.Fatal("invalid whoami unexpectedly succeeded")
	}
	if got, err := d.handle(context.Background(), team.Request{Op: "dashboard-presence"}); err != nil || len(got.Presence) != 0 {
		t.Fatalf("failed operation appeared in presence: %#v, %v", got, err)
	}

	challenge := d.takeChallenge("codex", "codex-presence")
	verified, err := d.handle(context.Background(), team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: "codex-presence", Secret: "secret", Challenge: challenge})
	if err != nil || verified.Self.State != "READY" {
		t.Fatalf("verify: response=%#v err=%v", verified, err)
	}
	got, err := d.handle(context.Background(), team.Request{Op: "dashboard-presence"})
	if err != nil || len(got.Presence) != 1 || got.Presence[0].Project != created.Project || got.Presence[0].Alias != "builder" || got.Presence[0].LastContact == 0 {
		t.Fatalf("READY verify missing from presence: %#v, %v", got, err)
	}
	verifiedAt := time.Now().Add(-30 * time.Second).Unix()
	d.mu.Lock()
	key := teamPresenceKey{project: created.Project, alias: "builder"}
	entry := d.presence[key]
	entry.LastContact = verifiedAt
	d.presence[key] = entry
	d.mu.Unlock()
	if _, err := d.handle(context.Background(), team.Request{Op: "whoami", Project: created.Project, Platform: "codex", Native: "codex-presence", Secret: "secret"}); err != nil {
		t.Fatal(err)
	}
	got, err = d.handle(context.Background(), team.Request{Op: "dashboard-presence"})
	if err != nil || len(got.Presence) != 1 || got.Presence[0].LastContact <= verifiedAt {
		t.Fatalf("successful whoami did not refresh contact: %#v, %v", got, err)
	}
	for _, op := range []string{"inbox", "status"} {
		d.mu.Lock()
		entry = d.presence[key]
		entry.LastContact = verifiedAt
		d.presence[key] = entry
		d.mu.Unlock()
		response, err := d.handle(context.Background(), team.Request{Op: op, Project: created.Project, Platform: "codex", Native: "codex-presence", Secret: "secret"})
		if err != nil {
			t.Fatalf("successful %s: %v", op, err)
		}
		if response.Self.ID != "" {
			t.Fatalf("successful %s exposed an internal identity in its response: %+v", op, response.Self)
		}
		d.mu.Lock()
		contactAt := d.presence[key].LastContact
		d.mu.Unlock()
		if contactAt <= verifiedAt {
			t.Fatalf("successful %s did not refresh contact: %d", op, contactAt)
		}
	}
	d.mu.Lock()
	entry = d.presence[key]
	entry.LastContact = verifiedAt
	d.presence[key] = entry
	d.mu.Unlock()
	if _, err := d.handle(context.Background(), team.Request{Op: "status-unknown", Project: created.Project, Platform: "codex", Native: "codex-presence", Secret: "secret"}); err != nil {
		t.Fatalf("diagnostic status: %v", err)
	}
	d.mu.Lock()
	contactAt := d.presence[key].LastContact
	d.mu.Unlock()
	if contactAt != verifiedAt {
		t.Fatalf("diagnostic status refreshed contact evidence: %d", contactAt)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "inbox", Project: created.Project, Platform: "codex", Native: "codex-presence", Secret: "wrong"}); err == nil {
		t.Fatal("inbox with an invalid identity unexpectedly succeeded")
	}
	d.mu.Lock()
	contactAt = d.presence[key].LastContact
	d.mu.Unlock()
	if contactAt != verifiedAt {
		t.Fatalf("failed inbox refreshed contact evidence: %d", contactAt)
	}
}

func TestTeamDispatchPresenceTracksClaudeWaitSeparatelyAndExpiresByProject(t *testing.T) {
	s, err := team.Open(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(t.TempDir(), s)

	created, err := d.handle(context.Background(), team.Request{Op: "create", Project: "Claude Presence", Platform: "claude", Native: "123e4567-e89b-42d3-a456-426614174001", Secret: "secret", Alias: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	challenge := d.takeChallenge("claude", "123e4567-e89b-42d3-a456-426614174001")
	if _, err := d.handle(context.Background(), team.Request{Op: "verify", Project: created.Project, Platform: "claude", Native: "123e4567-e89b-42d3-a456-426614174001", Secret: "secret", Challenge: challenge}); err != nil {
		t.Fatal(err)
	}
	key := teamPresenceKey{project: created.Project, alias: "claude"}
	d.mu.Lock()
	entry := d.presence[key]
	entry.LastContact = time.Now().Add(-30 * time.Second).Unix()
	seededContact := entry.LastContact
	d.presence[key] = entry
	d.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = d.handle(ctx, team.Request{Op: "wait", Project: created.Project, Platform: "claude", Native: "123e4567-e89b-42d3-a456-426614174001", Secret: "secret"})
	}()
	deadline := time.Now().Add(time.Second)
	for {
		d.mu.Lock()
		var channelAt, contactAt int64
		value := d.presence[key]
		channelAt, contactAt = value.LastChannel, value.LastContact
		d.mu.Unlock()
		if channelAt != 0 {
			if contactAt != seededContact {
				t.Fatalf("server-internal whoami during wait changed LastContact: got %d want %d", contactAt, seededContact)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Claude wait did not record channel contact")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done

	d.mu.Lock()
	d.presence[teamPresenceKey{project: "other-project", alias: "other"}] = team.Presence{Project: "other-project", Alias: "other", LastContact: time.Now().Unix()}
	d.presence[teamPresenceKey{project: "stale-project", alias: "stale"}] = team.Presence{Project: "stale-project", Alias: "stale", LastContact: time.Now().Add(-3 * time.Hour).Unix()}
	d.mu.Unlock()
	got, err := d.handle(context.Background(), team.Request{Op: "dashboard-presence"})
	if err != nil || len(got.Presence) != 2 {
		t.Fatalf("presence freshness/isolation result: %#v, %v", got, err)
	}
	for _, p := range got.Presence {
		if p.Project == "stale-project" {
			t.Fatal("stale project was returned")
		}
	}
	got, err = d.handle(context.Background(), team.Request{Op: "dashboard-presence"})
	if err != nil || len(got.Presence) != 2 {
		t.Fatalf("presence read changed retained entries: %#v, %v", got, err)
	}
}
