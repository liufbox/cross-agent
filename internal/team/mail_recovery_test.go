package team

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMailRecoverIsBodyFreeReadOnlyAndRecipientScoped(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET secret=CASE id WHEN 'a' THEN ? WHEN 'c' THEN ? END WHERE id IN ('a','c')`, secretDigest("s-a"), secretDigest("s-c")); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 3)
	for i := range ids {
		r := mailRequest("send", fmt.Sprintf("%d-recover-%d", time.Now().Unix(), i))
		r.Target, r.Route, r.Text = "@carol", "center", fmt.Sprintf("private-recover-body-%d", i)
		got, err := s.mail(r, alice)
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = got.ID
	}
	before := make([]string, len(ids))
	for i, id := range ids {
		if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, id).Scan(&before[i]); err != nil {
			t.Fatal(err)
		}
	}
	request := func(r Request, member Member) Request {
		r.Platform = member.Platform
		switch member.ID {
		case "a":
			r.Native, r.Secret = "native-a", "s-a"
		case "c":
			r.Native, r.Secret = "native-c", "s-c"
		}
		return r
	}
	page, err := s.Do(request(Request{Op: "recover", Limit: 2}, carol))
	if err != nil || len(page.Messages) != 2 || page.Cursor == "" {
		t.Fatalf("bad recovery page: response=%+v err=%v", page, err)
	}
	if page.Messages[0].ID != ids[0] || page.Messages[1].ID != ids[1] {
		t.Fatalf("recover did not preserve project sequence order: %+v", page.Messages)
	}
	for _, m := range page.Messages {
		if m.Text != "" {
			t.Fatalf("recover exposed message body: %+v", m)
		}
		if m.BodyAvailable == nil || !*m.BodyAvailable {
			t.Fatalf("recover did not report stored body availability: %+v", m)
		}
	}
	encoded, err := jsonMarshalForTest(page)
	if err != nil || strings.Contains(encoded, "private-recover-body") {
		t.Fatalf("recover response exposed body: %s (%v)", encoded, err)
	}
	next, err := s.Do(request(Request{Op: "recover", Cursor: page.Cursor}, carol))
	if err != nil || len(next.Messages) != 1 || next.Messages[0].ID != ids[2] {
		t.Fatalf("bad recovery continuation: response=%+v err=%v", next, err)
	}
	if _, err := s.Do(request(Request{Op: "recover", Project: "other"}, carol)); err == nil {
		t.Fatal("recover accepted a different project")
	}
	if emptyProject, err := s.Do(request(Request{Op: "recover", Limit: 1}, carol)); err != nil || len(emptyProject.Messages) != 1 {
		t.Fatalf("recover did not resolve an omitted project from authenticated identity: %+v err=%v", emptyProject, err)
	}
	if _, err := s.Do(request(Request{Op: "recover", Project: "p", Limit: 17}, carol)); err == nil {
		t.Fatal("recover accepted an oversized page")
	}
	if _, err := s.Do(request(Request{Op: "recover", Project: "p", Text: "not allowed"}, carol)); err == nil {
		t.Fatal("recover accepted an unrelated field")
	}
	if own, err := s.Do(request(Request{Op: "recover"}, alice)); err != nil || len(own.Messages) != 0 {
		t.Fatalf("recover exposed another member's inbox: %+v err=%v", own, err)
	}
	if _, err := s.db.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at) VALUES('c','p','HANDOFF',?,0)`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(request(Request{Op: "recover", Limit: 1}, carol)); err != nil {
		t.Fatalf("HANDOFF member lost recovery access: %v", err)
	}
	for i, id := range ids {
		var state string
		if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, id).Scan(&state); err != nil || state != before[i] {
			t.Fatalf("recover changed message state: before=%q after=%q err=%v", before[i], state, err)
		}
	}
}

func TestMailSchemaUpgradeAddsMeasuredColumnsIdempotently(t *testing.T) {
	s, _, _ := mailTestStore(t)
	for _, name := range []string{"delivery_method", "claimed_at", "call_ms", "result_retried", "duplicate_acks"} {
		if _, err := s.db.Exec(`ALTER TABLE mail_messages DROP COLUMN ` + name); err != nil {
			t.Fatalf("prepare old schema without %s: %v", name, err)
		}
	}
	if err := initMail(s.db); err != nil {
		t.Fatalf("upgrade old mail schema: %v", err)
	}
	if err := initMail(s.db); err != nil {
		t.Fatalf("repeat mail schema upgrade: %v", err)
	}
	for _, tc := range []struct{ name, want string }{
		{"delivery_method", `''`},
		{"claimed_at", `0`},
		{"call_ms", `-1`},
		{"result_retried", `0`},
		{"duplicate_acks", `0`},
	} {
		var found bool
		var defaultValue string
		if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('mail_messages') WHERE name=?),COALESCE((SELECT dflt_value FROM pragma_table_info('mail_messages') WHERE name=?),'')`, tc.name, tc.name).Scan(&found, &defaultValue); err != nil || !found || defaultValue != tc.want {
			t.Fatalf("column %s migration mismatch: found=%v default=%q err=%v", tc.name, found, defaultValue, err)
		}
	}
	var indexCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='mail_project_created'`).Scan(&indexCount); err != nil || indexCount != 1 {
		t.Fatalf("project-created index missing or duplicated: count=%d err=%v", indexCount, err)
	}
}

