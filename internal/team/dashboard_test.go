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
	healthAddMember(t, s, "handoff", "p", "READY")
	healthAddMember(t, s, "pending", "p", "PENDING")
	healthAddMember(t, s, "invalid", "p", "READY")
	healthAddMember(t, s, "other", "q", "READY")
	healthAddMember(t, s, "old", "q", "READY")
	readyID := "11111111-2222-4333-8444-abcdefabcdef"
	handoffID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	pendingID := "22222222-2222-4333-8444-abcdefabcdef"
	otherID := "33333333-2222-4333-8444-abcdefabcdef"
	oldID := "44444444-2222-4333-8444-abcdefabcdef"
	for _, update := range []struct{ id, native, peer, alias string }{
		{"ready", readyID, "private-peer-ready", "shared"},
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
	if _, err := s.db.Exec(`INSERT INTO member_exits(member_id,project,state,started_at) VALUES('handoff','p','HANDOFF',1),('old','q','LEFT',2)`); err != nil {
		t.Fatal(err)
	}
	var called []DashboardNameTarget
	projects, err := ReadDashboardWithNames(context.Background(), path, func(targets []DashboardNameTarget) map[DashboardNameTarget]DashboardSessionName {
		called = append(called, targets...)
		names := make(map[DashboardNameTarget]DashboardSessionName)
		for _, target := range targets {
			title := map[string]string{readyID: "Project P title", handoffID: "Handoff title", otherID: "Project Q title"}[target.Native]
			names[target] = DashboardSessionName{Name: title, Source: "codex"}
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
	if len(gotTargets) != 3 || gotTargets[readyID] != (DashboardNameTarget{Platform: "codex", Native: readyID, Peer: "private-peer-ready"}) || gotTargets[handoffID] != (DashboardNameTarget{Platform: "codex", Native: handoffID, Peer: "private-peer-handoff"}) || gotTargets[otherID] != (DashboardNameTarget{Platform: "codex", Native: otherID, Peer: "private-peer-other"}) {
		t.Fatalf("resolver called for wrong identities: %v", called)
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
	for _, secret := range []string{readyID, handoffID, pendingID, otherID, oldID, "private-peer-ready", "private-peer-handoff", "private-peer-pending", "private-peer-invalid", "private-peer-other", "private-peer-old"} {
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
	if byProject["p"]["shared"].SessionName != "Project P title" || byProject["p"]["handoff"].SessionName != "Handoff title" || byProject["p"]["pending"].SessionName != "" || byProject["p"]["invalid"].SessionName != "" {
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
		{"member active aggregate", dashboardMemberActiveSQL, []any{now - 120, now, "p"}, "mail_status_active"},
		{"health active aggregate", healthActiveCountsSQL, []any{now - 120, now, "p"}, "mail_status_active"},
		{"bounded activity aggregate", dashboardActivitySQL, []any{cutoff, now, receiptMin, receiptMax, cutoff, now, cutoff, now, receiptMin, receiptMax, cutoff, now}, "mail_status_active"},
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
