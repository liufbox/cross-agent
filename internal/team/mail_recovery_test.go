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
	if page.RecipientPlatform != "claude" || page.RecipientState != "READY" {
		t.Fatalf("recover did not return authenticated READY recipient evidence: platform=%q state=%q", page.RecipientPlatform, page.RecipientState)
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
	handoff, err := s.Do(request(Request{Op: "recover", Limit: 1}, carol))
	if err != nil || handoff.RecipientPlatform != "claude" || handoff.RecipientState != "HANDOFF" {
		t.Fatalf("HANDOFF recovery did not return authenticated state: response=%+v err=%v", handoff, err)
	}
	for i, id := range ids {
		var state string
		if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, id).Scan(&state); err != nil || state != before[i] {
			t.Fatalf("recover changed message state: before=%q after=%q err=%v", before[i], state, err)
		}
	}
}

func TestClaudeChannelOfflineRecoveryThenResumesInOrder(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET secret=CASE id WHEN 'a' THEN ? WHEN 'c' THEN ? END WHERE id IN ('a','c')`, secretDigest("s-a"), secretDigest("s-c")); err != nil {
		t.Fatal(err)
	}
	auth := func(r Request, m Member) Request {
		r.Platform = m.Platform
		r.Native = "native-a"
		r.Secret = "s-a"
		if m.ID == "c" {
			r.Native = "native-c"
			r.Secret = "s-c"
		}
		return r
	}
	send := func(suffix, body string) string {
		t.Helper()
		r := mailRequest("send", fmt.Sprintf("%d-claude-offline-%s", time.Now().Unix(), suffix))
		r.Target, r.Route, r.Text = "@carol", "center", body
		out, err := s.Do(auth(r, alice))
		if err != nil {
			t.Fatal(err)
		}
		return out.ID
	}
	first, second := send("one", "first private task"), send("two", "second private task")
	page, err := s.Do(auth(Request{Op: "recover"}, carol))
	if err != nil || len(page.Messages) != 2 || page.Messages[0].ID != first || page.Messages[1].ID != second || page.Messages[0].State != "QUEUED" {
		t.Fatalf("offline recovery order: %+v %v", page, err)
	}
	body, err := s.Do(auth(Request{Op: "inbox", ID: first}, carol))
	if err != nil || len(body.Messages) != 1 || body.Messages[0].ID != first || body.Messages[0].Text != "first private task" {
		t.Fatalf("exact manual fetch: %+v %v", body, err)
	}
	ackReq := auth(Request{Op: "ack", ID: first}, carol)
	if got, err := s.Do(ackReq); err != nil || got.Disposition != "first" {
		t.Fatalf("first ACK: %+v %v", got, err)
	}
	if got, err := s.Do(ackReq); err != nil || got.Disposition != "already_acked" {
		t.Fatalf("repeated ACK: %+v %v", got, err)
	}
	if _, err := s.Do(auth(Request{Op: "consume", ID: first}, carol)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Do(auth(Request{Op: "next"}, carol)); err != nil || got.ID != second || got.State != "CLAIMED" {
		t.Fatalf("resumed Channel did not claim only next item: %+v %v", got, err)
	}
	var duplicateAcks int
	if err := s.db.QueryRow(`SELECT duplicate_acks FROM mail_messages WHERE id=?`, first).Scan(&duplicateAcks); err != nil || duplicateAcks != 1 {
		t.Fatalf("duplicate ACK count=%d err=%v", duplicateAcks, err)
	}
}

func TestClaudePendingMemberCannotClaimMailDuringRecovery(t *testing.T) {
	s, _, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET secret=? WHERE id='a'`, secretDigest("s-a")); err != nil {
		t.Fatal(err)
	}
	join := Request{Op: "join", Project: "p", Platform: "claude", Native: "native-pending", Alias: "pending", Secret: "pending-secret"}
	pending, err := s.Do(join)
	if err != nil || pending.Self.State != "PENDING" {
		t.Fatalf("join pending: %+v %v", pending, err)
	}
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,text,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, uid(), "p", 1, "a", pending.Self.ID, fmt.Sprintf("%d-pending", time.Now().Unix()), "@pending", "center", "must wait for verification", "QUEUED", time.Now().Unix(), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	req := Request{Op: "next", Project: "p", Platform: "claude", Native: "native-pending", Secret: "pending-secret"}
	if _, err := s.Do(req); err == nil {
		t.Fatal("PENDING Claude member claimed a business message")
	}
	if _, err := s.Do(Request{Op: "recover", Project: "p", Platform: "claude", Native: "native-pending", Secret: "pending-secret"}); err == nil {
		t.Fatal("PENDING Claude member accessed recovery inbox")
	}
}