func TestMailResultRetryIsSingleScopedAndUsesOriginalLease(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET secret=CASE id WHEN 'c' THEN ? WHEN 'm' THEN ? END WHERE id IN ('c','m')`, secretDigest("s-c"), secretDigest("s-m")); err != nil {
		t.Fatal(err)
	}
	r := mailRequest("send", fmt.Sprintf("%d-result-retry", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "retry body"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.mail(Request{Op: "next"}, carol)
	if err != nil || len(claimed.Messages) != 1 {
		t.Fatalf("claim failed: response=%+v err=%v", claimed, err)
	}
	var claimedAt, claimUntil int64
	if err := s.db.QueryRow(`SELECT claimed_at,claim_until FROM mail_messages WHERE id=?`, sent.ID).Scan(&claimedAt, &claimUntil); err != nil || claimedAt <= 0 {
		t.Fatalf("claim timing not persisted: claimed_at=%d claim_until=%d err=%v", claimedAt, claimUntil, err)
	}
	resultAt := time.Now().Unix()
	callMS := int64(0)
	retry := Request{Op: "result-retry", Project: "p", ID: sent.ID, State: "ATTEMPTED", ResultAt: resultAt, CallMS: &callMS}
	retry.Platform, retry.Native, retry.Secret = "claude", "native-c", "s-c"
	masterRetry := Request{Op: "result-retry", Project: "p", ID: sent.ID, State: "UNKNOWN", ResultAt: resultAt, Platform: "codex", Native: "native-m", Secret: "s-m"}
	if _, err := s.Do(masterRetry); err == nil {
		t.Fatal("master retried on behalf of the actual recipient while claim was active")
	}
	got, err := s.Do(retry)
	if err != nil || got.State != "ATTEMPTED" {
		t.Fatalf("valid result retry failed: response=%+v err=%v", got, err)
	}
	var state string
	var retried int
	var savedCallMS int64
	var savedUntil int64
	if err := s.db.QueryRow(`SELECT state,result_retried,call_ms,claim_until FROM mail_messages WHERE id=?`, sent.ID).Scan(&state, &retried, &savedCallMS, &savedUntil); err != nil {
		t.Fatal(err)
	}
	if state != "ATTEMPTED" || retried != 1 || savedCallMS != 0 || savedUntil != resultAt+300 || savedUntil > claimUntil+300 {
		t.Fatalf("retry did not preserve measurement/lease semantics: state=%s retried=%d call_ms=%d until=%d original=%d", state, retried, savedCallMS, savedUntil, claimUntil)
	}
	if _, err := s.Do(retry); err == nil {
		t.Fatal("duplicate result retry succeeded")
	}
	wrongProject := Request{Op: "result-retry", Project: "wrong", ID: sent.ID, State: "UNKNOWN", ResultAt: resultAt, Platform: "claude", Native: "native-c", Secret: "s-c"}
	if _, err := s.Do(wrongProject); err == nil {
		t.Fatal("result retry accepted another project")
	}
}

func TestMailUpgradedQueuedDeliveryIsMeasuredWithoutRetry(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET secret=? WHERE id='c'`, secretDigest("s-c")); err != nil {
		t.Fatal(err)
	}
	r := mailRequest("send", fmt.Sprintf("%d-legacy-queued", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "legacy queued body"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='' WHERE id=? AND state='QUEUED'`, sent.ID); err != nil {
		t.Fatal(err)
	}
	for i, state := range []string{"CLAIMED", "CLOSED_UNKNOWN"} {
		if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at,claim_until) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, uid(), "p", 1000+i, "a", "c", fmt.Sprintf("legacy-settled-%d", i), "@carol", "center", "", "", "", state, time.Now().Unix(), time.Now().Unix(), time.Now().Unix()+300); err != nil {
			t.Fatal(err)
		}
	}
	claim := Request{Op: "next", Platform: "claude", Native: "native-c", Secret: "s-c"}
	if got, err := s.Do(claim); err != nil || got.State != "CLAIMED" {
		t.Fatalf("legacy queued message could not be claimed: response=%+v err=%v", got, err)
	}
	var method string
	if err := s.db.QueryRow(`SELECT delivery_method FROM mail_messages WHERE id=?`, sent.ID).Scan(&method); err != nil || method != "claude_channel" {
		t.Fatalf("legacy queued method was not assigned on claim: method=%q err=%v", method, err)
	}
	var untouched int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE seq IN (1000,1001) AND delivery_method=''`).Scan(&untouched); err != nil || untouched != 2 {
		t.Fatalf("claim backfilled old non-queued rows: untouched=%d err=%v", untouched, err)
	}
	zero := int64(0)
	result := Request{Op: "result", ID: sent.ID, State: "ATTEMPTED", CallMS: &zero, Platform: "claude", Native: "native-c", Secret: "s-c"}
	if got, err := s.Do(result); err != nil || got.State != "ATTEMPTED" {
		t.Fatalf("measured result failed without retry: response=%+v err=%v", got, err)
	}
	var savedMS int64
	var retried int
	if err := s.db.QueryRow(`SELECT call_ms,result_retried FROM mail_messages WHERE id=?`, sent.ID).Scan(&savedMS, &retried); err != nil || savedMS != 0 || retried != 0 {
		t.Fatalf("normal result was recorded as retry or lost zero measurement: call_ms=%d retried=%d err=%v", savedMS, retried, err)
	}
}

