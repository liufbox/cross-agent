package team

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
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
	if len(inbox.Messages) != 50 || inbox.Cursor == "" || inbox.Messages[0].Text == "" {
		t.Fatalf("bad bounded first page: len=%d cursor=%q first=%+v", len(inbox.Messages), inbox.Cursor, inbox.Messages[0])
	}
	page2, err := s.mail(Request{Op: "inbox", Limit: 50, Cursor: inbox.Cursor}, carol)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Messages) != 3 {
		t.Fatalf("expected 3 messages on second page, got %d", len(page2.Messages))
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
