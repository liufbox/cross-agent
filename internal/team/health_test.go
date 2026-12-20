package team

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func healthTestStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func healthAddProject(t *testing.T, s *Store, id, name, main string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO projects(id,name,main_id,version) VALUES(?,?,?,1)`, id, name, main); err != nil {
		t.Fatal(err)
	}
}

func healthAddMember(t *testing.T, s *Store, id, project, state string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES(?,?,?,?,?,?,?,?,?)`, id, project, "codex", "native-"+id, id, "worker", "peer-"+id, "secret-"+id, state); err != nil {
		t.Fatal(err)
	}
}

func healthAddMessage(t *testing.T, s *Store, project, id, sender, target, route, state string, created, lease, consumed int64) {
	t.Helper()
	var seq int64
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(seq),0)+1 FROM mail_messages WHERE project=?`, project).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	_, err := s.db.Exec(`INSERT INTO mail_messages(
		id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,
		created_at,updated_at,claim_until,consumed_at,expires_at
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, project, seq, sender, target, "req-"+id, "@"+target, route, "digest", "business body", "", state,
		created, created, lease, consumed, 0,
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadHealthMissingDatabaseDoesNotCreateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	if _, err := ReadHealth(context.Background(), path, time.Now()); err == nil {
		t.Fatal("ReadHealth opened a missing database")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("ReadHealth created database file: stat err=%v", err)
	}
}

func TestReadHealthEmptyProjectAndSpecialWindowsSafePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "团队 #health% sample.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "p-empty", "Empty", "")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	mainBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	statBefore, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	projects, err := ReadHealth(context.Background(), path, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 || projects[0].Project != "p-empty" || projects[0].Name != "Empty" {
		t.Fatalf("unexpected empty-project health: %+v", projects)
	}
	if projects[0].Joining != 0 {
		t.Fatalf("empty project unexpectedly has joining members: %+v", projects[0])
	}
	mainAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	statAfter, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mainBefore, mainAfter) {
		t.Fatal("ReadHealth changed the database file")
	}
	if !statBefore.ModTime().Equal(statAfter.ModTime()) || statBefore.Size() != statAfter.Size() {
		t.Fatalf("ReadHealth changed database metadata: before=%v after=%v", statBefore, statAfter)
	}
}

func TestReadHealthReadsLatestLiveWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live-wal.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "p-wal", "WAL", "")
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('m','p-wal','codex','n','m','worker','p','s','READY')`); err != nil {
		t.Fatal(err)
	}
	var journal string
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journal, "wal") {
		t.Fatalf("expected WAL mode, got %q", journal)
	}
	projects, err := ReadHealth(context.Background(), path, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 || projects[0].Ready != 1 {
		t.Fatalf("health probe missed live WAL writes: %+v", projects)
	}
}

func TestReadHealthCountsAndLeavesStateUnchangedAcrossProjects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "health.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "p1", "One", "a")
	healthAddProject(t, s, "p2", "Two", "d")
	healthAddMember(t, s, "a", "p1", "READY")
	healthAddMember(t, s, "b", "p1", "PENDING")
	healthAddMember(t, s, "c", "p1", "PENDING")
	healthAddMember(t, s, "d", "p2", "READY")
	now := int64(1_800_000_000)
	healthAddMessage(t, s, "p1", "q-old", "a", "b", "center", "QUEUED", now-180, 0, 0)
	healthAddMessage(t, s, "p1", "q-new", "a", "c", "center", "QUEUED", now-60, 0, 0)
	healthAddMessage(t, s, "p1", "n-old", "a", "b", "native", "QUEUED", now-600, 0, 0)
	healthAddMessage(t, s, "p1", "claimed-expired", "a", "b", "center", "CLAIMED", now-300, now-1, 0)
	healthAddMessage(t, s, "p1", "attempt-expired", "a", "c", "center", "ATTEMPTED", now-200, now-1, 0)
	healthAddMessage(t, s, "p1", "claim-active", "a", "b", "center", "CLAIMED", now-300, now+60, 0)
	healthAddMessage(t, s, "p1", "unknown-open", "a", "c", "center", "UNKNOWN", now-400, 0, 0)
	healthAddMessage(t, s, "p1", "unknown-closed", "a", "b", "center", "CLOSED_UNKNOWN", now-500, 0, 0)
	healthAddMessage(t, s, "p1", "awaiting", "a", "b", "center", "ACKED", now-90, 0, 0)
	healthAddMessage(t, s, "p1", "legacy-consumed", "a", "b", "center", "CONSUMED", now-80, 0, 0)
	healthAddMessage(t, s, "p1", "consumed", "a", "c", "center", "ACKED", now-200, 0, now-10)

	var statesBefore, statesAfter string
	if err := s.db.QueryRow(`SELECT group_concat(state,',') FROM mail_messages WHERE project='p1' ORDER BY seq`).Scan(&statesBefore); err != nil {
		t.Fatal(err)
	}
	projects, err := ReadHealth(context.Background(), path, time.Unix(now, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 2 {
		t.Fatalf("expected both projects, got %+v", projects)
	}
	got := projects[0]
	if got.Project != "p1" || got.Ready != 1 || got.Joining != 2 || got.Queued != 2 || got.Stalled != 1 || got.Unconfirmed != 2 || got.Unknown != 1 || got.AwaitingConsumption != 1 || got.OldestQueuedSeconds != 180 {
		t.Fatalf("wrong p1 health counts: %+v", got)
	}
	if projects[1].Project != "p2" || projects[1].Ready != 1 || projects[1].Joining != 0 || projects[1].Queued != 0 {
		t.Fatalf("wrong p2 health counts: %+v", projects[1])
	}
	if got.Unknown == 2 || got.AwaitingConsumption == 2 {
		t.Fatal("closed UNKNOWN or consumed ACK was counted")
	}
	if len(got.Anomalies) != 4 || got.AnomalyDetailLimited || len(got.AnomalyIDsForWatch()) != 4 {
		t.Fatalf("unexpected anomaly summaries or watch IDs: %+v ids=%+v", got.Anomalies, got.AnomalyIDsForWatch())
	}
	stages := map[string]AnomalySummary{}
	for _, anomaly := range got.Anomalies {
		stages[anomaly.Alias+"/"+anomaly.Stage] = anomaly
	}
	if stages["b/QUEUED"].Recent != 1 || stages["b/CLAIMED"].Recent != 1 || stages["c/ATTEMPTED"].Recent != 1 || stages["c/UNKNOWN"].Undated != 1 {
		t.Fatalf("unexpected anomaly timing buckets: %+v", stages)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "q-old") || strings.Contains(string(encoded), "unknown-open") || strings.Contains(string(encoded), "member_id") {
		t.Fatalf("health serialized private anomaly IDs: %s", encoded)
	}
	if err := s.db.QueryRow(`SELECT group_concat(state,',') FROM mail_messages WHERE project='p1' ORDER BY seq`).Scan(&statesAfter); err != nil {
		t.Fatal(err)
	}
	if statesBefore != statesAfter {
		t.Fatalf("ReadHealth changed delivery states: before=%q after=%q", statesBefore, statesAfter)
	}
}

func TestReadHealthDepartedTargetMatchesDashboardAndLegacyRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "health-departed.db")
	store := healthTestStore(t, path)
	healthAddProject(t, store, "p", "Project", "active")
	healthAddMember(t, store, "active", "p", "READY")
	healthAddMember(t, store, "departed", "p", "READY")
	now := time.Now().Unix()
	healthAddMessage(t, store, "p", "left-incoming", "active", "departed", "center", "QUEUED", now-180, 0, 0)
	healthAddMessage(t, store, "p", "left-outgoing", "departed", "active", "center", "QUEUED", now-170, 0, 0)
	healthAddMessage(t, store, "p", "left-unknown", "active", "departed", "center", "UNKNOWN", now-160, 0, 0)
	healthAddMessage(t, store, "p", "left-outgoing-acked", "departed", "active", "center", "ACKED", now-150, 0, 0)
	if _, err := store.db.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at) VALUES('departed','p','LEFT',?,?)`, now-10, now-10); err != nil {
		t.Fatal(err)
	}
	health, err := ReadHealth(context.Background(), path, time.Unix(now, 0))
	if err != nil || len(health) != 1 {
		t.Fatalf("health=%+v %v", health, err)
	}
	got := health[0]
	if got.Queued != 1 || got.Stalled != 1 || got.Unconfirmed != 0 || got.Unknown != 0 || got.AwaitingConsumption != 1 || got.OldestQueuedSeconds != 170 {
		t.Fatalf("departed target remained active or valid outgoing mail was lost: %+v", got)
	}
	if len(got.Anomalies) != 1 || got.Anomalies[0].Alias != "active" || len(got.AnomalyIDsForWatch()) != 1 || got.AnomalyIDsForWatch()[0].MemberID != "active" {
		t.Fatalf("departed target remained in health anomalies or monitor IDs: %+v", got)
	}
	dashboard, err := ReadDashboard(context.Background(), path)
	if err != nil || len(dashboard) != 1 {
		t.Fatalf("dashboard=%+v %v", dashboard, err)
	}
	project := dashboard[0]
	if project.Queued != got.Queued || project.Stalled != got.Stalled || project.Unconfirmed != got.Unconfirmed || project.Unknown != got.Unknown || project.Pending != 2 || len(project.Members) != 1 || project.Members[0].Alias != "active" {
		t.Fatalf("health and dashboard disagree: health=%+v dashboard=%+v", got, project)
	}
	var sender, target, state string
	if err := store.db.QueryRow(`SELECT sender_id,target_id,state FROM mail_messages WHERE id='left-outgoing'`).Scan(&sender, &target, &state); err != nil {
		t.Fatal(err)
	}
	if sender != "departed" || target != "active" || state != "QUEUED" {
		t.Fatalf("read-only counters rewrote old outgoing mail: %s %s %s", sender, target, state)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`DROP TABLE member_exits`); err != nil {
		legacy.Close()
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	legacyHealth, err := ReadHealth(context.Background(), path, time.Unix(now, 0))
	if err != nil || len(legacyHealth) != 1 || legacyHealth[0].Queued != 2 || legacyHealth[0].Unknown != 1 {
		t.Fatalf("database without member_exits did not use legacy read fallback: %+v %v", legacyHealth, err)
	}
}

