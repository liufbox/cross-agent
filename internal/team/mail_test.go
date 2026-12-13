package team

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mailTestStore(t *testing.T) (*Store, Member, Member) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	_, err = s.db.Exec(`INSERT INTO projects(id,name,main_id,version) VALUES('p','Project','m',1)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES
		('m','p','codex','native-m','master','main','peer-m','s-m','READY'),
		('a','p','codex','native-a','alice','worker','peer-a','s-a','READY'),
		('c','p','claude','native-c','carol','worker','peer-c','s-c','READY')`)
	if err != nil {
		t.Fatal(err)
	}
	return s, Member{ID: "a", Project: "p", Platform: "codex", Alias: "alice", State: "READY"}, Member{ID: "c", Project: "p", Platform: "claude", Alias: "carol", State: "READY"}
}

func mailRequest(op, id string) Request { return Request{Op: op, Project: "p", ID: id} }

func TestMailNativeOnlyAndReplay(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	resolved, err := s.mail(Request{Op: "resolve", Project: "p", Target: "@master"}, alice)
	if err != nil || resolved.Route != "native" || resolved.Target != "m" || resolved.Peer != "peer-m" || resolved.Self.Alias != "alice" || resolved.Self.Peer != "" {
		t.Fatalf("bad same-platform resolution: response=%+v err=%v", resolved, err)
	}
	text := "must never enter central storage"
	d := sha256.Sum256([]byte(text))
	r := mailRequest("send", fmt.Sprintf("%d-uuid", time.Now().Unix()))
	r.Target, r.Route, r.Digest, r.Query = "@master", "native", hex.EncodeToString(d[:]), "m"
	got, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if got.Route != "native" || got.Peer != "peer-m" || got.State != "CLAIMED" || got.ID == "" {
		t.Fatalf("unexpected native send response: %+v", got)
	}
	var body string
	if err := s.db.QueryRow(`SELECT COALESCE(text,'') FROM mail_messages WHERE id=?`, got.ID).Scan(&body); err != nil || body != "" {
		t.Fatalf("native body stored: body=%q err=%v", body, err)
	}
	replay, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if replay.ID != got.ID || replay.State != "REPLAY" || replay.Peer != "" {
		t.Fatalf("native replay could be called again: %+v", replay)
	}
	r.Route = "center"
	if _, err := s.mail(r, alice); err == nil {
		t.Fatal("same-platform send must reject center fallback")
	}
}