func TestClaudeOfflineReadThenResumeClaimAckAndLateResult(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET secret=CASE id WHEN 'a' THEN ? WHEN 'c' THEN ? END WHERE id IN ('a','c')`, secretDigest("s-a"), secretDigest("s-c")); err != nil {
		t.Fatal(err)
	}
	auth := func(r Request, m Member) Request {
		r.Platform = m.Platform
		if m.ID == "a" {
			r.Native, r.Secret = "native-a", "s-a"
		} else {
			r.Native, r.Secret = "native-c", "s-c"
		}
		return r
	}
	send := func(suffix string) string {
		t.Helper()
		r := mailRequest("send", fmt.Sprintf("%d-k3-%s", time.Now().Unix(), suffix))
		r.Target, r.Route, r.Text = "@carol", "center", "task "+suffix
		out, err := s.Do(auth(r, alice))
		if err != nil {
			t.Fatal(err)
		}
		return out.ID
	}
	first, second := send("first"), send("second")
	if got, err := s.Do(auth(Request{Op: "inbox", ID: first}, carol)); err != nil || len(got.Messages) != 1 || got.Messages[0].ID != first {
		t.Fatalf("offline exact read: %+v %v", got, err)
	}
	if got, err := s.Do(auth(Request{Op: "next"}, carol)); err != nil || got.ID != first || got.State != "CLAIMED" {
		t.Fatalf("Channel resume did not claim first: %+v %v", got, err)
	}
	ack := auth(Request{Op: "ack", ID: first}, carol)
	if got, err := s.Do(ack); err != nil || got.Disposition != "first" {
		t.Fatalf("first ACK: %+v %v", got, err)
	}
	if got, err := s.Do(ack); err != nil || got.Disposition != "already_acked" {
		t.Fatalf("repeated ACK: %+v %v", got, err)
	}
	callMS := int64(25)
	late := auth(Request{Op: "result", ID: first, State: "ATTEMPTED", CallMS: &callMS}, carol)
	if got, err := s.Do(late); err != nil || got.State != "ACKED" {
		t.Fatalf("late result after ACK: response=%+v err=%v", got, err)
	}
	assertState := func(consumedFlag bool) {
		t.Helper()
		var state string
		var acked, consumedAt int64
		if err := s.db.QueryRow(`SELECT state,acked_at,consumed_at FROM mail_messages WHERE id=?`, first).Scan(&state, &acked, &consumedAt); err != nil || state != "ACKED" || acked == 0 || (consumedFlag && consumedAt == 0) || (!consumedFlag && consumedAt != 0) {
			t.Fatalf("late result changed state: got=%s acked=%d consumed=%d want_consumed=%v err=%v", state, acked, consumedAt, consumedFlag, err)
		}
	}
	assertState(false)
	if _, err := s.Do(auth(Request{Op: "consume", ID: first}, carol)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Do(late); err != nil || got.State != "ACKED" {
		t.Fatalf("late result after consume: response=%+v err=%v", got, err)
	}
	assertState(true)
	if got, err := s.Do(auth(Request{Op: "next"}, carol)); err != nil || got.ID != second || got.State != "CLAIMED" {
		t.Fatalf("first item was reclaimed or next item lost: %+v %v", got, err)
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
	now := time.Now().Unix()
	sentID := uid()
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at,claim_until,claimed_at,delivery_method) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		sentID, "p", 1, "a", "m", fmt.Sprintf("%d-native-queue-measured", now), "@master", "native", strings.Repeat("a", 64), "", "CLAIMED", now, now, now+300, now, "codex_queue"); err != nil {
		t.Fatal(err)
	}
	sent := Response{ID: sentID}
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
	secondID := uid()
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at,claim_until,claimed_at,delivery_method) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		secondID, "p", 2, "a", "m", fmt.Sprintf("%d-native-external-tool", now), "@master", "native", strings.Repeat("b", 64), "", "CLAIMED", now, now, now+300, now, ""); err != nil {
		t.Fatal(err)
	}
	secondSent := Response{ID: secondID}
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

func TestMailRecoverUnknownIDSurvivesPageAndStateFiltering(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	for _, member := range []Member{{ID: "m", Project: "p", Platform: "codex"}, alice, carol} {
		secret := map[string]string{"m": "s-m", "a": "s-a", "c": "s-c"}[member.ID]
		if _, err := s.db.Exec(`UPDATE members SET secret=? WHERE id=?`, secretDigest(secret), member.ID); err != nil {
			t.Fatal(err)
		}
	}
	auth := func(r Request, member Member) Request {
		r.Platform = member.Platform
		switch member.ID {
		case "m":
			r.Native, r.Secret = "native-m", "s-m"
		case "a":
			r.Native, r.Secret = "native-a", "s-a"
		case "c":
			r.Native, r.Secret = "native-c", "s-c"
		}
		return r
	}
	send := func(suffix string) string {
		t.Helper()
		r := mailRequest("send", fmt.Sprintf("%d-recover-unknown-%s", time.Now().Unix(), suffix))
		r.Target, r.Route, r.Text = "@carol", "center", "private unknown body "+suffix
		response, err := s.mail(r, alice)
		if err != nil {
			t.Fatal(err)
		}
		return response.ID
	}
	ids := make([]string, 12)
	for i := range ids {
		ids[i] = send(fmt.Sprint(i))
		state := "ACKED"
		ackedAt := time.Now().Unix()
		if i >= len(ids)-2 {
			state, ackedAt = "UNKNOWN", 0
		}
		if _, err := s.db.Exec(`UPDATE mail_messages SET state=?,acked_at=?,unknown_at=CASE WHEN ?='UNKNOWN' THEN unixepoch() ELSE 0 END,unknown_reason=CASE WHEN ?='UNKNOWN' THEN 'TEST_UNKNOWN' ELSE '' END WHERE id=?`, state, ackedAt, state, state, ids[i]); err != nil {
			t.Fatal(err)
		}
	}

	first, err := s.Do(auth(Request{Op: "recover"}, carol))
	if err != nil || len(first.Messages) != 8 || first.UnknownID != ids[10] {
		t.Fatalf("default first page lost UNKNOWN ID beyond the page: messages=%d unknown_id=%q want=%q err=%v", len(first.Messages), first.UnknownID, ids[10], err)
	}
	filtered, err := s.Do(auth(Request{Op: "recover", State: "UNKNOWN", Limit: 1}, carol))
	if err != nil || len(filtered.Messages) != 1 || filtered.Messages[0].ID != ids[10] || filtered.UnknownID != ids[10] {
		t.Fatalf("filtered first page mismatch: %+v err=%v", filtered, err)
	}
	zeroCursor, err := s.Do(auth(Request{Op: "recover", State: "UNKNOWN", Cursor: "0", Limit: 1}, carol))
	if err != nil || len(zeroCursor.Messages) != 1 || zeroCursor.UnknownID != ids[10] {
		t.Fatalf("zero cursor did not count as first page: %+v err=%v", zeroCursor, err)
	}
	second, err := s.Do(auth(Request{Op: "recover", State: "UNKNOWN", Cursor: filtered.Cursor, Limit: 1}, carol))
	if err != nil || len(second.Messages) != 1 || second.Messages[0].ID != ids[11] || second.UnknownID != "" {
		t.Fatalf("filtered continuation mismatch: %+v err=%v", second, err)
	}
	third, err := s.Do(auth(Request{Op: "recover", State: "UNKNOWN", Cursor: second.Cursor, Limit: 1}, carol))
	if err != nil || len(third.Messages) != 0 || third.UnknownID != "" {
		t.Fatalf("filtered final page mismatch: %+v err=%v", third, err)
	}
	if _, err := s.Do(auth(Request{Op: "recover", State: "ACKED"}, carol)); err == nil {
		t.Fatal("recover accepted unsupported state filter ACKED")
	}
	encoded, err := jsonMarshalForTest(first)
	if err != nil || strings.Contains(encoded, "private unknown body") {
		t.Fatalf("UnknownID response exposed body: %s err=%v", encoded, err)
	}
}

func TestMailRecoverUnknownIDIsolationAndTerminalChangesAreReadOnly(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	for _, member := range []Member{{ID: "m", Project: "p", Platform: "codex"}, alice, carol} {
		secret := map[string]string{"m": "s-m", "a": "s-a", "c": "s-c"}[member.ID]
		if _, err := s.db.Exec(`UPDATE members SET secret=? WHERE id=?`, secretDigest(secret), member.ID); err != nil {
			t.Fatal(err)
		}
	}
	auth := func(r Request, member Member) Request {
		r.Platform = member.Platform
		switch member.ID {
		case "m":
			r.Native, r.Secret = "native-m", "s-m"
		case "a":
			r.Native, r.Secret = "native-a", "s-a"
		case "c":
			r.Native, r.Secret = "native-c", "s-c"
		}
		return r
	}
	send := func(sender Member, alias, suffix string) string {
		t.Helper()
		resolve, err := s.Do(auth(Request{Op: "resolve", Project: "p", Target: "@" + alias}, sender))
		if err != nil {
			t.Fatal(err)
		}
		r := mailRequest("send", fmt.Sprintf("%d-recover-isolate-%s", time.Now().Unix(), suffix))
		r.Target, r.Query, r.Route, r.Text = "@"+alias, resolve.Target, resolve.Route, "private isolation body "+suffix
		response, err := s.Do(auth(r, sender))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',claim_until=0,unknown_at=unixepoch(),unknown_reason='TEST_UNKNOWN' WHERE id=?`, response.ID); err != nil {
			t.Fatal(err)
		}
		return response.ID
	}
	carolUnknown := send(alice, "carol", "carol")
	aliceUnknown := send(carol, "alice", "alice")
	masterUnknown := send(carol, "master", "master")

	checkUnknownID := func(member Member, want string) {
		t.Helper()
		response, err := s.Do(auth(Request{Op: "recover"}, member))
		if err != nil || response.UnknownID != want {
			t.Fatalf("member %s got unknown_id=%q, want %q, err=%v", member.ID, response.UnknownID, want, err)
		}
	}
	main := Member{ID: "m", Project: "p", Platform: "codex"}
	checkUnknownID(carol, carolUnknown)
	checkUnknownID(alice, aliceUnknown)
	checkUnknownID(main, masterUnknown)

	var beforeState string
	var beforeAcked, beforeConsumed int64
	if err := s.db.QueryRow(`SELECT state,acked_at,consumed_at FROM mail_messages WHERE id=?`, carolUnknown).Scan(&beforeState, &beforeAcked, &beforeConsumed); err != nil {
		t.Fatal(err)
	}
	for _, member := range []Member{carol, alice, main} {
		if _, err := s.Do(auth(Request{Op: "recover", State: "UNKNOWN", Limit: 1}, member)); err != nil {
			t.Fatal(err)
		}
	}
	var afterState string
	var afterAcked, afterConsumed int64
	if err := s.db.QueryRow(`SELECT state,acked_at,consumed_at FROM mail_messages WHERE id=?`, carolUnknown).Scan(&afterState, &afterAcked, &afterConsumed); err != nil || beforeState != afterState || beforeAcked != afterAcked || beforeConsumed != afterConsumed {
		t.Fatalf("recover had side effects: before=%s/%d/%d after=%s/%d/%d err=%v", beforeState, beforeAcked, beforeConsumed, afterState, afterAcked, afterConsumed, err)
	}

	if _, err := s.Do(auth(Request{Op: "close-unknown", ID: carolUnknown}, alice)); err != nil {
		t.Fatalf("sender could not close UNKNOWN: %v", err)
	}
	if _, err := s.Do(auth(Request{Op: "ack", ID: carolUnknown}, carol)); err != nil {
		t.Fatalf("late ACK after close failed: %v", err)
	}
	checkUnknownID(carol, "")
	var lateAckCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_late_acks WHERE message_id=? AND receiver_id='c'`, carolUnknown).Scan(&lateAckCount); err != nil || lateAckCount != 1 {
		t.Fatalf("closed message late ACK count=%d err=%v", lateAckCount, err)
	}

	if _, err := s.Do(auth(Request{Op: "ack", ID: aliceUnknown}, alice)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(auth(Request{Op: "consume", ID: aliceUnknown}, alice)); err != nil {
		t.Fatal(err)
	}
	checkUnknownID(alice, "")
	checkUnknownID(main, masterUnknown)
}
