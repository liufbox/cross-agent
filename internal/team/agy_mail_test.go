package team

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAGYMailRouteQueueAndExactRead(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET platform='antigravity',peer='' WHERE id='c'`); err != nil {
		t.Fatal(err)
	}
	resolve, err := s.mail(Request{Op: "resolve", Project: "p", Target: "@carol"}, alice)
	if err != nil || resolve.Route != "agy_sidecar" || resolve.Peer != "" {
		t.Fatalf("resolve=%+v err=%v", resolve, err)
	}
	req := mailRequest("send", fmt.Sprintf("%d-agy-send", time.Now().Unix()))
	req.Target, req.Route, req.Text, req.Query = "@carol", "agy_sidecar", "private AGY text", "c"
	sent, err := s.mail(req, alice)
	if err != nil || sent.Route != "agy_sidecar" || sent.State != "QUEUED" || sent.ID == "" {
		t.Fatalf("send=%+v err=%v", sent, err)
	}
	var route, body, method string
	if err := s.db.QueryRow(`SELECT route,text,delivery_method FROM mail_messages WHERE id=?`, sent.ID).Scan(&route, &body, &method); err != nil || route != "agy_sidecar" || body != req.Text || method != "agy_sidecar" {
		t.Fatalf("stored route/body/method=%q/%q/%q err=%v", route, body, method, err)
	}
	var total, agy, native, center int
	if err := s.db.QueryRow(`SELECT sent,agy_sidecar,native,center FROM mail_stats WHERE project='p'`).Scan(&total, &agy, &native, &center); err != nil || total != 1 || agy != 1 || native != 0 || center != 0 {
		t.Fatalf("stats=%d/%d/%d/%d err=%v", total, agy, native, center, err)
	}
	status, err := s.mail(Request{Op: "status"}, alice)
	if err != nil || status.Counts["agy_sidecar"] != 1 {
		t.Fatalf("status AGY route count=%v err=%v", status.Counts, err)
	}
	if _, err := s.mail(Request{Op: "next"}, Member{ID: "c", Project: "p", Platform: "antigravity", State: "READY"}); err == nil {
		t.Fatal("AGY mail was available through next")
	}
	agyMember := Member{ID: "c", Project: "p", Platform: "antigravity", State: "READY"}
	if _, err := s.mail(Request{Op: "ack", ID: sent.ID}, agyMember); err == nil {
		t.Fatal("QUEUED AGY mail was acknowledged before being claimed/read")
	}
	if _, err := s.mail(Request{Op: "consume", ID: sent.ID}, agyMember); err == nil {
		t.Fatal("QUEUED AGY mail was consumed")
	}
	list, err := s.mail(Request{Op: "inbox"}, agyMember)
	if err != nil || len(list.Messages) != 1 || list.Messages[0].Text != "" {
		t.Fatalf("list exposed AGY body: response=%+v err=%v", list, err)
	}
	id, err := s.ClaimAGY("c", "attempt-1")
	if err != nil || id != sent.ID {
		t.Fatalf("claim id=%q err=%v", id, err)
	}
	inbox, err := s.mail(Request{Op: "inbox", ID: sent.ID}, agyMember)
	if err != nil || len(inbox.Messages) != 1 || inbox.Messages[0].Text != req.Text {
		t.Fatalf("exact inbox=%+v err=%v", inbox, err)
	}
	var readAt int64
	if err := s.db.QueryRow(`SELECT agy_read_at FROM mail_messages WHERE id=?`, sent.ID).Scan(&readAt); err != nil || readAt == 0 {
		t.Fatalf("agy_read_at=%d err=%v", readAt, err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: sent.ID}, agyMember); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: sent.ID}, agyMember); err != nil {
		t.Fatal(err)
	}
}

func TestAGYRouteTakesPriorityOverSamePlatform(t *testing.T) {
	s, _, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET platform='antigravity',peer='' WHERE id='c'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('d','p','antigravity','native-d','dave','worker','','s-d','READY')`); err != nil {
		t.Fatal(err)
	}
	dave := Member{ID: "d", Project: "p", Platform: "antigravity", Alias: "dave", State: "READY"}
	resolved, err := s.mail(Request{Op: "resolve", Project: "p", Target: "@carol"}, dave)
	if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), "conversation_id=native-c") {
		t.Fatalf("same-platform AGY resolve=%+v err=%v, want same-agent refusal with native-c", resolved, err)
	}
	req := mailRequest("send", fmt.Sprintf("%d-agy-same-platform", time.Now().Unix()))
	req.Target, req.Route, req.Text = "@carol", "agy_sidecar", "same platform body"
	if sent, err := s.mail(req, dave); err == nil || !strings.Contains(err.Error(), "same-machine same-agent") || !strings.Contains(err.Error(), "conversation_id=native-c") {
		t.Fatalf("same-platform AGY send=%+v err=%v, want same-agent refusal with native-c", sent, err)
	}
}