func TestMailResolveRetryKeepsOriginalRouteAcrossMasterChange(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	digest := sha256.Sum256([]byte("direct body"))
	r := Request{
		Op: "resolve", Project: "p", Target: "@master", ID: fmt.Sprintf("%d-resolve-retry", time.Now().Unix()),
		Digest: hex.EncodeToString(digest[:]), Query: "m",
	}
	resolved, err := s.mail(r, alice)
	if err != nil || resolved.Route != "native" || resolved.Target != "m" || resolved.Peer != "peer-m" {
		t.Fatalf("initial resolve failed: response=%+v err=%v", resolved, err)
	}
	send := r
	send.Op, send.Route = "send", resolved.Route
	sent, err := s.mail(send, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE projects SET main_id='c' WHERE id='p'`); err != nil {
		t.Fatal(err)
	}
	replay, err := s.mail(r, alice)
	if err != nil || replay.State != "REPLAY" || replay.ID != sent.ID || replay.Target != "m" || replay.Route != "native" || replay.Peer != "" {
		t.Fatalf("resolve replay changed route or exposed peer: response=%+v err=%v", replay, err)
	}
	changed := r
	changed.Digest = strings.Repeat("0", 64)
	if _, err := s.mail(changed, alice); err == nil {
		t.Fatal("resolve replay accepted a different digest")
	}
	changed = r
	changed.Target = "@carol"
	if _, err := s.mail(changed, alice); err == nil {
		t.Fatal("resolve replay accepted a changed target address")
	}
}

func TestMailCenterConsumeAndPaging(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	for i := 0; i < 53; i++ {
		r := mailRequest("send", fmt.Sprintf("%d-%03d", time.Now().Unix(), i))
		r.Target, r.Route, r.Text = "@carol", "center", fmt.Sprintf("body-%02d", i)
		if _, err := s.mail(r, alice); err != nil {
			t.Fatal(err)
		}
	}
	inbox, err := s.mail(Request{Op: "inbox", Limit: 500}, carol)
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox.Messages) != 16 || inbox.Cursor == "" || inbox.Messages[0].Text == "" {
		t.Fatalf("bad bounded first page: len=%d cursor=%q first=%+v", len(inbox.Messages), inbox.Cursor, inbox.Messages[0])
	}
	page2, err := s.mail(Request{Op: "inbox", Limit: 50, Cursor: inbox.Cursor}, carol)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Messages) != 16 {
		t.Fatalf("expected 16 messages on second page, got %d", len(page2.Messages))
	}
	first := inbox.Messages[0]
	if _, err := s.mail(Request{Op: "ack", ID: first.ID}, carol); err != nil {
		t.Fatal(err)
	}
	var retained string
	if err := s.db.QueryRow(`SELECT text FROM mail_messages WHERE id=?`, first.ID).Scan(&retained); err != nil || retained == "" {
		t.Fatalf("ACK must retain body: %q, %v", retained, err)
	}
	lateResult, err := s.mail(Request{Op: "result", ID: first.ID, State: "ATTEMPTED"}, carol)
	if err != nil || lateResult.State != "ACKED" {
		t.Fatalf("late delivery result regressed an early ACK: response=%+v err=%v", lateResult, err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: first.ID}, carol); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(text,'') FROM mail_messages WHERE id=?`, first.ID).Scan(&retained); err != nil || retained != "" {
		t.Fatalf("consume must delete body: %q, %v", retained, err)
	}
	var deliveryState string
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, first.ID).Scan(&deliveryState); err != nil || deliveryState != "ACKED" {
		t.Fatalf("consume must preserve delivery ACK: state=%q err=%v", deliveryState, err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: first.ID}, alice); err == nil {
		t.Fatal("sender must not consume recipient's message")
	}
}

