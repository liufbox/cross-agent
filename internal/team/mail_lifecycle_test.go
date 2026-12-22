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

func TestMailStructuredFieldsLifecycleAndEvents(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	now := time.Now().Unix()

	body := "修复权限绕过漏洞 commit abc1234，修改 auth/middleware.go 并补充防御性校验。"
	scope := "仅限 auth/middleware.go 与 auth/middleware_test.go；禁止修改数据库迁移。"
	acceptance := "go test ./auth/... 通过，且未授权请求返回 403。"

	req := mailRequest("send", fmt.Sprintf("%d-structured-1", now))
	req.Target = "@carol"
	req.Route = "center"
	req.MsgType = "review"
	req.Text = body
	req.Scope = scope
	req.Acceptance = acceptance

	sent, err := s.mail(req, alice)
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if sent.State != "QUEUED" {
		t.Fatalf("sent state = %q, want QUEUED", sent.State)
	}

	// Idempotent replay with identical structured metadata succeeds.
	replay, err := s.mail(req, alice)
	if err != nil || replay.State != "REPLAY" || replay.ID != sent.ID {
		t.Fatalf("replay failed: resp=%+v err=%v", replay, err)
	}
	// Reusing request ID with changed scope or type is rejected.
	conflict := req
	conflict.Scope = "expanded scope"
	if _, err := s.mail(conflict, alice); err == nil {
		t.Fatal("request ID conflict on scope was accepted")
	}
	conflict2 := req
	conflict2.MsgType = "task"
	if _, err := s.mail(conflict2, alice); err == nil {
		t.Fatal("request ID conflict on msg_type was accepted")
	}

	// Claim via next preserves verbatim text/scope/acceptance/type and project name.
	claimed, err := s.mail(Request{Op: "next"}, carol)
	if err != nil || len(claimed.Messages) != 1 {
		t.Fatalf("next failed: %+v err=%v", claimed, err)
	}
	msg := claimed.Messages[0]
	if msg.Text != body || msg.Scope != scope || msg.Acceptance != acceptance || msg.MsgType != "review" || msg.BodyDigest == "" {
		t.Fatalf("structured fields altered or missing: %+v", msg)
	}
	if claimed.Name == "" {
		t.Fatalf("expected project display name in mailNext response, got empty")
	}

	// Record ATTEMPTED with delivery digest/format.
	deliveryDigest := strings.Repeat("d", 64)
	callMS := int64(42)
	if _, err := s.mail(Request{
		Op: "result", ID: sent.ID, State: "ATTEMPTED",
		DeliveryDigest: deliveryDigest, DeliveryFormat: "structured_v1", CallMS: &callMS,
	}, carol); err != nil {
		t.Fatalf("result ATTEMPTED failed: %v", err)
	}

	// Exact inbox read returns verbatim fields and digest.
	inb, err := s.mail(Request{Op: "inbox", ID: sent.ID}, carol)
	if err != nil || len(inb.Messages) != 1 || inb.Messages[0].Text != body || inb.Messages[0].Scope != scope || inb.Messages[0].Acceptance != acceptance {
		t.Fatalf("inbox exact read mismatch: %+v err=%v", inb, err)
	}

	// First ACK sets work_stage=RECEIVED and disposition=first.
	ack1, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol)
	if err != nil || ack1.Disposition != "first" || ack1.WorkStage != "RECEIVED" {
		t.Fatalf("first ack mismatch: %+v err=%v", ack1, err)
	}

	// Checkpoint IN_PROGRESS with sensitive text in note -> redacted!
	cp1, err := s.mail(Request{
		Op: "checkpoint", ID: sent.ID, WorkStage: "IN_PROGRESS",
		WorkNote: "Authorization: Bearer super-secret-jwt-12345 password=myPass! cookie=sid=abc sk-1234567890abcdef",
	}, carol)
	if err != nil || cp1.State != "ACKED" || cp1.WorkStage != "IN_PROGRESS" {
		t.Fatalf("checkpoint IN_PROGRESS failed: %+v err=%v", cp1, err)
	}
	for _, secret := range []string{"super-secret-jwt-12345", "myPass!", "sid=abc", "sk-1234567890abcdef"} {
		if strings.Contains(cp1.WorkNote, secret) {
			t.Fatalf("checkpoint leaked secret %q in note: %q", secret, cp1.WorkNote)
		}
	}

	// Duplicate ACK returns already_acked + saved work_stage=IN_PROGRESS.
	ack2, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol)
	if err != nil || ack2.Disposition != "already_acked" || ack2.WorkStage != "IN_PROGRESS" {
		t.Fatalf("duplicate ack mismatch: %+v err=%v", ack2, err)
	}

	// Mark BLOCKED due to MODEL_REFUSAL -> consume MUST be refused and body preserved.
	cpBlock, err := s.mail(Request{
		Op: "checkpoint", ID: sent.ID, WorkStage: "BLOCKED", AnomalyKind: "MODEL_REFUSAL", WorkNote: "model safety refusal",
	}, carol)
	if err != nil || cpBlock.WorkStage != "BLOCKED" || cpBlock.AnomalyKind != "MODEL_REFUSAL" {
		t.Fatalf("checkpoint BLOCKED failed: %+v err=%v", cpBlock, err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: sent.ID}, carol); err == nil {
		t.Fatal("consume succeeded while work_stage=BLOCKED")
	}

	// Recover -> SAVED clears anomaly_kind and records RECOVERED event.
	cpSaved, err := s.mail(Request{
		Op: "checkpoint", ID: sent.ID, WorkStage: "SAVED", WorkNote: "verified manually and saved",
	}, carol)
	if err != nil || cpSaved.WorkStage != "SAVED" || cpSaved.AnomalyKind != "" {
		t.Fatalf("checkpoint SAVED recovery mismatch: %+v err=%v", cpSaved, err)
	}

	// Consume succeeds and clears text, scope, acceptance.
	cons, err := s.mail(Request{Op: "consume", ID: sent.ID}, carol)
	if err != nil || cons.State != "CONSUMED" || cons.Disposition != "consumed" {
		t.Fatalf("consume failed: %+v err=%v", cons, err)
	}
	var storedText, storedScope, storedAccept string
	if err := s.db.QueryRow(`SELECT text,scope,acceptance FROM mail_messages WHERE id=?`, sent.ID).Scan(&storedText, &storedScope, &storedAccept); err != nil {
		t.Fatal(err)
	}
	if storedText != "" || storedScope != "" || storedAccept != "" {
		t.Fatalf("consumed message retained private content: text=%q scope=%q accept=%q", storedText, storedScope, storedAccept)
	}

	// Consumed message rejects further checkpoints and returns consumed on ACK.
	if _, err := s.mail(Request{Op: "checkpoint", ID: sent.ID, WorkStage: "IN_PROGRESS"}, carol); err == nil {
		t.Fatal("checkpoint allowed on CONSUMED message")
	}
	ack3, err := s.mail(Request{Op: "ack", ID: sent.ID}, carol)
	if err != nil || ack3.Disposition != "consumed" || ack3.State != "CONSUMED" {
		t.Fatalf("ack on consumed mismatch: %+v err=%v", ack3, err)
	}

	// status-id exposes full sanitized lifecycle events and digests, NO body/scope/acceptance/secrets.
	diag, err := s.mail(Request{Op: "status-id", ID: sent.ID}, carol)
	if err != nil || len(diag.Messages) != 1 {
		t.Fatalf("status-id failed: %+v err=%v", diag, err)
	}
	dm := diag.Messages[0]
	if dm.MsgType != "review" || dm.DeliveryFormat != "structured_v1" || dm.DeliveryDigest != deliveryDigest || dm.BodyDigest != msg.BodyDigest {
		t.Fatalf("diagnostic metadata mismatch: %+v", dm)
	}
	var eventNames []string
	for _, ev := range dm.Events {
		eventNames = append(eventNames, ev.Event)
	}
	wantOrder := "SENT,CLAIMED,ATTEMPTED,ACKED,CHECKPOINT,DUPLICATE_ACK,CHECKPOINT,RECOVERED,CONSUMED"
	if strings.Join(eventNames, ",") != wantOrder {
		t.Fatalf("events=%s, want=%s", strings.Join(eventNames, ","), wantOrder)
	}
	raw, _ := json.Marshal(diag)
	for _, forbidden := range []string{body, scope, acceptance, "super-secret-jwt-12345", "myPass!", "sid=abc", "sk-1234567890abcdef"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("status-id leaked %q: %s", forbidden, raw)
		}
	}
}