func TestAGYClaimSkipsAckedUnconsumedHead(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET platform='antigravity' WHERE id='c'`); err != nil {
		t.Fatal(err)
	}
	makeMessage := func(suffix string) string {
		t.Helper()
		r := mailRequest("send", fmt.Sprintf("%d-%s", time.Now().Unix(), suffix))
		r.Target, r.Route, r.Text = "@carol", "agy_sidecar", "body"
		v, err := s.mail(r, alice)
		if err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	first, second := makeMessage("agy-acked-head"), makeMessage("agy-next")
	if got, err := s.ClaimAGY("c", "attempt-first"); err != nil || got != first {
		t.Fatalf("first claim=%q err=%v", got, err)
	}
	member := Member{ID: "c", Project: "p", Platform: "antigravity", Alias: "carol", State: "READY"}
	if _, err := s.mail(Request{Op: "inbox", ID: first}, member); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: first}, member); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ClaimAGY("c", "attempt-second"); err != nil || got != second {
		t.Fatalf("ACKED head blocked next claim: id=%q err=%v", got, err)
	}
}

func TestAGYAttemptBindingAndMonotonicResults(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET platform='antigravity' WHERE id='c'`); err != nil {
		t.Fatal(err)
	}
	req := mailRequest("send", fmt.Sprintf("%d-agy-attempt", time.Now().Unix()))
	req.Target, req.Route, req.Text = "@carol", "agy_sidecar", "attempt body"
	sent, err := s.mail(req, alice)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.ClaimAGY("c", "attempt-one"); err != nil || got != sent.ID {
		t.Fatalf("claim=%q err=%v", got, err)
	}
	if err := s.FinishAGY("c", sent.ID, "wrong", "ATTEMPTED", 10); err == nil {
		t.Fatal("wrong attempt was accepted")
	}
	if err := s.FinishAGY("c", sent.ID, "attempt-one", "ATTEMPTED", 10); err != nil {
		t.Fatal(err)
	}
	var callMS int64
	if err := s.db.QueryRow(`SELECT call_ms FROM mail_messages WHERE id=?`, sent.ID).Scan(&callMS); err != nil || callMS != 10 {
		t.Fatalf("ATTEMPTED call_ms=%d err=%v", callMS, err)
	}
	if err := s.FinishAGY("c", sent.ID, "attempt-one", "UNKNOWN", 11); err == nil {
		t.Fatal("ATTEMPTED result was rolled back to UNKNOWN before its deadline")
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, sent.ID).Scan(&state); err != nil || state != "ATTEMPTED" {
		t.Fatalf("ATTEMPTED state changed early to %q err=%v", state, err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET claim_until=unixepoch()-1 WHERE id=?`, sent.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ClaimAGY("c", "attempt-two"); err != nil || got != "" {
		t.Fatalf("expired ATTEMPTED message was retried: id=%q err=%v", got, err)
	}
	var reason string
	if err := s.db.QueryRow(`SELECT state,unknown_reason FROM mail_messages WHERE id=?`, sent.ID).Scan(&state, &reason); err != nil || state != "UNKNOWN" || reason != "ACK_TIMEOUT" {
		t.Fatalf("expired attempt recovery state=%q reason=%q err=%v", state, reason, err)
	}
	if err := s.FinishAGY("c", sent.ID, "attempt-one", "ATTEMPTED", 12); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, sent.ID).Scan(&state); err != nil || state != "UNKNOWN" {
		t.Fatalf("late ATTEMPTED result changed state to %q err=%v", state, err)
	}
	if err := s.FinishAGY("c", sent.ID, "", "UNKNOWN", 0); err == nil {
		t.Fatal("empty attempt was accepted")
	}
	if err := s.FinishAGY("c", sent.ID, "attempt-one", "MYSTERY", 0); err == nil {
		t.Fatal("unknown result state was accepted")
	}
}

func TestAGYUnknownAndPreCallRelease(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE members SET platform='antigravity' WHERE id='c'`); err != nil {
		t.Fatal(err)
	}
	makeMessage := func(suffix string) string {
		t.Helper()
		r := mailRequest("send", fmt.Sprintf("%d-%s", time.Now().Unix(), suffix))
		r.Target, r.Route, r.Text = "@carol", "agy_sidecar", "body"
		v, err := s.mail(r, alice)
		if err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	unknownID := makeMessage("agy-unknown")
	if _, err := s.ClaimAGY("c", "attempt-unknown"); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAGY("c", unknownID, "attempt-unknown", "UNKNOWN", 0); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ClaimAGY("c", "attempt-retry"); err != nil || got != "" {
		t.Fatalf("UNKNOWN was retried: %q %v", got, err)
	}
	agyMember := Member{ID: "c", Project: "p", Platform: "antigravity", Alias: "carol", State: "READY"}
	if inbox, err := s.mail(Request{Op: "inbox", ID: unknownID}, agyMember); err != nil || len(inbox.Messages) != 1 {
		t.Fatalf("recipient could not recover UNKNOWN by exact ID: %+v %v", inbox, err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: unknownID}, agyMember); err != nil {
		t.Fatalf("late recipient ACK failed: %v", err)
	}
	closeID := makeMessage("agy-close-late-ack")
	if _, err := s.ClaimAGY("c", "attempt-close"); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAGY("c", closeID, "attempt-close", "UNKNOWN", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "close-unknown", ID: closeID}, alice); err != nil {
		t.Fatalf("sender could not close UNKNOWN: %v", err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: closeID}, agyMember); err != nil {
		t.Fatalf("late ACK after closure was rejected: %v", err)
	}
	var lateAcks int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_late_acks WHERE message_id=? AND receiver_id='c'`, closeID).Scan(&lateAcks); err != nil || lateAcks != 1 {
		t.Fatalf("late ACK record count=%d err=%v", lateAcks, err)
	}
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('d','p','antigravity','native-d','dave','worker','','s-d','READY')`); err != nil {
		t.Fatal(err)
	}
	releaseReq := mailRequest("send", fmt.Sprintf("%d-agy-release", time.Now().Unix()))
	releaseReq.Target, releaseReq.Route, releaseReq.Text = "@dave", "agy_sidecar", "body"
	releaseSent, err := s.mail(releaseReq, alice)
	if err != nil {
		t.Fatal(err)
	}
	releaseID := releaseSent.ID
	if got, err := s.ClaimAGY("d", "attempt-release"); err != nil || got != releaseID {
		t.Fatalf("release claim=%q err=%v", got, err)
	}
	if err := s.FinishAGY("d", releaseID, "attempt-release", "QUEUED", 0); err != nil {
		t.Fatal(err)
	}
	var callMS int64
	if err := s.db.QueryRow(`SELECT call_ms FROM mail_messages WHERE id=?`, releaseID).Scan(&callMS); err != nil || callMS != -1 {
		t.Fatalf("released call_ms=%d want -1 err=%v", callMS, err)
	}
	if got, err := s.ClaimAGY("d", "attempt-release-2"); err != nil || got != releaseID {
		t.Fatalf("released item not requeued: %q %v", got, err)
	}
	if err := s.db.QueryRow(`SELECT call_ms FROM mail_messages WHERE id=?`, releaseID).Scan(&callMS); err != nil || callMS != -1 {
		t.Fatalf("reclaimed call_ms=%d want -1 err=%v", callMS, err)
	}
	if err := s.FinishAGY("d", releaseID, "attempt-release", "QUEUED", 0); err == nil {
		t.Fatal("expired claim was released")
	}
}

