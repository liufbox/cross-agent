package team

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadDashboardAggregatesWithoutPrivateFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dashboard.db")
	s := healthTestStore(t, path)
	defer s.Close()
	healthAddProject(t, s, "p1", "Project One", "a")
	healthAddProject(t, s, "p2", "Empty Project", "")
	healthAddMember(t, s, "a", "p1", "READY")
	healthAddMember(t, s, "b", "p1", "PENDING")
	// This member belongs to another project and must not appear in p1.
	healthAddMember(t, s, "c", "p2", "PENDING")
	now := time.Now().Unix()
	if _, err := s.db.Exec(`INSERT INTO mail_stats(project,sent,consumed,center,native) VALUES('p1',7,3,4,3)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO member_mail_stats(project,member_id,sent,consumed,center,native) VALUES('p1','a',5,1,2,3),('p1','b',2,2,2,0)`); err != nil {
		t.Fatal(err)
	}
	healthAddMessage(t, s, "p1", "queued", "a", "b", "center", "QUEUED", now-150, 0, 0)
	healthAddMessage(t, s, "p1", "unknown", "a", "b", "center", "UNKNOWN", now-90, 0, 0)
	healthAddMessage(t, s, "p1", "closed", "a", "b", "center", "CLOSED_UNKNOWN", now-40, 0, 0)
	healthAddMessage(t, s, "p1", "delivered", "a", "b", "center", "CLAIMED", now-30, now+100, 0)
	healthAddMessage(t, s, "p1", "unconfirmed", "a", "b", "center", "ATTEMPTED", now-125, now-1, 0)
	healthAddMessage(t, s, "p1", "acked", "a", "b", "center", "ACKED", now-15, 0, 0)
	healthAddMessage(t, s, "p1", "legacy-consumed", "a", "b", "center", "CONSUMED", now-5, 0, 0)
	healthAddMessage(t, s, "p1", "consumed", "b", "a", "center", "ACKED", now-200, 0, now-10)
	if _, err := s.db.Exec(`UPDATE mail_messages SET expires_at=? WHERE id='consumed'`, now+int64(mailRequestTTL.Seconds())+300-10); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET updated_at=? WHERE id='consumed'`, now-10); err != nil {
		t.Fatal(err)
	}

	projects, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 2 || projects[0].Project != "p1" || projects[1].Project != "p2" {
		t.Fatalf("unexpected projects: %+v", projects)
	}
	p := projects[0]
	if p.Sent != 7 || p.Consumed != 3 || p.Center != 4 || p.Native != 3 || p.Pending != 5 || p.Queued != 1 || p.Unknown != 1 || p.Stalled != 1 || p.Unconfirmed != 1 {
		t.Fatalf("unexpected project counters: %+v", p)
	}
	if len(p.Members) != 2 || p.Members[0].Alias != "a" || !p.Members[0].Main || p.Members[1].Alias != "b" || p.Members[1].State != "PENDING" {
		t.Fatalf("unexpected member rows: %+v", p.Members)
	}
	a, b := p.Members[0], p.Members[1]
	if a.Sent != 5 || a.Consumed != 1 || a.Center != 2 || a.Native != 3 || a.Pending != 0 || a.LastActivity != now-10 {
		t.Fatalf("unexpected sender member counters/activity: %+v", a)
	}
	if b.Sent != 2 || b.Consumed != 2 || b.Pending != 5 || b.Unknown != 1 || b.Queued != 1 || b.Stalled != 1 || b.Unconfirmed != 1 || b.LastActivity != now-15 {
		t.Fatalf("unexpected receiver member counters/activity: %+v", b)
	}
	if len(b.Anomalies) != 3 || len(a.Anomalies) != 0 {
		t.Fatalf("per-member anomaly summaries are missing or misrouted: a=%+v b=%+v", a.Anomalies, b.Anomalies)
	}
	stages := map[string]AnomalySummary{}
	for _, anomaly := range b.Anomalies {
		stages[anomaly.Stage] = anomaly
	}
	if stages["QUEUED"].Recent != 1 || stages["UNKNOWN"].Undated != 1 || stages["ATTEMPTED"].Recent != 1 {
		t.Fatalf("unexpected dashboard anomaly timing buckets: %+v", stages)
	}
	if projects[1].Members == nil || len(projects[1].Members) != 1 || projects[1].Pending != 0 {
		t.Fatalf("empty project members should be a non-null array: %+v", projects[1])
	}
	encoded, err := json.Marshal(projects)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"native-a", "peer-a", "secret-a", "business body", "digest", "sender_id", "target_id"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("dashboard leaked private field %q: %s", private, encoded)
		}
	}
}

func TestReadDashboardReadOnlyAndCanceled(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	if _, err := ReadDashboard(context.Background(), missing); err == nil {
		t.Fatal("expected missing database error")
	}
	if _, err := ReadDashboard(context.Background(), missing); err == nil {
		t.Fatal("missing database was created")
	}
	path := filepath.Join(t.TempDir(), "dashboard-cancel.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "p", "Project", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadDashboard(ctx, path); err == nil {
		t.Fatal("canceled context was ignored")
	}
}

func TestReadDashboardWithNamesOnlyResolvesReadyUUIDMembers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dashboard-names.db")
	s := healthTestStore(t, path)
	defer s.Close()
	healthAddProject(t, s, "p", "Project", "ready")
	healthAddProject(t, s, "q", "Other project", "other")
	healthAddMember(t, s, "ready", "p", "READY")
	healthAddMember(t, s, "agy-ready", "p", "READY")
	healthAddMember(t, s, "handoff", "p", "READY")
	healthAddMember(t, s, "pending", "p", "PENDING")
	healthAddMember(t, s, "invalid", "p", "READY")
	healthAddMember(t, s, "other", "q", "READY")
	healthAddMember(t, s, "old", "q", "READY")
	readyID := "11111111-2222-4333-8444-abcdefabcdef"
	agyNative := "55555555-2222-4333-8444-abcdefabcdef"
	handoffID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	pendingID := "22222222-2222-4333-8444-abcdefabcdef"
	otherID := "33333333-2222-4333-8444-abcdefabcdef"
	oldID := "44444444-2222-4333-8444-abcdefabcdef"
	for _, update := range []struct{ id, native, peer, alias string }{
		{"ready", readyID, "private-peer-ready", "shared"},
		{"agy-ready", agyNative, "private-peer-agy", "agy"},
		{"handoff", handoffID, "private-peer-handoff", "handoff"},
		{"pending", pendingID, "private-peer-pending", "pending"},
		{"invalid", "not-a-uuid", "private-peer-invalid", "invalid"},
		{"other", otherID, "private-peer-other", "shared"},
		{"old", oldID, "private-peer-old", "old"},
	} {
		if _, err := s.db.Exec(`UPDATE members SET native=?,peer=?,alias=? WHERE id=?`, update.native, update.peer, update.alias, update.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE members SET platform='antigravity',role='研究员：执行 | 内部' WHERE id='agy-ready'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO member_exits(member_id,project,state,started_at) VALUES('handoff','p','HANDOFF',1),('old','q','LEFT',2)`); err != nil {
		t.Fatal(err)
	}
	var called []DashboardNameTarget
	projects, err := ReadDashboardWithNames(context.Background(), path, func(targets []DashboardNameTarget) map[DashboardNameTarget]DashboardSessionName {
		called = append(called, targets...)
		names := make(map[DashboardNameTarget]DashboardSessionName)
		for _, target := range targets {
			title := map[string]string{readyID: "Project P title", handoffID: "Handoff title", otherID: "Project Q title"}[target.Native]
			source := "codex"
			if target.Platform == "antigravity" {
				title, source = "AGY title", "agy_manual"
			}
			names[target] = DashboardSessionName{Name: title, Source: source}
		}
		return names
	})
	if err != nil {
		t.Fatal(err)
	}
	gotTargets := make(map[string]DashboardNameTarget, len(called))
	for _, target := range called {
		gotTargets[target.Native] = target
	}
	if len(gotTargets) != 4 || gotTargets[readyID] != (DashboardNameTarget{Platform: "codex", Native: readyID, Peer: "private-peer-ready"}) || gotTargets[handoffID] != (DashboardNameTarget{Platform: "codex", Native: handoffID, Peer: "private-peer-handoff"}) || gotTargets[otherID] != (DashboardNameTarget{Platform: "codex", Native: otherID, Peer: "private-peer-other"}) {
		t.Fatalf("resolver called for wrong identities: %v", called)
	}
	agyTarget := gotTargets[agyNative]
	if agyTarget.Project != "p" || agyTarget.MemberID != "agy-ready" || agyTarget.Role != "研究员：执行 | 内部" || agyTarget.Platform != "antigravity" {
		t.Fatalf("formal AGY resolver identity incomplete: %+v", agyTarget)
	}
	if _, ok := gotTargets[pendingID]; ok {
		t.Fatalf("pending member was resolved despite valid UUID: %v", called)
	}
	if _, ok := gotTargets[oldID]; ok {
		t.Fatalf("exited binding was resolved: %v", called)
	}
	for _, target := range called {
		if target.Native == "not-a-uuid" {
			t.Fatalf("READY member with invalid native ID was resolved: %v", called)
		}
	}
	encoded, err := json.Marshal(projects)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{readyID, agyNative, handoffID, pendingID, otherID, oldID, "private-peer-ready", "private-peer-agy", "private-peer-handoff", "private-peer-pending", "private-peer-invalid", "private-peer-other", "private-peer-old", "agy-ready"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("dashboard exposed private identity %q: %s", secret, encoded)
		}
	}
	byProject := make(map[string]map[string]DashboardMember, len(projects))
	for _, project := range projects {
		byProject[project.Project] = make(map[string]DashboardMember, len(project.Members))
		for _, member := range project.Members {
			byProject[project.Project][member.Alias] = member
		}
	}
	if byProject["p"]["shared"].SessionName != "Project P title" || byProject["p"]["handoff"].SessionName != "Handoff title" || byProject["p"]["agy"].SessionName != "AGY title" || byProject["p"]["agy"].NameSource != "agy_manual" || byProject["p"]["pending"].SessionName != "" || byProject["p"]["invalid"].SessionName != "" {
		t.Fatalf("unexpected first project title projection: %+v", byProject["p"])
	}
	if byProject["q"]["shared"].SessionName != "Project Q title" || byProject["q"]["old"].Alias != "" {
		t.Fatalf("title reused across project bindings or exited binding retained: %+v", byProject["q"])
	}
	if byProject["p"]["shared"].SessionName == byProject["q"]["shared"].SessionName {
		t.Fatalf("same alias reused the other project's title: p=%+v q=%+v", byProject["p"]["shared"], byProject["q"]["shared"])
	}
}

func TestDashboardLifecycleProjectionAndOldDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "team.db")
	s := healthTestStore(t, path)
	defer s.Close()
	healthAddProject(t, s, "alpha", "A", "lead")
	healthAddProject(t, s, "beta", "B", "")
	for _, alias := range []string{"lead", "handoff", "retired"} {
		healthAddMember(t, s, alias, "alpha", "READY")
	}
	healthAddMember(t, s, "withdrawn", "alpha", "PENDING")
	_, err := s.db.Exec(`
INSERT INTO member_exits(member_id,project,state,started_at) VALUES
 ('handoff','alpha','HANDOFF',1),('retired','alpha','LEFT',1),('withdrawn','alpha','WITHDRAWN',1);
INSERT INTO member_events(project,member_id,kind,alias,at,version,confirmed_at) VALUES
 ('alpha','lead','JOINED','lead',100,1,101),('alpha','handoff','HANDOFF','handoff',102,2,0),('alpha','retired','LEFT','retired',103,3,0);`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		p, err := ReadDashboard(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		if len(p) != 2 || len(p[0].Members) != 2 || !p[0].Members[0].Handoff || p[0].Members[1].Handoff || p[0].PendingEvents != 2 || len(p[0].Events) != 3 || p[0].Events[0].Kind != "LEFT" || p[1].PendingEvents != 0 || len(p[1].Events) > 0 {
			t.Fatalf("incorrect lifecycle view: %+v", p)
		}
	}
	h, err := ReadHealth(context.Background(), path, time.Now())
	if err != nil || h[0].Ready != 1 || h[0].Joining != 0 || h[0].Handoff != 1 {
		t.Fatalf("incorrect health counts %v %v", h, err)
	}
	// Simulate the schema available before the first lifecycle-aware startup.
	if _, err = s.db.Exec("DROP TABLE member_events; DROP TABLE member_exits"); err != nil {
		t.Fatal(err)
	}
	p, err := ReadDashboard(context.Background(), path)
	if err != nil || len(p[0].Members) != 4 || p[0].PendingEvents != 0 {
		t.Fatalf("legacy snapshot: %v %v", p, err)
	}
	h, err = ReadHealth(context.Background(), path, time.Now())
	if err != nil || h[0].Ready != 3 || h[0].Joining != 1 || h[0].Handoff != 0 {
		t.Fatalf("legacy health: %v %v", h, err)
	}
}

