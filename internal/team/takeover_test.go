package team

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func addReadyMember(t *testing.T, s *Store, id, project, platform, native, alias string) Member {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES(?,?,?,?,?,'worker','',?,'READY')`,
		id, project, platform, native, alias, "sec-"+alias); err != nil {
		t.Fatal(err)
	}
	return Member{ID: id, Project: project, Platform: platform, Native: native, Alias: alias, State: "READY"}
}

func TestTakeoverFullLifecycleAuthFencingAndNoRedispatch(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE projects SET main_id=? WHERE id='p'`, "m"); err != nil {
		t.Fatal(err)
	}
	master := Member{ID: "m", Project: "p", Platform: "codex", Native: "native-m", Alias: "master-m", State: "READY", Main: true}
	bob := addReadyMember(t, s, "b", "p", "codex", "native-b", "bob")
	dave := addReadyMember(t, s, "d", "p", "claude", "native-d", "dave")

	// Alice (codex) sends task to Carol (claude).
	req := mailRequest("send", fmt.Sprintf("%d-takeover-1", time.Now().Unix()))
	req.Target = "@carol"
	req.Route = "center"
	req.MsgType = "task"
	req.Text = "完成 auth 中间件权限修复，提交哈希 11223344"
	req.Scope = "internal/auth/"
	req.Acceptance = "go test ./internal/auth/... 通过"
	sent, err := s.mail(req, alice)
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{
		Op: "ack", ID: sent.ID,
		WorkingDir: `F:\repo\.worktrees\wt-1`,
		Worktree:   `F:\repo\.worktrees\wt-1`,
		GitBranch:  "feat/auth-fix",
	}, carol); err != nil {
		t.Fatalf("ack failed: %v", err)
	}

	// Carol checkpoints progress + workspace + sensitive token (must be scrubbed).
	cp, err := s.mail(Request{
		Op: "checkpoint", ID: sent.ID,
		TaskID: "AUTH-42", WorkStage: "INTERRUPTED", AnomalyKind: "QUOTA_EXHAUSTED",
		WorkingDir: `F:\repo\.worktrees\wt-1`, Worktree: `F:\repo\.worktrees\wt-1`, GitBranch: "feat/auth-fix",
		Summary:      "已完成 middleware 鉴权校验 token=secret12345",
		Remaining:    "补充 403 边界单测并回归",
		Verification: "go test ./internal/auth 已跑 2/3",
		WorkNote:     "quota exhausted password=myPwd",
	}, carol)
	if err != nil || cp.State != "ACKED" || cp.WorkStage != "INTERRUPTED" || cp.WorkState == nil {
		t.Fatalf("checkpoint INTERRUPTED mismatch: %+v err=%v", cp, err)
	}
	if strings.Contains(cp.WorkState.Summary, "secret12345") || strings.Contains(cp.WorkState.WorkNote, "myPwd") {
		t.Fatalf("work_state leaked secrets: %+v", cp.WorkState)
	}
	if cp.WorkState.TaskID != "AUTH-42" || cp.WorkState.Worktree != `F:\repo\.worktrees\wt-1` || cp.WorkState.GitBranch != "feat/auth-fix" || cp.WorkState.OwnerSession == "" {
		t.Fatalf("work_state missing durable context: %+v", cp.WorkState)
	}

	// Interrupted task must NOT be consumed or closed.
	if _, err := s.mail(Request{Op: "consume", ID: sent.ID}, carol); err == nil {
		t.Fatal("consume succeeded while work_stage=INTERRUPTED")
	}

	// Preview shows eligible and metadata-only (no body text).
	pv, err := s.mail(Request{Op: "takeover-preview", ID: sent.ID}, bob)
	if err != nil || pv.TakeoverPreview == nil || !pv.TakeoverPreview.CanTakeover || pv.TakeoverPreview.OwnerEpoch != 1 {
		t.Fatalf("takeover-preview mismatch: %+v err=%v", pv, err)
	}
	if pv.TakeoverPreview.Worktree != `F:\repo\.worktrees\wt-1` || pv.TakeoverPreview.GitBranch != "feat/auth-fix" {
		t.Fatalf("takeover-preview omitted workspace: %+v", pv.TakeoverPreview)
	}

	// Unauthorized session (no master grant, no admin secret) is rejected.
	if _, err := s.mail(Request{Op: "takeover", ID: sent.ID, ExpectedEpoch: 1}, bob); err == nil {
		t.Fatal("unauthorized takeover was accepted")
	}
	// Non-master cannot authorize takeover.
	if _, err := s.mail(Request{Op: "takeover-authorize", ID: sent.ID, Target: "@bob", ExpectedEpoch: 1}, alice); err == nil {
		t.Fatal("non-master was allowed to authorize takeover")
	}

	// Master authorizes Bob.
	authResp, err := s.mail(Request{Op: "takeover-authorize", ID: sent.ID, Target: "@bob", ExpectedEpoch: 1, Reason: "carol quota exhausted"}, master)
	if err != nil || authResp.WorkState == nil || authResp.WorkState.AuthorizedToAlias != "bob" {
		t.Fatalf("takeover-authorize failed: %+v err=%v", authResp, err)
	}
	// Un-authorized Dave still cannot take over.
	if _, err := s.mail(Request{Op: "takeover", ID: sent.ID, ExpectedEpoch: 1}, dave); err == nil {
		t.Fatal("wrong candidate Dave took over Bob's grant")
	}

	// Bob executes takeover atomically and receives full handoff bundle.
	taken, err := s.mail(Request{Op: "takeover", ID: sent.ID, ExpectedEpoch: 1, Reason: "resume auth fix"}, bob)
	if err != nil || taken.Takeover == nil {
		t.Fatalf("takeover failed: %+v err=%v", taken, err)
	}
	b := taken.Takeover
	if b.OwnerEpoch != 2 || b.PreviousOwnerAlias != "carol" || b.NewOwnerAlias != "bob" ||
		b.TaskID != "AUTH-42" || b.Text != req.Text || b.Scope != req.Scope || b.Acceptance != req.Acceptance ||
		b.Worktree != `F:\repo\.worktrees\wt-1` || b.GitBranch != "feat/auth-fix" ||
		!strings.Contains(b.Summary, "middleware") || b.Remaining != "补充 403 边界单测并回归" ||
		len(b.OwnershipHistory) != 1 || b.AuthorizedBy != "@master" {
		t.Fatalf("unexpected takeover bundle: %+v", b)
	}

	// Stale epoch CAS rejected (prevents concurrent double takeover).
	if _, err := s.mail(Request{Op: "takeover", ID: sent.ID, ExpectedEpoch: 1, AdminSecret: "admin"}, dave); err == nil {
		t.Fatal("stale owner_epoch takeover succeeded")
	}

	// Message MUST remain ACKED and MUST NOT be re-queued/re-dispatched.
	var msgState, targetID string
	if err := s.db.QueryRow(`SELECT state,target_id FROM mail_messages WHERE id=?`, sent.ID).Scan(&msgState, &targetID); err != nil {
		t.Fatal(err)
	}
	if msgState != "ACKED" || targetID != "b" {
		t.Fatalf("post-takeover state=%q target=%q, want ACKED/b", msgState, targetID)
	}
	queued, err := s.QueuedCodex()
	if err != nil || len(queued) != 0 {
		t.Fatalf("taken-over ACKED message must not appear in QueuedCodex: %v err=%v", queued, err)
	}

	// Original owner Carol returns -> fenced out on inbox, ack, checkpoint, consume!
	for _, op := range []struct {
		name string
		req  Request
	}{
		{"inbox", Request{Op: "inbox", ID: sent.ID}},
		{"ack", Request{Op: "ack", ID: sent.ID}},
		{"checkpoint", Request{Op: "checkpoint", ID: sent.ID, WorkStage: "IN_PROGRESS"}},
		{"consume", Request{Op: "consume", ID: sent.ID}},
	} {
		if _, err := s.mail(op.req, carol); err == nil || !strings.Contains(err.Error(), "taken over by @bob") {
			t.Fatalf("old owner %s was not fenced out: err=%v", op.name, err)
		}
	}

	// Verify TASK_TAKEOVER member_event was recorded for master visibility.
	var takeoverEvents int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM member_events WHERE project='p' AND kind='TASK_TAKEOVER' AND confirmed_at=0`).Scan(&takeoverEvents); err != nil || takeoverEvents != 1 {
		t.Fatalf("expected 1 unconfirmed TASK_TAKEOVER event, got %d (err=%v)", takeoverEvents, err)
	}

	// Bob saves and consumes cleanly.
	if _, err := s.mail(Request{Op: "checkpoint", ID: sent.ID, WorkStage: "SAVED", Verification: "go test ./internal/auth/... PASS"}, bob); err != nil {
		t.Fatalf("bob checkpoint SAVED failed: %v", err)
	}
	if cons, err := s.mail(Request{Op: "consume", ID: sent.ID}, bob); err != nil || cons.State != "CONSUMED" {
		t.Fatalf("bob consume failed: %+v err=%v", cons, err)
	}
}

func TestTakeoverEscalationAndSafetyBlockNotification(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE projects SET main_id=? WHERE id='p'`, "m"); err != nil {
		t.Fatal(err)
	}
	bob := addReadyMember(t, s, "b", "p", "codex", "native-b", "bob")

	req := mailRequest("send", fmt.Sprintf("%d-safety-1", time.Now().Unix()))
	req.Target, req.Route, req.MsgType, req.Text = "@carol", "center", "review", "审计权限校验逻辑"
	sent, err := s.mail(req, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	// Model response blocked before ACK -> UNKNOWN + TASK_BLOCKED event, body preserved, no re-queue.
	if _, err := s.mail(Request{Op: "result", ID: sent.ID, State: "UNKNOWN", Reason: "RESPONSE_BLOCKED"}, carol); err != nil {
		t.Fatalf("result RESPONSE_BLOCKED failed: %v", err)
	}
	var blockedEvents int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM member_events WHERE project='p' AND kind='TASK_BLOCKED' AND confirmed_at=0`).Scan(&blockedEvents); err != nil || blockedEvents != 1 {
		t.Fatalf("expected 1 TASK_BLOCKED event, got %d (err=%v)", blockedEvents, err)
	}

	// Escalate to master when unrecoverable -> preserves body & state, creates TASK_ESCALATED.
	esc, err := s.mail(Request{Op: "takeover-escalate", ID: sent.ID, AnomalyKind: "RESPONSE_BLOCKED", Reason: "cannot recover automatically"}, alice)
	if err != nil || esc.WorkStage != "ESCALATED" || esc.State != "UNKNOWN" {
		t.Fatalf("takeover-escalate mismatch: %+v err=%v", esc, err)
	}
	var escEvents int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM member_events WHERE project='p' AND kind='TASK_ESCALATED' AND confirmed_at=0`).Scan(&escEvents); err != nil || escEvents != 1 {
		t.Fatalf("expected 1 TASK_ESCALATED event, got %d (err=%v)", escEvents, err)
	}
	// Body must still be preserved!
	var savedBody string
	if err := s.db.QueryRow(`SELECT text FROM mail_messages WHERE id=?`, sent.ID).Scan(&savedBody); err != nil || savedBody != req.Text {
		t.Fatalf("escalated message lost body: %q (err=%v)", savedBody, err)
	}

	// Local-admin approved takeover surfaces safety warning against auto-loop retry.
	taken, err := s.mail(Request{Op: "takeover", ID: sent.ID, ExpectedEpoch: 1, AdminSecret: "verified-admin", Reason: "manual switch"}, bob)
	if err != nil || taken.Takeover == nil {
		t.Fatalf("admin takeover failed: %+v err=%v", taken, err)
	}
	if !strings.Contains(taken.Takeover.Warning, "RESPONSE_BLOCKED") || !strings.Contains(taken.Takeover.Warning, "Do NOT auto-loop") {
		t.Fatalf("takeover bundle omitted safety no-loop warning: %q", taken.Takeover.Warning)
	}
}

