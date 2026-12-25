package team

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestHandoffBriefWriteSanitizeLimitAndFallback(t *testing.T) {
	s, err := Open(t.TempDir() + "/brief.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	cr, err := s.Do(Request{Op: "create", Project: "BriefProj", Platform: "claude", Native: "80000000-0000-4000-8000-000000000001", Secret: "s-pm", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "claude", Native: "80000000-0000-4000-8000-000000000001", Secret: "s-pm", Challenge: cr.Challenge}); err != nil {
		t.Fatal(err)
	}
	proj := cr.Project
	w := newGroupTestMember(t, s, proj, "codex", "80000000-0000-4000-8000-000000000002", "s-w", "worker", "")

	// Oversized brief > 8192 bytes rejected.
	if _, err := s.Do(Request{
		Op: "handoff-brief", Platform: "claude", Native: "80000000-0000-4000-8000-000000000001", Secret: "s-pm",
		Goal: strings.Repeat("a", 4500), Decisions: strings.Repeat("b", 4500),
	}); err == nil {
		t.Fatal("expected oversized handoff-brief to fail")
	}

	// Secret redaction works.
	saved, err := s.Do(Request{
		Op: "handoff-brief", Platform: "claude", Native: "80000000-0000-4000-8000-000000000001", Secret: "s-pm",
		Goal: "finish release", Decisions: "token=sk-1234567890abcdef12345678", NextSteps: "deploy",
	})
	if err != nil || saved.State != "SAVED" || saved.HandoffBrief == nil {
		t.Fatalf("save handoff-brief failed: resp=%+v err=%v", saved, err)
	}
	if strings.Contains(saved.HandoffBrief.Decisions, "1234567890abcdef") {
		t.Fatalf("secret leaked in handoff-brief: %q", saved.HandoffBrief.Decisions)
	}

	// Fallback synthesis when member never wrote a brief leaks ZERO message body,
	// while extracting .md ledger pointers from role and worktree/branch from mail_work_state.
	w.Role = "业务线协调；台账 ledger-业务3-member17.md 与 PROGRESS.md"
	sentBrief, err := s.Do(Request{
		Op: "send", Platform: "claude", Native: "80000000-0000-4000-8000-000000000001", Secret: "s-pm",
		Target: "@worker", Route: "center", Text: "TOP_SECRET_BODY_DO_NOT_LEAK",
		ID: fmt.Sprintf("%d-brief-secret", time.Now().Unix()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO mail_work_state(message_id,project,task_id,owner_member_id,worktree,git_branch,updated_at) VALUES(?,?,?,?,?,?,?)`,
		sentBrief.ID, proj, sentBrief.ID, w.ID, `F:\code\.worktrees\parked-b-f5`, "feat/parked-b-f5", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	synth, err := loadOrSynthesizeHandoffBriefTx(tx, proj, w, time.Now().Unix())
	if err != nil || !synth.Synthesized {
		t.Fatalf("expected synthesized brief, got %+v err=%v", synth, err)
	}
	if strings.Contains(synth.InFlight, "TOP_SECRET_BODY_DO_NOT_LEAK") {
		t.Fatalf("synthesized brief leaked mail body: %q", synth.InFlight)
	}
	if !strings.Contains(synth.Decisions, "ledger-业务3-member17.md") || !strings.Contains(synth.Decisions, "PROGRESS.md") || !strings.Contains(synth.Decisions, "feat/parked-b-f5") {
		t.Fatalf("synthesized brief missing ledger/worktree pointers: %q", synth.Decisions)
	}
}

func TestSessionRotateModeIsolationAndConflict(t *testing.T) {
	s, err := Open(t.TempDir() + "/iso.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	cr, err := s.Do(Request{Op: "create", Project: "IsoProj", Platform: "claude", Native: "81000000-0000-4000-8000-000000000001", Secret: "s-pm", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "claude", Native: "81000000-0000-4000-8000-000000000001", Secret: "s-pm", Challenge: cr.Challenge}); err != nil {
		t.Fatal(err)
	}
	proj := cr.Project
	w1 := newGroupTestMember(t, s, proj, "codex", "81000000-0000-4000-8000-000000000002", "s-w1", "w1", "")
	_ = newGroupTestMember(t, s, proj, "claude", "81000000-0000-4000-8000-000000000003", "s-w2", "w2", "")

	// Authorize takeover on w1; rotate must be rejected with conflict and cannot consume takeover.
	if _, err := s.AdminSessionTakeoverAuthorize(proj, "w1", "crash"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminSessionRotateAuthorize(proj, "w1", "", "slim", false); GroupErrorCode(err) != "takeover_grant_mode_conflict" {
		t.Fatalf("expected takeover_grant_mode_conflict, got %v", err)
	}
	if _, err := s.Do(Request{Op: "session-rotate", Platform: "claude", Native: "81000000-0000-4000-8000-000000000003", Secret: "s-w2", Target: "@w1"}); err == nil {
		t.Fatal("session-rotate must not consume a mode='takeover' grant")
	}

	// Expire grant; rotate authorize can now overwrite and reset mode='rotate'.
	if _, err := s.db.Exec(`UPDATE session_takeover_grants SET authorized_until=? WHERE project=? AND from_member_id=?`, time.Now().Unix()-60, proj, w1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminSessionRotateAuthorize(proj, "w1", "", "slim", false); err != nil {
		t.Fatalf("rotate authorize after expiry failed: %v", err)
	}
	if _, err := s.AdminSessionTakeoverAuthorize(proj, "w1", "crash"); GroupErrorCode(err) != "takeover_grant_mode_conflict" {
		t.Fatalf("expected takeover_grant_mode_conflict against active rotate grant, got %v", err)
	}
	if _, err := s.Do(Request{Op: "session-takeover", Platform: "claude", Native: "81000000-0000-4000-8000-000000000003", Secret: "s-w2", Target: "@w1"}); err == nil {
		t.Fatal("session-takeover must not consume a mode='rotate' grant")
	}
}

func TestSessionRotateMasterLeadMemberTasksAndRefChain(t *testing.T) {
	s, err := Open(t.TempDir() + "/rot.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	cr, err := s.Do(Request{Op: "create", Project: "RotProj", Platform: "claude", Native: "82000000-0000-4000-8000-000000000001", Secret: "s-m1", Alias: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "verify", Platform: "claude", Native: "82000000-0000-4000-8000-000000000001", Secret: "s-m1", Challenge: cr.Challenge}); err != nil {
		t.Fatal(err)
	}
	proj := cr.Project
	if _, err := s.AdminGroupCreate(Request{Project: proj, GroupID: "buy", GroupName: "购买模块"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdminProjectTier(Request{Project: proj, TierMode: "two_tier", CrossGroupPolicy: "via_lead"}); err != nil {
		t.Fatal(err)
	}
	l1 := newGroupTestMember(t, s, proj, "codex", "82000000-0000-4000-8000-000000000002", "s-l1", "l1", "buy")
	if _, err := s.AdminGroupSetLead(Request{Project: proj, GroupID: "buy", Target: "@l1"}); err != nil {
		t.Fatal(err)
	}
	member := newGroupTestMember(t, s, proj, "codex", "82000000-0000-4000-8000-000000000003", "s-mem", "mem1", "buy")
	if _, err := s.db.Exec(`UPDATE members SET platform='antigravity',peer='' WHERE id=?`, member.ID); err != nil {
		t.Fatal(err)
	}
	_ = newGroupTestMember(t, s, proj, "claude", "82000000-0000-4000-8000-000000000004", "s-m2", "m2", "")
	_ = newGroupTestMember(t, s, proj, "claude", "82000000-0000-4000-8000-000000000005", "s-m3", "m3", "")
	_ = newGroupTestMember(t, s, proj, "claude", "82000000-0000-4000-8000-000000000006", "s-l2", "l2", "")
	asst := newGroupTestMember(t, s, proj, "claude", "82000000-0000-4000-8000-000000000007", "s-asst", "asst", "")
	if _, err := s.db.Exec(`UPDATE members SET task_tracker=1 WHERE id=?`, asst.ID); err != nil {
		t.Fatal(err)
	}

	// Ungrouped task_tracker assistant cannot rotate into a tier-2 group.
	if _, err := s.AdminSessionRotateAuthorize(proj, "l1", "", "slim", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "session-rotate", Platform: "claude", Native: "82000000-0000-4000-8000-000000000007", Secret: "s-asst", Target: "@l1"}); GroupErrorCode(err) != "group_lead_conflict" {
		t.Fatalf("expected group_lead_conflict for ungrouped task_tracker rotating into group, got %v", err)
	}

	// Seed message from member to @group:buy (resolved to l1) AND task owned by l1 reviewed by l2.
	toGroup, err := s.Do(Request{
		Op: "send", Platform: "antigravity", Native: "82000000-0000-4000-8000-000000000003", Secret: "s-mem",
		Target: "@group:buy", Route: "center", Text: "buy issue", ID: fmt.Sprintf("%d-to-group", time.Now().Unix()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{
		Op: "task-create", Platform: "claude", Native: "82000000-0000-4000-8000-000000000001", Secret: "s-m1",
		Task: &TaskRequest{ID: "T-001", Title: "buy task", Owner: "@l1", Reviewer: "@l2"},
	}); err != nil {
		t.Fatal(err)
	}

	// Rotate group lead l1 -> l2: preserves @group:buy target_address, bumps lead_epoch, clears self-review!
	rotLead, err := s.Do(Request{Op: "session-rotate", Platform: "claude", Native: "82000000-0000-4000-8000-000000000006", Secret: "s-l2", Target: "@l1"})
	if err != nil || rotLead.SessionRotate == nil {
		t.Fatalf("lead rotate failed: resp=%+v err=%v", rotLead, err)
	}
	if !rotLead.SessionRotate.PreviousOwnerWasLead || !rotLead.SessionRotate.PreviousOwnerRetired || rotLead.SessionRotate.NewLeadEpoch != 3 {
		t.Fatalf("unexpected lead rotate bundle: %+v", rotLead.SessionRotate)
	}
	var tAddr string
	_ = s.db.QueryRow(`SELECT target_address FROM mail_messages WHERE id=?`, toGroup.ID).Scan(&tAddr)
	if tAddr != "@group:buy" {
		t.Fatalf("expected @group:buy preserved on rotated message, got %q", tAddr)
	}
	var revID string
	_ = s.db.QueryRow(`SELECT reviewer_id FROM tasks WHERE project=? AND task_id='T-001'`, proj).Scan(&revID)
	if revID != "" {
		t.Fatalf("expected reviewer cleared to avoid self-review, got %q", revID)
	}
	if !s.IsRetiredSecret("codex", "s-l1") {
		t.Fatal("expected IsRetiredSecret(codex, s-l1) == true after rotation")
	}

	// Master m1 sends to member (bypass-tier), then m1 -> m2 -> m3 (2-hop rotation).
	origFromM1, err := s.Do(Request{
		Op: "send", Platform: "claude", Native: "82000000-0000-4000-8000-000000000001", Secret: "s-m1",
		Target: "@mem1", Route: "agy_sidecar", Text: "check", BypassTier: true, ID: fmt.Sprintf("%d-m1-to-mem", time.Now().Unix()),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Stale main_epoch rejected!
	if _, err := s.AdminSessionRotateAuthorize(proj, "m1", "", "slim", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE projects SET main_epoch=main_epoch+1 WHERE id=?`, proj); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "session-rotate", Platform: "claude", Native: "82000000-0000-4000-8000-000000000004", Secret: "s-m2", Target: "@m1"}); GroupErrorCode(err) != "stale_version" {
		t.Fatalf("expected stale_version on main_epoch mismatch, got %v", err)
	}
	// Re-authorize cleanly & check verify hint on newly joined member before rotating m1 -> m2 -> m3.
	if _, err := s.AdminSessionRotateAuthorize(proj, "m1", "", "slim", false); err != nil {
		t.Fatal(err)
	}
	hj, err := s.Do(Request{Op: "join", Project: proj, Platform: "claude", Native: "82000000-0000-4000-8000-000000000008", Secret: "s-hint", Alias: "hinted"})
	if err != nil {
		t.Fatal(err)
	}
	hv, err := s.Do(Request{Op: "verify", Platform: "claude", Native: "82000000-0000-4000-8000-000000000008", Secret: "s-hint", Challenge: hj.Challenge})
	if err != nil || !strings.Contains(hv.Warning, "team session-rotate --from @m1") {
		t.Fatalf("expected verify warning hinting session-rotate --from @m1, got resp=%+v err=%v", hv, err)
	}
	if _, err := s.Do(Request{Op: "session-rotate", Platform: "claude", Native: "82000000-0000-4000-8000-000000000004", Secret: "s-m2", Target: "@m1"}); err != nil {
		t.Fatalf("m1->m2 rotate failed: %v", err)
	}
	if _, err := s.AdminSessionRotateAuthorize(proj, "m2", "", "slim", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "session-rotate", Platform: "claude", Native: "82000000-0000-4000-8000-000000000005", Secret: "s-m3", Target: "@m2"}); err != nil {
		t.Fatalf("m2->m3 rotate failed: %v", err)
	}

	// Member in two_tier replies to @master using --ref to m1's pre-rotation message (2 hops!).
	if _, err := s.Do(Request{
		Op: "send", Platform: "antigravity", Native: "82000000-0000-4000-8000-000000000003", Secret: "s-mem",
		Target: "@master", Route: "center", Text: "reply ok", Ref: origFromM1.ID, ID: fmt.Sprintf("%d-mem-ref-m3", time.Now().Unix()),
	}); err != nil {
		t.Fatalf("2-hop --ref reply from grouped member to rotated @master failed: %v", err)
	}
	_ = l1
	_ = member
}