func TestDashboardRoleProjectionAndLegacyTimestampColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "roles.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "alpha", "A", "lead")
	for _, member := range []struct{ id, state string }{
		{"lead", "READY"}, {"explicit", "READY"}, {"old", "READY"}, {"recent", "READY"}, {"handoff", "READY"}, {"pending", "PENDING"},
	} {
		healthAddMember(t, s, member.id, "alpha", member.state)
	}
	now := time.Now().Unix()
	if _, err := s.db.Exec(`UPDATE members SET role='',role_updated_at=? WHERE id='lead'`, now-120); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE members SET role='writer' WHERE id='explicit';
UPDATE members SET role='待分配',role_updated_at=0 WHERE id='old';
UPDATE members SET role='待分配',role_updated_at=? WHERE id='recent';
	UPDATE members SET role='待分配',role_updated_at=0 WHERE id='handoff';`, now-60); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO member_exits(member_id,project,state,started_at) VALUES('handoff','alpha','HANDOFF',1)`); err != nil {
		t.Fatal(err)
	}
	projects, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]DashboardMember{}
	for _, member := range projects[0].Members {
		got[member.Alias] = member
	}
	if got["lead"].Role != mainDefaultRole || got["lead"].RoleSource != "main_default" || got["lead"].RoleReminder || got["lead"].RoleUpdatedAt != 0 {
		t.Fatalf("main role projection: %+v", got["lead"])
	}
	var retainedMainRoleAt int64
	if err := s.db.QueryRow(`SELECT role_updated_at FROM members WHERE id='lead'`).Scan(&retainedMainRoleAt); err != nil || retainedMainRoleAt != now-120 {
		t.Fatalf("dashboard modified main role timer: %d, %v", retainedMainRoleAt, err)
	}
	if got["explicit"].Role != "writer" || got["explicit"].RoleSource != "explicit" || got["explicit"].RoleReminder {
		t.Fatalf("explicit role projection: %+v", got["explicit"])
	}
	if got["old"].Role != unassignedRole || got["old"].RoleSource != "unassigned" || !got["old"].RoleReminder || got["old"].RoleUpdatedAt != 0 {
		t.Fatalf("old unassigned projection: %+v", got["old"])
	}
	if got["recent"].RoleReminder || got["recent"].RoleUpdatedAt != now-60 || got["handoff"].RoleReminder {
		t.Fatalf("recent or handoff reminder: expected=%d recent=%+v handoff=%+v", now-60, got["recent"], got["handoff"])
	}
	health, err := ReadHealth(context.Background(), path, time.Unix(now, 0))
	if err != nil || health[0].RoleReminders != 1 {
		t.Fatalf("health role reminders: %+v err=%v", health, err)
	}
	if _, err := s.db.Exec(`ALTER TABLE members DROP COLUMN role_updated_at`); err != nil {
		t.Fatal(err)
	}
	projects, err = ReadDashboard(context.Background(), path)
	if err != nil || projects[0].Members[0].RoleUpdatedAt != 0 {
		t.Fatalf("legacy dashboard role timestamp: %+v err=%v", projects, err)
	}
	health, err = ReadHealth(context.Background(), path, time.Unix(now, 0))
	if err != nil || health[0].RoleReminders != 2 {
		t.Fatalf("legacy health role reminders: %+v err=%v", health, err)
	}
}

