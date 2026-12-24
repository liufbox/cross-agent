package team

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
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
	if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), "threadId=peer-m") {
		t.Fatalf("same-platform resolution was not refused with native target: response=%+v err=%v", resolved, err)
	}
	text := "must never enter central storage"
	d := sha256.Sum256([]byte(text))
	reqID := fmt.Sprintf("%d-uuid", time.Now().Unix())
	r := mailRequest("send", reqID)
	r.Target, r.Route, r.Digest, r.Query = "@master", "native", hex.EncodeToString(d[:]), "m"
	if got, err := s.mail(r, alice); err == nil || !strings.Contains(err.Error(), "same-machine same-agent") {
		t.Fatalf("same-platform new native send was not refused: response=%+v err=%v", got, err)
	}
	// Historical native row must still support idempotent REPLAY.
	histID := uid()
	now := time.Now().Unix()
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at,claim_until,claimed_at,delivery_method) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		histID, "p", 1, "a", "m", reqID, "@master", "native", hex.EncodeToString(d[:]), "", "CLAIMED", now, now, now+300, now, "codex_thread"); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := s.db.QueryRow(`SELECT COALESCE(text,'') FROM mail_messages WHERE id=?`, histID).Scan(&body); err != nil || body != "" {
		t.Fatalf("legacy native request unexpectedly gained a body: body=%q err=%v", body, err)
	}
	r.Text = text
	replay, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if replay.ID != histID || replay.State != "REPLAY" || replay.Peer != "" || replay.NativeBody {
		t.Fatalf("native replay could be called again: %+v", replay)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(text,'') FROM mail_messages WHERE id=?`, histID).Scan(&body); err != nil || body != "" {
		t.Fatalf("legacy replay backfilled the native body: body=%q err=%v", body, err)
	}
	r.Route = "center"
	if _, err := s.mail(r, alice); err == nil {
		t.Fatal("same-platform send must reject center fallback")
	}
}

func TestMailNativeBodyRoundTripAndDigestValidation(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	text := "恢复后可以读取的原生正文"
	digest := sha256.Sum256([]byte(text))
	reqID := fmt.Sprintf("%d-native-body", time.Now().Unix())
	id := uid()
	now := time.Now().Unix()
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at,claim_until,claimed_at,delivery_method) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, "p", 1, "a", "m", reqID, "@master", "native", hex.EncodeToString(digest[:]), text, "CLAIMED", now, now, now+300, now, "codex_thread"); err != nil {
		t.Fatal(err)
	}
	if err := initMail(s.db); err != nil {
		t.Fatalf("simulate service restart: %v", err)
	}
	master := Member{ID: "m", Project: "p", Platform: "codex", Alias: "master", State: "READY"}
	batch, err := s.mail(Request{Op: "inbox", Limit: 16}, master)
	if err != nil || len(batch.Messages) != 1 || batch.Messages[0].Text != "" {
		t.Fatalf("native batch exposed body: response=%+v err=%v", batch, err)
	}
	byID, err := s.mail(Request{Op: "inbox", ID: id}, master)
	if err != nil || len(byID.Messages) != 1 || byID.Messages[0].Text != text {
		t.Fatalf("authorized native inbox did not return body: response=%+v err=%v", byID, err)
	}
	wrongMember := Member{ID: "c", Project: "p", Platform: "claude", Alias: "carol", State: "READY"}
	if denied, err := s.mail(Request{Op: "inbox", ID: id}, wrongMember); err != nil || len(denied.Messages) != 0 {
		t.Fatalf("another member read native body: response=%+v err=%v", denied, err)
	}
	r := mailRequest("send", reqID)
	r.Target, r.Route, r.Text, r.Digest = "@master", "native", text, hex.EncodeToString(digest[:])
	bad := r
	bad.ID = fmt.Sprintf("%d-bad-native-body", time.Now().Unix())
	bad.Text = "tampered"
	if _, err := s.mail(bad, alice); err == nil {
		t.Fatal("native send accepted text with a mismatched digest")
	}
	if _, err := s.mail(Request{Op: "consume", ID: id}, master); err != nil {
		t.Fatal(err)
	}
	var storedBody string
	if err := s.db.QueryRow(`SELECT text FROM mail_messages WHERE id=?`, id).Scan(&storedBody); err != nil || storedBody != "" {
		t.Fatalf("consume did not clear native body: text=%q err=%v", storedBody, err)
	}
	if byID, err = s.mail(Request{Op: "inbox", ID: id}, master); err != nil || len(byID.Messages) != 0 {
		t.Fatalf("consumed native body remained readable: response=%+v err=%v", byID, err)
	}
}

func TestMailAckDispositionDuplicateCountAndConsumption(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-disposition", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "body"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	const concurrentAcks = 8
	type ackResult struct {
		response Response
		err      error
	}
	results := make(chan ackResult, concurrentAcks)
	var wg sync.WaitGroup
	for i := 0; i < concurrentAcks; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			response, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol)
			results <- ackResult{response: response, err: err}
		}()
	}
	wg.Wait()
	close(results)
	firstCount, duplicateCount := 0, 0
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent ack failed: %v", result.err)
		}
		switch result.response.Disposition {
		case "first":
			firstCount++
		case "already_acked":
			duplicateCount++
		default:
			t.Fatalf("unexpected concurrent ack disposition: %+v", result.response)
		}
	}
	if firstCount != 1 || duplicateCount != concurrentAcks-1 {
		t.Fatalf("concurrent ack dispositions: first=%d duplicates=%d", firstCount, duplicateCount)
	}
	ackedAt := int64(0)
	if err := s.db.QueryRow(`SELECT acked_at FROM mail_messages WHERE id=?`, sent.ID).Scan(&ackedAt); err != nil {
		t.Fatal(err)
	}
	var duplicates int
	var ackedAtAfter int64
	if err := s.db.QueryRow(`SELECT duplicate_acks,acked_at FROM mail_messages WHERE id=?`, sent.ID).Scan(&duplicates, &ackedAtAfter); err != nil || duplicates != concurrentAcks-1 || ackedAtAfter != ackedAt {
		t.Fatalf("duplicate ack changed first receipt: duplicates=%d acked_at=%d want=%d err=%v", duplicates, ackedAtAfter, ackedAt, err)
	}
	consumed, err := s.mail(Request{Op: "consume", ID: sent.ID}, carol)
	if err != nil || consumed.Disposition != "consumed" {
		t.Fatalf("consume disposition: %+v err=%v", consumed, err)
	}
	late, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol)
	if err != nil || late.Disposition != "consumed" {
		t.Fatalf("late ack disposition: %+v err=%v", late, err)
	}
	closedReq := mailRequest("send", fmt.Sprintf("%d-closed-disposition", time.Now().Unix()))
	closedReq.Target, closedReq.Route, closedReq.Text = "@carol", "center", "closed body"
	closed, err := s.mail(closedReq, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN' WHERE id=?`, closed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "close-unknown", ID: closed.ID}, alice); err != nil {
		t.Fatal(err)
	}
	closedAck, err := s.mail(Request{Op: "ack", ID: closed.ID}, carol)
	if err != nil || closedAck.Disposition != "closed" {
		t.Fatalf("closed ack disposition: %+v err=%v", closedAck, err)
	}
}

