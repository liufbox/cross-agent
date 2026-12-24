package team

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClaudeSilentDropStateAndAutoHeal(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	now := time.Now().Unix()

	sendCenter := func(suffix string) string {
		t.Helper()
		r := mailRequest("send", fmt.Sprintf("%d-sd-%s", now, suffix))
		r.Target, r.Route, r.Text = "@carol", "center", "msg "+suffix
		out, err := s.mail(r, alice)
		if err != nil {
			t.Fatal(err)
		}
		return out.ID
	}

	m1 := sendCenter("1")
	m2 := sendCenter("2")
	m3 := sendCenter("3")
	m4 := sendCenter("4")

	// Mark m1 and m2 as unrecovered ACK_TIMEOUT in the last 24h.
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',unknown_at=?,claim_until=0 WHERE id IN (?,?)`, now-300, m1, m2); err != nil {
		t.Fatal(err)
	}
	// Mark m3 as active in-flight ATTEMPTED, m4 as expired ATTEMPTED.
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ATTEMPTED',claim_until=? WHERE id=?`, now+300, m3); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ATTEMPTED',claim_until=? WHERE id=?`, now-30, m4); err != nil {
		t.Fatal(err)
	}

	got, err := s.ClaudeSilentDropState("p", carol.ID, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	// 2 UNKNOWN(ACK_TIMEOUT) + 1 expired ATTEMPTED = 3; active in-flight = 1.
	if got.ConsecutiveTimeouts != 3 || got.InFlight != 1 || got.ExpiredInFlight != 1 {
		t.Fatalf("unexpected silent-drop state: %+v", got)
	}

	// Any newer in-memory lastContact (> unknown_at and > expired claim_until) resets count to 0.
	healed, err := s.ClaudeSilentDropState("p", carol.ID, now, now-10)
	if err != nil {
		t.Fatal(err)
	}
	if healed.ConsecutiveTimeouts != 0 || healed.InFlight != 1 {
		t.Fatalf("expected lastContact auto-heal, got %+v", healed)
	}

	// A newer ACK persisted in DB also resets count to 0.
	m5 := sendCenter("5")
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ACKED',acked_at=? WHERE id=?`, now+5, m5); err != nil {
		t.Fatal(err)
	}
	ackedHeal, err := s.ClaudeSilentDropState("p", carol.ID, now+10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ackedHeal.ConsecutiveTimeouts != 0 {
		t.Fatalf("expected DB ACK auto-heal, got %+v", ackedHeal)
	}

	// Outbound send from Claude after timeout must NOT clear consecutive timeouts.
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',unknown_at=?,claim_until=0 WHERE id IN (?,?)`, now-2, m1, m2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET acked_at=0 WHERE id=?`, m5); err != nil {
		t.Fatal(err)
	}
	rOut := mailRequest("send", fmt.Sprintf("%d-sd-out", now))
	rOut.Target, rOut.Route, rOut.Text = "@alice", "center", "reply"
	if _, err := s.mail(rOut, carol); err != nil {
		t.Fatal(err)
	}
	sentNoHeal, err := s.ClaudeSilentDropState("p", carol.ID, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if sentNoHeal.ConsecutiveTimeouts < 2 {
		t.Fatalf("outbound send must NOT heal silent-drop timeouts, got %+v", sentNoHeal)
	}

	// Verify CleanupExpired transitions expired ATTEMPTED without WAL checkpoint.
	mExp := sendCenter("exp")
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ATTEMPTED',claim_until=? WHERE id=?`, now-25, mExp); err != nil {
		t.Fatal(err)
	}
	if err := s.CleanupExpired(); err != nil {
		t.Fatal(err)
	}
	var expState, expReason string
	if err := s.db.QueryRow(`SELECT state,unknown_reason FROM mail_messages WHERE id=?`, mExp).Scan(&expState, &expReason); err != nil || expState != "UNKNOWN" || expReason != "ACK_TIMEOUT" {
		t.Fatalf("expected UNKNOWN/ACK_TIMEOUT, got %s/%s err=%v", expState, expReason, err)
	}

	// ContactMember must NOT be set on next/result/result-retry.
	m6 := sendCenter("6")
	claimed, err := s.mail(Request{Op: "next"}, carol)
	if err != nil || claimed.ContactMember.ID != "" {
		t.Fatalf("next must not set ContactMember: %+v %v", claimed, err)
	}
	if res, err := s.mail(Request{Op: "result", ID: m6, State: "ATTEMPTED"}, carol); err != nil || res.ContactMember.ID != "" {
		t.Fatalf("result must not set ContactMember: %+v %v", res, err)
	}
	rec, err := s.mail(Request{Op: "recover"}, carol)
	if err != nil || rec.ContactMember.ID != carol.ID {
		t.Fatalf("recover must set ContactMember: %+v %v", rec, err)
	}
}

