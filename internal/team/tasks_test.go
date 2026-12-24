package team

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func taskTestMember(t *testing.T, s *Store, op, project, platform, native, secret, alias string) Response {
	t.Helper()
	res, err := s.Do(Request{Op: op, Project: project, Platform: platform, Native: native, Secret: secret, Alias: alias})
	if err != nil {
		t.Fatalf("%s %s failed: %v", op, alias, err)
	}
	if platform != "antigravity" {
		if _, err := s.Do(Request{Op: "verify", Platform: platform, Native: native, Secret: secret, Challenge: res.Challenge}); err != nil {
			t.Fatalf("verify %s failed: %v", alias, err)
		}
	}
	return res
}

func taskReqID(suffix string) string {
	return fmt.Sprintf("%d-%s", time.Now().Unix(), suffix)
}

func TestTasksSmoothUpgradeFromLegacyDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Create pre-agy_sidecar, pre-task_tracker, pre-tasks schema.
	_, err = db.Exec(`
		CREATE TABLE projects (id TEXT PRIMARY KEY, name TEXT NOT NULL, main_id TEXT NOT NULL DEFAULT '', version INTEGER NOT NULL DEFAULT 1);
		CREATE TABLE members (id TEXT PRIMARY KEY, project TEXT NOT NULL, platform TEXT NOT NULL, native TEXT NOT NULL, alias TEXT NOT NULL, role TEXT NOT NULL DEFAULT '', peer TEXT NOT NULL DEFAULT '', secret TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('PENDING','READY')), UNIQUE(project, alias));
		CREATE TABLE mail_messages (
			id TEXT PRIMARY KEY, project TEXT NOT NULL, seq INTEGER NOT NULL,
			sender_id TEXT NOT NULL, target_id TEXT NOT NULL, request_id TEXT NOT NULL,
			target_address TEXT NOT NULL, route TEXT NOT NULL CHECK(route IN ('native','center')),
			digest TEXT NOT NULL DEFAULT '', text TEXT NOT NULL DEFAULT '', ref TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
			claim_until INTEGER NOT NULL DEFAULT 0, consumed_at INTEGER NOT NULL DEFAULT 0,
			expires_at INTEGER NOT NULL DEFAULT 0, UNIQUE(project,sender_id,request_id), UNIQUE(project,seq)
		);
		CREATE TABLE mail_stats (project TEXT PRIMARY KEY, sent INTEGER NOT NULL DEFAULT 0, consumed INTEGER NOT NULL DEFAULT 0, center INTEGER NOT NULL DEFAULT 0, native INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE member_mail_stats (project TEXT NOT NULL, member_id TEXT NOT NULL, sent INTEGER NOT NULL DEFAULT 0, consumed INTEGER NOT NULL DEFAULT 0, center INTEGER NOT NULL DEFAULT 0, native INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(project,member_id));
		INSERT INTO projects(id,name,main_id,version) VALUES('p1','Legacy','m1',1);
		INSERT INTO members(id,project,platform,native,alias,secret,state) VALUES('m1','p1','codex','11111111-1111-4111-8111-111111111111','owner',?, 'READY');
	`, secretDigest("sec-1"))
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open legacy DB failed: %v", err)
	}
	defer s.Close()

	// Verify task_tracker column, tasks table, task_events table, and mail_messages.task_id all exist.
	for _, q := range []string{
		`SELECT EXISTS(SELECT 1 FROM pragma_table_info('members') WHERE name='task_tracker')`,
		`SELECT EXISTS(SELECT 1 FROM pragma_table_info('mail_messages') WHERE name='task_id')`,
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='tasks')`,
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='task_events')`,
		`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name='mail_project_task')`,
	} {
		var ok bool
		if err := s.db.QueryRow(q).Scan(&ok); err != nil || !ok {
			t.Fatalf("migration check failed for %s: ok=%v err=%v", q, ok, err)
		}
	}

	// Legacy project with zero tasks omits TaskSummary on whoami and omits Tasks on Dashboard.
	who, err := s.Do(Request{Op: "whoami", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "sec-1"})
	if err != nil {
		t.Fatal(err)
	}
	if who.TaskSummary != nil {
		t.Fatalf("expected nil TaskSummary for empty task ledger, got %+v", who.TaskSummary)
	}
	dash, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(dash) != 1 || len(dash[0].Tasks) != 0 {
		t.Fatalf("unexpected legacy dashboard: %+v", dash)
	}
}