func TestMailLegacyConsumedStateIsTerminalAndHidden(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-legacy-consumed", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "legacy consumed body"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='CONSUMED',consumed_at=0 WHERE id=?`, sent.ID); err != nil {
		t.Fatal(err)
	}
	ack, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol)
	if err != nil || ack.Disposition != "consumed" || ack.State != "CONSUMED" {
		t.Fatalf("legacy consumed ack changed terminal state: response=%+v err=%v", ack, err)
	}
	var state string
	var consumedAt int64
	if err := s.db.QueryRow(`SELECT state,consumed_at FROM mail_messages WHERE id=?`, sent.ID).Scan(&state, &consumedAt); err != nil || state != "CONSUMED" || consumedAt != 0 {
		t.Fatalf("legacy consumed state was mutated: state=%q consumed_at=%d err=%v", state, consumedAt, err)
	}
	status, err := s.mail(Request{Op: "status"}, carol)
	if err != nil || status.Counts["pending"] != 0 {
		t.Fatalf("legacy consumed state counted as pending: response=%+v err=%v", status, err)
	}
	inbox, err := s.mail(Request{Op: "inbox", ID: sent.ID}, carol)
	if err != nil || len(inbox.Messages) != 0 {
		t.Fatalf("legacy consumed message remained in inbox: response=%+v err=%v", inbox, err)
	}
	recovered, err := s.mail(Request{Op: "recover"}, carol)
	if err != nil || len(recovered.Messages) != 0 {
		t.Fatalf("legacy consumed message remained recoverable: response=%+v err=%v", recovered, err)
	}
}