func TestSessionTakeoverCrossAgentAllUnsettledRoleAndConcurrency(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE projects SET main_id=? WHERE id='p'`, "m"); err != nil {
		t.Fatal(err)
	}
	master := Member{ID: "m", Project: "p", Platform: "codex", Native: "native-m", Alias: "master", State: "READY", Main: true}
	// Give Carol a distinct role and platform=claude; add AGY target for cross-agent agy_sidecar test.
	if _, err := s.db.Exec(`UPDATE members SET platform='claude',role='backend-auth' WHERE id='c'`); err != nil {
		t.Fatal(err)
	}
	carol.Platform = "claude"
	carol.Role = "backend-auth"
	// Create two candidate successors: bob (unassigned role -> should adopt role) and dave (explicit role).
	bob := addReadyMember(t, s, "b", "p", "codex", "native-b", "bob")
	if _, err := s.db.Exec(`UPDATE members SET role='待分配' WHERE id='b'`); err != nil {
		t.Fatal(err)
	}
	bob.Role = "待分配"
	dave := addReadyMember(t, s, "d", "p", "claude", "native-d", "dave")
	agy := addReadyMember(t, s, "g", "p", "antigravity", "123e4567-e89b-42d3-a456-426614174999", "agy1")

	// Message 1: ACKED with checkpoint context on Carol.
	r1 := mailRequest("send", fmt.Sprintf("%d-st-1", time.Now().Unix()))
	r1.Target, r1.Route, r1.MsgType, r1.Text = "@carol", "center", "task", "task one acked"
	m1, err := s.mail(r1, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "ack", ID: m1.ID, Worktree: `F:\repo\wt-a`, GitBranch: "feat/a"}, carol); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "checkpoint", ID: m1.ID, WorkStage: "INTERRUPTED", AnomalyKind: "QUOTA_EXHAUSTED", Summary: "half done", Remaining: "write tests"}, carol); err != nil {
		t.Fatal(err)
	}

	// Message 2: QUEUED (never dispatched yet) on Carol.
	r2 := mailRequest("send", fmt.Sprintf("%d-st-2", time.Now().Unix()))
	r2.Target, r2.Route, r2.MsgType, r2.Text = "@carol", "center", "update", "task two queued"
	m2, err := s.mail(r2, alice)
	if err != nil {
		t.Fatal(err)
	}

	// Message 3: UNKNOWN with empty body (must be skipped & preserved untouched).
	r3 := mailRequest("send", fmt.Sprintf("%d-st-3", time.Now().Unix()))
	r3.Target, r3.Route, r3.MsgType, r3.Text = "@carol", "center", "task", "task three empty"
	m3, err := s.mail(r3, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',text='' WHERE id=?`, m3.ID); err != nil {
		t.Fatal(err)
	}

	// Preview must be metadata-only and report all 3 unsettled items.
	pv, err := s.AdminSessionTakeoverPreview("p", "@carol")
	if err != nil || pv.SessionTakeoverPreview == nil {
		t.Fatalf("admin preview failed: %+v err=%v", pv, err)
	}
	spv := pv.SessionTakeoverPreview
	if !spv.CanTakeover || spv.UnsettledCount != 3 || spv.AckedCount != 1 || spv.QueuedCount != 1 || spv.UnknownCount != 1 || spv.FromRole != "backend-auth" {
		t.Fatalf("unexpected session preview: %+v", spv)
	}
	for _, tk := range spv.Tasks {
		if tk.Text != "" || tk.Scope != "" || tk.Acceptance != "" {
			t.Fatalf("preview leaked message body: %+v", tk)
		}
	}

	// Unauthorized takeover rejected with guidance naming @master.
	if _, err := s.mail(Request{Op: "session-takeover", Target: "@carol"}, bob); err == nil || !strings.Contains(err.Error(), "@master") {
		t.Fatalf("expected unauthorized error naming @master, got %v", err)
	}

	// Dashboard issues single-use open grant.
	if _, err := s.AdminSessionTakeoverAuthorize("p", "@carol", "DASHBOARD_TAKEOVER"); err != nil {
		t.Fatalf("admin authorize failed: %v", err)
	}

	// Bob (Codex) takes over Carol (Claude).
	resp, err := s.mail(Request{Op: "session-takeover", Target: "@carol", Reason: "switch to codex"}, bob)
	if err != nil || resp.SessionTakeover == nil {
		t.Fatalf("session takeover failed: %+v err=%v", resp, err)
	}
	b := resp.SessionTakeover
	if b.TransferredCount != 2 || b.SkippedCount != 1 || !b.AdoptedRole || b.NewOwnerRole != "backend-auth" || !b.PreviousOwnerRetired {
		t.Fatalf("unexpected bundle: %+v", b)
	}
	if resp.FromNative != "native-c" {
		t.Fatalf("expected internal FromNative='native-c', got %q", resp.FromNative)
	}
	if b.Worktree != `F:\repo\wt-a` || b.GitBranch != "feat/a" {
		t.Fatalf("bundle lost workspace context: %+v", b)
	}

	// Second concurrent candidate Dave MUST fail because grant was atomically deleted and Carol is retired.
	if _, err := s.mail(Request{Op: "session-takeover", Target: "@carol"}, dave); err == nil {
		t.Fatal("concurrent second candidate succeeded taking over @carol")
	}

	// Both transferred messages are ACKED on Bob, never re-queued.
	for _, mid := range []string{m1.ID, m2.ID} {
		var st, tid string
		if err := s.db.QueryRow(`SELECT state,target_id FROM mail_messages WHERE id=?`, mid).Scan(&st, &tid); err != nil {
			t.Fatal(err)
		}
		if st != "ACKED" || tid != bob.ID {
			t.Fatalf("msg %s state=%q target=%q, want ACKED/%s", mid, st, tid, bob.ID)
		}
	}
	// Empty-body UNKNOWN remains untouched on Carol.
	var uState, uTarget string
	if err := s.db.QueryRow(`SELECT state,target_id FROM mail_messages WHERE id=?`, m3.ID).Scan(&uState, &uTarget); err != nil || uState != "UNKNOWN" || uTarget != carol.ID {
		t.Fatalf("skipped empty UNKNOWN altered: state=%q target=%q err=%v", uState, uTarget, err)
	}

	// Carol is fenced out on transferred message.
	if _, err := s.mail(Request{Op: "ack", ID: m1.ID}, carol); err == nil || !strings.Contains(err.Error(), "taken over by @bob") {
		t.Fatalf("old owner Carol not fenced out: %v", err)
	}

	// Master-authorized AGY -> Codex takeover: agy_sidecar message becomes consumable by Codex!
	rAGY := mailRequest("send", fmt.Sprintf("%d-st-agy", time.Now().Unix()))
	rAGY.Target, rAGY.Route, rAGY.MsgType, rAGY.Text = "@agy1", "agy_sidecar", "task", "agy sidecar task"
	mAGY, err := s.mail(rAGY, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "session-takeover-authorize", Ref: "@agy1", Target: "@dave"}, master); err != nil {
		t.Fatalf("master authorize AGY failed: %v", err)
	}
	// Wrong target Bob cannot use Dave's grant.
	if _, err := s.mail(Request{Op: "session-takeover", Target: "@agy1"}, bob); err == nil {
		t.Fatal("bob stole dave's targeted grant")
	}
	agyTaken, err := s.mail(Request{Op: "session-takeover", Target: "@agy1"}, dave)
	if err != nil || agyTaken.SessionTakeover == nil || agyTaken.SessionTakeover.TransferredCount != 1 {
		t.Fatalf("dave AGY takeover failed: %+v err=%v", agyTaken, err)
	}
	// Dave can now consume the transferred agy_sidecar message directly.
	if cons, err := s.mail(Request{Op: "consume", ID: mAGY.ID}, dave); err != nil || cons.State != "CONSUMED" {
		t.Fatalf("dave failed to consume transferred agy_sidecar message: %+v err=%v", cons, err)
	}
	_ = agy
}

