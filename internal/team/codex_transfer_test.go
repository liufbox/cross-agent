package team

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestMemberTransferCodexQueueRejoinIsolation(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "codex-transfer.db")
	store, err := Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	main, err := store.Do(Request{Op: "create", Project: "codex-transfer", Platform: "claude", Native: "main", Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "main", Secret: "main-secret", Challenge: main.Challenge}); err != nil {
		t.Fatal(err)
	}
	const nativeID = "123e4567-e89b-42d3-a456-426614174150"
	worker, err := store.Do(Request{Op: "join", Project: main.Project, Platform: "codex", Native: nativeID, Secret: "old-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: nativeID, Secret: "old-secret", Challenge: worker.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "send", Project: main.Project, Platform: "claude", Native: "main", Secret: "main-secret", ID: fmt.Sprintf("%d-codex-old", time.Now().Unix()), Target: "@worker", Route: "center", Text: "old queued body"}); err != nil {
		t.Fatal(err)
	}
	left, err := store.Do(Request{Op: "leave", Project: main.Project, Platform: "codex", Native: nativeID, Secret: "old-secret", State: "transfer", ID: worker.Self.ID, Limit: int(mustVersion(t, store, main.Project))})
	if err != nil || left.State != "LEFT" {
		t.Fatalf("Codex transfer=%+v %v", left, err)
	}
	queued, err := store.QueuedCodex()
	if err != nil || len(queued) != 0 {
		t.Fatalf("exited Codex remained dispatchable: %v %v", queued, err)
	}
	rejoined, err := store.Do(Request{Op: "join", Project: main.Project, Platform: "codex", Native: nativeID, Secret: "new-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: nativeID, Secret: "new-secret", Challenge: rejoined.Challenge}); err != nil {
		t.Fatal(err)
	}
	if rejoined.Self.ID == worker.Self.ID {
		t.Fatal("Codex rejoin reused member ID")
	}
	queued, err = store.QueuedCodex()
	if err != nil || len(queued) != 0 {
		t.Fatalf("old queue was assigned to new Codex identity: %v %v", queued, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	queued, err = store.QueuedCodex()
	if err != nil || len(queued) != 0 {
		t.Fatalf("restart reassigned old queue to new Codex identity: %v %v", queued, err)
	}
	ready, err := store.ReadyCodex()
	if err != nil || len(ready) != 1 {
		t.Fatalf("restart lost active Codex registrations: %v %v", ready, err)
	}
}