func TestMailAttemptedResponseBlockedPreservesBodyAndBlocksConsume(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	req := mailRequest("send", fmt.Sprintf("%d-blocked-1", time.Now().Unix()))
	req.Target, req.Route, req.MsgType, req.Text = "@carol", "center", "task", "检查鉴权中间件是否存在越权访问"
	sent, err := s.mail(req, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "result", ID: sent.ID, State: "ATTEMPTED"}, carol); err != nil {
		t.Fatal(err)
	}

	// Wrong recipient cannot record checkpoint.
	if _, err := s.mail(Request{Op: "checkpoint", ID: sent.ID, WorkStage: "NEEDS_VERIFICATION", AnomalyKind: "RESPONSE_BLOCKED"}, alice); err == nil {
		t.Fatal("sender was allowed to checkpoint recipient's message")
	}
	// ATTEMPTED cannot jump to SAVED via checkpoint.
	if _, err := s.mail(Request{Op: "checkpoint", ID: sent.ID, WorkStage: "SAVED"}, carol); err == nil {
		t.Fatal("unacknowledged ATTEMPTED allowed SAVED checkpoint")
	}
	// Valid NEEDS_VERIFICATION + RESPONSE_BLOCKED transitions ATTEMPTED -> UNKNOWN, preserves body, blocks consume.
	cp, err := s.mail(Request{Op: "checkpoint", ID: sent.ID, WorkStage: "NEEDS_VERIFICATION", AnomalyKind: "RESPONSE_BLOCKED", WorkNote: "display blocked"}, carol)
	if err != nil || cp.State != "UNKNOWN" || cp.WorkStage != "NEEDS_VERIFICATION" || cp.AnomalyKind != "RESPONSE_BLOCKED" {
		t.Fatalf("checkpoint NEEDS_VERIFICATION mismatch: %+v err=%v", cp, err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: sent.ID}, carol); err == nil {
		t.Fatal("consume succeeded on UNKNOWN/NEEDS_VERIFICATION message")
	}
	var savedBody, unknownReason string
	if err := s.db.QueryRow(`SELECT text,unknown_reason FROM mail_messages WHERE id=?`, sent.ID).Scan(&savedBody, &unknownReason); err != nil {
		t.Fatal(err)
	}
	if savedBody != req.Text || unknownReason != "RESPONSE_BLOCKED" {
		t.Fatalf("preserved body=%q reason=%q, want text=%q reason=RESPONSE_BLOCKED", savedBody, unknownReason, req.Text)
	}
	// Recovery shows the message with work_stage and anomaly_kind, without body text.
	rec, err := s.mail(Request{Op: "recover", State: "UNKNOWN"}, carol)
	if err != nil || len(rec.Messages) != 1 || rec.Messages[0].WorkStage != "NEEDS_VERIFICATION" || rec.Messages[0].AnomalyKind != "RESPONSE_BLOCKED" || rec.Messages[0].Text != "" {
		t.Fatalf("recover mismatch: %+v err=%v", rec, err)
	}
}

