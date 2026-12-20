package team

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMailDiagnosticsAreReadOnlyScopedAndBodyFree(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-diagnostic", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "private body must not be returned"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.mail(Request{Op: "next"}, carol)
	if err != nil || len(claimed.Messages) != 1 {
		t.Fatalf("claim failed: %+v %v", claimed, err)
	}
	stageAt := time.Now().Unix() - 47
	if _, err := s.db.Exec(`UPDATE mail_messages SET updated_at=?,claim_until=? WHERE id=?`, stageAt, time.Now().Unix()+300, sent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "result", ID: sent.ID, State: "UNKNOWN", Reason: "CLAUDE_CHANNEL_FAILED"}, carol); err != nil {
		t.Fatal(err)
	}
	expiredID := uid()
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at,claim_until) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, expiredID, "p", 1000, "a", "c", "expired", "@carol", "center", "", "must remain untouched", "", "CLAIMED", stageAt-900, stageAt-900, stageAt-1); err != nil {
		t.Fatal(err)
	}

	got, err := s.mail(Request{Op: "status-id", ID: sent.ID}, carol)
	if err != nil || len(got.Messages) != 1 {
		t.Fatalf("exact diagnostic failed: %+v %v", got, err)
	}
	m := got.Messages[0]
	if got.State != "" || m.State != "UNKNOWN" || m.UnknownReason != "CLAUDE_CHANNEL_FAILED" || m.UnknownFrom != "CLAIMED" || m.UnknownWaitSeconds == nil || *m.UnknownWaitSeconds != m.UnknownAt-stageAt || m.Text != "" {
		t.Fatalf("unexpected diagnostic row: response=%+v message=%+v", got, m)
	}
	if m.CreatedAt == 0 || m.UpdatedAt == 0 || m.UnknownAt == 0 || m.ClaimUntil != 0 {
		t.Fatalf("missing lifecycle timestamps: %+v", m)
	}
	page, err := s.mail(Request{Op: "status-unknown", Limit: 10}, carol)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].ID != sent.ID || page.State != "" {
		t.Fatalf("unknown page mismatch: %+v %v", page, err)
	}
	var expiredState string
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, expiredID).Scan(&expiredState); err != nil || expiredState != "CLAIMED" {
		t.Fatalf("diagnostic query ran housekeeping: state=%q err=%v", expiredState, err)
	}
	encoded, err := jsonMarshalForTest(got)
	if err != nil || strings.Contains(encoded, "private body") || strings.Contains(encoded, "must remain untouched") {
		t.Fatalf("diagnostics exposed message text: %s (%v)", encoded, err)
	}
	if _, err := s.mail(Request{Op: "status-id", ID: uid()}, alice); err == nil || err.Error() != "no visible record" {
		t.Fatalf("missing ID did not return unified invisible result: %v", err)
	}
	master := Member{ID: "m", Project: "p", Platform: "codex", State: "READY", Main: true}
	if response, err := s.mail(Request{Op: "status-id", ID: sent.ID}, master); err != nil || len(response.Messages) != 1 {
		t.Fatalf("main could not inspect an unrelated member's message: %+v %v", response, err)
	}
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('b','p','codex','native-b','ben','worker','peer-b','s-b','READY')`); err != nil {
		t.Fatal(err)
	}
	ben := Member{ID: "b", Project: "p", Platform: "codex", State: "READY"}
	if _, err := s.mail(Request{Op: "status-id", ID: sent.ID}, ben); err == nil || err.Error() != "no visible record" {
		t.Fatalf("unauthorized exact query did not return unified invisible result: %v", err)
	}
	handoff := carol
	handoff.State = "HANDOFF"
	if response, err := s.mail(Request{Op: "status-id", ID: sent.ID}, handoff); err != nil || len(response.Messages) != 1 {
		t.Fatalf("handoff participant lost diagnostic read access: %+v %v", response, err)
	}
	if _, err := s.mail(Request{Op: "status-id", ID: sent.ID, State: "UNKNOWN"}, carol); err == nil {
		t.Fatal("status-id accepted a state filter")
	}
}

func TestMailDiagnosticUnknownReasonValidationAndFirstAck(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	nativeID := uid()
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at,claim_until,claimed_at,delivery_method) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		nativeID, "p", 99, "a", "m", fmt.Sprintf("%d-native-queue", time.Now().Unix()), "@master", "native", strings.Repeat("a", 64), "", "CLAIMED", time.Now().Unix(), time.Now().Unix(), time.Now().Unix()+300, time.Now().Unix(), "codex_queue"); err != nil {
		t.Fatal(err)
	}
	nativeSent := Response{ID: nativeID}
	if _, err := s.mail(Request{Op: "result", ID: nativeSent.ID, State: "UNKNOWN", Reason: "CODEX_QUEUE_TIMEOUT"}, alice); err != nil {
		t.Fatalf("Codex native sender could not report a local queue timeout: %v", err)
	}
	r := mailRequest("send", fmt.Sprintf("%d-reason", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "body"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	forged := Request{Op: "result", ID: sent.ID, State: "UNKNOWN", Reason: "SERVICE_RESTART"}
	if _, err := s.mail(forged, carol); err == nil {
		t.Fatal("client forged a service-only unknown reason")
	}
	if _, err := s.mail(Request{Op: "result", ID: sent.ID, State: "UNKNOWN", Reason: "CODEX_QUEUE_TIMEOUT"}, carol); err == nil {
		t.Fatal("Claude center target claimed a Codex timeout")
	}
	if _, err := s.mail(Request{Op: "result", ID: sent.ID, State: "UNKNOWN", Reason: "CLAUDE_CHANNEL_FAILED"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol); err != nil {
		t.Fatal(err)
	}
	var firstAck int64
	if err := s.db.QueryRow(`SELECT acked_at FROM mail_messages WHERE id=?`, sent.ID).Scan(&firstAck); err != nil || firstAck == 0 {
		t.Fatalf("first ACK timestamp was not stored: %d %v", firstAck, err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ACKED',acked_at=0 WHERE id=?`, sent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol); err != nil {
		t.Fatal(err)
	}
	var ackAfterDuplicate int64
	if err := s.db.QueryRow(`SELECT acked_at FROM mail_messages WHERE id=?`, sent.ID).Scan(&ackAfterDuplicate); err != nil || ackAfterDuplicate != 0 {
		t.Fatalf("duplicate ACK backfilled a legacy ACK timestamp: %d %v", ackAfterDuplicate, err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: sent.ID}, carol); err != nil {
		t.Fatal(err)
	}
	var directConsumeAck int64
	if err := s.db.QueryRow(`SELECT acked_at FROM mail_messages WHERE id=?`, sent.ID).Scan(&directConsumeAck); err != nil || directConsumeAck != 0 {
		t.Fatalf("consume fabricated an ACK timestamp: %d %v", directConsumeAck, err)
	}
}

