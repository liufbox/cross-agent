package team

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

const pullAGYNative = "a1234567-b123-c123-d123-e123456789ab"

func pullAGYSetup(t *testing.T) (*Store, Member, Request, Member) {
	t.Helper()
	s, alice, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET platform='antigravity',native=?,secret=? WHERE id='c'`, pullAGYNative, secretDigest("s-c")); err != nil {
		t.Fatal(err)
	}
	r := Request{Op: "pull", Project: "p", Platform: "antigravity", Native: pullAGYNative, Secret: "s-c"}
	me, err := s.AGYMember(r)
	if err != nil {
		t.Fatal(err)
	}
	return s, alice, r, me
}

func pullAGYSend(t *testing.T, s *Store, sender Member, target, suffix, body string) string {
	t.Helper()
	r := mailRequest("send", fmt.Sprintf("%d-%s", time.Now().Unix(), suffix))
	r.Target, r.Route, r.Text = "@carol", "agy_sidecar", body
	sent, err := s.mail(r, sender)
	if err != nil || sent.ID == "" || sent.Route != "agy_sidecar" {
		t.Fatalf("send AGY message=%+v err=%v", sent, err)
	}
	return sent.ID
}

func TestPullAGYEmptyAndAuthentication(t *testing.T) {
	s, _, r, _ := pullAGYSetup(t)
	out, err := s.PullAGY(r)
	if err != nil || out.State != "EMPTY" || out.ID != "" || out.Project != "p" || out.Self.ID != "c" || len(out.Messages) != 0 {
		t.Fatalf("empty pull=%+v err=%v", out, err)
	}
	bad := r
	bad.Secret = "wrong"
	if _, err := s.PullAGY(bad); err == nil {
		t.Fatal("bad credentials were accepted")
	}
	bad = r
	bad.Text = "forbidden"
	if _, err := s.PullAGY(bad); err == nil {
		t.Fatal("pull accepted unrelated message parameters")
	}
	if _, err := s.db.Exec(`INSERT INTO member_exits(member_id,project,state,started_at) VALUES('c','p','HANDOFF',unixepoch())`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PullAGY(r); err == nil {
		t.Fatal("HANDOFF recipient was allowed to pull")
	}
}

func TestPullAGYOrderingLostResponseAndExactRecovery(t *testing.T) {
	s, alice, r, me := pullAGYSetup(t)
	first := pullAGYSend(t, s, alice, "c", "pull-first", "first body")
	second := pullAGYSend(t, s, alice, "c", "pull-second", "second body")
	out, err := s.PullAGY(r)
	if err != nil || out.ID != first || out.State != "ATTEMPTED" || len(out.Messages) != 0 {
		t.Fatalf("first pull=%+v err=%v", out, err)
	}
	var method, state, attempt string
	var claimedAt, until, callMS int64
	if err := s.db.QueryRow(`SELECT delivery_method,state,agy_attempt,claimed_at,claim_until,call_ms FROM mail_messages WHERE id=?`, first).Scan(&method, &state, &attempt, &claimedAt, &until, &callMS); err != nil {
		t.Fatal(err)
	}
	if method != "agy_pull" || state != "ATTEMPTED" || attempt == "" || claimedAt == 0 || until < claimedAt+599 || callMS != -1 {
		t.Fatalf("pull persistence method=%s state=%s attempt=%q claimed=%d until=%d call_ms=%d", method, state, attempt, claimedAt, until, callMS)
	}
	// The first result is treated as lost: a subsequent pull is blocked and
	// never issues a second attempt or reveals a later queue item.
	out, err = s.PullAGY(r)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("lost response retry=%+v err=%v", out, err)
	}
	if got, err := s.PullAGY(r); err != nil || got.State != "BLOCKED" || got.ID != "" {
		t.Fatalf("later queue item was not blocked: %+v %v", got, err)
	}
	recoverReq := r
	recoverReq.Op = "recover"
	page, err := s.Do(recoverReq)
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("recipient recovery page: %v, %d messages", err, len(page.Messages))
	}
	head := page.Messages[0]
	if head.ID != first || head.State != "ATTEMPTED" || head.DeliveryMethod != "agy_pull" || head.Text != "" || head.BodyAvailable == nil || !*head.BodyAvailable {
		t.Fatal("recipient cannot distinguish the previously pulled item")
	}
	inbox, err := s.mail(Request{Op: "inbox", ID: head.ID}, me)
	if err != nil || len(inbox.Messages) != 1 || inbox.Messages[0].Text != "first body" {
		t.Fatalf("exact-ID recovery=%+v err=%v", inbox, err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: first}, me); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: first}, me); err != nil {
		t.Fatal(err)
	}
	out, err = s.PullAGY(r)
	if err != nil || out.ID != second || out.State != "ATTEMPTED" {
		t.Fatalf("next pull after consume=%+v err=%v", out, err)
	}
}

func TestPullAGYExpiryBecomesUnknownWithoutReplay(t *testing.T) {
	s, alice, r, me := pullAGYSetup(t)
	id := pullAGYSend(t, s, alice, "c", "pull-expiry", "recover body")
	if got, err := s.PullAGY(r); err != nil || got.ID != id {
		t.Fatalf("pull=%+v err=%v", got, err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET claim_until=unixepoch()-1 WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	out, err := s.PullAGY(r)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("expired pull=%+v err=%v", out, err)
	}
	var state, method, reason string
	if err := s.db.QueryRow(`SELECT state,delivery_method,unknown_reason FROM mail_messages WHERE id=?`, id).Scan(&state, &method, &reason); err != nil {
		t.Fatal(err)
	}
	if state != "UNKNOWN" || method != "agy_pull" || reason != "ACK_TIMEOUT" {
		t.Fatalf("expiry status=%s method=%s reason=%s", state, method, reason)
	}
	inbox, err := s.mail(Request{Op: "inbox", ID: id}, me)
	if err != nil || len(inbox.Messages) != 1 || inbox.Messages[0].Text != "recover body" {
		t.Fatalf("expired item recovery=%+v err=%v", inbox, err)
	}
	recovered, err := s.mail(Request{Op: "recover"}, me)
	if err != nil || len(recovered.Messages) != 1 || recovered.Messages[0].DeliveryMethod != "agy_pull" {
		t.Fatalf("expired item recover status=%+v err=%v", recovered, err)
	}
	status, err := s.mail(Request{Op: "status-id", ID: id}, me)
	if err != nil || len(status.Messages) != 1 || status.Messages[0].DeliveryMethod != "agy_pull" {
		t.Fatalf("expired item status=%+v err=%v", status, err)
	}
}

func TestPullAGYConcurrentClaimsAreExclusive(t *testing.T) {
	s, alice, r, _ := pullAGYSetup(t)
	id := pullAGYSend(t, s, alice, "c", "pull-race", "race body")
	const workers = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	var attempted, blocked, wrong int
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := s.PullAGY(r)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				wrong++
			} else if out.State == "ATTEMPTED" && out.ID == id {
				attempted++
			} else if out.State == "BLOCKED" && out.ID == "" {
				blocked++
			} else {
				wrong++
			}
		}()
	}
	wg.Wait()
	if attempted != 1 || blocked != workers-1 || wrong != 0 {
		t.Fatalf("contention attempted=%d blocked=%d wrong=%d", attempted, blocked, wrong)
	}
}

func TestPullAGYConditionalIDNeverFallsBackOrSkipsHead(t *testing.T) {
	s, alice, r, _ := pullAGYSetup(t)
	first := pullAGYSend(t, s, alice, "c", "conditional-first", "first body")
	second := pullAGYSend(t, s, alice, "c", "conditional-second", "second body")
	conditional := r
	conditional.Op, conditional.ID = "pull-id", second
	conditional.Project = ""
	out, err := s.PullAGY(conditional)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("later ID conditional pull=%+v err=%v", out, err)
	}
	for _, id := range []string{first, second} {
		var state, method, attempt string
		if err := s.db.QueryRow(`SELECT state,delivery_method,agy_attempt FROM mail_messages WHERE id=?`, id).Scan(&state, &method, &attempt); err != nil {
			t.Fatal(err)
		}
		if state != "QUEUED" || method != "agy_sidecar" || attempt != "" {
			t.Fatalf("mismatch mutated %s: state=%s method=%s attempt=%q", id, state, method, attempt)
		}
	}
	conditional.ID = first
	out, err = s.PullAGY(conditional)
	if err != nil || out.State != "ATTEMPTED" || out.ID != first || out.Self.State != "READY" || out.Self.Platform != "antigravity" {
		t.Fatalf("exact conditional pull=%+v err=%v", out, err)
	}
	conditional.ID = second
	out, err = s.PullAGY(conditional)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("conditional pull crossed attempted head=%+v err=%v", out, err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',claim_until=0 WHERE id=?`, first); err != nil {
		t.Fatal(err)
	}
	out, err = s.PullAGY(conditional)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("conditional pull crossed unknown head=%+v err=%v", out, err)
	}
	bad := conditional
	bad.Text = "forbidden"
	if _, err := s.PullAGY(bad); err == nil {
		t.Fatal("conditional pull accepted unrelated parameters")
	}
	bad = conditional
	bad.ID = "not-a-uuid"
	if _, err := s.PullAGY(bad); err == nil {
		t.Fatal("conditional pull accepted an invalid UUID")
	}
	bad = conditional
	bad.Project = "p"
	if _, err := s.PullAGY(bad); err == nil {
		t.Fatal("conditional pull accepted an unrelated project parameter")
	}
}