func TestMailResolveRetryKeepsOriginalRouteAcrossMasterChange(t *testing.T) {
	s, _, carol := mailTestStore(t)
	body := "cross-platform body"
	digest := sha256.Sum256([]byte(body))
	r := Request{
		Op: "resolve", Project: "p", Target: "@master", ID: fmt.Sprintf("%d-resolve-retry", time.Now().Unix()),
		Digest: hex.EncodeToString(digest[:]), Query: "m",
	}
	resolved, err := s.mail(r, carol)
	if err != nil || resolved.Route != "center" || resolved.Target != "m" || resolved.Peer != "" {
		t.Fatalf("initial resolve failed: response=%+v err=%v", resolved, err)
	}
	send := r
	send.Op, send.Route, send.Digest, send.Text = "send", resolved.Route, "", body
	sent, err := s.mail(send, carol)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE projects SET main_id='a' WHERE id='p'`); err != nil {
		t.Fatal(err)
	}
	replay, err := s.mail(r, carol)
	if err != nil || replay.State != "REPLAY" || replay.ID != sent.ID || replay.Target != "m" || replay.Route != "center" || replay.Peer != "" {
		t.Fatalf("resolve replay changed route or exposed peer: response=%+v err=%v", replay, err)
	}
	changed := r
	changed.Digest = strings.Repeat("0", 64)
	if _, err := s.mail(changed, carol); err == nil {
		t.Fatal("resolve replay accepted a different digest")
	}
	changed = r
	changed.Target = "@alice"
	if _, err := s.mail(changed, carol); err == nil {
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

func TestMailDiagnosticStatusIncludesSafeDeliveryEvidenceAndPreservesZero(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-diagnostic-evidence", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "must not be returned"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET call_ms=0,result_retried=1 WHERE id=?`, sent.ID); err != nil {
		t.Fatal(err)
	}
	diagnostic, err := s.mail(Request{Op: "status-id", ID: sent.ID}, alice)
	if err != nil || len(diagnostic.Messages) != 1 {
		t.Fatalf("status-id: response=%+v err=%v", diagnostic, err)
	}
	got := diagnostic.Messages[0]
	if got.Seq == 0 || got.DeliveryMethod != "claude_channel" || got.ClaimedAt == 0 || got.CallMS == nil || *got.CallMS != 0 || got.ResultRetried == nil || !*got.ResultRetried {
		t.Fatalf("status-id missing evidence or lost measured zero: %+v", got)
	}
	encoded, err := json.Marshal(diagnostic)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "must not be returned") || strings.Contains(string(encoded), "ref") {
		t.Fatalf("diagnostic leaked content or reference: %s", encoded)
	}
}

func TestMailDiagnosticStatusOmitsUnavailableLegacyMeasurement(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-legacy-diagnostic", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "text"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='',claimed_at=0,call_ms=-1 WHERE id=?`, sent.ID); err != nil {
		t.Fatal(err)
	}
	diagnostic, err := s.mail(Request{Op: "status-id", ID: sent.ID}, alice)
	if err != nil || len(diagnostic.Messages) != 1 {
		t.Fatalf("status-id: response=%+v err=%v", diagnostic, err)
	}
	got := diagnostic.Messages[0]
	if got.DeliveryMethod != "" || got.ClaimedAt != 0 || got.CallMS != nil || got.ResultRetried == nil || *got.ResultRetried {
		t.Fatalf("missing evidence was reported as recorded: %+v", got)
	}
}

func TestMailInboxDoesNotExposeDiagnosticOnlyFields(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-inbox-contract", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "inbox body"
	if _, err := s.mail(r, alice); err != nil {
		t.Fatal(err)
	}
	inbox, err := s.mail(Request{Op: "inbox"}, carol)
	if err != nil || len(inbox.Messages) != 1 {
		t.Fatalf("inbox: response=%+v err=%v", inbox, err)
	}
	encoded, err := json.Marshal(inbox)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"delivery_method"`, `"claimed_at"`, `"call_ms"`, `"result_retried"`} {
		if strings.Contains(string(encoded), field) {
			t.Fatalf("ordinary inbox exposed diagnostic-only field %s: %s", field, encoded)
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
	now := time.Now().Unix()
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at,claim_until,claimed_at,delivery_method) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		uid(), "p", 99, "a", "m", fmt.Sprintf("%d-direct", now), "@master", "native", hex.EncodeToString(digest[:]), "", "CLAIMED", now, now, now+300, now, "codex_thread"); err != nil {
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

func TestMailMasterAddressCaseNormalizationAndSameRequestReplay(t *testing.T) {
	s, _, carol := mailTestStore(t)
	body := "master replay body"
	digest := sha256.Sum256([]byte(body))
	r := Request{
		Op: "resolve", Project: "p", Target: "@Master", ID: fmt.Sprintf("%d-master-case", time.Now().Unix()),
		Digest: hex.EncodeToString(digest[:]),
	}
	resolved, err := s.mail(r, carol)
	if err != nil || resolved.Target != "m" || resolved.Route != "center" {
		t.Fatalf("resolve @Master: response=%+v err=%v", resolved, err)
	}
	send := r
	send.Op, send.Route, send.Query, send.Digest, send.Text = "send", resolved.Route, resolved.Target, "", body
	first, err := s.mail(send, carol)
	if err != nil || first.ID == "" {
		t.Fatalf("send @Master: response=%+v err=%v", first, err)
	}
	count := func() int {
		t.Helper()
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project='p' AND sender_id='c' AND request_id=?`, r.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if count() != 1 {
		t.Fatalf("first send created %d messages, want 1", count())
	}
	replay := send
	replay.Target = "@master"
	second, err := s.mail(replay, carol)
	if err != nil || second.ID != first.ID || second.State != "REPLAY" || count() != 1 {
		t.Fatalf("same-number @master replay: response=%+v count=%d err=%v", second, count(), err)
	}
	resolveReplay := r
	resolveReplay.Target = "@master"
	resolvedAgain, err := s.mail(resolveReplay, carol)
	if err != nil || resolvedAgain.ID != first.ID || resolvedAgain.Target != "m" || resolvedAgain.State != "REPLAY" {
		t.Fatalf("same-number resolve replay: response=%+v err=%v", resolvedAgain, err)
	}
	changed := replay
	changed.Text = "different body"
	if _, err := s.mail(changed, carol); err == nil {
		t.Fatal("same request ID accepted a different body")
	}
	changed = replay
	changed.Ref = "different-reference"
	if _, err := s.mail(changed, carol); err == nil {
		t.Fatal("same request ID accepted a different reference")
	}
}