func TestAGYQueuedReleaseRejectsExpiredOrObservedAttempts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantState string
		consumed  bool
		prep      func(*testing.T, *Store, string, Member)
	}{
		{name: "expired", wantState: "UNKNOWN", prep: func(t *testing.T, s *Store, id string, _ Member) {
			if _, err := s.db.Exec(`UPDATE mail_messages SET claim_until=unixepoch()-1 WHERE id=?`, id); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "read", wantState: "CLAIMED", prep: func(t *testing.T, s *Store, id string, m Member) {
			if _, err := s.mail(Request{Op: "inbox", ID: id}, m); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "acked", wantState: "ACKED", prep: func(t *testing.T, s *Store, id string, m Member) {
			if _, err := s.mail(Request{Op: "inbox", ID: id}, m); err != nil {
				t.Fatal(err)
			}
			if _, err := s.mail(Request{Op: "ack", ID: id}, m); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "consumed", wantState: "ACKED", consumed: true, prep: func(t *testing.T, s *Store, id string, m Member) {
			if _, err := s.mail(Request{Op: "inbox", ID: id}, m); err != nil {
				t.Fatal(err)
			}
			if _, err := s.mail(Request{Op: "ack", ID: id}, m); err != nil {
				t.Fatal(err)
			}
			if _, err := s.mail(Request{Op: "consume", ID: id}, m); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "unknown", wantState: "UNKNOWN", prep: func(t *testing.T, s *Store, id string, _ Member) {
			if err := s.FinishAGY("c", id, "attempt-release-check", "UNKNOWN", 0); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, alice, _ := mailTestStore(t)
			if _, err := s.db.Exec(`UPDATE members SET platform='antigravity' WHERE id='c'`); err != nil {
				t.Fatal(err)
			}
			req := mailRequest("send", fmt.Sprintf("%d-release-check-%s", time.Now().Unix(), tc.name))
			req.Target, req.Route, req.Text = "@carol", "agy_sidecar", "body"
			sent, err := s.mail(req, alice)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := s.ClaimAGY("c", "attempt-release-check"); err != nil || got != sent.ID {
				t.Fatalf("claim=%q err=%v", got, err)
			}
			member := Member{ID: "c", Project: "p", Platform: "antigravity", Alias: "carol", State: "READY"}
			tc.prep(t, s, sent.ID, member)
			if err := s.FinishAGY("c", sent.ID, "attempt-release-check", "QUEUED", 0); err == nil {
				t.Fatal("invalid AGY claim was released")
			}
			var state string
			var readAt, consumedAt int64
			if err := s.db.QueryRow(`SELECT state,agy_read_at,consumed_at FROM mail_messages WHERE id=?`, sent.ID).Scan(&state, &readAt, &consumedAt); err != nil {
				t.Fatal(err)
			}
			if state != tc.wantState {
				t.Fatalf("rejected release changed state to %s, want %s", state, tc.wantState)
			}
			if tc.name == "read" && readAt == 0 {
				t.Fatal("read evidence was lost")
			}
			if consumedAt > 0 != tc.consumed {
				t.Fatalf("consumed_at=%d want consumed=%t", consumedAt, tc.consumed)
			}
		})
	}
}

func TestMailUpgradeOldRouteConstraintRetainsRecordsAndIndexes(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	id := "legacy-upgrade-mail"
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at) VALUES(?,?,77,?,?,?,'@carol','center','legacy-digest','legacy body','QUEUED',10,11)`, id, "p", alice.ID, "c", "legacy-request"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO mail_stats(project,sent,consumed,center,native) VALUES('legacy-project',9,4,6,3)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO member_mail_stats(project,member_id,sent,consumed,center,native) VALUES('legacy-project','legacy-member',8,2,5,3)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP INDEX mail_recipient_queue; DROP INDEX mail_recipient_page; DROP INDEX mail_sender_page; DROP INDEX mail_expiry; DROP INDEX mail_claim_expiry; DROP INDEX mail_project_created; DROP INDEX mail_status_active; DROP INDEX mail_status_closed;`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE mail_messages RENAME TO mail_messages_v2;`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TABLE mail_messages (id TEXT PRIMARY KEY,project TEXT NOT NULL,seq INTEGER NOT NULL,sender_id TEXT NOT NULL,target_id TEXT NOT NULL,request_id TEXT NOT NULL,target_address TEXT NOT NULL,route TEXT NOT NULL CHECK(route IN ('native','center')),digest TEXT NOT NULL DEFAULT '',text TEXT NOT NULL DEFAULT '',ref TEXT NOT NULL DEFAULT '',state TEXT NOT NULL,created_at INTEGER NOT NULL,updated_at INTEGER NOT NULL,claim_until INTEGER NOT NULL DEFAULT 0,acked_at INTEGER NOT NULL DEFAULT 0,unknown_reason TEXT NOT NULL DEFAULT '',unknown_at INTEGER NOT NULL DEFAULT 0,unknown_from TEXT NOT NULL DEFAULT '',unknown_wait_seconds INTEGER NOT NULL DEFAULT 0,consumed_at INTEGER NOT NULL DEFAULT 0,expires_at INTEGER NOT NULL DEFAULT 0,delivery_method TEXT NOT NULL DEFAULT '',claimed_at INTEGER NOT NULL DEFAULT 0,call_ms INTEGER NOT NULL DEFAULT -1,result_retried INTEGER NOT NULL DEFAULT 0,duplicate_acks INTEGER NOT NULL DEFAULT 0,UNIQUE(project,sender_id,request_id),UNIQUE(project,seq)); INSERT INTO mail_messages SELECT id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at,claim_until,acked_at,unknown_reason,unknown_at,unknown_from,unknown_wait_seconds,consumed_at,expires_at,delivery_method,claimed_at,call_ms,result_retried,duplicate_acks FROM mail_messages_v2; DROP TABLE mail_messages_v2;`); err != nil {
		t.Fatal(err)
	}
	if err := initMail(s.db); err != nil {
		t.Fatal(err)
	}
	var route, textBody string
	if err := s.db.QueryRow(`SELECT route,text FROM mail_messages WHERE id=?`, id).Scan(&route, &textBody); err != nil || route != "center" || textBody != "legacy body" {
		t.Fatalf("legacy message=%q/%q err=%v", route, textBody, err)
	}
	var sent, consumed, center, native int
	if err := s.db.QueryRow(`SELECT sent,consumed,center,native FROM mail_stats WHERE project='legacy-project'`).Scan(&sent, &consumed, &center, &native); err != nil || sent != 9 || consumed != 4 || center != 6 || native != 3 {
		t.Fatalf("stats=%d/%d/%d/%d err=%v", sent, consumed, center, native, err)
	}
	var indexCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name IN ('mail_recipient_queue','mail_recipient_page','mail_sender_page','mail_expiry','mail_claim_expiry','mail_project_created','mail_status_active','mail_status_closed')`).Scan(&indexCount); err != nil || indexCount != 8 {
		t.Fatalf("indexes=%d err=%v", indexCount, err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET route='other' WHERE id=?`, id); err == nil {
		t.Fatal("route constraint was lost in migration")
	}
}

