package team

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAdminRemoveReadyMemberPreservesHistoryAndAllowsRejoin(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "admin-remove.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	createResp, err := s.Do(Request{Op: "create", Project: "Proj", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-main", Alias: "master", Role: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-main", Challenge: createResp.Challenge}); err != nil {
		t.Fatal(err)
	}
	joinResp, err := s.Do(Request{Op: "join", Project: createResp.Project, Platform: "claude", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-claude", Alias: "worker", Role: "dev", Peer: "al-222222222222"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "claude", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-claude", Challenge: joinResp.Challenge}); err != nil {
		t.Fatal(err)
	}

	// Send one unsettled queued message to the Claude worker.
	if _, err := s.Do(Request{Op: "send", Project: createResp.Project, Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-main", Target: "@worker", Route: "center", Text: "keep me", ID: fmt.Sprintf("%d-admin-remove-1", time.Now().Unix())}); err != nil {
		t.Fatal(err)
	}

	// Refuses removing current main.
	if _, err := s.AdminRemove(createResp.Project, createResp.Self.ID, 0, true); err == nil || !strings.Contains(err.Error(), "main") {
		t.Fatalf("expected main refusal, got %v", err)
	}

	preview, err := s.AdminRemove(createResp.Project, joinResp.Self.ID, 0, true)
	if err != nil {
		t.Fatalf("preview failed: %v", err)
	}
	if preview.State != "PREVIEW" || preview.Counts["incoming"] != 1 {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	// Stale version fails.
	if _, err := s.AdminRemove(createResp.Project, joinResp.Self.ID, preview.Version-1, false); err == nil {
		t.Fatal("expected stale version error")
	}

	removed, err := s.AdminRemove(createResp.Project, joinResp.Self.ID, preview.Version, false)
	if err != nil {
		t.Fatalf("admin remove failed: %v", err)
	}
	if removed.State != "LEFT" || removed.Version != preview.Version+1 {
		t.Fatalf("unexpected remove result: %+v", removed)
	}

	// Unsettled message is preserved.
	var kept int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND target_id=? AND text='keep me'`, createResp.Project, joinResp.Self.ID).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("expected preserved message, kept=%d err=%v", kept, err)
	}

	// Old session can re-join with a rotated credential.
	rejoin, err := s.Do(Request{Op: "join", Project: createResp.Project, Platform: "claude", Native: "22222222-2222-4222-8222-222222222222", Secret: "s-claude-new", Alias: "worker2", Role: "dev", Peer: "al-222222222222"})
	if err != nil || rejoin.Self.State != "PENDING" {
		t.Fatalf("rejoin after admin remove failed: resp=%+v err=%v", rejoin, err)
	}
}

func TestAdminRemoveBlocksActiveLeaseAndWithdrawsPending(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "admin-pending.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	createResp, err := s.Do(Request{Op: "create", Project: "Proj2", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-main", Alias: "master", Role: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "s-main", Challenge: createResp.Challenge}); err != nil {
		t.Fatal(err)
	}

	// Pending member withdraw.
	pendingResp, err := s.Do(Request{Op: "join", Project: createResp.Project, Platform: "claude", Native: "33333333-3333-4333-8333-333333333333", Secret: "s-pending", Alias: "ghost", Role: "tmp", Peer: "al-333333333333"})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := s.AdminRemove(createResp.Project, pendingResp.Self.ID, 0, true)
	if err != nil || preview.State != "PREVIEW" {
		t.Fatalf("pending preview failed: resp=%+v err=%v", preview, err)
	}
	withdrawn, err := s.AdminRemove(createResp.Project, pendingResp.Self.ID, preview.Version, false)
	if err != nil || withdrawn.State != "WITHDRAWN" {
		t.Fatalf("pending withdraw failed: resp=%+v err=%v", withdrawn, err)
	}

	// Active lease blocks READY removal.
	readyResp, err := s.Do(Request{Op: "join", Project: createResp.Project, Platform: "claude", Native: "44444444-4444-4444-8444-444444444444", Secret: "s-ready", Alias: "busy", Role: "dev", Peer: "al-444444444444"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "claude", Native: "44444444-4444-4444-8444-444444444444", Secret: "s-ready", Challenge: readyResp.Challenge}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,state,created_at,updated_at,claim_until) VALUES('lease-1',?,1,?,?,?,'@busy','center','CLAIMED',?,?,?)`, createResp.Project, createResp.Self.ID, readyResp.Self.ID, uid(), now, now, now+120); err != nil {
		t.Fatal(err)
	}
	p2, err := s.AdminRemove(createResp.Project, readyResp.Self.ID, 0, true)
	if err != nil || p2.Counts["active_leases"] != 1 {
		t.Fatalf("expected active_leases=1, got resp=%+v err=%v", p2, err)
	}
	blocked, err := s.AdminRemove(createResp.Project, readyResp.Self.ID, p2.Version, false)
	if err != nil || blocked.State != "BLOCKED" {
		t.Fatalf("expected BLOCKED for active lease, got resp=%+v err=%v", blocked, err)
	}
}