func TestMailUnknownTimeoutReasonsAndStageWaitsUseFixedTime(t *testing.T) {
	s, _, _ := mailTestStore(t)
	const now int64 = 1_700_000_100
	claimID, attemptID := uid(), uid()
	for _, row := range []struct {
		id, state string
		created   int64
		updated   int64
	}{
		{claimID, "CLAIMED", now - 900, now - 900},
		{attemptID, "ATTEMPTED", now - 700, now - 47},
	} {
		if err := insertDiagnosticMessage(s, row.id, row.state, row.created, row.updated, now-1); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := mailHousekeeping(tx, now); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		id, reason, phase string
		wait              int64
	}{
		{claimID, "CLAIM_TIMEOUT", "CLAIMED", 900},
		{attemptID, "ACK_TIMEOUT", "ATTEMPTED", 47},
	} {
		var state, reason, phase string
		var unknownAt, wait int64
		if err := s.db.QueryRow(`SELECT state,unknown_reason,unknown_at,unknown_from,unknown_wait_seconds FROM mail_messages WHERE id=?`, want.id).Scan(&state, &reason, &unknownAt, &phase, &wait); err != nil {
			t.Fatal(err)
		}
		if state != "UNKNOWN" || reason != want.reason || unknownAt != now || phase != want.phase || wait != want.wait {
			t.Fatalf("timeout transition mismatch: state=%q reason=%q unknown_at=%d phase=%q wait=%d; want=%+v", state, reason, unknownAt, phase, wait, want)
		}
	}
}