func TestDashboardAggregateQueryPlansUseMailIndexes(t *testing.T) {
	s := healthTestStore(t, filepath.Join(t.TempDir(), "dashboard-plans.db"))
	now := time.Now().Unix()
	cutoff := now - int64((2 * time.Hour).Seconds())
	receiptMin := cutoff + int64(mailRequestTTL.Seconds()) + 300
	receiptMax := now + int64(mailRequestTTL.Seconds()) + 300
	checks := []struct {
		name  string
		sql   string
		args  []any
		index string
	}{
		{"project active aggregate", dashboardProjectActiveSQL, []any{now - 120, now, "p"}, "mail_status_active"},
		{"member active aggregate", strings.ReplaceAll(dashboardMemberActiveSQL, "{{recent_ack_timeouts}}", "CASE WHEN state='UNKNOWN' AND unknown_reason='ACK_TIMEOUT' AND unknown_at>0 AND unknown_at>=? THEN 1 ELSE 0 END"), []any{now - 120, now, now - 86400, "p"}, "mail_status_active"},
		{"health active aggregate", healthActiveCountsSQL, []any{now - 120, now, "p"}, "mail_status_active"},
		{"bounded activity aggregate", dashboardActivitySQL, []any{cutoff, now, receiptMin, receiptMax, cutoff, now, cutoff, now, receiptMin, receiptMax, cutoff, now}, "mail_status_active"},
		{"bounded communications aggregate", strings.ReplaceAll(dashboardCommunicationsSQL, "{{duplicate_acks}}", "0"), []any{now - 300, now - 300, "p", now - int64((24 * time.Hour).Seconds()), now}, "mail_project_created"},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+check.sql, check.args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var details strings.Builder
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				details.WriteString(detail)
				details.WriteByte('\n')
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(details.String(), check.index) {
				t.Fatalf("query plan did not use %s:\n%s", check.index, details.String())
			}
			if check.name == "bounded activity aggregate" && !strings.Contains(details.String(), "mail_expiry") {
				t.Fatalf("activity query did not use receipt expiry index:\n%s", details.String())
			}
		})
	}
}