func TestSessionTakeoverZeroMessagesAndMasterPreserved(t *testing.T) {
	s, _, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE projects SET main_id=? WHERE id='p'`, "m"); err != nil {
		t.Fatal(err)
	}
	master := Member{ID: "m", Project: "p", Platform: "codex", Native: "native-m", Alias: "master", Role: "lead-pm", State: "READY", Main: true}
	if _, err := s.db.Exec(`UPDATE members SET role='lead-pm' WHERE id='m'`); err != nil {
		t.Fatal(err)
	}
	bob := addReadyMember(t, s, "b", "p", "claude", "native-b", "bob")
	if _, err := s.db.Exec(`UPDATE members SET role='' WHERE id='b'`); err != nil {
		t.Fatal(err)
	}
	bob.Role = ""

	if _, err := s.AdminSessionTakeoverAuthorize("p", "@master", "master switch"); err != nil {
		t.Fatalf("authorize master takeover failed: %v", err)
	}
	resp, err := s.mail(Request{Op: "session-takeover", Target: "@master"}, bob)
	if err != nil || resp.SessionTakeover == nil {
		t.Fatalf("0-message master takeover failed: %+v err=%v", resp, err)
	}
	if resp.SessionTakeover.PreviousOwnerRetired || !resp.SessionTakeover.PreviousOwnerWasMaster || !resp.SessionTakeover.AdoptedRole || resp.SessionTakeover.NewOwnerRole != "lead-pm" {
		t.Fatalf("unexpected master takeover bundle: %+v", resp.SessionTakeover)
	}
	if !strings.Contains(resp.SessionTakeover.Warning, "master") {
		t.Fatalf("expected warning about keeping master registered, got %q", resp.SessionTakeover.Warning)
	}
	_ = master
}

func TestSessionTakeoverReleaseAttemptedLeaseAndRejectClaimed(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE projects SET main_id=? WHERE id='p'`, "m"); err != nil {
		t.Fatal(err)
	}
	bob := addReadyMember(t, s, "b", "p", "codex", "native-b", "bob")
	now := time.Now().Unix()

	// 1. Active CLAIMED lease blocks release even when releaseAttemptedLease=true.
	rClaim := mailRequest("send", fmt.Sprintf("%d-lease-claim", now))
	rClaim.Target, rClaim.Route, rClaim.MsgType, rClaim.Text = "@carol", "center", "task", "claimed task"
	mClaim, err := s.mail(rClaim, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.mail(Request{Op: "next"}, carol); err != nil {
		t.Fatal(err)
	}
	claimUntil := now + 120
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='CLAIMED', claim_until=? WHERE id=?`, claimUntil, mClaim.ID); err != nil {
		t.Fatal(err)
	}
	cpv, err := s.AdminSessionTakeoverPreview("p", "@carol")
	if err != nil || cpv.SessionTakeoverPreview == nil {
		t.Fatalf("claimed preview failed: %+v err=%v", cpv, err)
	}
	if cpv.SessionTakeoverPreview.CanTakeover ||
		cpv.SessionTakeoverPreview.BlockReason != "ACTIVE_DELIVERY_LEASE" ||
		cpv.SessionTakeoverPreview.ActiveClaimedLeaseCount != 1 ||
		cpv.SessionTakeoverPreview.ActiveAttemptedLeaseCount != 0 ||
		cpv.SessionTakeoverPreview.CanReleaseAttemptedLease ||
		cpv.SessionTakeoverPreview.ActiveLeaseRemainingSeconds <= 0 {
		t.Fatalf("unexpected claimed lease preview: %+v", cpv.SessionTakeoverPreview)
	}
	if _, err := s.AdminSessionTakeoverAuthorizeWithOptions("p", "@carol", "try release claimed", true); err == nil {
		t.Fatal("expected authorize with releaseAttemptedLease=true to reject active CLAIMED lease")
	}
	var cState string
	var cUntil int64
	if err := s.db.QueryRow(`SELECT state,claim_until FROM mail_messages WHERE id=?`, mClaim.ID).Scan(&cState, &cUntil); err != nil {
		t.Fatal(err)
	}
	if cState != "CLAIMED" || cUntil != claimUntil {
		t.Fatalf("CLAIMED row altered: state=%q claim_until=%d, want CLAIMED/%d", cState, cUntil, claimUntil)
	}

	// 2. Active ATTEMPTED lease allows explicit release -> UNKNOWN (never QUEUED) + mail_events record + takeover.
	attemptUntil := now + 600
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='ATTEMPTED', claim_until=?, anomaly_kind='' WHERE id=?`, attemptUntil, mClaim.ID); err != nil {
		t.Fatal(err)
	}
	apv, err := s.AdminSessionTakeoverPreview("p", "@carol")
	if err != nil || apv.SessionTakeoverPreview == nil {
		t.Fatalf("attempted preview failed: %+v err=%v", apv, err)
	}
	if apv.SessionTakeoverPreview.CanTakeover ||
		apv.SessionTakeoverPreview.BlockReason != "ACTIVE_DELIVERY_LEASE" ||
		apv.SessionTakeoverPreview.ActiveClaimedLeaseCount != 0 ||
		apv.SessionTakeoverPreview.ActiveAttemptedLeaseCount != 1 ||
		!apv.SessionTakeoverPreview.CanReleaseAttemptedLease ||
		apv.SessionTakeoverPreview.ActiveLeaseRemainingSeconds <= 0 ||
		apv.SessionTakeoverPreview.ActiveLeaseMaxUntil != attemptUntil {
		t.Fatalf("unexpected attempted lease preview: %+v", apv.SessionTakeoverPreview)
	}
	// Without release option, authorize must still be blocked.
	if _, err := s.AdminSessionTakeoverAuthorize("p", "@carol", "no release"); err == nil {
		t.Fatal("expected default authorize to reject active ATTEMPTED lease")
	}
	// With release option, ATTEMPTED -> UNKNOWN (TAKEOVER_LEASE_RELEASED) + mail_events row.
	authResp, err := s.AdminSessionTakeoverAuthorizeWithOptions("p", "@carol", "release attempted", true)
	if err != nil || authResp.State != "AUTHORIZED" || authResp.SessionTakeoverPreview == nil || !authResp.SessionTakeoverPreview.CanTakeover {
		t.Fatalf("authorize with releaseAttemptedLease=true failed: %+v err=%v", authResp, err)
	}
	var st, uReason, uFrom, anomaly string
	var afterUntil int64
	if err := s.db.QueryRow(`SELECT state,claim_until,unknown_reason,unknown_from,anomaly_kind FROM mail_messages WHERE id=?`, mClaim.ID).Scan(&st, &afterUntil, &uReason, &uFrom, &anomaly); err != nil {
		t.Fatal(err)
	}
	if st != "UNKNOWN" || afterUntil != 0 || uReason != "TAKEOVER_LEASE_RELEASED" || uFrom != "ATTEMPTED" || anomaly != "SESSION_INTERRUPTED" {
		t.Fatalf("unexpected released row: state=%q claim_until=%d unknown_reason=%q unknown_from=%q anomaly_kind=%q", st, afterUntil, uReason, uFrom, anomaly)
	}
	var evEvent, evFrom, evTo, evReason, evAnomaly, evNote string
	if err := s.db.QueryRow(`SELECT event,from_state,to_state,reason,anomaly_kind,note FROM mail_events WHERE message_id=? AND reason='TAKEOVER_LEASE_RELEASED' ORDER BY id DESC LIMIT 1`, mClaim.ID).Scan(&evEvent, &evFrom, &evTo, &evReason, &evAnomaly, &evNote); err != nil {
		t.Fatalf("expected TAKEOVER_LEASE_RELEASED mail_event, err=%v", err)
	}
	if evEvent != "UNKNOWN" || evFrom != "ATTEMPTED" || evTo != "UNKNOWN" || evReason != "TAKEOVER_LEASE_RELEASED" || evAnomaly != "SESSION_INTERRUPTED" || evNote != "dashboard_takeover_release_attempted_lease" {
		t.Fatalf("unexpected mail_event: event=%q from=%q to=%q reason=%q anomaly=%q note=%q", evEvent, evFrom, evTo, evReason, evAnomaly, evNote)
	}
	// Must never revert to QUEUED.
	if queued, err := s.QueuedCodex(); err != nil || len(queued) != 0 {
		t.Fatalf("released ATTEMPTED message reverted to QUEUED: %v err=%v", queued, err)
	}

	// Successor takes over -> transfers UNKNOWN to ACKED, increments owner_epoch to 2, retires non-master predecessor.
	taken, err := s.mail(Request{Op: "session-takeover", Target: "@carol", Reason: "after lease release"}, bob)
	if err != nil || taken.SessionTakeover == nil {
		t.Fatalf("session takeover after lease release failed: %+v err=%v", taken, err)
	}
	b := taken.SessionTakeover
	if b.TransferredCount != 1 || !b.PreviousOwnerRetired || len(b.Tasks) != 1 || b.Tasks[0].State != "ACKED" || b.Tasks[0].OwnerEpoch != 2 {
		t.Fatalf("unexpected post-release takeover bundle: %+v", b)
	}
}