func TestMailLegacyResultFallbackZeroWaitAndMissingUnknownTime(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	const fixed int64 = 1_700_000_100
	nativeID := uid()
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at,claim_until,claimed_at,delivery_method) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		nativeID, "p", 99, "a", "m", fmt.Sprintf("%d-native-fallback", time.Now().Unix()), "@master", "native", strings.Repeat("b", 64), "", "CLAIMED", fixed, fixed, fixed+300, fixed, "codex_thread"); err != nil {
		t.Fatal(err)
	}
	nativeSent := Response{ID: nativeID}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := mailResult(tx, Request{Op: "result", ID: nativeSent.ID, State: "UNKNOWN"}, alice, fixed); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	nativeFallback, err := s.mail(Request{Op: "status-id", ID: nativeSent.ID}, alice)
	if err != nil || len(nativeFallback.Messages) != 1 || nativeFallback.Messages[0].UnknownReason != "SENDER_REPORTED_UNKNOWN" || nativeFallback.Messages[0].UnknownWaitSeconds == nil || *nativeFallback.Messages[0].UnknownWaitSeconds != 0 {
		t.Fatalf("legacy native result fallback or zero wait missing: %+v %v", nativeFallback, err)
	}
	r := mailRequest("send", fmt.Sprintf("%d-fallback", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "payload"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET updated_at=? WHERE id=?`, fixed, sent.ID); err != nil {
		t.Fatal(err)
	}
	tx, err = s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := mailResult(tx, Request{Op: "result", ID: sent.ID, State: "UNKNOWN"}, carol, fixed); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := s.mail(Request{Op: "status-id", ID: sent.ID}, carol)
	if err != nil || len(got.Messages) != 1 {
		t.Fatalf("fallback diagnostic failed: %+v %v", got, err)
	}
	m := got.Messages[0]
	if m.UnknownReason != "CENTER_REPORTED_UNKNOWN" || m.UnknownFrom != "CLAIMED" || m.UnknownAt != fixed || m.UnknownWaitSeconds == nil || *m.UnknownWaitSeconds != 0 {
		t.Fatalf("legacy result fallback or known zero wait missing: %+v", m)
	}
	legacyID := uid()
	if err := insertDiagnosticMessage(s, legacyID, "UNKNOWN", fixed-100, fixed-100, 0); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := s.db.QueryRow(`UPDATE mail_messages SET unknown_reason='',unknown_at=0,unknown_from='',unknown_wait_seconds=0 WHERE id=? RETURNING id`, legacyID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	legacy, err := s.mail(Request{Op: "status-id", ID: id}, alice)
	if err != nil || len(legacy.Messages) != 1 || legacy.Messages[0].UnknownAt != 0 || legacy.Messages[0].UnknownWaitSeconds != nil {
		t.Fatalf("legacy unknown without timing was presented as known: %+v %v", legacy, err)
	}
	legacyJSON, err := jsonMarshalForTest(legacy)
	if err != nil || strings.Contains(legacyJSON, `"unknown_wait_seconds"`) {
		t.Fatalf("unknown wait was emitted for a legacy row with no timing: %s (%v)", legacyJSON, err)
	}
}

func TestMailOldAckDirectConsumeAndLateAckDiagnostics(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	const now int64 = 1_700_000_100
	oldAckID := uid()
	if err := insertDiagnosticMessage(s, oldAckID, "ACKED", now-50, now-50, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: oldAckID}, carol); err != nil {
		t.Fatal(err)
	}
	var oldAckAt int64
	if err := s.db.QueryRow(`SELECT acked_at FROM mail_messages WHERE id=?`, oldAckID).Scan(&oldAckAt); err != nil || oldAckAt != 0 {
		t.Fatalf("duplicate ACK backfilled an old ACKED row: at=%d err=%v", oldAckAt, err)
	}
	consumeReq := mailRequest("send", fmt.Sprintf("%d-direct-consume", time.Now().Unix()))
	consumeReq.Target, consumeReq.Route, consumeReq.Text = "@carol", "center", "consume directly"
	consumeSent, err := s.mail(consumeReq, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: consumeSent.ID}, carol); err != nil {
		t.Fatal(err)
	}
	var directAck, consumed int64
	if err := s.db.QueryRow(`SELECT acked_at,consumed_at FROM mail_messages WHERE id=?`, consumeSent.ID).Scan(&directAck, &consumed); err != nil || directAck != 0 || consumed == 0 {
		t.Fatalf("direct consumption invented an ACK timestamp: acked=%d consumed=%d err=%v", directAck, consumed, err)
	}
	lateReq := mailRequest("send", fmt.Sprintf("%d-late-ack", time.Now().Unix()))
	lateReq.Target, lateReq.Route, lateReq.Text = "@carol", "center", "will close"
	lateSent, err := s.mail(lateReq, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "result", ID: lateSent.ID, State: "UNKNOWN"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "close-unknown", ID: lateSent.ID}, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: lateSent.ID}, carol); err != nil {
		t.Fatal(err)
	}
	late, err := s.mail(Request{Op: "status-id", ID: lateSent.ID}, alice)
	if err != nil || len(late.Messages) != 1 || late.Messages[0].State != "CLOSED_UNKNOWN" || late.Messages[0].UnknownReason != "CENTER_REPORTED_UNKNOWN" || late.Messages[0].LateAckAt == 0 {
		t.Fatalf("closed late ACK was not retained for diagnostics: %+v %v", late, err)
	}
}

func insertDiagnosticMessage(s *Store, id, state string, createdAt, updatedAt, claimUntil int64) error {
	_, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at,claim_until) VALUES(?, 'p', (SELECT COALESCE(MAX(seq),0)+1000 FROM mail_messages WHERE project='p'), ?, 'c', ?, '@carol', 'center', '', 'body', '', ?, ?, ?, ?)`, id, "a", "test-"+id, state, createdAt, updatedAt, claimUntil)
	return err
}