func TestDashboardCommunicationsDirectionMetricsAndLegacySchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dashboard-communications.db")
	s := healthTestStore(t, path)
	defer s.Close()
	healthAddProject(t, s, "p", "Project", "a")
	healthAddProject(t, s, "other", "Other", "x")
	for _, id := range []string{"a", "b", "c", "d"} {
		healthAddMember(t, s, id, "p", "READY")
	}
	healthAddMember(t, s, "x", "other", "READY")
	// Use clear aliases for direction checks; one recipient belongs to Claude.
	if _, err := s.db.Exec(`UPDATE members SET platform='claude' WHERE id IN ('c','d','x')`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	healthAddMessage(t, s, "p", "center-unknown-acked", "a", "c", "center", "ACKED", now-40, 0, 0)
	healthAddMessage(t, s, "p", "native-unknown-open", "a", "b", "native", "UNKNOWN", now-30, 0, 0)
	healthAddMessage(t, s, "p", "native-old-window", "a", "b", "native", "ACKED", now-20, 0, 0)
	healthAddMessage(t, s, "p", "codex-native-acked", "b", "a", "native", "ACKED", now-60, 0, 0)
	healthAddMessage(t, s, "p", "claude-direct-consumed", "c", "d", "native", "ACKED", now-15, 0, now-5)
	healthAddMessage(t, s, "p", "claude-old-unknown", "d", "c", "native", "UNKNOWN", now-10, 0, 0)
	healthAddMessage(t, s, "p", "claude-center-acked", "c", "a", "center", "ACKED", now-60, 0, 0)
	healthAddMessage(t, s, "p", "claude-center-old-mode", "d", "b", "center", "ACKED", now-50, 0, 0)
	healthAddMessage(t, s, "p", "claude-closed-late-ack", "c", "b", "center", "CLOSED_UNKNOWN", now-20, 0, 0)
	healthAddMessage(t, s, "other", "other-message", "x", "x", "native", "ACKED", now-10, 0, 0)
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='claude_channel',claimed_at=?,call_ms=0,unknown_at=?,acked_at=?,result_retried=1 WHERE id='center-unknown-acked'`, now-39, now-38, now-37); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='codex_thread',claimed_at=?,call_ms=-1,unknown_at=? WHERE id='native-unknown-open'`, now-30, now-29); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='codex_queue',claimed_at=?,call_ms=200,acked_at=? WHERE id='codex-native-acked'`, now-50, now-54); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='claude_send',call_ms=-1,consumed_at=? WHERE id='claude-direct-consumed'`, now-5); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='',call_ms=-1 WHERE id='claude-old-unknown'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='codex_queue',claimed_at=?,call_ms=100,acked_at=? WHERE id='claude-center-acked'`, now-50, now-55); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='',claimed_at=?,call_ms=-1,acked_at=? WHERE id='claude-center-old-mode'`, now-47, now-44); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET delivery_method='codex_queue',unknown_at=? WHERE id='claude-closed-late-ack'`, now-18); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO mail_late_acks(message_id,project,receiver_id,acked_at) VALUES('claude-closed-late-ack','p','b',?)`, now-17); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET created_at=? WHERE id='native-old-window'`, now-int64((25*time.Hour).Seconds())); err != nil {
		t.Fatal(err)
	}
	projects, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	byProject := map[string]DashboardProject{}
	for _, project := range projects {
		byProject[project.Project] = project
	}
	p := byProject["p"]
	if !p.Communications.Available || len(p.Communications.Directions) != 4 {
		t.Fatalf("communications unavailable or directions missing: %+v", p.Communications)
	}
	if p.Communications.Directions[0].Key != "codex_to_codex" || p.Communications.Directions[0].From != "codex" || p.Communications.Directions[0].To != "codex" {
		t.Fatalf("unexpected first direction: %+v", p.Communications.Directions[0])
	}
	if p.Communications.Directions[2].Key != "codex_to_claude" || len(p.Communications.Directions[2].Methods) != 1 {
		t.Fatalf("cross-platform direction not isolated: %+v", p.Communications.Directions[2])
	}
	center := p.Communications.Directions[2].Methods[0]
	if direction := p.Communications.Directions[2]; direction.Sent != 1 || direction.Unknown != 1 || direction.UnknownRate != 1 || direction.OpenUnknown != 0 || direction.Recovered != 1 || direction.ResultRetried != 1 || direction.CallMs.Samples != 1 || direction.CallMs.Mean != 0 {
		t.Fatalf("direction rollup did not aggregate the method once: %+v", direction)
	}
	if center.Method != "claude_channel" || center.Sent != 1 || center.Unknown != 1 || center.UnknownRate != 1 || center.OpenUnknown != 0 || center.Recovered != 1 || center.ResultRetried != 1 {
		t.Fatalf("unexpected center counters: %+v", center)
	}
	if center.CallMs.Samples != 1 || center.CallMs.Mean != 0 || center.ClaimWaitMs.Samples != 1 || center.ClaimWaitMs.Mean != 1000 || center.CreatedToAckSeconds.Samples != 1 || center.CreatedToAckSeconds.Mean != 3 || center.UnknownToConfirmSeconds.Samples != 1 || center.UnknownToConfirmSeconds.Mean != 1 {
		t.Fatalf("zero or timing samples incorrect: %+v", center)
	}
	if got := p.Communications.Directions[0].Methods; len(got) != 2 {
		t.Fatalf("native direction or old-window exclusion incorrect: %+v", got)
	} else {
		byMethod := map[string]DashboardDeliveryMethod{}
		for _, method := range got {
			byMethod[method.Method] = method
		}
		if byMethod["codex_thread"].Sent != 1 || byMethod["codex_thread"].OpenUnknown != 1 || byMethod["codex_thread"].UnknownRate != 1 || byMethod["codex_thread"].CallMs.Samples != 0 || byMethod["codex_queue"].Sent != 1 || byMethod["codex_queue"].ClaimWaitMs.Samples != 0 || p.Communications.Directions[0].ClaimWaitMs.Samples != 0 {
			t.Fatalf("native direction/missing timing or old-window exclusion incorrect: %+v", got)
		}
	}
	if len(p.Communications.Directions[1].Methods) != 2 || len(p.Communications.Directions[3].Methods) != 2 {
		t.Fatalf("all directions must retain their method samples: %+v", p.Communications.Directions)
	}
	claudeToClaude := p.Communications.Directions[1]
	if claudeToClaude.Sent != 2 || claudeToClaude.Unknown != 1 || claudeToClaude.UnknownRate != 0.5 || claudeToClaude.OpenUnknown != 1 || claudeToClaude.Recovered != 0 {
		t.Fatalf("Claude-to-Claude totals failed for direct consumption and legacy UNKNOWN: %+v", claudeToClaude)
	}
	claudeMethods := map[string]DashboardDeliveryMethod{}
	for _, method := range claudeToClaude.Methods {
		claudeMethods[method.Method] = method
	}
	if claudeMethods["claude_send"].Sent != 1 || claudeMethods["claude_send"].Unknown != 0 || claudeMethods["unknown"].Sent != 1 || claudeMethods["unknown"].Unknown != 1 {
		t.Fatalf("unknown legacy method was not grouped distinctly: %+v", claudeMethods)
	}
	claudeToCodex := p.Communications.Directions[3]
	if claudeToCodex.Sent != 3 || claudeToCodex.Unknown != 1 || claudeToCodex.UnknownRate != 1.0/3.0 || claudeToCodex.OpenUnknown != 0 || claudeToCodex.Recovered != 0 || claudeToCodex.UnknownToConfirmSeconds.Samples != 0 {
		t.Fatalf("Claude-to-Codex totals counted closed late ACK as recovery: %+v", claudeToCodex)
	}
	if claudeToCodex.ClaimWaitMs.Samples != 2 || claudeToCodex.ClaimWaitMs.Mean != 6500 || claudeToCodex.CreatedToAckSeconds.Samples != 2 || claudeToCodex.CreatedToAckSeconds.Mean != 5.5 {
		t.Fatalf("direction means were not sample-weighted: %+v", claudeToCodex)
	}
	if len(claudeToCodex.Methods) != 2 {
		t.Fatalf("expected one known and one historical-unknown delivery mode: %+v", claudeToCodex.Methods)
	}
	if byProject["other"].Communications.Directions[1].Methods[0].Sent != 1 {
		t.Fatalf("other project data missing: %+v", byProject["other"].Communications)
	}
	if _, err := s.db.Exec(`DROP INDEX mail_project_created`); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"delivery_method", "claimed_at", "call_ms", "result_retried"} {
		if _, err := s.db.Exec(`ALTER TABLE mail_messages DROP COLUMN ` + column); err != nil {
			t.Fatal(err)
		}
	}
	projects, err = ReadDashboard(context.Background(), path)
	byProject = map[string]DashboardProject{}
	for _, project := range projects {
		byProject[project.Project] = project
	}
	if err != nil || byProject["p"].Communications.Available {
		t.Fatalf("legacy database should keep dashboard readable and mark stats unavailable: %+v err=%v", projects, err)
	}
}

func TestDashboardMatureTimelyAckAndDuplicateAckMetrics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dashboard-timely-acks.db")
	s := healthTestStore(t, path)
	defer s.Close()
	healthAddProject(t, s, "p", "Project", "a")
	for _, id := range []string{"a", "b", "c", "d"} {
		healthAddMember(t, s, id, "p", "READY")
	}
	if _, err := s.db.Exec(`UPDATE members SET platform='claude' WHERE id IN ('c','d')`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	healthAddMessage(t, s, "p", "ack-at-300", "a", "b", "native", "ACKED", now-300, 0, 0)
	healthAddMessage(t, s, "p", "ack-at-301", "c", "d", "native", "ACKED", now-301, 0, 0)
	healthAddMessage(t, s, "p", "ack-at-299", "a", "c", "native", "ACKED", now-299, 0, 0)
	healthAddMessage(t, s, "p", "direct-consume", "c", "a", "native", "CONSUMED", now-310, 0, now-1)
	healthAddMessage(t, s, "p", "late-ack", "d", "a", "native", "CLOSED_UNKNOWN", now-320, 0, 0)
	if _, err := s.db.Exec(`UPDATE mail_messages SET acked_at=created_at+300 WHERE id='ack-at-300'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET acked_at=created_at+301,duplicate_acks=4 WHERE id='ack-at-301'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET acked_at=created_at+299,duplicate_acks=2 WHERE id='ack-at-299'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO mail_late_acks(message_id,project,receiver_id,acked_at) VALUES('late-ack','p','a',?)`, now-1); err != nil {
		t.Fatal(err)
	}
	projects, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	p := projects[0]
	if !p.Communications.Available || !p.Communications.DuplicateAcksAvailable || p.Communications.DuplicateAcks != 6 || p.Communications.Sent != 5 {
		t.Fatalf("project duplicate ACK total or availability incorrect: %+v", p.Communications)
	}
	byKey := map[string]DashboardDirection{}
	for _, direction := range p.Communications.Directions {
		byKey[direction.Key] = direction
	}
	if d := byKey["codex_to_codex"]; d.MatureAckSamples != 1 || d.TimelyAcks != 1 || d.TimelyAckRate != 1 {
		t.Fatalf("300-second boundary should count as timely: %+v", d)
	}
	if d := byKey["codex_to_claude"]; d.MatureAckSamples != 0 || d.TimelyAcks != 0 || d.TimelyAckRate != 0 || d.DuplicateAcks != 2 {
		t.Fatalf("299-second message should not enter mature denominator: %+v", d)
	}
	if d := byKey["claude_to_claude"]; d.MatureAckSamples != 1 || d.TimelyAcks != 0 || d.DuplicateAcks != 4 {
		t.Fatalf("301-second ACK should be late and duplicate count retained: %+v", d)
	}
	if d := byKey["claude_to_codex"]; d.MatureAckSamples != 2 || d.TimelyAcks != 0 {
		t.Fatalf("direct consumption or late ACK counted as timely: %+v", d)
	}
	if _, err := s.db.Exec(`ALTER TABLE mail_messages DROP COLUMN duplicate_acks`); err != nil {
		t.Fatal(err)
	}
	projects, err = ReadDashboard(context.Background(), path)
	if err != nil || !projects[0].Communications.Available || projects[0].Communications.DuplicateAcksAvailable || projects[0].Communications.Directions[0].MatureAckSamples != 1 {
		t.Fatalf("legacy duplicate ACK column should not hide existing metrics: %+v err=%v", projects, err)
	}
}

func TestDashboardMemberWaitingMetricsAndLegacyAckTimestamp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dashboard-waiting.db")
	s := healthTestStore(t, path)
	defer s.Close()
	healthAddProject(t, s, "p", "Project", "lead")
	for _, alias := range []string{"lead", "zero", "unknown", "idle", "active"} {
		healthAddMember(t, s, alias, "p", "READY")
	}
	now := time.Now().Unix()
	healthAddMessage(t, s, "p", "ack-zero", "lead", "zero", "center", "ACKED", now-5, 0, 0)
	healthAddMessage(t, s, "p", "ack-old", "lead", "active", "center", "ACKED", now-1000, 0, 0)
	healthAddMessage(t, s, "p", "ack-unknown", "lead", "unknown", "center", "ACKED", now-50, 0, 0)
	healthAddMessage(t, s, "p", "claim-young", "lead", "active", "center", "CLAIMED", now-20, now+60, 0)
	healthAddMessage(t, s, "p", "attempt-old", "lead", "active", "center", "ATTEMPTED", now-90, now+60, 0)
	if _, err := s.db.Exec(`UPDATE mail_messages SET acked_at=? WHERE id='ack-zero'`, now+60); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET acked_at=? WHERE id='ack-old'`, now-900); err != nil {
		t.Fatal(err)
	}
	projects, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]DashboardMember)
	for _, member := range projects[0].Members {
		got[member.Alias] = member
	}
	zero := got["zero"]
	if zero.AwaitingConsumption != 1 || zero.OldestAwaitingConsumptionSeconds == nil || *zero.OldestAwaitingConsumptionSeconds != 0 || zero.OldestAwaitingConsumptionUnknown {
		t.Fatalf("zero-second ACK age was not preserved: %+v", zero)
	}
	unknown := got["unknown"]
	if unknown.AwaitingConsumption != 1 || unknown.OldestAwaitingConsumptionSeconds != nil || !unknown.OldestAwaitingConsumptionUnknown {
		t.Fatalf("missing ACK history was not marked unknown: %+v", unknown)
	}
	active := got["active"]
	if active.AwaitingConsumption != 1 || active.OldestAwaitingConsumptionSeconds == nil || *active.OldestAwaitingConsumptionSeconds < 900 || active.OldestUnackedSeconds == nil || *active.OldestUnackedSeconds < 90 {
		t.Fatalf("oldest waits were not aggregated from ACK and message creation: %+v", active)
	}
	if idle := got["idle"]; idle.AwaitingConsumption != 0 || idle.OldestAwaitingConsumptionSeconds != nil || idle.OldestAwaitingConsumptionUnknown || idle.OldestUnackedSeconds != nil {
		t.Fatalf("no-sample metrics should remain distinguishable: %+v", idle)
	}
	// Older databases have no ACK timestamp. Counts stay exact and the age is
	// explicitly unknown without making the read-only dashboard unavailable.
	if _, err := s.db.Exec(`ALTER TABLE mail_messages DROP COLUMN acked_at`); err != nil {
		t.Fatal(err)
	}
	projects, err = ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	got = make(map[string]DashboardMember)
	for _, member := range projects[0].Members {
		got[member.Alias] = member
	}
	if got["active"].AwaitingConsumption != 1 || got["active"].OldestAwaitingConsumptionSeconds != nil || !got["active"].OldestAwaitingConsumptionUnknown || got["active"].OldestUnackedSeconds == nil {
		t.Fatalf("legacy dashboard did not keep exact count and available wait age: %+v", got["active"])
	}
}