func TestSessionTakeoverGrantPausesDispatch(t *testing.T) {
	s, alice, carol := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE projects SET main_id=? WHERE id='p'`, "m"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()

	// Add a Codex recipient (bob) and an Antigravity recipient (agy) with proper secret digest.
	bob := addReadyMember(t, s, "b", "p", "codex", "native-b", "bob")
	agyNative := "123e4567-e89b-42d3-a456-426614174888"
	agySecret := "sec-agy-pause"
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('g','p','antigravity',?,'agy-pause','worker','',?,'READY')`,
		agyNative, secretDigest(agySecret)); err != nil {
		t.Fatal(err)
	}

	// Queue a center message for Carol (claude) and authorize takeover grant.
	rCarol := mailRequest("send", fmt.Sprintf("%d-pause-carol", now))
	rCarol.Target, rCarol.Route, rCarol.MsgType, rCarol.Text = "@carol", "center", "task", "paused for carol"
	mCarol, err := s.mail(rCarol, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminSessionTakeoverAuthorize("p", "@carol", "pause carol"); err != nil {
		t.Fatal(err)
	}
	// mailNext must return empty while grant is active.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	nextResp, err := mailNext(tx, carol, now)
	_ = tx.Rollback()
	if err != nil || nextResp.ID != "" || len(nextResp.Messages) != 0 {
		t.Fatalf("expected mailNext paused for Carol, got resp=%+v err=%v", nextResp, err)
	}
	var stCarol string
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, mCarol.ID).Scan(&stCarol); err != nil || stCarol != "QUEUED" {
		t.Fatalf("carol message state=%q err=%v, want QUEUED", stCarol, err)
	}

	// Queue a center message directly for Bob (codex) to test QueuedCodex() exclusion.
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at)
		VALUES('msg-bob-pause','p',999,'a','b',?,'@bob','center','d','paused for bob','QUEUED',?,?)`,
		fmt.Sprintf("%d-pause-bob", now), now, now); err != nil {
		t.Fatal(err)
	}
	if got, err := s.QueuedCodex(); err != nil || len(got) != 1 || got[0] != bob.Native {
		t.Fatalf("expected bob in QueuedCodex before grant, got %v err=%v", got, err)
	}
	if _, err := s.AdminSessionTakeoverAuthorize("p", "@bob", "pause bob"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.QueuedCodex(); err != nil || len(got) != 0 {
		t.Fatalf("expected QueuedCodex empty while grant active, got %v err=%v", got, err)
	}

	// Queue an agy_sidecar message for AGY and authorize takeover grant.
	rAGY := mailRequest("send", fmt.Sprintf("%d-pause-agy", now))
	rAGY.Target, rAGY.Route, rAGY.MsgType, rAGY.Text = "@agy-pause", "agy_sidecar", "task", "paused for agy"
	mAGY, err := s.mail(rAGY, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminSessionTakeoverAuthorize("p", "@agy-pause", "pause agy"); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimAGY("g", "att-pause-1"); err != nil || claimed != "" {
		t.Fatalf("expected ClaimAGY paused, got claimed=%q err=%v", claimed, err)
	}
	pullResp, err := s.PullAGY(Request{Op: "pull", Platform: "antigravity", Native: agyNative, Secret: agySecret})
	if err != nil || pullResp.State != "EMPTY" || pullResp.ID != "" {
		t.Fatalf("expected PullAGY EMPTY while grant active, got resp=%+v err=%v", pullResp, err)
	}
	var stAGY string
	if err := s.db.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, mAGY.ID).Scan(&stAGY); err != nil || stAGY != "QUEUED" {
		t.Fatalf("agy message state=%q err=%v, want QUEUED", stAGY, err)
	}

	// Expire all grants -> dispatch resumes for all three paths.
	if _, err := s.db.Exec(`UPDATE session_takeover_grants SET authorized_until=?`, now-1); err != nil {
		t.Fatal(err)
	}
	if got, err := s.QueuedCodex(); err != nil || len(got) != 1 || got[0] != bob.Native {
		t.Fatalf("expected bob resumed in QueuedCodex after expiry, got %v err=%v", got, err)
	}
	tx, err = s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	nextAfter, err := mailNext(tx, carol, now)
	_ = tx.Rollback()
	if err != nil || nextAfter.ID != mCarol.ID {
		t.Fatalf("expected mailNext to resume after expiry, got resp=%+v err=%v", nextAfter, err)
	}
	if claimed, err := s.ClaimAGY("g", "att-resume-1"); err != nil || claimed != mAGY.ID {
		t.Fatalf("expected ClaimAGY to resume after expiry, got claimed=%q err=%v", claimed, err)
	}
}

func TestMailResolveSelfSendAndMasterSelfSend(t *testing.T) {
	s, alice, _ := mailTestStore(t)
	if _, err := s.db.Exec(`UPDATE projects SET main_id=? WHERE id='p'`, alice.ID); err != nil {
		t.Fatal(err)
	}
	alice.Main = true

	for _, target := range []string{"@" + alice.Alias, "@master", "@MASTER"} {
		_, err := s.mailResolve(Request{Op: "resolve", Target: target}, alice)
		if err == nil || err.Error() != "self-send is not allowed" {
			t.Fatalf("mailResolve(%q) err = %v, want %q", target, err, "self-send is not allowed")
		}
	}

	// Missing target in mailTarget must carry the target_not_ready prefix.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	_, targetErr := mailTarget(tx, "p", "@does-not-exist")
	_ = tx.Rollback()
	if targetErr == nil || !strings.HasPrefix(targetErr.Error(), "target not found or not READY:") {
		t.Fatalf("mailTarget missing err = %v, want prefix %q", targetErr, "target not found or not READY:")
	}
}