func TestMailSendWarnsWhenClaudeChannelSilentDrop(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	now := time.Now().Unix()

	for _, suf := range []string{"a", "b"} {
		r := mailRequest("send", fmt.Sprintf("%d-w-%s", now, suf))
		r.Target, r.Route, r.Text = "@carol", "center", "old "+suf
		sent, err := s.mail(r, alice)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',unknown_at=?,claim_until=0 WHERE id=?`, now-120, sent.ID); err != nil {
			t.Fatal(err)
		}
	}

	r := mailRequest("send", fmt.Sprintf("%d-w-new", now))
	r.Target, r.Route, r.Text = "@carol", "center", "new message"
	out, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != "QUEUED" {
		t.Fatalf("expected QUEUED, got %s", out.State)
	}
	if !strings.Contains(out.Warning, "2 unrecovered ACK_TIMEOUT") {
		t.Fatalf("missing existing warning substring: %q", out.Warning)
	}
	if !strings.Contains(out.Warning, "Claude channel delivery is paused (message remains safely QUEUED)") {
		t.Fatalf("missing silent-drop paused guidance: %q", out.Warning)
	}
}

func TestReadHealthDetectsSilentDropClaudeAndLegacySchema(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "team.db")
	s := healthTestStore(t, dbPath)
	now := time.Now()
	nowUnix := now.Unix()
	healthAddProject(t, s, "p1", "proj", "m-claude")
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('m-codex','p1','codex','nat-x','dev','dev','p-x','sec-x','READY')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('m-claude','p1','claude','nat-c','pm','pm','p-c','sec-c','READY')`); err != nil {
		t.Fatal(err)
	}
	healthAddMessage(t, s, "p1", "u1", "m-codex", "m-claude", "center", "UNKNOWN", nowUnix-900, 0, 0)
	healthAddMessage(t, s, "p1", "u2", "m-codex", "m-claude", "center", "UNKNOWN", nowUnix-800, 0, 0)
	healthAddMessage(t, s, "p1", "q1", "m-codex", "m-claude", "center", "QUEUED", nowUnix-60, 0, 0)
	if _, err := s.db.Exec(`UPDATE mail_messages SET unknown_reason='ACK_TIMEOUT',unknown_at=? WHERE id IN ('u1','u2')`, nowUnix-300); err != nil {
		t.Fatal(err)
	}

	projects, err := ReadHealth(context.Background(), dbPath, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 || len(projects[0].SilentDropClaude) != 1 {
		t.Fatalf("expected 1 silent-drop Claude entry, got %+v", projects)
	}
	sd := projects[0].SilentDropClaude[0]
	if sd.Alias != "pm" || sd.ConsecutiveTimeouts != 2 || sd.QueuedWaiting != 1 {
		t.Fatalf("unexpected silent-drop summary: %+v", sd)
	}

	// ACK after unknown_at clears silent drop in ReadHealth.
	healthAddMessage(t, s, "p1", "ack1", "m-codex", "m-claude", "center", "ACKED", nowUnix-10, 0, 0)
	if _, err := s.db.Exec(`UPDATE mail_messages SET acked_at=? WHERE id='ack1'`, nowUnix-5); err != nil {
		t.Fatal(err)
	}
	projects, err = ReadHealth(context.Background(), dbPath, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects[0].SilentDropClaude) != 0 {
		t.Fatalf("expected silent-drop cleared after ACK, got %+v", projects[0].SilentDropClaude)
	}

	// Legacy schema without unknown_reason/unknown_at must not error.
	legacyPath := filepath.Join(t.TempDir(), "legacy.db")
	legacy := healthTestStore(t, legacyPath)
	healthAddProject(t, legacy, "p1", "proj", "m-claude")
	if _, err := legacy.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('m-claude','p1','claude','nat-c','pm','pm','p-c','sec-c','READY')`); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.db.Exec(`ALTER TABLE mail_messages DROP COLUMN unknown_reason`); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.db.Exec(`ALTER TABLE mail_messages DROP COLUMN unknown_at`); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadHealth(context.Background(), legacyPath, now); err != nil {
		t.Fatalf("legacy schema ReadHealth failed: %v", err)
	}
}

