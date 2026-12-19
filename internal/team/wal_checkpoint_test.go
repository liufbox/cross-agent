package team

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedWALMailRows(t *testing.T, s *Store, project, senderID, targetID string, startSeq, count int, bodySize int) {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`
		INSERT INTO mail_messages(
			id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	body := strings.Repeat("W", bodySize)
	now := time.Now().Unix()
	for i := 0; i < count; i++ {
		seq := startSeq + i
		id := fmt.Sprintf("wal-msg-%06d", seq)
		reqID := fmt.Sprintf("%d-wal-%06d", now, seq)
		if _, err := stmt.Exec(id, project, seq, senderID, targetID, reqID, "@target", "center", "", body, "", "QUEUED", now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestReadHealthAndDashboardTightTimeoutDoNotLeakWALReader(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "wal-leak.db")
	s := healthTestStore(t, dbPath)
	healthAddProject(t, s, "p-wal-leak", "WAL Leak", "m1")
	healthAddMember(t, s, "m1", "p-wal-leak", "READY")
	healthAddMember(t, s, "m2", "p-wal-leak", "READY")
	seedWALMailRows(t, s, "p-wal-leak", "m1", "m2", 1, 1500, 128)

	for i := 0; i < 200; i++ {
		timeout := time.Duration(50+(i%40)*50) * time.Microsecond
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		if i%2 == 0 {
			_, _ = ReadHealth(ctx, dbPath, time.Now())
		} else {
			_, _ = ReadDashboard(ctx, dbPath)
		}
		cancel()
	}

	var busy, logFrames, ckptFrames int
	if err := s.db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &ckptFrames); err != nil {
		t.Fatalf("wal_checkpoint(TRUNCATE) failed: %v", err)
	}
	if busy != 0 {
		t.Fatalf("expected checkpoint busy=0 after tight-timeout reads, got busy=%d log=%d ckpt=%d", busy, logFrames, ckptFrames)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close store failed: %v", err)
	}
	if err := os.Remove(dbPath); err != nil {
		t.Fatalf("expected db file to be removable without leaked handles: %v", err)
	}
}

func TestStoreCleanupTruncatesOversizedWAL(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "wal-truncate.db")
	s := healthTestStore(t, dbPath)
	defer s.Close()
	healthAddProject(t, s, "p-wal-trunc", "WAL Truncate", "m1")
	healthAddMember(t, s, "m1", "p-wal-trunc", "READY")
	healthAddMember(t, s, "m2", "p-wal-trunc", "READY")
	seedWALMailRows(t, s, "p-wal-trunc", "m1", "m2", 1, 200, 256)

	dsn, err := healthReadOnlyDSN(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	dbRO, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer dbRO.Close()
	dbRO.SetMaxOpenConns(1)
	if _, err := dbRO.Exec(`PRAGMA query_only=ON`); err != nil {
		t.Fatal(err)
	}
	txRO, err := dbRO.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer txRO.Rollback()
	var count int
	if err := txRO.QueryRow(`SELECT COUNT(*) FROM mail_messages`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 200 {
		t.Fatalf("pinned reader count = %d, want 200", count)
	}

	// Write enough data while the external reader is pinned to push WAL past 4 MiB.
	seedWALMailRows(t, s, "p-wal-trunc", "m1", "m2", 201, 1400, 3500)
	walPath := dbPath + "-wal"
	st, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("expected WAL file to exist: %v", err)
	}
	if st.Size() <= walTruncateThresholdBytes {
		t.Fatalf("expected WAL > %d bytes before cleanup, got %d", walTruncateThresholdBytes, st.Size())
	}

	started := time.Now()
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup while reader pinned failed: %v", err)
	}
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("Cleanup blocked for %s while reader was pinned; want < 1s", elapsed)
	}

	if err := txRO.Rollback(); err != nil {
		t.Fatalf("rollback pinned reader failed: %v", err)
	}
	if err := dbRO.Close(); err != nil {
		t.Fatalf("close pinned reader failed: %v", err)
	}

	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup after reader closed failed: %v", err)
	}
	st, err = os.Stat(walPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat WAL after cleanup failed: %v", err)
	}
	if err == nil && st.Size() != 0 {
		t.Fatalf("expected WAL truncated to 0 bytes after cleanup, got %d", st.Size())
	}
}
