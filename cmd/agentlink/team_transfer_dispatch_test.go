package main

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestMemberTransferClearsAGYBindingAndRejoinQueue(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "agy-transfer.db")
	store, err := team.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dispatch := newTeamDispatch(t.TempDir(), store)
	main, err := store.Do(team.Request{Op: "create", Project: "agy-transfer", Platform: "codex", Native: "main", Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", Challenge: main.Challenge}); err != nil {
		t.Fatal(err)
	}
	const nativeID = "123e4567-e89b-42d3-a456-426614174151"
	joined, err := dispatch.handle(context.Background(), team.Request{Op: "join", Project: main.Project, Platform: "antigravity", Native: nativeID, Secret: "old-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	verifyAGY := func(memberID, secret string) {
		t.Helper()
		pointer, err := store.BeginAGYChallenge(memberID)
		if err != nil {
			t.Fatal(err)
		}
		fetched, err := store.Do(team.Request{Op: "inbox", Project: main.Project, Platform: "antigravity", Native: nativeID, Secret: secret, ID: pointer})
		if err != nil || fetched.Challenge == "" {
			t.Fatalf("AGY control inbox=%+v %v", fetched, err)
		}
		if _, err := dispatch.handle(context.Background(), team.Request{Op: "verify", Project: main.Project, Platform: "antigravity", Native: nativeID, Secret: secret, Challenge: fetched.Challenge}); err != nil {
			t.Fatal(err)
		}
	}
	verifyAGY(joined.Self.ID, "old-secret")
	if _, err := store.Do(team.Request{Op: "send", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", ID: fmt.Sprintf("%d-agy-old", time.Now().Unix()), Target: "@worker", Route: "agy_sidecar", Text: "old AGY body"}); err != nil {
		t.Fatal(err)
	}
	preview, err := dispatch.handle(context.Background(), team.Request{Op: "leave", Platform: "antigravity", Native: nativeID, Secret: "old-secret"})
	if err != nil {
		t.Fatal(err)
	}
	left, err := dispatch.handle(context.Background(), team.Request{Op: "leave", Project: main.Project, Platform: "antigravity", Native: nativeID, Secret: "old-secret", State: "transfer", ID: joined.Self.ID, Limit: int(preview.Version)})
	if err != nil || left.State != "LEFT" {
		t.Fatalf("AGY transfer=%+v %v", left, err)
	}
	if dispatch.agy[nativeID] != nil {
		t.Fatal("exited AGY binding remained cached")
	}
	if _, err := store.ClaimAGY(joined.Self.ID, "old-attempt"); err == nil {
		t.Fatal("exited AGY member could claim old mail")
	}
	rejoined, err := dispatch.handle(context.Background(), team.Request{Op: "join", Project: main.Project, Platform: "antigravity", Native: nativeID, Secret: "new-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	verifyAGY(rejoined.Self.ID, "new-secret")
	if rejoined.Self.ID == joined.Self.ID || dispatch.agy[nativeID] == nil || dispatch.agy[nativeID].member.ID != rejoined.Self.ID {
		t.Fatal("AGY rejoin did not establish an isolated new binding")
	}
	if id, err := store.ClaimAGY(rejoined.Self.ID, "new-attempt"); err != nil || id != "" {
		t.Fatalf("old AGY queue reached new identity: id=%q err=%v", id, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = team.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if id, err := store.ClaimAGY(rejoined.Self.ID, "restart-attempt"); err != nil || id != "" {
		t.Fatalf("restart assigned old AGY queue to new identity: id=%q err=%v", id, err)
	}
}