func TestAGYQueueHeadReadOnlyStatesAndEmptyQueryCost(t *testing.T) {
	s, alice, _, me := pullAGYSetup(t)
	const emptyQueries = 128
	started := time.Now()
	for index := 0; index < emptyQueries; index++ {
		id, state, err := s.AGYQueueHead(context.Background(), me.ID)
		if err != nil || id != "" || state != "" {
			t.Fatalf("empty head=%q state=%q err=%v", id, state, err)
		}
	}
	elapsed := time.Since(started)
	t.Logf("empty AGY queue head: %d queries in %s, average %s", emptyQueries, elapsed, elapsed/emptyQueries)
	first := pullAGYSend(t, s, alice, "c", "peek-first", "private first body")
	second := pullAGYSend(t, s, alice, "c", "peek-second", "private second body")
	for _, blockedState := range []string{"QUEUED", "CLAIMED", "ATTEMPTED", "UNKNOWN"} {
		if _, err := s.db.Exec(`UPDATE mail_messages SET state=? WHERE id=?`, blockedState, first); err != nil {
			t.Fatal(err)
		}
		id, state, err := s.AGYQueueHead(context.Background(), me.ID)
		if err != nil || id != first || state != blockedState {
			t.Fatalf("head state %s returned id=%q state=%q err=%v; second=%s", blockedState, id, state, err, second)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO member_exits(member_id,project,state,started_at) VALUES('c','p','HANDOFF',unixepoch())`); err != nil {
		t.Fatal(err)
	}
	id, state, err := s.AGYQueueHead(context.Background(), me.ID)
	if err != nil || id != "" || state != "" {
		t.Fatalf("handoff head=%q state=%q err=%v", id, state, err)
	}
}

func TestPullAGYAndReceiptReportQueuedRemaining(t *testing.T) {
	s, alice, r, me := pullAGYSetup(t)
	first := pullAGYSend(t, s, alice, "c", "rem-1", "first")
	second := pullAGYSend(t, s, alice, "c", "rem-2", "second")
	third := pullAGYSend(t, s, alice, "c", "rem-3", "third")
	if count, err := s.AGYQueuedCount(context.Background(), me.ID); err != nil || count != 3 {
		t.Fatalf("initial AGYQueuedCount=%d err=%v", count, err)
	}
	pulled, err := s.PullAGY(r)
	if err != nil || pulled.ID != first || pulled.QueuedRemaining != 2 {
		t.Fatalf("first pull=%+v err=%v want queued_remaining=2", pulled, err)
	}
	if _, err := s.mail(Request{Op: "inbox", ID: first}, me); err != nil {
		t.Fatal(err)
	}
	acked, err := s.mail(Request{Op: "ack", ID: first}, me)
	if err != nil || acked.QueuedRemaining != 2 {
		t.Fatalf("first ack=%+v err=%v want queued_remaining=2", acked, err)
	}
	dup, err := s.mail(Request{Op: "ack", ID: first}, me)
	if err != nil || dup.Disposition != "already_acked" || dup.QueuedRemaining != 2 {
		t.Fatalf("dup ack=%+v err=%v want queued_remaining=2", dup, err)
	}
	consumed, err := s.mail(Request{Op: "consume", ID: first}, me)
	if err != nil || consumed.QueuedRemaining != 2 {
		t.Fatalf("first consume=%+v err=%v want queued_remaining=2", consumed, err)
	}
	pulled2, err := s.PullAGY(r)
	if err != nil || pulled2.ID != second || pulled2.QueuedRemaining != 1 {
		t.Fatalf("second pull=%+v err=%v want queued_remaining=1", pulled2, err)
	}
	if _, err := s.mail(Request{Op: "inbox", ID: second}, me); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: second}, me); err != nil {
		t.Fatal(err)
	}
	pulled3, err := s.PullAGY(r)
	if err != nil || pulled3.ID != third || pulled3.QueuedRemaining != 0 {
		t.Fatalf("third pull=%+v err=%v want queued_remaining=0", pulled3, err)
	}
}

func TestPullAGYBlockedOnUnknownHeadSurfacesSummaryAndQueuedCount(t *testing.T) {
	s, alice, r, _ := pullAGYSetup(t)
	first := pullAGYSend(t, s, alice, "c", "unk-head-1", "first")
	second := pullAGYSend(t, s, alice, "c", "unk-head-2", "second")
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='AGY_CALL_UNKNOWN',claim_until=0 WHERE id=?`, first); err != nil {
		t.Fatal(err)
	}
	blocked, err := s.PullAGY(r)
	if err != nil || blocked.State != "BLOCKED" || blocked.ID != "" {
		t.Fatalf("unconditional pull on UNKNOWN head=%+v err=%v", blocked, err)
	}
	if blocked.UnknownID != first || blocked.LatestUnknownID != first || blocked.UnknownCount != 1 || blocked.QueuedRemaining != 1 {
		t.Fatalf("expected UNKNOWN head summary and queued_remaining=1, got %+v", blocked)
	}
	// Conditional pull-id mismatch must NOT leak the blocking head ID.
	cond := r
	cond.Op, cond.ID, cond.Project = "pull-id", second, ""
	mismatch, err := s.PullAGY(cond)
	if err != nil || mismatch.State != "BLOCKED" || mismatch.ID != "" || mismatch.UnknownID != "" || mismatch.UnknownCount != 0 {
		t.Fatalf("conditional mismatch leaked blocking head: %+v err=%v", mismatch, err)
	}
}
