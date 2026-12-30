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

func TestAGYPresenceDoesNotBlockOnBindingMu(t *testing.T) {
	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(home, s)
	created, err := d.handle(context.Background(), team.Request{
		Op: "agy-create-now", Project: "AGYLockFree", Platform: "antigravity",
		Native: "11111111-1111-4111-8111-111111111111", Secret: "agy-secret", Alias: "agy-a",
	})
	if err != nil {
		t.Fatalf("agy-create-now: %v", err)
	}
	key, err := teamCredentialAt(filepath.Join(home, agySidecarKey))
	if err != nil {
		t.Fatal(err)
	}
	claim, err := d.agyClaimForSidecar(false, "sidecar-1")
	if err != nil || claim.ID == "" {
		t.Fatalf("agyClaimForSidecar: claim=%#v err=%v", claim, err)
	}
	// While flight is active and bindingMu is held, agyPresence must return DELIVERING + SIDECAR immediately.
	d.bindingMu.Lock()
	delivCh := make(chan team.Response, 1)
	go func() {
		var out team.Response
		d.agyPresence(&out)
		delivCh <- out
	}()
	var delivOut team.Response
	select {
	case delivOut = <-delivCh:
	case <-time.After(100 * time.Millisecond):
		d.bindingMu.Unlock()
		t.Fatal("agyPresence blocked on d.bindingMu (DELIVERING)")
	}
	d.bindingMu.Unlock()
	var sawSidecar, sawDelivering bool
	for _, p := range delivOut.Presence {
		if p.AGYState == "SIDECAR" && p.LastChannel > 0 {
			sawSidecar = true
		}
		if p.Project == created.Project && p.Alias == "agy-a" && p.AGYState == "DELIVERING" {
			sawDelivering = true
		}
	}
	if !sawSidecar || !sawDelivering {
		t.Fatalf("expected SIDECAR and DELIVERING in lock-free snapshot, got %#v", delivOut.Presence)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "agy-check", Secret: key.Secret, SidecarID: "sidecar-1", Native: claim.Peer, ID: claim.ID, Attempt: claim.Attempt}); err != nil {
		t.Fatalf("agy-check: %v", err)
	}
	ms := int64(5)
	if _, err := d.handle(context.Background(), team.Request{Op: "agy-finish", Secret: key.Secret, SidecarID: "sidecar-1", Native: claim.Peer, ID: claim.ID, Attempt: claim.Attempt, State: "ATTEMPTED", CallMS: &ms}); err != nil {
		t.Fatalf("agy-finish: %v", err)
	}
	inb, err := d.handle(context.Background(), team.Request{
		Op: "inbox", Project: created.Project, Platform: "antigravity",
		Native: "11111111-1111-4111-8111-111111111111", Secret: "agy-secret", ID: claim.ID,
	})
	if err != nil || inb.Challenge == "" {
		t.Fatalf("inbox challenge: inb=%#v err=%v", inb, err)
	}
	if _, err := d.handle(context.Background(), team.Request{
		Op: "verify", Project: created.Project, Platform: "antigravity",
		Native: "11111111-1111-4111-8111-111111111111", Secret: "agy-secret", Challenge: inb.Challenge,
	}); err != nil {
		t.Fatalf("verify: %v", err)
	}
	beforeEvent := time.Now().UnixNano()
	for time.Now().UnixNano() <= beforeEvent {
		time.Sleep(2 * time.Millisecond)
	}
	if _, err := d.handle(context.Background(), team.Request{
		Op: "agy-event", Platform: "antigravity",
		Native: "11111111-1111-4111-8111-111111111111", Secret: "agy-secret",
		State: "IDLE", EventAt: time.Now().UnixNano(),
	}); err != nil {
		t.Fatalf("agy-event IDLE: %v", err)
	}

	// Hold bindingMu and verify agyPresence completes immediately (<100ms) with IDLE.
	d.bindingMu.Lock()
	done := make(chan team.Response, 1)
	go func() {
		var out team.Response
		d.agyPresence(&out)
		done <- out
	}()
	var got team.Response
	select {
	case got = <-done:
	case <-time.After(100 * time.Millisecond):
		d.bindingMu.Unlock()
		t.Fatal("agyPresence blocked on d.bindingMu (IDLE)")
	}
	d.bindingMu.Unlock()

	var sawIdle bool
	for _, p := range got.Presence {
		if p.Project == created.Project && p.Alias == "agy-a" && p.AGYState == "IDLE" {
			sawIdle = true
		}
	}
	if !sawIdle {
		t.Fatalf("expected IDLE in lock-free snapshot, got %#v", got.Presence)
	}

	// Verify cleanupRetiredMemberLocked refreshes the snapshot.
	d.bindingMu.Lock()
	d.cleanupRetiredMemberLocked(created.Project, "agy-a", "antigravity", "11111111-1111-4111-8111-111111111111")
	d.bindingMu.Unlock()
	var after team.Response
	d.agyPresence(&after)
	for _, p := range after.Presence {
		if p.Project == created.Project && p.Alias == "agy-a" {
			t.Fatalf("retired AGY member remained in snapshot: %#v", after.Presence)
		}
	}
}