func TestMailRefValidationAndRetryAfterRefExpiry(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	parentReq := mailRequest("send", fmt.Sprintf("%d-parent", time.Now().Unix()))
	parentReq.Target, parentReq.Route, parentReq.Text = "@carol", "center", "question"
	parent, err := s.mail(parentReq, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: parent.ID}, carol); err != nil {
		t.Fatal(err)
	}
	replyReq := mailRequest("send", fmt.Sprintf("%d-reply", time.Now().Unix()))
	replyReq.Target, replyReq.Query, replyReq.Route, replyReq.Text, replyReq.Ref = "@alice", "a", "center", "answer", parent.ID
	reply, err := s.mail(replyReq, carol)
	if err != nil {
		t.Fatalf("reverse-direction project ref was rejected: %v", err)
	}

	invalid := replyReq
	invalid.ID = fmt.Sprintf("%d-missing-ref", time.Now().Unix())
	invalid.Ref = "not-a-message"
	if _, err := s.mail(invalid, carol); err == nil {
		t.Fatal("missing reference was accepted")
	}
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at)
		VALUES('foreign-ref','other',1,'a','c','foreign','@carol','center','','body','','ACKED',unixepoch(),unixepoch())`); err != nil {
		t.Fatal(err)
	}
	invalid.ID, invalid.Ref = fmt.Sprintf("%d-foreign-ref", time.Now().Unix()), "foreign-ref"
	if _, err := s.mail(invalid, carol); err == nil {
		t.Fatal("cross-project reference was accepted")
	}

	if _, err := s.db.Exec(`DELETE FROM mail_messages WHERE id=?`, parent.ID); err != nil {
		t.Fatal(err)
	}
	replay, err := s.mail(replyReq, carol)
	if err != nil || replay.ID != reply.ID || replay.State != "REPLAY" {
		t.Fatalf("retry depended on expired reference: response=%+v err=%v", replay, err)
	}
}

func TestMailResultTransitionsAndCloseUnknown(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-unknown", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "uncertain"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "result", ID: sent.ID, State: "ATTEMPTED"}, carol); err == nil {
		t.Fatal("QUEUED message was reported attempted before claim")
	}
	claimed, err := s.mail(Request{Op: "next"}, carol)
	if err != nil || len(claimed.Messages) != 1 {
		t.Fatalf("claim failed: response=%+v err=%v", claimed, err)
	}
	if _, err := s.mail(Request{Op: "result", ID: sent.ID, State: "UNKNOWN"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "result", ID: sent.ID, State: "ATTEMPTED"}, carol); err == nil {
		t.Fatal("UNKNOWN regressed to ATTEMPTED")
	}
	if _, err := s.mail(Request{Op: "close-unknown", ID: sent.ID}, carol); err == nil {
		t.Fatal("recipient closed sender's UNKNOWN notification")
	}
	if _, err := s.db.Exec(`INSERT INTO projects(id,name,main_id,version) VALUES('other','Other','o',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('o','other','codex','native-o','other','worker','peer-o','s-o','READY')`); err != nil {
		t.Fatal(err)
	}
	other := Member{ID: "o", Project: "other", Platform: "codex", Alias: "other", State: "READY"}
	if _, err := s.mail(Request{Op: "close-unknown", Project: "p", ID: sent.ID}, other); err == nil {
		t.Fatal("cross-project member closed a notification")
	}
	closed, err := s.mail(Request{Op: "close-unknown", ID: sent.ID}, alice)
	if err != nil || closed.State != "CLOSED_UNKNOWN" {
		t.Fatalf("sender could not close UNKNOWN: response=%+v err=%v", closed, err)
	}
	var state, body string
	var consumedAt, expiresAt int64
	if err := s.db.QueryRow(`SELECT state,text,consumed_at,expires_at FROM mail_messages WHERE id=?`, sent.ID).Scan(&state, &body, &consumedAt, &expiresAt); err != nil {
		t.Fatal(err)
	}
	if state != "CLOSED_UNKNOWN" || body != "" || consumedAt != 0 || expiresAt <= time.Now().Unix() {
		t.Fatalf("close-unknown masqueraded as consume: state=%s body=%q consumed=%d expiry=%d", state, body, consumedAt, expiresAt)
	}
	if _, err := s.mail(Request{Op: "consume", ID: sent.ID}, carol); err == nil {
		t.Fatal("CLOSED_UNKNOWN was consumed as an ordinary message")
	}
	closedInbox, err := s.mail(Request{Op: "inbox", Limit: 16}, carol)
	if err != nil || len(closedInbox.Messages) != 0 {
		t.Fatalf("CLOSED_UNKNOWN remained in recipient inbox: response=%+v err=%v", closedInbox, err)
	}
	closedByID, err := s.mail(Request{Op: "inbox", ID: sent.ID}, carol)
	if err != nil || len(closedByID.Messages) != 0 {
		t.Fatalf("CLOSED_UNKNOWN remained in ID-addressed inbox: response=%+v err=%v", closedByID, err)
	}
	late, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol)
	if err != nil || late.State != "CLOSED_UNKNOWN" {
		t.Fatalf("late ACK did not preserve closed state: response=%+v err=%v", late, err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol); err != nil {
		t.Fatal(err)
	}
	var ackRows int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_late_acks WHERE message_id=?`, sent.ID).Scan(&ackRows); err != nil || ackRows != 1 {
		t.Fatalf("late ACK was not deduplicated: count=%d err=%v", ackRows, err)
	}
	status, err := s.mail(Request{Op: "status", Limit: 50}, alice)
	if err != nil {
		t.Fatal(err)
	}
	if status.Counts["pending"] != 0 || status.Counts["unknown"] != 0 || status.Counts["closed_unknown"] != 1 || status.Counts["consumed"] != 0 {
		t.Fatalf("bad close-unknown status counts: %+v", status.Counts)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	} else {
		got, _ := s.mail(Request{Op: "next"}, carol)
		if len(got.Messages) != 0 {
			t.Fatal("closed UNKNOWN was redelivered")
		}
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET expires_at=? WHERE id=?`, time.Now().Unix()-1, sent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE id=?`, sent.ID).Scan(&ackRows); err != nil || ackRows != 0 {
		t.Fatalf("Cleanup did not expire CLOSED_UNKNOWN: count=%d err=%v", ackRows, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_late_acks WHERE message_id=?`, sent.ID).Scan(&ackRows); err != nil || ackRows != 0 {
		t.Fatalf("Cleanup did not expire late ACK evidence: count=%d err=%v", ackRows, err)
	}
}

func TestMailInboxByIDOnlyReturnsActualRecipient(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-specific-inbox", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "private body"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	byRecipient, err := s.mail(Request{Op: "inbox", Project: "p", ID: sent.ID}, carol)
	if err != nil || len(byRecipient.Messages) != 1 || byRecipient.Messages[0].Text != "private body" {
		t.Fatalf("recipient could not fetch its message by ID: response=%+v err=%v", byRecipient, err)
	}
	bySender, err := s.mail(Request{Op: "inbox", Project: "p", ID: sent.ID}, alice)
	if err != nil || len(bySender.Messages) != 0 {
		t.Fatalf("sender fetched recipient-only message: response=%+v err=%v", bySender, err)
	}
	byWrongProject, err := s.mail(Request{Op: "inbox", Project: "other", ID: sent.ID}, carol)
	if err == nil || len(byWrongProject.Messages) != 0 {
		t.Fatalf("cross-project ID query was accepted: response=%+v err=%v", byWrongProject, err)
	}
}

func TestMailStatusCountsUsePartialIndexes(t *testing.T) {
	s, _, _ := mailTestStore(t)
	queries := []struct {
		name, query, index string
	}{
		{"pending", `SELECT COUNT(*) FROM mail_messages WHERE project='p' AND consumed_at=0 AND state<>'CLOSED_UNKNOWN'`, "mail_status_active"},
		{"member-pending", `SELECT COUNT(*) FROM mail_messages WHERE project='p' AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND (sender_id='a' OR target_id='a')`, "mail_status_active"},
		{"unknown", `SELECT COUNT(*) FROM mail_messages WHERE project='p' AND state='UNKNOWN' AND consumed_at=0 AND state<>'CLOSED_UNKNOWN'`, "mail_status_active"},
		{"closed", `SELECT COUNT(*) FROM mail_messages WHERE project='p' AND state='CLOSED_UNKNOWN'`, "mail_status_closed"},
	}
	for _, tc := range queries {
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN ` + tc.query)
		if err != nil {
			t.Fatalf("%s query plan: %v", tc.name, err)
		}
		used := false
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				rows.Close()
				t.Fatalf("%s query plan scan: %v", tc.name, err)
			}
			used = used || strings.Contains(detail, tc.index)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatalf("%s query plan rows: %v", tc.name, err)
		}
		rows.Close()
		if !used {
			t.Fatalf("%s count did not use %s", tc.name, tc.index)
		}
	}
}