func TestInitMailUpgradesLegacyColumnsBeforeRestartRecovery(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE mail_messages (
id TEXT PRIMARY KEY, project TEXT NOT NULL, seq INTEGER NOT NULL, sender_id TEXT NOT NULL,
target_id TEXT NOT NULL, request_id TEXT NOT NULL, target_address TEXT NOT NULL,
route TEXT NOT NULL, digest TEXT NOT NULL DEFAULT '', text TEXT NOT NULL DEFAULT '',
ref TEXT NOT NULL DEFAULT '', state TEXT NOT NULL, created_at INTEGER NOT NULL,
updated_at INTEGER NOT NULL, claim_until INTEGER NOT NULL DEFAULT 0,
consumed_at INTEGER NOT NULL DEFAULT 0, expires_at INTEGER NOT NULL DEFAULT 0)`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	stageAt := now - 47
	_, err = db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,state,created_at,updated_at,claim_until) VALUES('legacy','p',1,'s','t','r','@t','center','CLAIMED',?,?,?)`, now-500, stageAt, now+100)
	if err != nil {
		t.Fatal(err)
	}
	if err := initMail(db); err != nil {
		t.Fatal(err)
	}
	var state, reason, phase string
	var unknownAt, wait int64
	if err := db.QueryRow(`SELECT state,unknown_reason,unknown_at,unknown_from,unknown_wait_seconds FROM mail_messages WHERE id='legacy'`).Scan(&state, &reason, &unknownAt, &phase, &wait); err != nil {
		t.Fatal(err)
	}
	if state != "UNKNOWN" || reason != "SERVICE_RESTART" || unknownAt == 0 || phase != "CLAIMED" || wait != unknownAt-stageAt {
		t.Fatalf("legacy startup recovery lost phase timing: state=%q reason=%q unknown_at=%d phase=%q wait=%d stage_at=%d", state, reason, unknownAt, phase, wait, stageAt)
	}
}

func TestMailDiagnosticQueryPlanUsesStatusIndex(t *testing.T) {
	s, _, _ := mailTestStore(t)
	for _, scenario := range []struct {
		op    string
		main  bool
		args  []any
		want  string
		label string
	}{
		{"status-unknown", true, []any{"p", 0, 50}, "mail_status_active", "main UNKNOWN"},
		{"status-unknown", false, []any{"p", "a", "a", 0, 50}, "mail_status_active", "member UNKNOWN"},
		{"status-id", true, []any{"p", uid()}, "mail_messages", "main exact"},
		{"status-id", false, []any{"p", "a", "a", uid()}, "mail_messages", "member exact"},
	} {
		query := `EXPLAIN QUERY PLAN ` + mailDiagnosticQuery(scenario.op, scenario.main)
		rows, err := s.db.Query(query, scenario.args...)
		if err != nil {
			t.Fatalf("%s EXPLAIN failed: %v", scenario.label, err)
		}
		var details []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(details, "\n")
		if !strings.Contains(joined, scenario.want) {
			t.Fatalf("%s query plan did not use expected index %q: %s", scenario.label, scenario.want, joined)
		}
	}
}

func jsonMarshalForTest(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}