func TestMailRejectsBareAndUnicodeFoldedMasterTargets(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	for _, target := range []string{"master", "Master", "@maſter"} {
		resolve := Request{Op: "resolve", Project: "p", Target: target}
		if _, err := s.mail(resolve, alice); err == nil {
			t.Fatalf("resolve accepted non-canonical dynamic master address %q", target)
		}
		send := mailRequest("send", fmt.Sprintf("%d-bad-master-%d", time.Now().Unix(), len(target)))
		send.Target, send.Route, send.Text = target, "center", "body"
		if _, err := s.mail(send, alice); err == nil {
			t.Fatalf("send accepted non-canonical dynamic master address %q", target)
		}
	}
}

func TestMailMasterReplaySurvivesTransferAndNewSendChecksTargetID(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	body := "old master message"
	digest := sha256.Sum256([]byte(body))
	r := Request{
		Op: "resolve", Project: "p", Target: "@Master", ID: fmt.Sprintf("%d-master-transfer", time.Now().Unix()),
		Digest: hex.EncodeToString(digest[:]),
	}
	resolved, err := s.mail(r, carol)
	if err != nil || resolved.Target != "m" || resolved.Route != "center" {
		t.Fatalf("initial resolve: response=%+v err=%v", resolved, err)
	}
	send := r
	send.Op, send.Route, send.Query, send.Digest, send.Text = "send", resolved.Route, resolved.Target, "", body
	original, err := s.mail(send, carol)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('d','p','antigravity','native-d','dave','worker','','s-d','READY')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE projects SET main_id='d' WHERE id='p'`); err != nil {
		t.Fatal(err)
	}
	resolveReplay := r
	resolveReplay.Target = "@master"
	replay, err := s.mail(resolveReplay, carol)
	if err != nil || replay.State != "REPLAY" || replay.ID != original.ID || replay.Target != "m" || replay.Route != "center" {
		t.Fatalf("same-number resolve after master transfer: response=%+v err=%v", replay, err)
	}
	sendReplay := send
	sendReplay.Target = "@master"
	replayed, err := s.mail(sendReplay, carol)
	if err != nil || replayed.State != "REPLAY" || replayed.ID != original.ID {
		t.Fatalf("same-number send after master transfer: response=%+v err=%v", replayed, err)
	}
	fresh := mailRequest("send", fmt.Sprintf("%d-new-master-target", time.Now().Unix()))
	fresh.Target, fresh.Query, fresh.Route, fresh.Text = "@master", "m", "agy_sidecar", "new target body"
	if _, err := s.mail(fresh, alice); err == nil {
		t.Fatal("new send accepted the old target ID after master transfer")
	}
	fresh.Query = "d"
	accepted, err := s.mail(fresh, alice)
	if err != nil || accepted.Route != "agy_sidecar" {
		t.Fatalf("new READY Antigravity master was not accepted: response=%+v err=%v", accepted, err)
	}
	var currentTarget string
	if err := s.db.QueryRow(`SELECT target_id FROM mail_messages WHERE id=?`, accepted.ID).Scan(&currentTarget); err != nil || currentTarget != "d" {
		t.Fatalf("new message target=%q err=%v, want current main d", currentTarget, err)
	}
}

func TestClaudeToClaudeAllowsCenterChannelRoute(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET platform='claude' WHERE id IN ('a','m')`); err != nil {
		t.Fatal(err)
	}
	alice.Platform = "claude"
	defaultResolved, err := s.mail(Request{Op: "resolve", Project: "p", Target: "@master"}, alice)
	if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), "peer=peer-m") {
		t.Fatalf("default claude resolve=%+v err=%v, want same-agent refusal with peer-m", defaultResolved, err)
	}
	nativeResolved, err := s.mail(Request{Op: "resolve", Project: "p", Target: "@master", Route: "native"}, alice)
	if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), "peer=peer-m") {
		t.Fatalf("explicit native claude resolve=%+v err=%v, want same-agent refusal with peer-m", nativeResolved, err)
	}
	nativeReq := mailRequest("send", fmt.Sprintf("%d-claude-native-rejected", time.Now().Unix()))
	nativeReq.Target, nativeReq.Query, nativeReq.Route, nativeReq.Digest = "@master", "m", "native", strings.Repeat("a", 64)
	if _, err := s.mail(nativeReq, alice); err == nil || !strings.Contains(err.Error(), "same-machine same-agent") {
		t.Fatalf("claude native send err=%v, want same-agent refusal", err)
	}
	req := mailRequest("send", fmt.Sprintf("%d-claude-center", time.Now().Unix()))
	req.Target, req.Query, req.Route, req.Text = "@master", "m", "center", "via claude_channel"
	if sent, err := s.mail(req, alice); err == nil || !strings.Contains(err.Error(), "same-machine same-agent") {
		t.Fatalf("claude center send=%+v err=%v, want same-agent refusal", sent, err)
	}
}

