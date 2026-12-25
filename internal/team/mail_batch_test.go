package team

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMailInboxAndAckBatchAndUnackedReminder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "batch.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	p := taskTestMember(t, s, "create", "BatchProj", "codex", "11111111-1111-4111-8111-111111112001", "sec-m", "master")
	taskTestMember(t, s, "join", p.Project, "claude", "22222222-2222-4222-8222-222222222001", "sec-c", "worker")
	pOther := taskTestMember(t, s, "create", "OtherBatch", "codex", "33333333-3333-4333-8333-333333332001", "sec-o", "other")

	mReq := Request{Platform: "codex", Native: "11111111-1111-4111-8111-111111112001", Secret: "sec-m"}
	cReq := Request{Platform: "claude", Native: "22222222-2222-4222-8222-222222222001", Secret: "sec-c"}

	sendMsg := func(seq int, body string) string {
		t.Helper()
		id := fmt.Sprintf("%d-aaaa-4aaa-8aaa-%012d", time.Now().Unix(), seq)
		r := mReq
		r.Op, r.Target, r.ID, r.Route, r.Text = "send", "@worker", id, "center", body
		res, err := s.Do(r)
		if err != nil {
			t.Fatalf("send %d failed: %v", seq, err)
		}
		// Mark ATTEMPTED so RecipientChecked and unacked reminders apply.
		if _, err := s.db.Exec(`UPDATE mail_messages SET state='ATTEMPTED', claim_until=? WHERE id=?`, time.Now().Unix()+600, res.ID); err != nil {
			t.Fatal(err)
		}
		return res.ID
	}

	var ids []string
	for i := 1; i <= 10; i++ {
		ids = append(ids, sendMsg(i, fmt.Sprintf("body-%d", i)))
	}
	// Cross-project message ID must not be readable or ackable by worker.
	otherMsgID := "99999999-9999-4999-8999-999999999999"
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		otherMsgID, pOther.Project, 1, pOther.Self.ID, pOther.Self.ID, otherMsgID, "@other", "center", "d", "secret", "ATTEMPTED", time.Now().Unix(), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}

	// mail-inbox-batch with 1 valid + 1 cross-project ID.
	ib := cReq
	ib.Op, ib.BatchIDs = "mail-inbox-batch", ids[0]+","+otherMsgID
	ibRes, err := s.Do(ib)
	if err != nil {
		t.Fatalf("mail-inbox-batch failed: %v", err)
	}
	if len(ibRes.BatchInbox) != 2 || !ibRes.BatchInbox[0].OK || !ibRes.BatchInbox[0].RecipientChecked || ibRes.BatchInbox[0].Message == nil || ibRes.BatchInbox[0].Message.Text != "body-1" {
		t.Fatalf("unexpected first batch inbox item: %+v", ibRes.BatchInbox)
	}
	if ibRes.BatchInbox[1].OK {
		t.Fatalf("expected cross-project inbox item to fail: %+v", ibRes.BatchInbox[1])
	}

	// mail-inbox-batch rejects > 8 IDs and duplicates.
	tooMany := cReq
	tooMany.Op, tooMany.BatchIDs = "mail-inbox-batch", strings.Join(ids[:9], ",")
	if _, err := s.Do(tooMany); err == nil {
		t.Fatal("expected error for 9 inbox batch IDs")
	}

	// 256 KiB cap truncation test: insert oversized bodies directly to verify defense-in-depth cap.
	big1 := sendMsg(101, "placeholder-1")
	big2 := sendMsg(102, "placeholder-2")
	if _, err := s.db.Exec(`UPDATE mail_messages SET text=? WHERE id=?`, strings.Repeat("A", 140*1024), big1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET text=? WHERE id=?`, strings.Repeat("B", 140*1024), big2); err != nil {
		t.Fatal(err)
	}
	ibCap := cReq
	ibCap.Op, ibCap.BatchIDs = "mail-inbox-batch", big1+","+big2
	capRes, err := s.Do(ibCap)
	if err != nil {
		t.Fatalf("mail-inbox-batch cap failed: %v", err)
	}
	if !capRes.BatchTruncated || len(capRes.BatchInbox) != 1 || !capRes.BatchInbox[0].OK {
		t.Fatalf("expected truncated=true with 1 item, got truncated=%v len=%d", capRes.BatchTruncated, len(capRes.BatchInbox))
	}

	// Single ack excludes just-acked ID and caps UnackedAttemptedIDs at 8 while reporting full count (11 remaining: 9 + 2 big).
	ack1 := cReq
	ack1.Op, ack1.ID = "ack", ids[0]
	ack1Res, err := s.Do(ack1)
	if err != nil {
		t.Fatal(err)
	}
	if ack1Res.UnackedAttemptedCount != 11 || len(ack1Res.UnackedAttemptedIDs) != 8 {
		t.Fatalf("expected unacked_attempted_count=11 ids=8, got count=%d len=%d", ack1Res.UnackedAttemptedCount, len(ack1Res.UnackedAttemptedIDs))
	}
	for _, uid := range ack1Res.UnackedAttemptedIDs {
		if uid == ids[0] {
			t.Fatalf("just-acked ID %s must be excluded from unacked_attempted_ids", ids[0])
		}
	}

	// mail-ack-batch with mix of valid + cross-project ID.
	ab := cReq
	ab.Op, ab.BatchIDs = "mail-ack-batch", strings.Join(ids[1:5], ",")+","+otherMsgID
	abRes, err := s.Do(ab)
	if err != nil {
		t.Fatalf("mail-ack-batch failed: %v", err)
	}
	if len(abRes.BatchAck) != 5 {
		t.Fatalf("expected 5 batch ack results, got %+v", abRes.BatchAck)
	}
	for i := 0; i < 4; i++ {
		if !abRes.BatchAck[i].OK || abRes.BatchAck[i].State != "ACKED" || abRes.BatchAck[i].Disposition != "first" {
			t.Fatalf("unexpected ack item %d: %+v", i, abRes.BatchAck[i])
		}
	}
	if abRes.BatchAck[4].OK {
		t.Fatalf("expected cross-project ack item to fail: %+v", abRes.BatchAck[4])
	}
	// Remaining unacked ATTEMPTED = 11 - 4 = 7.
	if abRes.UnackedAttemptedCount != 7 || len(abRes.UnackedAttemptedIDs) != 7 {
		t.Fatalf("expected remaining unacked=7, got count=%d len=%d", abRes.UnackedAttemptedCount, len(abRes.UnackedAttemptedIDs))
	}
	if abRes.AwaitingConsumption != 5 {
		t.Fatalf("expected AwaitingConsumption=5, got %d", abRes.AwaitingConsumption)
	}
}