func TestInitMailMigratesLegacySchemaAndDeliversWithoutNewFields(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy-v2.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	_, err = db.Exec(`
CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT NOT NULL, main_id TEXT NOT NULL DEFAULT '', version INTEGER NOT NULL DEFAULT 1, main_epoch INTEGER NOT NULL DEFAULT 1);
CREATE TABLE members (id TEXT PRIMARY KEY, project TEXT NOT NULL, platform TEXT NOT NULL, native TEXT NOT NULL, alias TEXT NOT NULL, role TEXT NOT NULL DEFAULT '', peer TEXT NOT NULL DEFAULT '', secret TEXT NOT NULL, state TEXT NOT NULL);
CREATE TABLE mail_messages (
	id TEXT PRIMARY KEY, project TEXT NOT NULL, seq INTEGER NOT NULL, sender_id TEXT NOT NULL,
	target_id TEXT NOT NULL, request_id TEXT NOT NULL, target_address TEXT NOT NULL,
	route TEXT NOT NULL, digest TEXT NOT NULL DEFAULT '', text TEXT NOT NULL DEFAULT '',
	ref TEXT NOT NULL DEFAULT '', state TEXT NOT NULL, created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL, claim_until INTEGER NOT NULL DEFAULT 0,
	consumed_at INTEGER NOT NULL DEFAULT 0, expires_at INTEGER NOT NULL DEFAULT 0);
INSERT INTO projects(id,name,main_id,version,main_epoch) VALUES('p','LegacyProj','a',1,1);
INSERT INTO members(id,project,platform,native,alias,state,secret) VALUES('a','p','codex','na','alice','READY','s'),('c','p','claude','nc','carol','READY','s');
INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,text,state,created_at,updated_at) VALUES('old-1','p',1,'a','c','r1','@carol','center','legacy task body','QUEUED',unixepoch(),unixepoch());
`)
	if err != nil {
		t.Fatal(err)
	}
	if err := initMail(db); err != nil {
		t.Fatalf("initMail migration failed: %v", err)
	}
	s := &Store{db: db}
	carol := Member{ID: "c", Project: "p", Platform: "claude", Alias: "carol", State: "READY"}
	claimed, err := s.mail(Request{Op: "next"}, carol)
	if err != nil || len(claimed.Messages) != 1 || claimed.Messages[0].ID != "old-1" || claimed.Messages[0].Text != "legacy task body" || claimed.Messages[0].MsgType != "" {
		t.Fatalf("legacy message claim mismatch: %+v err=%v", claimed, err)
	}
	ack, err := s.mail(Request{Op: "ack", ID: "old-1"}, carol)
	if err != nil || ack.Disposition != "first" {
		t.Fatalf("legacy ack failed: %+v err=%v", ack, err)
	}
	if _, err := s.mail(Request{Op: "consume", ID: "old-1"}, carol); err != nil {
		t.Fatalf("legacy consume failed: %v", err)
	}
}