func TestCodexQueueAttemptLeaseIs600sAndClaudeRemains300s(t *testing.T) {
	s, alice, carol := mailTestStore(t)

	now := time.Now().Unix()
	toCodex := mailRequest("send", fmt.Sprintf("%d-to-codex-lease", now))
	toCodex.Target, toCodex.Query, toCodex.Route, toCodex.Text = "@alice", "a", "center", "codex body"
	sentCodex, err := s.mail(toCodex, carol)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(mailRequest("next", ""), alice); err != nil {
		t.Fatal(err)
	}
	beforeCodex := time.Now().Unix()
	resCodex := mailRequest("result", "")
	resCodex.ID, resCodex.State = sentCodex.ID, "ATTEMPTED"
	if _, err := s.mail(resCodex, alice); err != nil {
		t.Fatal(err)
	}
	var codexClaimUntil int64
	if err := s.db.QueryRow(`SELECT claim_until FROM mail_messages WHERE id=?`, sentCodex.ID).Scan(&codexClaimUntil); err != nil {
		t.Fatal(err)
	}
	if codexClaimUntil < beforeCodex+600 || codexClaimUntil > time.Now().Unix()+601 {
		t.Fatalf("codex_queue claim_until=%d, want ~%d (+600s)", codexClaimUntil, beforeCodex+600)
	}
	// At +301s, codex_queue message must NOT transition to UNKNOWN (ACK_TIMEOUT).
	tx1, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := mailHousekeeping(tx1, beforeCodex+301); err != nil {
		_ = tx1.Rollback()
		t.Fatal(err)
	}
	if err := tx1.Commit(); err != nil {
		t.Fatal(err)
	}
	var st string
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, sentCodex.ID).Scan(&st); err != nil || st != "ATTEMPTED" {
		t.Fatalf("codex_queue state at +301s=%q err=%v, want ATTEMPTED", st, err)
	}
	// At +601s, codex_queue message must transition to UNKNOWN (ACK_TIMEOUT).
	tx2, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := mailHousekeeping(tx2, codexClaimUntil+1); err != nil {
		_ = tx2.Rollback()
		t.Fatal(err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	var reason string
	if err := s.db.QueryRow(`SELECT state,unknown_reason FROM mail_messages WHERE id=?`, sentCodex.ID).Scan(&st, &reason); err != nil || st != "UNKNOWN" || reason != "ACK_TIMEOUT" {
		t.Fatalf("codex_queue state=%q reason=%q err=%v, want UNKNOWN/ACK_TIMEOUT at +601s", st, reason, err)
	}

	// Verify claude_channel also uses the 600s lease.
	toClaude := mailRequest("send", fmt.Sprintf("%d-to-claude-lease", now))
	toClaude.Target, toClaude.Query, toClaude.Route, toClaude.Text = "@carol", "c", "center", "claude body"
	sentClaude, err := s.mail(toClaude, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(mailRequest("next", ""), carol); err != nil {
		t.Fatal(err)
	}
	beforeClaude := time.Now().Unix()
	resClaude := mailRequest("result", "")
	resClaude.ID, resClaude.State = sentClaude.ID, "ATTEMPTED"
	if _, err := s.mail(resClaude, carol); err != nil {
		t.Fatal(err)
	}
	var claudeClaimUntil int64
	if err := s.db.QueryRow(`SELECT claim_until FROM mail_messages WHERE id=?`, sentClaude.ID).Scan(&claudeClaimUntil); err != nil {
		t.Fatal(err)
	}
	if claudeClaimUntil < beforeClaude+600 || claudeClaimUntil > time.Now().Unix()+601 {
		t.Fatalf("claude_channel claim_until=%d, want ~%d (+600s)", claudeClaimUntil, beforeClaude+600)
	}
	tx3, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := mailHousekeeping(tx3, beforeClaude+301); err != nil {
		_ = tx3.Rollback()
		t.Fatal(err)
	}
	if err := tx3.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, sentClaude.ID).Scan(&st); err != nil || st != "ATTEMPTED" {
		t.Fatalf("claude_channel state at +301s=%q err=%v, want ATTEMPTED", st, err)
	}
	tx4, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := mailHousekeeping(tx4, claudeClaimUntil+1); err != nil {
		_ = tx4.Rollback()
		t.Fatal(err)
	}
	if err := tx4.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT state,unknown_reason FROM mail_messages WHERE id=?`, sentClaude.ID).Scan(&st, &reason); err != nil || st != "UNKNOWN" || reason != "ACK_TIMEOUT" {
		t.Fatalf("claude_channel state=%q reason=%q err=%v, want UNKNOWN/ACK_TIMEOUT at +601s", st, reason, err)
	}
	if got := mailAttemptLeaseSeconds("other"); got != 300 {
		t.Fatalf("fallback lease=%d, want 300", got)
	}
}

func TestMailRecoverReturnsOldestLatestAndCount(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	now := time.Now().Unix()
	var ids []string
	for i := 0; i < 3; i++ {
		req := mailRequest("send", fmt.Sprintf("%d-unk-%d", now, i))
		req.Target, req.Query, req.Route, req.Text = "@carol", "c", "center", fmt.Sprintf("body-%d", i)
		sent, err := s.mail(req, alice)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',claim_until=0 WHERE id=?`, sent.ID); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, sent.ID)
	}
	res, err := s.mailRecover(Request{Op: "recover", Project: "p", Limit: 2}, carol)
	if err != nil {
		t.Fatal(err)
	}
	if res.UnknownID != ids[0] || res.LatestUnknownID != ids[2] || res.UnknownCount != 3 {
		t.Fatalf("mailRecover unknown summary got oldest=%q latest=%q count=%d, want %q %q 3", res.UnknownID, res.LatestUnknownID, res.UnknownCount, ids[0], ids[2])
	}
}