func TestAGYNineDirectionIsolationSimulation(t *testing.T) {
	s, _, _ := mailTestStore(t)
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES
		('e','p','claude','native-e','claude-target','worker','peer-e','s-e','READY'),
		('d','p','antigravity','native-d','agy-source','worker','','s-d','READY'),
		('f','p','antigravity','native-f','agy-target','worker','','s-f','READY')`); err != nil {
		t.Fatal(err)
	}
	sources := []Member{
		{ID: "a", Project: "p", Platform: "codex", Alias: "alice", State: "READY"},
		{ID: "c", Project: "p", Platform: "claude", Alias: "carol", State: "READY"},
		{ID: "d", Project: "p", Platform: "antigravity", Alias: "agy-source", State: "READY"},
	}
	targets := []Member{
		{ID: "m", Project: "p", Platform: "codex", Alias: "master", State: "READY"},
		{ID: "e", Project: "p", Platform: "claude", Alias: "claude-target", State: "READY"},
		{ID: "f", Project: "p", Platform: "antigravity", Alias: "agy-target", State: "READY"},
	}
	var pair int
	for _, source := range sources {
		for _, target := range targets {
			pair++
			body := fmt.Sprintf("simulation %s -> %s direction %d", source.Platform, target.Platform, pair)
			resolved, err := s.mail(Request{Op: "resolve", Project: "p", Target: "@" + target.Alias}, source)
			if source.Platform == target.Platform {
				if err == nil || !strings.Contains(err.Error(), "same-machine same-agent") {
					t.Fatalf("same-platform resolve %s -> %s was not refused: resp=%+v err=%v", source.Platform, target.Platform, resolved, err)
				}
				requestID := fmt.Sprintf("%d-nine-direction-%d", time.Now().Unix(), pair)
				req := mailRequest("send", requestID)
				req.Target, req.Query, req.Route, req.Text = "@"+target.Alias, target.ID, "center", body
				if sent, err := s.mail(req, source); err == nil || !strings.Contains(err.Error(), "same-machine same-agent") {
					t.Fatalf("same-platform send %s -> %s was not refused: resp=%+v err=%v", source.Platform, target.Platform, sent, err)
				}
				t.Logf("direction=%s->%s route=refused_same_agent", source.Platform, target.Platform)
				continue
			}
			if err != nil {
				t.Fatalf("resolve %s -> %s: %v", source.Platform, target.Platform, err)
			}
			want := "center"
			if target.Platform == "antigravity" {
				want = "agy_sidecar"
			}
			if resolved.Target != target.ID || resolved.Route != want {
				t.Fatalf("resolve %s -> %s returned target=%s route=%s want=%s", source.Platform, target.Platform, resolved.Target, resolved.Route, want)
			}
			requestID := fmt.Sprintf("%d-nine-direction-%d", time.Now().Unix(), pair)
			req := mailRequest("send", requestID)
			req.Target, req.Query, req.Route, req.Text = "@"+target.Alias, target.ID, resolved.Route, body
			sent, err := s.mail(req, source)
			if err != nil {
				t.Fatalf("send %s -> %s: %v", source.Platform, target.Platform, err)
			}
			if sent.ID == "" || sent.Route != want {
				t.Fatalf("send %s -> %s returned %+v want route=%s", source.Platform, target.Platform, sent, want)
			}

			var received Response
			var simulatedTool string
			switch sent.Route {
			case "center":
				simulatedTool = "simulated center next"
				received, err = s.mail(Request{Op: "next"}, target)
			case "agy_sidecar":
				simulatedTool = "simulated AGY sidecar ClaimAGY + inbox --id"
				var id string
				id, err = s.ClaimAGY(target.ID, "simulation-attempt-"+fmt.Sprint(pair))
				if err == nil && id != sent.ID {
					t.Fatalf("AGY claim %s -> %s returned %q, want %q", source.Platform, target.Platform, id, sent.ID)
				}
				if err == nil {
					received, err = s.mail(Request{Op: "inbox", ID: id}, target)
				}
			default:
				t.Fatalf("unexpected route %q for %s -> %s", sent.Route, source.Platform, target.Platform)
			}
			if err != nil || len(received.Messages) != 1 || received.Messages[0].ID != sent.ID || received.Messages[0].Text != body {
				t.Fatalf("retrieve %s -> %s: message=%+v err=%v", source.Platform, target.Platform, received.Messages, err)
			}
			if _, err := s.mail(Request{Op: "ack", ID: sent.ID}, target); err != nil {
				t.Fatalf("first ACK %s -> %s: %v", source.Platform, target.Platform, err)
			}
			if _, err := s.mail(Request{Op: "consume", ID: sent.ID}, target); err != nil {
				t.Fatalf("consume %s -> %s: %v", source.Platform, target.Platform, err)
			}
			t.Logf("direction=%s->%s route=%s simulated_tool=%q message_id=%s ACK=first consumed=true", source.Platform, target.Platform, sent.Route, simulatedTool, sent.ID)
		}
	}
	var sentCount, consumedCount, centerCount, nativeCount, agyCount int
	if err := s.db.QueryRow(`SELECT sent,consumed,center,native,agy_sidecar FROM mail_stats WHERE project='p'`).Scan(&sentCount, &consumedCount, &centerCount, &nativeCount, &agyCount); err != nil {
		t.Fatal(err)
	}
	if sentCount != 6 || consumedCount != 6 || centerCount != 4 || nativeCount != 0 || agyCount != 2 {
		t.Fatalf("project stats sent=%d consumed=%d center=%d native=%d agy_sidecar=%d", sentCount, consumedCount, centerCount, nativeCount, agyCount)
	}
	for _, source := range sources {
		status, err := s.mail(Request{Op: "status"}, source)
		if err != nil || status.Counts["sent"] != 2 {
			t.Fatalf("member stats for %s: counts=%v err=%v", source.Platform, status.Counts, err)
		}
	}
}