func TestClaudeSilentDropClaimedAtAttributionAndReleaseSuperseded(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	now := time.Now().Unix()

	sendCenter := func(suffix string) string {
		t.Helper()
		r := mailRequest("send", fmt.Sprintf("%d-sup-%s", now, suffix))
		r.Target, r.Route, r.Text = "@carol", "center", "msg "+suffix
		out, err := s.mail(r, alice)
		if err != nil {
			t.Fatal(err)
		}
		return out.ID
	}

	old1 := sendCenter("old1")
	old2 := sendCenter("old2")
	new1 := sendCenter("new1")
	connectAt := now + 10

	// old1 already expired to ACK_TIMEOUT AFTER connectAt, but was CLAIMED BEFORE connectAt.
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',claimed_at=?,unknown_at=?,claim_until=0 WHERE id=?`, now-500, connectAt+100, old1); err != nil {
		t.Fatal(err)
	}
	// old2 is still ATTEMPTED from before connectAt.
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ATTEMPTED',claimed_at=?,claim_until=? WHERE id=?`, now-400, connectAt+200, old2); err != nil {
		t.Fatal(err)
	}
	// new1 is ATTEMPTED from AFTER connectAt.
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ATTEMPTED',claimed_at=?,claim_until=? WHERE id=?`, connectAt+5, connectAt+605, new1); err != nil {
		t.Fatal(err)
	}

	// Because old1 & old2 were claimed BEFORE connectAt, they must NOT blame the new channel.
	// Active unexpired InFlight still counts both old2 and new1 until ReleaseSupersededClaudeInFlight runs.
	st, err := s.ClaudeSilentDropState("p", carol.ID, connectAt+150, connectAt)
	if err != nil {
		t.Fatal(err)
	}
	if st.ConsecutiveTimeouts != 0 || st.InFlight != 2 {
		t.Fatalf("old-channel claimed_at rows must not blame new channel, while unexpired InFlight counts all live rows: %+v", st)
	}

	// ReleaseSupersededClaudeInFlight transitions ONLY old2 to UNKNOWN(SESSION_INTERRUPTED), leaving new1 untouched.
	released, err := s.ReleaseSupersededClaudeInFlight("p", carol.ID, connectAt, connectAt)
	if err != nil {
		t.Fatal(err)
	}
	if released != 1 {
		t.Fatalf("expected 1 superseded row released, got %d", released)
	}
	stAfter, err := s.ClaudeSilentDropState("p", carol.ID, connectAt+150, connectAt)
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.ConsecutiveTimeouts != 0 || stAfter.InFlight != 1 {
		t.Fatalf("after releasing superseded row, expected ConsecutiveTimeouts=0 InFlight=1, got %+v", stAfter)
	}
	var sOld2, rOld2, sNew1 string
	if err := s.db.QueryRow(`SELECT state,unknown_reason FROM mail_messages WHERE id=?`, old2).Scan(&sOld2, &rOld2); err != nil || sOld2 != "UNKNOWN" || rOld2 != "SESSION_INTERRUPTED" {
		t.Fatalf("old2 expected UNKNOWN/SESSION_INTERRUPTED, got %s/%s err=%v", sOld2, rOld2, err)
	}
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, new1).Scan(&sNew1); err != nil || sNew1 != "ATTEMPTED" {
		t.Fatalf("new1 must remain ATTEMPTED, got %s err=%v", sNew1, err)
	}
}

func TestClaudeSilentDropCountsOverlappingSameChannelTimeouts(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	now := time.Now().Unix()

	sendCenter := func(suffix string) string {
		t.Helper()
		r := mailRequest("send", fmt.Sprintf("%d-ovl-%s", now, suffix))
		r.Target, r.Route, r.Text = "@carol", "center", "msg "+suffix
		out, err := s.mail(r, alice)
		if err != nil {
			t.Fatal(err)
		}
		return out.ID
	}

	m1 := sendCenter("1")
	m2 := sendCenter("2")
	m3 := sendCenter("3")
	m4 := sendCenter("4")
	healAt := now - 1000

	// Concurrent m1 & m2 on the same channel instance:
	// m1 claimed T-900, ACKed T-600; m2 claimed T-888, timed out T-280 (AFTER m1 ACK).
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ACKED',claimed_at=?,acked_at=?,consumed_at=? WHERE id=?`, now-900, now-600, now-590, m1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',claimed_at=?,unknown_at=?,claim_until=0 WHERE id=?`, now-888, now-280, m2); err != nil {
		t.Fatal(err)
	}
	// Subsequent m3 claimed T-200, expired ATTEMPTED at T-10 (not yet cleaned to UNKNOWN).
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ATTEMPTED',claimed_at=?,claim_until=? WHERE id=?`, now-200, now-10, m3); err != nil {
		t.Fatal(err)
	}
	// m4 active in-flight.
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ATTEMPTED',claimed_at=?,claim_until=? WHERE id=?`, now-5, now+595, m4); err != nil {
		t.Fatal(err)
	}

	st, err := s.ClaudeSilentDropState("p", carol.ID, now, healAt)
	if err != nil {
		t.Fatal(err)
	}
	if st.ConsecutiveTimeouts != 2 || st.ExpiredInFlight != 1 || st.InFlight != 1 {
		t.Fatalf("expected overlapping same-channel timeout m2 + expired m3 to count as 2 (InFlight=1), got %+v", st)
	}
}