func TestMailSendAndReceiptSurfaceUnknownSummary(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	now := time.Now().Unix()

	// Before any UNKNOWN exists, send/ack/consume leave the summary fields zero.
	cleanReq := mailRequest("send", fmt.Sprintf("%d-clean-send", now))
	cleanReq.Target, cleanReq.Query, cleanReq.Route, cleanReq.Text = "@alice", "a", "center", "clean"
	cleanSent, err := s.mail(cleanReq, carol)
	if err != nil {
		t.Fatal(err)
	}
	if cleanSent.UnknownCount != 0 || cleanSent.UnknownID != "" || cleanSent.LatestUnknownID != "" {
		t.Fatalf("clean send unexpectedly carried unknown summary: %+v", cleanSent)
	}
	cleanAck, err := s.mail(Request{Op: "ack", ID: cleanSent.ID}, alice)
	if err != nil || cleanAck.UnknownCount != 0 || cleanAck.UnknownID != "" || cleanAck.LatestUnknownID != "" {
		t.Fatalf("clean ack unexpectedly carried unknown summary: %+v err=%v", cleanAck, err)
	}
	cleanCons, err := s.mail(Request{Op: "consume", ID: cleanSent.ID}, alice)
	if err != nil || cleanCons.UnknownCount != 0 || cleanCons.UnknownID != "" || cleanCons.LatestUnknownID != "" {
		t.Fatalf("clean consume unexpectedly carried unknown summary: %+v err=%v", cleanCons, err)
	}

	// Create two incoming UNKNOWN messages for carol.
	var unkIDs []string
	for i := 0; i < 2; i++ {
		req := mailRequest("send", fmt.Sprintf("%d-unk-summary-%d", now, i))
		req.Target, req.Query, req.Route, req.Text = "@carol", "c", "center", fmt.Sprintf("unk-%d", i)
		sent, err := s.mail(req, alice)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',claim_until=0 WHERE id=?`, sent.ID); err != nil {
			t.Fatal(err)
		}
		unkIDs = append(unkIDs, sent.ID)
	}

	// When carol sends a message, the response surfaces her own incoming UNKNOWN summary.
	replyReq := mailRequest("send", fmt.Sprintf("%d-carol-reply", now))
	replyReq.Target, replyReq.Query, replyReq.Route, replyReq.Text = "@alice", "a", "center", "reply"
	reply, err := s.mail(replyReq, carol)
	if err != nil {
		t.Fatal(err)
	}
	if reply.UnknownID != unkIDs[0] || reply.LatestUnknownID != unkIDs[1] || reply.UnknownCount != 2 {
		t.Fatalf("mailSend unknown summary got oldest=%q latest=%q count=%d, want %q %q 2", reply.UnknownID, reply.LatestUnknownID, reply.UnknownCount, unkIDs[0], unkIDs[1])
	}

	// When carol receives and acks/duplicates/consumes a new message, she sees the same UNKNOWN summary.
	freshReq := mailRequest("send", fmt.Sprintf("%d-fresh-to-carol", now))
	freshReq.Target, freshReq.Query, freshReq.Route, freshReq.Text = "@carol", "c", "center", "fresh"
	fresh, err := s.mail(freshReq, alice)
	if err != nil {
		t.Fatal(err)
	}
	ack1, err := s.mail(Request{Op: "ack", ID: fresh.ID}, carol)
	if err != nil || ack1.UnknownID != unkIDs[0] || ack1.LatestUnknownID != unkIDs[1] || ack1.UnknownCount != 2 {
		t.Fatalf("first ack unknown summary=%+v err=%v", ack1, err)
	}
	ack2, err := s.mail(Request{Op: "ack", ID: fresh.ID}, carol)
	if err != nil || ack2.UnknownID != unkIDs[0] || ack2.LatestUnknownID != unkIDs[1] || ack2.UnknownCount != 2 {
		t.Fatalf("duplicate ack unknown summary=%+v err=%v", ack2, err)
	}
	cons, err := s.mail(Request{Op: "consume", ID: fresh.ID}, carol)
	if err != nil || cons.UnknownID != unkIDs[0] || cons.LatestUnknownID != unkIDs[1] || cons.UnknownCount != 2 {
		t.Fatalf("consume unknown summary=%+v err=%v", cons, err)
	}
}