func TestAnomalySummariesReadLegacyDatabaseWithoutUnknownAt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-anomalies.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "p", "Project", "m")
	healthAddMember(t, s, "m", "p", "READY")
	healthAddMessage(t, s, "p", "unknown", "m", "m", "native", "UNKNOWN", 100, 0, 0)
	if _, err := s.db.Exec(`ALTER TABLE mail_messages DROP COLUMN unknown_at`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	health, err := ReadHealth(context.Background(), path, time.Unix(200, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(health) != 1 || len(health[0].Anomalies) != 1 || health[0].Anomalies[0].Undated != 1 {
		t.Fatalf("legacy UNKNOWN should remain visible as undated: %+v", health)
	}
	dashboard, err := ReadDashboard(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(dashboard) != 1 || len(dashboard[0].Members) != 1 || len(dashboard[0].Members[0].Anomalies) != 1 || dashboard[0].Members[0].Anomalies[0].Undated != 1 {
		t.Fatalf("legacy dashboard anomaly should remain visible as undated: %+v", dashboard)
	}
}

func TestHealthAnomalyIdentifierLimit256To257(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anomaly-limit.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "p", "Project", "m")
	healthAddMember(t, s, "m", "p", "READY")
	for i := 0; i < healthAnomalyIDLimit; i++ {
		healthAddMessage(t, s, "p", fmt.Sprintf("unknown-%03d", i), "m", "m", "center", "UNKNOWN", 100, 0, 0)
	}
	now := time.Unix(200, 0)
	projects, err := ReadHealth(context.Background(), path, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects[0].AnomalyIDsForWatch()) != healthAnomalyIDLimit || !projects[0].AnomalyDetailLimited || projects[0].Anomalies[0].Undated != healthAnomalyIDLimit {
		t.Fatalf("257 anomalies should keep only the bounded ID sample and exact summary: %+v ids=%d", projects[0], len(projects[0].AnomalyIDsForWatch()))
	}
	dashboard, err := ReadDashboard(context.Background(), path)
	if err != nil || len(dashboard) != 1 || !dashboard[0].AnomalyDetailLimited {
		t.Fatalf("dashboard should flag over-256 anomaly summaries: %+v err=%v", dashboard, err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='CLOSED_UNKNOWN' WHERE id='unknown-000'`); err != nil {
		t.Fatal(err)
	}
	projects, err = ReadHealth(context.Background(), path, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects[0].AnomalyIDsForWatch()) != 256 || projects[0].AnomalyDetailLimited || projects[0].Anomalies[0].Undated != 256 {
		t.Fatalf("256 anomalies should restore a complete bounded sample: %+v ids=%d", projects[0], len(projects[0].AnomalyIDsForWatch()))
	}
	dashboard, err = ReadDashboard(context.Background(), path)
	if err != nil || len(dashboard) != 1 || dashboard[0].AnomalyDetailLimited {
		t.Fatalf("dashboard should clear detail limit at 256: %+v err=%v", dashboard, err)
	}
}

func TestReadHealthCancellationAndActiveIndexPlan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "health-plan.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "p", "Project", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadHealth(ctx, path, time.Now()); err == nil {
		t.Fatal("canceled context was ignored")
	}

	rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+healthActiveCountsSQL, int64(0), int64(0), "p")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	usedActive := false
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		usedActive = usedActive || strings.Contains(detail, "mail_status_active")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !usedActive {
		t.Fatal("health counters do not use the partial active-mail index")
	}
}

func TestStorePingHealthAllowsEmptyDatabaseAndReportsClosedDB(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ping.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PingHealth(context.Background()); err != nil {
		t.Fatalf("empty project table should be healthy: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.PingHealth(ctx); err == nil {
		t.Fatal("PingHealth ignored context cancellation")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.PingHealth(context.Background()); err == nil {
		t.Fatal("closed database passed PingHealth")
	}
}

func TestReadHealthDetectsStalledInFlight24hUnknownAndHighDuplicateAcks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "health-blindspots.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "p", "Monitor", "a")
	healthAddMember(t, s, "a", "p", "READY")
	healthAddMember(t, s, "b", "p", "READY")
	now := int64(1_800_000_000)

	// In-flight ATTEMPTED > 120s (lease still active) must be flagged.
	healthAddMessage(t, s, "p", "inf-old", "a", "b", "center", "ATTEMPTED", now-150, now+150, 0)
	// Recent ATTEMPTED (<= 120s) must NOT be flagged.
	healthAddMessage(t, s, "p", "inf-new", "a", "b", "center", "ATTEMPTED", now-60, now+240, 0)
	// Unconsumed ACKED with duplicate_acks >= 5 must be flagged; < 5 ignored.
	healthAddMessage(t, s, "p", "dup-high", "a", "b", "center", "ACKED", now-300, 0, 0)
	healthAddMessage(t, s, "p", "dup-low", "a", "b", "center", "ACKED", now-300, 0, 0)
	if _, err := s.db.Exec(`UPDATE mail_messages SET duplicate_acks=312 WHERE id='dup-high'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET duplicate_acks=4 WHERE id='dup-low'`); err != nil {
		t.Fatal(err)
	}
	// UNKNOWN aged 2h stays recent (24h window); UNKNOWN aged 25h becomes historical.
	healthAddMessage(t, s, "p", "unk-2h", "a", "b", "center", "UNKNOWN", now-7200, 0, 0)
	healthAddMessage(t, s, "p", "unk-25h", "a", "b", "center", "UNKNOWN", now-90000, 0, 0)
	if _, err := s.db.Exec(`UPDATE mail_messages SET unknown_at=? WHERE id='unk-2h'`, now-7200); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET unknown_at=? WHERE id='unk-25h'`, now-90000); err != nil {
		t.Fatal(err)
	}

	projects, err := ReadHealth(context.Background(), path, time.Unix(now, 0))
	if err != nil || len(projects) != 1 {
		t.Fatalf("ReadHealth=%+v err=%v", projects, err)
	}
	got := projects[0]
	if got.StalledInFlight != 1 || got.OldestInFlightSeconds != 150 {
		t.Fatalf("StalledInFlight=%d OldestInFlightSeconds=%d, want 1/150", got.StalledInFlight, got.OldestInFlightSeconds)
	}
	if got.HighDuplicateAcks != 1 || got.MaxDuplicateAcks != 312 {
		t.Fatalf("HighDuplicateAcks=%d MaxDuplicateAcks=%d, want 1/312", got.HighDuplicateAcks, got.MaxDuplicateAcks)
	}
	if len(got.Anomalies) != 1 || got.Anomalies[0].Stage != "UNKNOWN" || got.Anomalies[0].Recent != 1 || got.Anomalies[0].Historical != 1 {
		t.Fatalf("unexpected 24h UNKNOWN anomaly buckets: %+v", got.Anomalies)
	}
}

func TestReadHealthWaitsThroughTransientWriteLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "health-busy.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "p", "BusyTest", "a")
	healthAddMember(t, s, "a", "p", "READY")
	// Switch to rollback journal so BEGIN EXCLUSIVE holds a lock that blocks
	// concurrent read-only connections until busy_timeout waits it out.
	if _, err := s.db.Exec(`PRAGMA journal_mode=DELETE`); err != nil {
		t.Fatal(err)
	}
	conn, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), `BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), `UPDATE projects SET name='AfterLock' WHERE id='p'`); err != nil {
		_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(200 * time.Millisecond)
		_, _ = conn.ExecContext(context.Background(), `COMMIT`)
	}()
	projects, err := ReadHealth(context.Background(), path, time.Now())
	<-done
	if err != nil || len(projects) != 1 || projects[0].Name != "AfterLock" {
		t.Fatalf("ReadHealth under transient lock: projects=%+v err=%v", projects, err)
	}
}

func TestReadHealthCountsQueuedOver120AcrossCenterAndAGY(t *testing.T) {
	path := filepath.Join(t.TempDir(), "health-agy-queue.db")
	s := healthTestStore(t, path)
	healthAddProject(t, s, "p", "QueueMix", "a")
	healthAddMember(t, s, "a", "p", "READY")
	healthAddMember(t, s, "b", "p", "READY")
	now := int64(1_800_000_000)

	for i := 0; i < 4; i++ {
		healthAddMessage(t, s, "p", fmt.Sprintf("agy-old-%d", i), "a", "b", "agy_sidecar", "QUEUED", now-150-int64(i), 0, 0)
	}
	for i := 0; i < 5; i++ {
		healthAddMessage(t, s, "p", fmt.Sprintf("agy-new-%d", i), "a", "b", "agy_sidecar", "QUEUED", now-30-int64(i), 0, 0)
	}

	projects, err := ReadHealth(context.Background(), path, time.Unix(now, 0))
	if err != nil || len(projects) != 1 {
		t.Fatalf("ReadHealth=%+v err=%v", projects, err)
	}
	got := projects[0]
	if got.Queued != 9 || got.Stalled != 0 || got.QueuedOver120 != 4 {
		t.Fatalf("got Queued=%d Stalled=%d QueuedOver120=%d, want 9/0/4", got.Queued, got.Stalled, got.QueuedOver120)
	}
}
