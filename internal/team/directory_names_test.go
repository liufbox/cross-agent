package team

import (
	"context"
	"path/filepath"
	"testing"
)

func TestReadProjectDirectoryNamesFiltersToActiveReadyMembers(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "team.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	masterNative := "11111111-1111-4111-8111-111111111111"
	created, err := s.Do(Request{Op: "create", Project: "proj-a", Platform: "codex", Native: masterNative, Secret: "sec-m", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "codex", Native: masterNative, Secret: "sec-m", Challenge: created.Challenge}); err != nil {
		t.Fatal(err)
	}

	readyClaudeNative := "22222222-2222-4222-8222-222222222222"
	joinedReady, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "claude", Native: readyClaudeNative, Secret: "sec-r", Alias: "dev", Peer: "al-222222222222"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "claude", Native: readyClaudeNative, Secret: "sec-r", Challenge: joinedReady.Challenge}); err != nil {
		t.Fatal(err)
	}

	// PENDING member must be excluded.
	pendingNative := "33333333-3333-4333-8333-333333333333"
	if _, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "codex", Native: pendingNative, Secret: "sec-p", Alias: "pending-user"}); err != nil {
		t.Fatal(err)
	}

	// Exited member must be excluded.
	exitNative := "44444444-4444-4444-8444-444444444444"
	joinedExit, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "codex", Native: exitNative, Secret: "sec-e", Alias: "exited-user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "codex", Native: exitNative, Secret: "sec-e", Challenge: joinedExit.Challenge}); err != nil {
		t.Fatal(err)
	}
	preview, err := s.Do(Request{Op: "leave", Project: created.Project, Platform: "codex", Native: exitNative, Secret: "sec-e"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "leave", Project: created.Project, Platform: "codex", Native: exitNative, Secret: "sec-e", State: "begin", ID: preview.Self.ID, Limit: int(preview.Version)}); err != nil {
		t.Fatal(err)
	}

	// Retired member must be excluded.
	retiredNative := "55555555-5555-4555-8555-555555555555"
	joinedRetired, err := s.Do(Request{Op: "join", Project: created.Project, Platform: "codex", Native: retiredNative, Secret: "sec-x", Alias: "retired-user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: created.Project, Platform: "codex", Native: retiredNative, Secret: "sec-x", Challenge: joinedRetired.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE members SET native='retired:' || id WHERE project=? AND alias='retired-user'`, created.Project); err != nil {
		t.Fatal(err)
	}

	// Other project member must be excluded.
	otherNative := "66666666-6666-4666-8666-666666666666"
	otherProj, err := s.Do(Request{Op: "create", Project: "proj-b", Platform: "codex", Native: otherNative, Secret: "sec-o", Alias: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: otherProj.Project, Platform: "codex", Native: otherNative, Secret: "sec-o", Challenge: otherProj.Challenge}); err != nil {
		t.Fatal(err)
	}

	rows, err := ReadProjectDirectoryNames(context.Background(), dbPath, created.Project)
	if err != nil {
		t.Fatalf("ReadProjectDirectoryNames failed: %v", err)
	}
	got := make(map[string]DirectoryNameMember, len(rows))
	for _, r := range rows {
		got[r.Member.Alias] = r
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 active ready members, got %d: %+v", len(got), rows)
	}
	if got["pm"].Native != masterNative || got["dev"].Native != readyClaudeNative || got["dev"].Peer != "al-222222222222" {
		t.Fatalf("unexpected member data: %+v", got)
	}
	if _, err := ReadProjectDirectoryNames(context.Background(), dbPath, "not-a-uuid"); err == nil {
		t.Fatal("expected invalid project ID error")
	}
	if _, err := ReadProjectDirectoryNames(context.Background(), "", created.Project); err == nil {
		t.Fatal("expected empty path error")
	}
}