func TestMailSendWarnsOnTargetRecentAckTimeouts(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	now := time.Now().Unix()

	markAckTimeout := func(id string, unknownAt int64) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',unknown_at=?,claim_until=0 WHERE id=?`, unknownAt, id); err != nil {
			t.Fatal(err)
		}
	}

	// 1 recent ACK_TIMEOUT plus undated/old rows must NOT trigger warning.
	for _, tc := range []struct {
		suffix    string
		unknownAt int64
	}{
		{"recent1", now - 300},
		{"undated", 0},
		{"old", now - 90000},
	} {
		req := mailRequest("send", fmt.Sprintf("%d-to-carol-%s", now, tc.suffix))
		req.Target, req.Query, req.Route, req.Text = "@carol", "c", "center", tc.suffix
		sent, err := s.mail(req, alice)
		if err != nil {
			t.Fatal(err)
		}
		if sent.Warning != "" {
			t.Fatalf("unexpected warning before threshold for %s: %q", tc.suffix, sent.Warning)
		}
		markAckTimeout(sent.ID, tc.unknownAt)
	}

	// Send one more to @carol while only 1 recent exists -> still no warning.
	oneReq := mailRequest("send", fmt.Sprintf("%d-to-carol-still-one", now))
	oneReq.Target, oneReq.Query, oneReq.Route, oneReq.Text = "@carol", "c", "center", "still-one"
	oneSent, err := s.mail(oneReq, alice)
	if err != nil {
		t.Fatal(err)
	}
	if oneSent.Warning != "" {
		t.Fatalf("unexpected warning with only 1 recent ACK_TIMEOUT: %q", oneSent.Warning)
	}
	markAckTimeout(oneSent.ID, now-120)

	// Now 2 recent ACK_TIMEOUTs exist: sending to @carol succeeds non-blockingly with warning.
	warnReq := mailRequest("send", fmt.Sprintf("%d-to-carol-warn", now))
	warnReq.Target, warnReq.Query, warnReq.Route, warnReq.Text = "@carol", "c", "center", "warn"
	warnSent, err := s.mail(warnReq, alice)
	if err != nil {
		t.Fatalf("send should remain non-blocking: %v", err)
	}
	if warnSent.State != "QUEUED" || !strings.Contains(warnSent.Warning, "@carol") || !strings.Contains(warnSent.Warning, "2 unrecovered ACK_TIMEOUT") {
		t.Fatalf("expected target ACK_TIMEOUT warning, got %+v", warnSent)
	}

	// REPLAY with same request ID returns REPLAY cleanly without changing behavior.
	replay, err := s.mail(warnReq, alice)
	if err != nil || replay.State != "REPLAY" || replay.ID != warnSent.ID {
		t.Fatalf("expected clean REPLAY, got %+v err=%v", replay, err)
	}

	// Sending via @master must report the resolved alias (@alice), not "@master".
	if _, err := s.db.Exec(`UPDATE projects SET main_id='a' WHERE id='p'`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		req := mailRequest("send", fmt.Sprintf("%d-to-master-%d", now, i))
		req.Target, req.Query, req.Route, req.Text = "@master", "a", "center", fmt.Sprintf("m-%d", i)
		sent, err := s.mail(req, carol)
		if err != nil {
			t.Fatal(err)
		}
		markAckTimeout(sent.ID, now-60)
	}
	masterReq := mailRequest("send", fmt.Sprintf("%d-to-master-warn", now))
	masterReq.Target, masterReq.Query, masterReq.Route, masterReq.Text = "@master", "a", "center", "m-warn"
	masterSent, err := s.mail(masterReq, carol)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(masterSent.Warning, "@alice") || strings.Contains(masterSent.Warning, "@master") {
		t.Fatalf("expected resolved alias @alice in warning, got %q", masterSent.Warning)
	}
}

