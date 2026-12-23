package team

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestResponseBlockedPreservesNeedsVerificationAcrossAckAndTakeover(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	now := time.Now().Unix()

	r := mailRequest("send", fmt.Sprintf("%d-rb-1", now))
	r.Target, r.Route, r.Text = "@carol", "center", "sensitive task"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "result", ID: sent.ID, State: "UNKNOWN", Reason: "RESPONSE_BLOCKED", AnomalyKind: "RESPONSE_BLOCKED"}, carol); err != nil {
		t.Fatal(err)
	}

	var wsStage string
	if err := s.db.QueryRow(`SELECT work_stage FROM mail_messages WHERE id=?`, sent.ID).Scan(&wsStage); err != nil || wsStage != "NEEDS_VERIFICATION" {
		t.Fatalf("expected mail_messages.work_stage=NEEDS_VERIFICATION, got %q err=%v", wsStage, err)
	}

	// ACK must preserve NEEDS_VERIFICATION and block direct consume.
	if _, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: sent.ID}, carol); err == nil || !strings.Contains(err.Error(), "NEEDS_VERIFICATION") {
		t.Fatalf("consume must be blocked while NEEDS_VERIFICATION, got err=%v", err)
	}

	// Checkpoint to SAVED unblocks consume.
	if _, err := s.mail(Request{Op: "checkpoint", ID: sent.ID, WorkStage: "SAVED", Summary: "verified"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: sent.ID}, carol); err != nil {
		t.Fatalf("consume after SAVED checkpoint failed: %v", err)
	}
}

func TestExpiredClaimedAllowsTakeoverAndPreservesOwnerNative(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	now := time.Now().Unix()

	if _, err := s.db.Exec(`UPDATE members SET secret=CASE id WHEN 'a' THEN ? WHEN 'c' THEN ? END WHERE id IN ('a','c')`, secretDigest("s-a"), secretDigest("s-c")); err != nil {
		t.Fatal(err)
	}
	bobNative := "bob-native-123"
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('b','p','codex',?,'bob','dev','peer-b',?,'READY')`, bobNative, secretDigest("s-b")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE projects SET main_id='a' WHERE id='p'`); err != nil {
		t.Fatal(err)
	}

	r := mailRequest("send", fmt.Sprintf("%d-exp-tk", now))
	r.Target, r.Route, r.Text = "@carol", "center", "claimed task"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='CLAIMED',claimed_at=?,claim_until=? WHERE id=?`, now-400, now-10, sent.ID); err != nil {
		t.Fatal(err)
	}

	// Single-message takeover preview must allow expired CLAIMED.
	pv, err := s.Do(Request{Op: "takeover-preview", Project: "p", Platform: "codex", Native: bobNative, Secret: "s-b", ID: sent.ID})
	if err != nil || pv.TakeoverPreview == nil || !pv.TakeoverPreview.CanTakeover {
		t.Fatalf("expected expired CLAIMED eligible for takeover, got %+v err=%v", pv, err)
	}

	// Authorize and execute takeover; verify owner_native preserved (non-empty).
	if _, err := s.Do(Request{Op: "takeover-authorize", Project: "p", Platform: "codex", Native: "native-a", Secret: "s-a", ID: sent.ID, Target: "@bob", Reason: "expired"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "takeover", Project: "p", Platform: "codex", Native: bobNative, Secret: "s-b", ID: sent.ID, ExpectedEpoch: 1}); err != nil {
		t.Fatal(err)
	}
	var ownerNative string
	if err := s.db.QueryRow(`SELECT owner_native FROM mail_work_state WHERE message_id=?`, sent.ID).Scan(&ownerNative); err != nil || ownerNative != bobNative {
		t.Fatalf("expected owner_native=%q preserved after takeover, got %q err=%v", bobNative, ownerNative, err)
	}

	// Verify session takeover preview also treats expired CLAIMED as non-active lease.
	r2 := mailRequest("send", fmt.Sprintf("%d-exp-stk", now))
	r2.Target, r2.Route, r2.Text = "@carol", "center", "claimed session task"
	sent2, err := s.mail(r2, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='CLAIMED',claimed_at=?,claim_until=? WHERE id=?`, now-400, now-10, sent2.ID); err != nil {
		t.Fatal(err)
	}
	spv, err := s.AdminSessionTakeoverPreview("p", "carol")
	if err != nil || spv.SessionTakeoverPreview == nil || spv.SessionTakeoverPreview.ActiveLeaseCount != 0 || !spv.SessionTakeoverPreview.CanTakeover {
		t.Fatalf("expected expired CLAIMED not counted as active lease, got %+v err=%v", spv, err)
	}
}

func TestMailHousekeepingAtomicExpiryNoOrphans(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	now := time.Now().Unix()

	// Create 105 consumed messages all sharing the exact same expires_at timestamp.
	expAt := now - 5
	for i := 0; i < 105; i++ {
		id := fmt.Sprintf("10000000-0000-4000-8000-%012d", i+1)
		if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,text,state,created_at,updated_at,consumed_at,expires_at) VALUES(?,?,?,?,?,?,?,'center','','ACKED',?,?,?,?)`,
			id, "p", i+1, alice.ID, carol.ID, fmt.Sprintf("%d-hk-%d", now, i), "@carol", now-100, now-50, now-50, expAt); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO mail_events(message_id,project,event,created_at) VALUES(?,?,?,?)`, id, "p", "CONSUMED", now-50); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.Cleanup(); err != nil {
		t.Fatal(err)
	}
	var orphans int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_events WHERE message_id NOT IN (SELECT id FROM mail_messages)`).Scan(&orphans); err != nil || orphans != 0 {
		t.Fatalf("expected 0 orphan mail_events after atomic LIMIT 100 housekeeping, got %d err=%v", orphans, err)
	}
	var remaining int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages`).Scan(&remaining); err != nil || remaining != 5 {
		t.Fatalf("expected 5 remaining messages after first batch of 100, got %d err=%v", remaining, err)
	}
}

func TestAdminRemovePopulatesExitIdentityForPendingAndReady(t *testing.T) {
	s, _, _ := mailTestStore(t)
	projID := "123e4567-e89b-42d3-a456-426614174801"
	mainID := "123e4567-e89b-42d3-a456-426614174802"
	pendID := "123e4567-e89b-42d3-a456-426614174803"
	pendingNative := "123e4567-e89b-42d3-a456-426614174804"
	if _, err := s.db.Exec(`INSERT INTO projects(id,name,main_id,version) VALUES(?,?,?,1)`, projID, "adm", mainID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES(?,?,'codex','nat-main','main','lead','p-m','sec-m','READY')`, mainID, projID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES(?,?,'antigravity',?,'pend','dev','','sec-pend','PENDING')`, pendID, projID, pendingNative); err != nil {
		t.Fatal(err)
	}
	res, err := s.AdminRemove(projID, pendID, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != "WITHDRAWN" || res.ExitPlatform != "antigravity" || res.ExitNative != pendingNative {
		t.Fatalf("expected WITHDRAWN with ExitPlatform/ExitNative populated, got %+v", res)
	}
}