func TestMailSelfUnknownPlatformAndEscapedPageBound(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	digest := sha256.Sum256([]byte("self"))
	r := mailRequest("send", fmt.Sprintf("%d-self", time.Now().Unix()))
	r.Target, r.Route, r.Digest = "@alice", "native", hex.EncodeToString(digest[:])
	if _, err := s.mail(r, alice); err == nil {
		t.Fatal("self-send was accepted")
	}
	if _, err := s.db.Exec(`UPDATE members SET platform='unknown-platform' WHERE id='c'`); err != nil {
		t.Fatal(err)
	}
	unknown := mailRequest("send", fmt.Sprintf("%d-unknown-platform", time.Now().Unix()))
	unknown.Target, unknown.Route, unknown.Text = "@carol", "center", "text"
	if _, err := s.mail(unknown, alice); err == nil {
		t.Fatal("unrecognized target platform was accepted")
	}
	if _, err := s.db.Exec(`UPDATE members SET platform='unknown-platform' WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "status"}, alice); err == nil {
		t.Fatal("unrecognized sender platform was accepted")
	}
	if _, err := s.db.Exec(`UPDATE members SET platform='codex' WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE members SET platform='claude' WHERE id='c'`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 17; i++ {
		pageReq := mailRequest("send", fmt.Sprintf("%d-escape-%02d", time.Now().Unix(), i))
		pageReq.Target, pageReq.Route, pageReq.Text = "@carol", "center", strings.Repeat("\x00", 8192)
		if _, err := s.mail(pageReq, alice); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.mail(Request{Op: "inbox", Limit: 50}, carol)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 16 || len(encoded) >= 1<<20 {
		t.Fatalf("worst-case escaped inbox exceeds page bound: messages=%d bytes=%d", len(page.Messages), len(encoded))
	}
}

func TestMailRouteIdentityAndIsolation(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-identity", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "private"
	if _, err := s.mail(r, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "inbox", Limit: 50}, alice); err != nil {
		t.Fatal(err)
	} else {
		res, _ := s.mail(Request{Op: "inbox", Limit: 50}, alice)
		if len(res.Messages) != 0 {
			t.Fatalf("sender saw another member's inbox: %+v", res.Messages)
		}
	}
	if _, err := s.mail(Request{Op: "inbox", Limit: 50}, Member{ID: "outsider", Project: "other", Platform: "codex", State: "READY"}); err == nil {
		t.Fatal("cross-project member must not query this project")
	}
	gotCenter, err := s.mail(Request{Op: "next"}, carol)
	if err != nil || len(gotCenter.Messages) != 1 || gotCenter.Messages[0].Route != "center" || gotCenter.Messages[0].Text != "private" {
		t.Fatalf("recipient did not claim its center message: response=%+v err=%v", gotCenter, err)
	}
	digest := sha256.Sum256([]byte("direct"))
	native := mailRequest("send", fmt.Sprintf("%d-direct", time.Now().Unix()))
	native.Target, native.Route, native.Digest = "@master", "native", hex.EncodeToString(digest[:])
	if _, err := s.mail(native, alice); err != nil {
		t.Fatal(err)
	}
	master := Member{ID: "m", Project: "p", Platform: "codex", Alias: "master", State: "READY"}
	if got, err := s.mail(Request{Op: "next"}, master); err != nil || len(got.Messages) != 0 {
		t.Fatalf("center next returned native message: response=%+v err=%v", got, err)
	}
}

func TestMailRestartAndConsumedReplay(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-restart", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "survives restart"
	first, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.mail(Request{Op: "next"}, carol)
	if err != nil || len(claimed.Messages) != 1 || claimed.ID != first.ID {
		t.Fatalf("claim failed: response=%+v err=%v", claimed, err)
	}
	if err := initMail(s.db); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, first.ID).Scan(&state); err != nil || state != "UNKNOWN" {
		t.Fatalf("restart did not mark uncertain claim UNKNOWN: state=%s err=%v", state, err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	} else {
		got, _ := s.mail(Request{Op: "next"}, carol)
		if len(got.Messages) != 0 {
			t.Fatal("UNKNOWN message was automatically redelivered")
		}
	}
	if _, err := s.mail(Request{Op: "consume", ID: first.ID}, carol); err != nil {
		t.Fatal(err)
	}
	replay, err := s.mail(r, alice)
	if err != nil || replay.State != "REPLAY" || replay.ID != first.ID || replay.Peer != "" {
		t.Fatalf("consumed request was not recognized idempotently: response=%+v err=%v", replay, err)
	}
}

func TestMailOldRequestAndIdempotencyConflict(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-old", time.Now().Add(-49*time.Hour).Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "text"
	if _, err := s.mail(r, alice); err == nil {
		t.Fatal("old request must be rejected")
	}
	r.ID = fmt.Sprintf("%d-new", time.Now().Unix())
	first, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	r.Text = "different content"
	if _, err := s.mail(r, alice); err == nil {
		t.Fatal("request ID collision with different payload must be rejected")
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE id=?`, first.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("idempotency created duplicate: count=%d err=%v", n, err)
	}
}