func TestAdminCloseHistoricalUnknown(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('d','p','claude','native-d','dave','worker','','s-d','READY')`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	oldAt := now - anomalyRecentSeconds - 3600
	recentAt := now - 300
	seed := func(id, sender, target, state, body string, createdAt, unknownAt int64) {
		t.Helper()
		_, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at,unknown_at,consumed_at)
			VALUES(?,'p',(SELECT COALESCE(MAX(seq),0)+1 FROM mail_messages WHERE project='p'),?,?,?,?,'center','d',?,?,?,?,?,0)`,
			id, sender, target, "req-"+id, "@target", body, state, createdAt, createdAt, unknownAt)
		if err != nil {
			t.Fatal(err)
		}
	}
	seed("carol-old", alice.ID, carol.ID, "UNKNOWN", "old-body", oldAt, oldAt)
	seed("carol-undated-old", alice.ID, carol.ID, "UNKNOWN", "undated-body", oldAt, 0)
	seed("carol-recent", alice.ID, carol.ID, "UNKNOWN", "recent-body", recentAt, recentAt)
	seed("carol-queued", alice.ID, carol.ID, "QUEUED", "queued-body", oldAt, 0)
	seed("dave-old", alice.ID, "d", "UNKNOWN", "dave-body", oldAt, oldAt)

	resp, err := s.AdminCloseHistoricalUnknown("p", "@carol")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Counts["closed"] != 2 || len(resp.Messages) != 2 {
		t.Fatalf("expected 2 closed for @carol, got %+v", resp)
	}
	for _, id := range []string{"carol-old", "carol-undated-old"} {
		var st, body string
		if err := s.db.QueryRow(`SELECT state,text FROM mail_messages WHERE id=?`, id).Scan(&st, &body); err != nil {
			t.Fatal(err)
		}
		if st != "CLOSED_UNKNOWN" || body != "" {
			t.Fatalf("%s expected CLOSED_UNKNOWN empty body, got %s/%q", id, st, body)
		}
		var evCount int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_events WHERE message_id=? AND event='CLOSED_UNKNOWN' AND disposition='admin_historical_close'`, id).Scan(&evCount); err != nil || evCount != 1 {
			t.Fatalf("%s expected 1 audit event, got %d err=%v", id, evCount, err)
		}
	}
	for id, want := range map[string]string{"carol-recent": "UNKNOWN", "carol-queued": "QUEUED", "dave-old": "UNKNOWN"} {
		var st string
		if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, id).Scan(&st); err != nil {
			t.Fatal(err)
		}
		if st != want {
			t.Fatalf("%s state=%s, want %s", id, st, want)
		}
	}

	respAll, err := s.AdminCloseHistoricalUnknown("p", "")
	if err != nil {
		t.Fatal(err)
	}
	if respAll.Counts["closed"] != 1 || len(respAll.Messages) != 1 || respAll.Messages[0].ID != "dave-old" {
		t.Fatalf("expected only dave-old closed in project sweep, got %+v", respAll)
	}
	var carolRecentState, carolQueuedState string
	_ = s.db.QueryRow(`SELECT state FROM mail_messages WHERE id='carol-recent'`).Scan(&carolRecentState)
	_ = s.db.QueryRow(`SELECT state FROM mail_messages WHERE id='carol-queued'`).Scan(&carolQueuedState)
	if carolRecentState != "UNKNOWN" || carolQueuedState != "QUEUED" {
		t.Fatalf("project sweep touched non-historical messages: recent=%s queued=%s", carolRecentState, carolQueuedState)
	}
}