func TestTasksFullLifecycleDAGAuthzAndCAS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tasks.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	p := taskTestMember(t, s, "create", "ProjA", "codex", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1", "sec-m", "lead")
	taskTestMember(t, s, "join", p.Project, "claude", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb2", "sec-dev", "dev")
	taskTestMember(t, s, "join", p.Project, "codex", "cccccccc-cccc-4ccc-8ccc-ccccccccccc3", "sec-trk", "trk")
	taskTestMember(t, s, "join", p.Project, "claude", "dddddddd-dddd-4ddd-8ddd-ddddddddddd4", "sec-rev", "rev")
	_ = taskTestMember(t, s, "create", "ProjB", "codex", "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeee5", "sec-b", "leadb")

	masterReq := Request{Platform: "codex", Native: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1", Secret: "sec-m"}
	devReq := Request{Platform: "claude", Native: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb2", Secret: "sec-dev"}
	trkReq := Request{Platform: "codex", Native: "cccccccc-cccc-4ccc-8ccc-ccccccccccc3", Secret: "sec-trk"}
	revReq := Request{Platform: "claude", Native: "dddddddd-dddd-4ddd-8ddd-ddddddddddd4", Secret: "sec-rev"}
	otherReq := Request{Platform: "codex", Native: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeee5", Secret: "sec-b"}

	// Create T-001 (auto ID) in ProjA and T-001 in ProjB (isolated short IDs).
	r1 := masterReq
	r1.Op = "task-create"
	r1.Task = &TaskRequest{Title: "Design schema", Owner: "@dev", Reviewer: "@rev", SpecRef: "docs/spec.md"}
	res1, err := s.Do(r1)
	if err != nil {
		t.Fatal(err)
	}
	if res1.Task.TaskID != "T-001" || !res1.Task.Ready || res1.Task.State != "TODO" || res1.Task.Version != 1 {
		t.Fatalf("unexpected T-001: %+v", res1.Task)
	}
	rb := otherReq
	rb.Op = "task-create"
	rb.Task = &TaskRequest{Title: "ProjB isolated"}
	resB, err := s.Do(rb)
	if err != nil || resB.Task.TaskID != "T-001" {
		t.Fatalf("ProjB auto ID failed: res=%+v err=%v", resB, err)
	}

	// Case-insensitive duplicate ID rejected.
	rDup := masterReq
	rDup.Op = "task-create"
	rDup.Task = &TaskRequest{ID: "t-001", Title: "Dup"}
	if _, err := s.Do(rDup); TaskErrorCode(err) != "task_duplicate_id" {
		t.Fatalf("expected task_duplicate_id, got %v", err)
	}

	// Create T-002 depending on T-001 => NOT ready.
	r2 := masterReq
	r2.Op = "task-create"
	r2.Task = &TaskRequest{Title: "Implement API", Owner: "@dev", Reviewer: "@rev", Deps: "t-001"}
	res2, err := s.Do(r2)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Task.TaskID != "T-002" || res2.Task.Ready || len(res2.Task.WaitingDeps) != 1 || res2.Task.WaitingDeps[0] != "T-001" {
		t.Fatalf("unexpected T-002: %+v", res2.Task)
	}

	// Self-cycle rejected.
	rSelf := masterReq
	rSelf.Op = "task-update"
	rSelf.Task = &TaskRequest{ID: "T-001", Deps: "T-001", DepsSet: true}
	if _, err := s.Do(rSelf); TaskErrorCode(err) != "task_cycle" {
		t.Fatalf("expected self task_cycle, got %v", err)
	}

	// 2-node cycle rejected (T-001 depends on T-002 while T-002 depends on T-001).
	rCyc := masterReq
	rCyc.Op = "task-update"
	rCyc.Task = &TaskRequest{ID: "T-001", Deps: "T-002", DepsSet: true}
	if _, err := s.Do(rCyc); TaskErrorCode(err) != "task_cycle" {
		t.Fatalf("expected 2-node task_cycle, got %v", err)
	}

	// Non-tracker cannot create tasks.
	rUnauth := trkReq
	rUnauth.Op = "task-create"
	rUnauth.Task = &TaskRequest{Title: "Unauthorized"}
	if _, err := s.Do(rUnauth); TaskErrorCode(err) != "task_unauthorized" {
		t.Fatalf("expected task_unauthorized, got %v", err)
	}

	// Grant tracker: reject @master dynamic alias, accept @trk.
	rTrkBad := masterReq
	rTrkBad.Op, rTrkBad.Target, rTrkBad.Task = "task-tracker", "@master", &TaskRequest{Enabled: true}
	if _, err := s.Do(rTrkBad); TaskErrorCode(err) != "task_target_not_ready" {
		t.Fatalf("expected @master tracker rejection, got %v", err)
	}
	rTrkOn := masterReq
	rTrkOn.Op, rTrkOn.Target, rTrkOn.Task = "task-tracker", "@trk", &TaskRequest{Enabled: true}
	if _, err := s.Do(rTrkOn); err != nil {
		t.Fatalf("grant tracker failed: %v", err)
	}

	// Tracker can create T-003 and update title/deps/state, but CANNOT reassign owner/reviewer or CANCEL.
	rTrkCreate := trkReq
	rTrkCreate.Op = "task-create"
	rTrkCreate.Task = &TaskRequest{Title: "Tracker task"}
	res3, err := s.Do(rTrkCreate)
	if err != nil || res3.Task.TaskID != "T-003" {
		t.Fatalf("tracker create failed: res=%+v err=%v", res3, err)
	}
	rTrkReassign := trkReq
	rTrkReassign.Op = "task-update"
	rTrkReassign.Task = &TaskRequest{ID: "T-001", Owner: "@rev", OwnerSet: true}
	if _, err := s.Do(rTrkReassign); TaskErrorCode(err) != "task_unauthorized" {
		t.Fatalf("tracker reassign should fail, got %v", err)
	}
	rTrkCancel := trkReq
	rTrkCancel.Op = "task-update"
	rTrkCancel.Task = &TaskRequest{ID: "T-003", State: "CANCELLED", StateSet: true}
	if _, err := s.Do(rTrkCancel); TaskErrorCode(err) != "task_unauthorized" {
		t.Fatalf("tracker cancel should fail, got %v", err)
	}

	// Owner can update state & summary, NOT title/owner/DONE.
	rOwnerTitle := devReq
	rOwnerTitle.Op = "task-update"
	rOwnerTitle.Task = &TaskRequest{ID: "T-001", Title: "Hijack", TitleSet: true}
	if _, err := s.Do(rOwnerTitle); TaskErrorCode(err) != "task_unauthorized" {
		t.Fatalf("owner title edit should fail, got %v", err)
	}
	rOwnerDone := devReq
	rOwnerDone.Op = "task-update"
	rOwnerDone.Task = &TaskRequest{ID: "T-001", State: "DONE", StateSet: true}
	if _, err := s.Do(rOwnerDone); TaskErrorCode(err) != "task_invalid_state" {
		t.Fatalf("owner setting DONE via update should fail, got %v", err)
	}
	rOwnerReview := devReq
	rOwnerReview.Op = "task-update"
	rOwnerReview.Task = &TaskRequest{ID: "T-001", State: "IN_REVIEW", StateSet: true, Summary: "Schema ready", SummarySet: true}
	resRev, err := s.Do(rOwnerReview)
	if err != nil || resRev.Task.State != "IN_REVIEW" || resRev.Task.Version != 2 {
		t.Fatalf("owner IN_REVIEW update failed: res=%+v err=%v", resRev, err)
	}

	// Optional CAS conflict when stale --version supplied.
	rStale := devReq
	rStale.Op = "task-update"
	rStale.Task = &TaskRequest{ID: "T-001", Version: 1, Summary: "stale", SummarySet: true}
	if _, err := s.Do(rStale); TaskErrorCode(err) != "task_version_conflict" {
		t.Fatalf("expected task_version_conflict, got %v", err)
	}

	// Self-acceptance strictly forbidden even for owner.
	rSelfAcc := devReq
	rSelfAcc.Op = "task-accept"
	rSelfAcc.Task = &TaskRequest{ID: "T-001", Decision: "pass"}
	if _, err := s.Do(rSelfAcc); TaskErrorCode(err) != "task_self_accept" {
		t.Fatalf("expected task_self_accept, got %v", err)
	}

	// Assigned reviewer sees TaskSummary on whoami; rejects then passes T-001.
	revWho, err := s.Do(Request{Op: "whoami", Platform: revReq.Platform, Native: revReq.Native, Secret: revReq.Secret})
	if err != nil || revWho.TaskSummary == nil || revWho.TaskSummary.MyReviewCount != 1 {
		t.Fatalf("expected reviewer TaskSummary.MyReviewCount=1, got %+v err=%v", revWho.TaskSummary, err)
	}
	devWho, err := s.Do(Request{Op: "whoami", Platform: devReq.Platform, Native: devReq.Native, Secret: devReq.Secret})
	if err != nil || devWho.TaskSummary != nil {
		t.Fatalf("non-master/non-tracker/non-reviewer should have nil TaskSummary, got %+v err=%v", devWho.TaskSummary, err)
	}

	rReject := revReq
	rReject.Op = "task-accept"
	rReject.Task = &TaskRequest{ID: "T-001", Decision: "reject", Note: "needs index"}
	resRej, err := s.Do(rReject)
	if err != nil || resRej.Task.State != "IN_PROGRESS" {
		t.Fatalf("reject failed: res=%+v err=%v", resRej, err)
	}
	rOwnerReview2 := devReq
	rOwnerReview2.Op = "task-update"
	rOwnerReview2.Task = &TaskRequest{ID: "T-001", State: "IN_REVIEW", StateSet: true}
	if _, err := s.Do(rOwnerReview2); err != nil {
		t.Fatal(err)
	}
	rPass := revReq
	rPass.Op = "task-accept"
	rPass.Task = &TaskRequest{ID: "T-001", Decision: "pass", Note: "verified"}
	resDone, err := s.Do(rPass)
	if err != nil || resDone.Task.State != "DONE" {
		t.Fatalf("accept pass failed: res=%+v err=%v", resDone, err)
	}

	// Non-master cannot modify DONE terminal task.
	rTerm := trkReq
	rTerm.Op = "task-update"
	rTerm.Task = &TaskRequest{ID: "T-001", Summary: "tamper", SummarySet: true}
	if _, err := s.Do(rTerm); TaskErrorCode(err) != "task_terminal_state" {
		t.Fatalf("expected task_terminal_state, got %v", err)
	}

	// T-002 is now dynamically ready!
	rListReady := devReq
	rListReady.Op = "task-list"
	rListReady.Task = &TaskRequest{ReadyOnly: true}
	readyRes, err := s.Do(rListReady)
	if err != nil {
		t.Fatal(err)
	}
	foundT2 := false
	for _, item := range readyRes.Tasks {
		if item.TaskID == "T-002" && item.Ready {
			foundT2 = true
		}
	}
	if !foundT2 {
		t.Fatalf("expected T-002 in --ready list after T-001 DONE, got %+v", readyRes.Tasks)
	}

	// CANCELLED dep keeps downstream NOT ready.
	rCancel3 := masterReq
	rCancel3.Op = "task-update"
	rCancel3.Task = &TaskRequest{ID: "T-003", State: "CANCELLED", StateSet: true}
	if _, err := s.Do(rCancel3); err != nil {
		t.Fatal(err)
	}
	r4 := masterReq
	r4.Op = "task-create"
	r4.Task = &TaskRequest{Title: "Depends on cancelled", Deps: "T-003"}
	res4, err := s.Do(r4)
	if err != nil || res4.Task.Ready || len(res4.Task.WaitingDeps) != 1 || res4.Task.WaitingDeps[0] != "T-003" {
		t.Fatalf("expected T-004 waiting on cancelled T-003, got %+v err=%v", res4.Task, err)
	}

	// Tracker persists across SetMain handoff.
	var ver int64
	if err := s.db.QueryRow(`SELECT version FROM projects WHERE id=?`, p.Project).Scan(&ver); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetMain(p.Project, "@dev", ver); err != nil {
		t.Fatalf("SetMain failed: %v", err)
	}
	rTrkStill := trkReq
	rTrkStill.Op = "task-create"
	rTrkStill.Task = &TaskRequest{Title: "Post handoff tracker task"}
	if _, err := s.Do(rTrkStill); err != nil {
		t.Fatalf("tracker should persist across SetMain handoff: %v", err)
	}

	// Dashboard exposes Tasks without raw member UUIDs/IDs.
	dash, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(dash)
	var projA *DashboardProject
	for i := range dash {
		if dash[i].Project == p.Project {
			projA = &dash[i]
		}
	}
	if projA == nil || len(projA.Tasks) != 5 {
		t.Fatalf("expected 5 dashboard tasks in ProjA, got %+v", projA)
	}
	var devMemberID string
	_ = s.db.QueryRow(`SELECT id FROM members WHERE project=? AND alias='dev'`, p.Project).Scan(&devMemberID)
	if devMemberID != "" && strings.Contains(string(raw), devMemberID) {
		t.Fatalf("dashboard JSON leaked internal member ID %s", devMemberID)
	}
}

func TestTasksMailLinkageInheritanceAndSessionTakeoverHint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "link.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	p := taskTestMember(t, s, "create", "LinkProj", "codex", "11111111-1111-4111-8111-111111111111", "sec-m", "lead")
	taskTestMember(t, s, "join", p.Project, "claude", "22222222-2222-4222-8222-222222222222", "sec-d", "dev")
	taskTestMember(t, s, "join", p.Project, "codex", "33333333-3333-4333-8333-333333333333", "sec-n", "newbie")
	pOther := taskTestMember(t, s, "create", "OtherProj", "codex", "44444444-4444-4444-8444-444444444444", "sec-o", "other")

	masterReq := Request{Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "sec-m"}
	devReq := Request{Platform: "claude", Native: "22222222-2222-4222-8222-222222222222", Secret: "sec-d"}
	newReq := Request{Platform: "codex", Native: "33333333-3333-4333-8333-333333333333", Secret: "sec-n"}
	otherReq := Request{Platform: "codex", Native: "44444444-4444-4444-8444-444444444444", Secret: "sec-o"}

	// Create task in OtherProj.
	co := otherReq
	co.Op, co.Task = "task-create", &TaskRequest{ID: "OTHER-1", Title: "Other task"}
	if _, err := s.Do(co); err != nil {
		t.Fatal(err)
	}
	// Cross-project send --task rejected.
	rCross := masterReq
	rCross.Op, rCross.Target, rCross.ID, rCross.Route, rCross.Text, rCross.TaskID = "send", "@dev", taskReqID("11111111-1111-4111-8111-1111111111aa"), "center", "secret body", "OTHER-1"
	if _, err := s.Do(rCross); TaskErrorCode(err) != "task_not_found" {
		t.Fatalf("expected cross-project task_not_found, got %v", err)
	}

	// Create T-001 in LinkProj owned by @dev.
	ct := masterReq
	ct.Op, ct.Task = "task-create", &TaskRequest{Title: "Linked work", Owner: "@dev"}
	if _, err := s.Do(ct); err != nil {
		t.Fatal(err)
	}

	// Send message linked to T-001.
	reqID := taskReqID("22222222-2222-4222-8222-2222222222bb")
	sendReq := masterReq
	sendReq.Op, sendReq.Target, sendReq.ID, sendReq.Route, sendReq.MsgType, sendReq.Text, sendReq.TaskID = "send", "@dev", reqID, "center", "task", "SUPER_SECRET_BODY_DO_NOT_LEAK", "t-001"
	sent, err := s.Do(sendReq)
	if err != nil {
		t.Fatal(err)
	}
	// Resolve replay mismatch with different task_id rejected.
	resReplay := masterReq
	resReplay.Op, resReplay.Target, resReplay.ID, resReplay.Digest, resReplay.TaskID = "resolve", "@dev", reqID, "0000000000000000000000000000000000000000000000000000000000000000", "T-999"
	if _, err := s.Do(resReplay); err == nil || !strings.Contains(err.Error(), "different content") {
		t.Fatalf("expected resolve replay conflict on task_id mismatch, got %v", err)
	}

	// Dev acks without explicit TaskID => mail_work_state inherits T-001.
	ackReq := devReq
	ackReq.Op, ackReq.ID = "ack", sent.ID
	ackRes, err := s.Do(ackReq)
	if err != nil {
		t.Fatal(err)
	}
	if ackRes.WorkState == nil || ackRes.WorkState.TaskID != "T-001" {
		t.Fatalf("expected ack WorkState.TaskID=T-001, got %+v", ackRes.WorkState)
	}

	// task show returns linked mail metadata with ZERO body text.
	showReq := masterReq
	showReq.Op, showReq.Task = "task-show", &TaskRequest{ID: "T-001"}
	showRes, err := s.Do(showReq)
	if err != nil {
		t.Fatal(err)
	}
	if len(showRes.TaskMessages) != 1 || showRes.TaskMessages[0].MessageID != sent.ID {
		t.Fatalf("expected linked message metadata, got %+v", showRes.TaskMessages)
	}
	encoded, _ := json.Marshal(showRes)
	if strings.Contains(string(encoded), "SUPER_SECRET_BODY_DO_NOT_LEAK") {
		t.Fatal("task show leaked message body!")
	}

	// Authorize and execute session takeover from @dev -> @newbie.
	// Tasks table MUST NOT be auto-mutated; bundle MUST report unsettled_task_ids=["T-001"].
	authReq := masterReq
	authReq.Op, authReq.Alias, authReq.Target, authReq.Reason = "session-takeover-authorize", "@dev", "@newbie", "test"
	if _, err := s.Do(authReq); err != nil {
		t.Fatal(err)
	}
	tkReq := newReq
	tkReq.Op, tkReq.Target = "session-takeover", "@dev"
	tkRes, err := s.Do(tkReq)
	if err != nil {
		t.Fatal(err)
	}
	if tkRes.SessionTakeover == nil || len(tkRes.SessionTakeover.UnsettledTaskIDs) != 1 || tkRes.SessionTakeover.UnsettledTaskIDs[0] != "T-001" {
		t.Fatalf("expected UnsettledTaskIDs=[T-001], got %+v", tkRes.SessionTakeover)
	}
	if len(tkRes.SessionTakeover.Tasks) != 1 || tkRes.SessionTakeover.Tasks[0].TaskID != "T-001" {
		t.Fatalf("expected transferred message task_id=T-001, got %+v", tkRes.SessionTakeover.Tasks)
	}
	// Task owner remains @dev (marked departed) until master reassigns.
	showAfter, err := s.Do(showReq)
	if err != nil {
		t.Fatal(err)
	}
	if showAfter.Task.OwnerAlias != "dev" || !showAfter.Task.OwnerDeparted {
		t.Fatalf("expected task owner to stay departed @dev until master reassigns, got %+v", showAfter.Task)
	}
	_ = pOther
}

func TestClaudeAckTimeoutUnknownAwaitingCountAndDashboardSplit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "smooth-opt.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	p := taskTestMember(t, s, "create", "OptProj", "codex", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1", "sec-m", "lead")
	taskTestMember(t, s, "join", p.Project, "claude", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb2", "sec-c", "cl")
	taskTestMember(t, s, "join", p.Project, "antigravity", "cccccccc-cccc-4ccc-8ccc-ccccccccccc3", "sec-a", "ag")
	if _, err := s.db.Exec(`UPDATE members SET state='READY' WHERE project=?`, p.Project); err != nil {
		t.Fatal(err)
	}

	var clID, leadID, agID string
	_ = s.db.QueryRow(`SELECT id FROM members WHERE project=? AND alias='cl'`, p.Project).Scan(&clID)
	_ = s.db.QueryRow(`SELECT id FROM members WHERE project=? AND alias='lead'`, p.Project).Scan(&leadID)
	_ = s.db.QueryRow(`SELECT id FROM members WHERE project=? AND alias='ag'`, p.Project).Scan(&agID)

	now := time.Now().Unix()
	insertMsg := func(id string, seq int, target, route, state, reason string, unknownAt int64) {
		t.Helper()
		_, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,text,state,created_at,updated_at,unknown_reason,unknown_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, p.Project, seq, leadID, target, fmt.Sprintf("%d-%s", now, id), "@"+target, route, "body", state, now-300, now-200, reason, unknownAt)
		if err != nil {
			t.Fatal(err)
		}
	}

	// 1 recent ACK_TIMEOUT, 1 historical (>24h) ACK_TIMEOUT, 1 non-ACK_TIMEOUT UNKNOWN
	insertMsg("11111111-1111-4111-8111-111111111001", 1, clID, "center", "UNKNOWN", "ACK_TIMEOUT", now-120)
	insertMsg("11111111-1111-4111-8111-111111111002", 2, clID, "center", "UNKNOWN", "ACK_TIMEOUT", now-90000)
	insertMsg("11111111-1111-4111-8111-111111111003", 3, clID, "center", "UNKNOWN", "SERVICE_RESTART", now-60)

	info, err := s.ClaudeAckTimeoutUnknown(p.Project, clID, now)
	if err != nil {
		t.Fatal(err)
	}
	if info.Count != 1 || info.OldestID != "11111111-1111-4111-8111-111111111001" {
		t.Fatalf("unexpected ClaudeAckTimeoutUnknown: %+v", info)
	}

	// When a center message is currently in-flight (ATTEMPTED), suppress reminder.
	insertMsg("11111111-1111-4111-8111-111111111004", 4, clID, "center", "ATTEMPTED", "", 0)
	infoBlocked, err := s.ClaudeAckTimeoutUnknown(p.Project, clID, now)
	if err != nil || infoBlocked.Count != 0 {
		t.Fatalf("expected 0 when ATTEMPTED exists, got %+v err=%v", infoBlocked, err)
	}
	_, _ = s.db.Exec(`DELETE FROM mail_messages WHERE id='11111111-1111-4111-8111-111111111004'`)

	// Dashboard splits active (2: seq 1 + seq 3) vs historical (1: seq 2).
	dash, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(dash) != 1 || dash[0].Unknown != 3 || dash[0].UnknownActive != 2 || dash[0].UnknownHistorical != 1 {
		t.Fatalf("unexpected dashboard unknown split: %+v", dash)
	}

	// ack returns AwaitingConsumption count.
	ackRes, err := s.Do(Request{Op: "ack", Platform: "claude", Native: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb2", Secret: "sec-c", ID: "11111111-1111-4111-8111-111111111001"})
	if err != nil {
		t.Fatal(err)
	}
	if ackRes.AwaitingConsumption != 1 {
		t.Fatalf("expected ack AwaitingConsumption=1, got %d", ackRes.AwaitingConsumption)
	}

	// PullAGY returns AwaitingConsumption count on EMPTY.
	for i := 0; i < 5; i++ {
		mid := fmt.Sprintf("22222222-2222-4222-8222-22222222200%d", i)
		insertMsg(mid, 10+i, agID, "agy_sidecar", "ACKED", "", 0)
	}
	pullRes, err := s.PullAGY(Request{Op: "pull", Platform: "antigravity", Native: "cccccccc-cccc-4ccc-8ccc-ccccccccccc3", Secret: "sec-a"})
	if err != nil {
		t.Fatal(err)
	}
	if pullRes.State != "EMPTY" || pullRes.AwaitingConsumption != 5 {
		t.Fatalf("expected PullAGY EMPTY with AwaitingConsumption=5, got %+v", pullRes)
	}
}

func TestGroupLeadTaskPermissionsAndDashboard(t *testing.T) {
	path := filepath.Join(t.TempDir(), "group-tasks.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	p := taskTestMember(t, s, "create", "GrpTaskProj", "codex", "11111111-1111-4111-8111-111111111101", "sec-m", "master")
	taskTestMember(t, s, "join", p.Project, "claude", "22222222-2222-4222-8222-222222222101", "sec-l1", "lead1")
	taskTestMember(t, s, "join", p.Project, "claude", "22222222-2222-4222-8222-222222222102", "sec-d1", "dev1")
	taskTestMember(t, s, "join", p.Project, "codex", "22222222-2222-4222-8222-222222222103", "sec-d2", "dev2")
	taskTestMember(t, s, "join", p.Project, "claude", "22222222-2222-4222-8222-222222222104", "sec-trk", "trk")

	mReq := Request{Platform: "codex", Native: "11111111-1111-4111-8111-111111111101", Secret: "sec-m"}
	l1Req := Request{Platform: "claude", Native: "22222222-2222-4222-8222-222222222101", Secret: "sec-l1"}
	d1Req := Request{Platform: "claude", Native: "22222222-2222-4222-8222-222222222102", Secret: "sec-d1"}
	d2Req := Request{Platform: "codex", Native: "22222222-2222-4222-8222-222222222103", Secret: "sec-d2"}
	trkReq := Request{Platform: "claude", Native: "22222222-2222-4222-8222-222222222104", Secret: "sec-trk"}

	// Create two groups: g1 (lead1 + dev1) and g2 (dev2).
	if _, err := s.Do(Request{Op: "group-create", Platform: mReq.Platform, Native: mReq.Native, Secret: mReq.Secret, GroupID: "g1", GroupName: "组一", Target: "@lead1", MemberAliases: "@lead1,@dev1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "group-create", Platform: mReq.Platform, Native: mReq.Native, Secret: mReq.Secret, GroupID: "g2", GroupName: "组二", MemberAliases: "@dev2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "task-tracker", Platform: mReq.Platform, Native: mReq.Native, Secret: mReq.Secret, Target: "@trk", Task: &TaskRequest{Enabled: true}}); err != nil {
		t.Fatal(err)
	}

	// Lead1 creates task without specifying --group => forced into g1.
	c1 := l1Req
	c1.Op, c1.Task = "task-create", &TaskRequest{Title: "G1 task", Owner: "@dev1", Reviewer: "@dev2"} // cross-group reviewer allowed
	res1, err := s.Do(c1)
	if err != nil || res1.Task == nil || res1.Task.GroupID != "g1" {
		t.Fatalf("expected lead1 task forced into g1 with cross-group reviewer, got %+v err=%v", res1.Task, err)
	}

	// Lead1 cannot create task in g2 or top-level (none).
	for _, gid := range []string{"g2", "none"} {
		bad := l1Req
		bad.Op, bad.Task = "task-create", &TaskRequest{Title: "Bad group", GroupID: gid}
		if _, err := s.Do(bad); TaskErrorCode(err) != "task_unauthorized" {
			t.Fatalf("expected task_unauthorized for lead1 group=%s, got %v", gid, err)
		}
	}
	// Lead1 cannot assign owner outside g1 or set owner==reviewer.
	badOwn := l1Req
	badOwn.Op, badOwn.Task = "task-create", &TaskRequest{Title: "Out owner", Owner: "@dev2"}
	if _, err := s.Do(badOwn); TaskErrorCode(err) != "task_unauthorized" {
		t.Fatalf("expected task_unauthorized for out-of-group owner, got %v", err)
	}
	badSelf := l1Req
	badSelf.Op, badSelf.Task = "task-create", &TaskRequest{Title: "Self rev", Owner: "@dev1", Reviewer: "@dev1"}
	if _, err := s.Do(badSelf); TaskErrorCode(err) != "task_self_accept" {
		t.Fatalf("expected task_self_accept for lead1 owner==reviewer, got %v", err)
	}

	// Tracker must validate group existence.
	badTrk := trkReq
	badTrk.Op, badTrk.Task = "task-create", &TaskRequest{Title: "Missing group", GroupID: "missing"}
	if _, err := s.Do(badTrk); GroupErrorCode(err) != "group_not_found" {
		t.Fatalf("expected group_not_found for tracker missing group, got %v", err)
	}

	// Master creates top-level task (no reviewer) and g2 task.
	ct := mReq
	ct.Op, ct.Task = "task-create", &TaskRequest{Title: "Top task"}
	resTop, err := s.Do(ct)
	if err != nil || resTop.Task.GroupID != "" {
		t.Fatalf("expected top task created, got %+v err=%v", resTop.Task, err)
	}
	cg2 := mReq
	cg2.Op, cg2.Task = "task-create", &TaskRequest{Title: "G2 task", GroupID: "g2", Owner: "@dev2"}
	resG2, err := s.Do(cg2)
	if err != nil || resG2.Task.GroupID != "g2" {
		t.Fatalf("expected g2 task created, got %+v err=%v", resG2.Task, err)
	}

	// Lead1 cannot change task.group_id on g1 task, nor touch g2/top task.
	chgGrp := l1Req
	chgGrp.Op, chgGrp.Task = "task-update", &TaskRequest{ID: res1.Task.TaskID, GroupID: "g2", GroupIDSet: true}
	if _, err := s.Do(chgGrp); TaskErrorCode(err) != "task_unauthorized" {
		t.Fatalf("expected task_unauthorized when lead1 changes group_id, got %v", err)
	}
	crossUpd := l1Req
	crossUpd.Op, crossUpd.Task = "task-update", &TaskRequest{ID: resG2.Task.TaskID, Summary: "nope", SummarySet: true}
	if _, err := s.Do(crossUpd); TaskErrorCode(err) != "task_unauthorized" {
		t.Fatalf("expected task_unauthorized for lead1 updating g2 task, got %v", err)
	}

	// Lead1 can clear reviewer & reassign owner within g1, then accept when IN_REVIEW (not self).
	clrRev := l1Req
	clrRev.Op, clrRev.Task = "task-update", &TaskRequest{ID: res1.Task.TaskID, Reviewer: "", ReviewerSet: true}
	if _, err := s.Do(clrRev); err != nil {
		t.Fatalf("lead1 failed clearing reviewer: %v", err)
	}
	revState := d1Req
	revState.Op, revState.Task = "task-update", &TaskRequest{ID: res1.Task.TaskID, State: "IN_REVIEW", StateSet: true}
	if _, err := s.Do(revState); err != nil {
		t.Fatalf("dev1 failed moving to IN_REVIEW: %v", err)
	}
	// Top-level task without reviewer cannot be accepted by lead1.
	topRev := mReq
	topRev.Op, topRev.Task = "task-update", &TaskRequest{ID: resTop.Task.TaskID, State: "IN_REVIEW", StateSet: true}
	if _, err := s.Do(topRev); err != nil {
		t.Fatal(err)
	}
	badTopAcc := l1Req
	badTopAcc.Op, badTopAcc.Task = "task-accept", &TaskRequest{ID: resTop.Task.TaskID, Decision: "pass"}
	if _, err := s.Do(badTopAcc); TaskErrorCode(err) != "task_unauthorized" {
		t.Fatalf("expected task_unauthorized for lead1 accepting top-level task, got %v", err)
	}
	// Lead1 can accept g1 task with no explicit reviewer since owner=dev1 != lead1.
	okAcc := l1Req
	okAcc.Op, okAcc.Task = "task-accept", &TaskRequest{ID: res1.Task.TaskID, Decision: "pass"}
	if _, err := s.Do(okAcc); err != nil {
		t.Fatalf("expected lead1 to accept g1 task without reviewer, got %v", err)
	}
	// Lead1 cannot reopen terminal DONE task.
	reopen := l1Req
	reopen.Op, reopen.Task = "task-update", &TaskRequest{ID: res1.Task.TaskID, State: "IN_PROGRESS", StateSet: true}
	if _, err := s.Do(reopen); TaskErrorCode(err) != "task_terminal_state" {
		t.Fatalf("expected task_terminal_state for lead1 reopening DONE, got %v", err)
	}

	// Lead1 receives TaskSummary on whoami; ordinary non-lead dev2 without review duties gets nil.
	l1Who, err := s.Do(Request{Op: "whoami", Platform: l1Req.Platform, Native: l1Req.Native, Secret: l1Req.Secret})
	if err != nil || l1Who.TaskSummary == nil || l1Who.TaskSummary.Total != 3 {
		t.Fatalf("expected lead1 TaskSummary total=3, got %+v err=%v", l1Who.TaskSummary, err)
	}
	d2Who, err := s.Do(Request{Op: "whoami", Platform: d2Req.Platform, Native: d2Req.Native, Secret: d2Req.Secret})
	if err != nil || d2Who.TaskSummary != nil {
		t.Fatalf("expected ordinary member TaskSummary nil, got %+v err=%v", d2Who.TaskSummary, err)
	}

	// task-list --group g2 and --group none.
	lg2, err := s.Do(Request{Op: "task-list", Platform: mReq.Platform, Native: mReq.Native, Secret: mReq.Secret, Task: &TaskRequest{GroupID: "g2"}})
	if err != nil || len(lg2.Tasks) != 1 || lg2.Tasks[0].TaskID != resG2.Task.TaskID {
		t.Fatalf("unexpected g2 task list: %+v err=%v", lg2.Tasks, err)
	}
	lNone, err := s.Do(Request{Op: "task-list", Platform: mReq.Platform, Native: mReq.Native, Secret: mReq.Secret, Task: &TaskRequest{GroupID: "none"}})
	if err != nil || len(lNone.Tasks) != 1 || lNone.Tasks[0].TaskID != resTop.Task.TaskID {
		t.Fatalf("unexpected top-level task list: %+v err=%v", lNone.Tasks, err)
	}

	// Lead1 can cancel an open g1 task.
	c1b := l1Req
	c1b.Op, c1b.Task = "task-create", &TaskRequest{Title: "G1 cancel me"}
	res1b, err := s.Do(c1b)
	if err != nil {
		t.Fatal(err)
	}
	can1b := l1Req
	can1b.Op, can1b.Task = "task-update", &TaskRequest{ID: res1b.Task.TaskID, State: "CANCELLED", StateSet: true}
	if _, err := s.Do(can1b); err != nil {
		t.Fatalf("lead1 failed cancelling g1 task: %v", err)
	}

	// Dashboard exposes ActiveTaskCount on g2 (=1) and g1 (=0 because DONE/CANCELLED) and GroupID on tasks.
	dash, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(dash) != 1 || len(dash[0].Groups) != 2 {
		t.Fatalf("unexpected dashboard groups: %+v", dash)
	}
	activeByG := map[string]int64{}
	for _, g := range dash[0].Groups {
		activeByG[g.GroupID] = g.ActiveTaskCount
	}
	if activeByG["g1"] != 0 || activeByG["g2"] != 1 {
		t.Fatalf("expected active tasks g1=0 g2=1, got %+v", activeByG)
	}

	// Disbanding g2 moves its open task to top-level (group_id='').
	if _, err := s.Do(Request{Op: "group-disband", Platform: mReq.Platform, Native: mReq.Native, Secret: mReq.Secret, GroupID: "g2"}); err != nil {
		t.Fatalf("group-disband g2 failed: %v", err)
	}
	showG2, err := s.Do(Request{Op: "task-show", Platform: mReq.Platform, Native: mReq.Native, Secret: mReq.Secret, Task: &TaskRequest{ID: resG2.Task.TaskID}})
	if err != nil || showG2.Task.GroupID != "" {
		t.Fatalf("expected disbanded g2 task moved to top-level, got %+v err=%v", showG2.Task, err)
	}

	// Legacy fallback: ReadDashboard succeeds on a tasks table without group_id column.
	legPath := filepath.Join(t.TempDir(), "legacy-tasks.db")
	ls, err := Open(legPath)
	if err != nil {
		t.Fatal(err)
	}
	lp := taskTestMember(t, ls, "create", "LegProj", "codex", "33333333-3333-4333-8333-333333333101", "sec-lm", "lead")
	_, err = ls.Do(Request{Op: "task-create", Platform: "codex", Native: "33333333-3333-4333-8333-333333333101", Secret: "sec-lm", Task: &TaskRequest{Title: "Old task"}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ls.db.Exec(`DROP INDEX IF EXISTS tasks_project_group`)
	if _, err := ls.db.Exec(`ALTER TABLE tasks DROP COLUMN group_id`); err != nil {
		t.Fatalf("drop group_id failed: %v", err)
	}
	_ = ls.Close()
	legDash, err := ReadDashboard(context.Background(), legPath)
	if err != nil || len(legDash) != 1 || legDash[0].Project != lp.Project || len(legDash[0].Tasks) != 1 {
		t.Fatalf("legacy ReadDashboard without tasks.group_id failed: %+v err=%v", legDash, err)
	}
}