func TestMailNativeCodexQueueMeasurementAndFailureReason(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-native-queue-measured", time.Now().Unix()))
	r.Target, r.Route, r.Digest, r.DeliveryMethod = "@master", "native", strings.Repeat("a", 64), "codex_queue"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	var method string
	var claimedAt int64
	if err := s.db.QueryRow(`SELECT delivery_method,claimed_at FROM mail_messages WHERE id=?`, sent.ID).Scan(&method, &claimedAt); err != nil || method != "codex_queue" || claimedAt == 0 {
		t.Fatalf("native queue metadata missing: method=%q claimed_at=%d err=%v", method, claimedAt, err)
	}
	callMS := int64(23)
	result := Request{Op: "result", ID: sent.ID, State: "UNKNOWN", Reason: "CODEX_QUEUE_TIMEOUT", CallMS: &callMS}
	got, err := s.mail(result, alice)
	if err != nil || got.State != "UNKNOWN" {
		t.Fatalf("native Codex queue result was rejected: response=%+v err=%v", got, err)
	}
	var savedMS int64
	var reason string
	if err := s.db.QueryRow(`SELECT call_ms,unknown_reason FROM mail_messages WHERE id=?`, sent.ID).Scan(&savedMS, &reason); err != nil || savedMS != callMS || reason != "CODEX_QUEUE_TIMEOUT" {
		t.Fatalf("native queue measurement/reason not stored: call_ms=%d reason=%q err=%v", savedMS, reason, err)
	}
	second := mailRequest("send", fmt.Sprintf("%d-native-external-tool", time.Now().Unix()))
	second.Target, second.Route, second.Digest = "@master", "native", strings.Repeat("b", 64)
	secondSent, err := s.mail(second, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "result", ID: secondSent.ID, State: "ATTEMPTED", CallMS: &callMS}, alice); err == nil {
		t.Fatal("unmeasured native external tool accepted call_ms")
	}
}

func TestMailResultRetryRejectsExpiredLeaseEvenPastCleanupCap(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	r := mailRequest("send", fmt.Sprintf("%d-expired-result-retry", time.Now().Unix()))
	r.Target, r.Route, r.Text = "@carol", "center", "expired body"
	sent, err := s.mail(r, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := s.db.Exec(`UPDATE mail_messages SET claim_until=?,claimed_at=?,updated_at=? WHERE id=?`, now-1, now-20, now-20, sent.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		id := uid()
		if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at,claim_until,claimed_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, "p", 1000+i, "a", "c", fmt.Sprintf("expired-%d", i), "@carol", "center", "", "", "", "CLAIMED", now-100, now-100, now-10, now-100); err != nil {
			t.Fatal(err)
		}
	}
	resultAt := now - 2
	_, err = s.mail(Request{Op: "result-retry", Project: "p", ID: sent.ID, State: "ATTEMPTED", ResultAt: resultAt}, carol)
	if err == nil {
		t.Fatal("expired result retry succeeded after housekeeping reached its 100-row cap")
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, sent.ID).Scan(&state); err != nil || state != "CLAIMED" {
		t.Fatalf("expired retry changed the untouched row: state=%q err=%v", state, err)
	}
}