func TestReadDashboardRecentAckTimeoutsAndLegacySchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ack-timeout-dashboard.db")
	s := healthTestStore(t, path)
	if _, err := s.db.Exec(`INSERT INTO projects(id,name,main_id,version) VALUES('p','Demo','lead',1)`); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct{ id, alias, platform string }{
		{"lead", "lead", "codex"},
		{"target", "target", "claude"},
		{"clean", "clean", "claude"},
	} {
		if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,secret,state) VALUES(?,?,?,?,?,'s','READY')`, m.id, "p", m.platform, "n-"+m.id, m.alias); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	insert := func(id, state, reason string, unknownAt, consumedAt int64) {
		t.Helper()
		healthAddMessage(t, s, "p", id, "lead", "target", "center", state, now-1200, 0, consumedAt)
		if _, err := s.db.Exec(`UPDATE mail_messages SET unknown_reason=?, unknown_at=? WHERE id=?`, reason, unknownAt, id); err != nil {
			t.Fatal(err)
		}
	}
	insert("recent-1", "UNKNOWN", "ACK_TIMEOUT", now-600, 0)
	insert("recent-2", "UNKNOWN", "ACK_TIMEOUT", now-300, 0)
	insert("old", "UNKNOWN", "ACK_TIMEOUT", now-90000, 0)
	insert("undated", "UNKNOWN", "ACK_TIMEOUT", 0, 0)
	insert("restart", "UNKNOWN", "SERVICE_RESTART", now-200, 0)
	insert("consumed", "CONSUMED", "ACK_TIMEOUT", now-100, now-50)

	projects, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	byAlias := make(map[string]DashboardMember)
	for _, m := range projects[0].Members {
		byAlias[m.Alias] = m
	}
	if byAlias["target"].RecentAckTimeouts != 2 {
		t.Fatalf("target.RecentAckTimeouts = %d, want 2", byAlias["target"].RecentAckTimeouts)
	}
	if byAlias["clean"].RecentAckTimeouts != 0 {
		t.Fatalf("clean.RecentAckTimeouts = %d, want 0", byAlias["clean"].RecentAckTimeouts)
	}

	// Legacy DB without unknown_reason / unknown_at must still load cleanly with 0.
	if _, err := s.db.Exec(`ALTER TABLE mail_messages DROP COLUMN unknown_reason`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE mail_messages DROP COLUMN unknown_at`); err != nil {
		t.Fatal(err)
	}
	projects, err = ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatalf("legacy ReadDashboard without unknown_reason/unknown_at failed: %v", err)
	}
	for _, m := range projects[0].Members {
		if m.RecentAckTimeouts != 0 {
			t.Fatalf("legacy member %s RecentAckTimeouts = %d, want 0", m.Alias, m.RecentAckTimeouts)
		}
	}
}
