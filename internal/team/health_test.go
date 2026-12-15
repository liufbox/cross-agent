package team

import (
	"bytes"
	"context"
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
	if err := s.db.QueryRow(`SELECT group_concat(state,',') FROM mail_messages WHERE project='p1' ORDER BY seq`).Scan(&statesAfter); err != nil {
		t.Fatal(err)
	}
	if statesBefore != statesAfter {
		t.Fatalf("ReadHealth changed delivery states: before=%q after=%q", statesBefore, statesAfter)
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
