package regserver

import (
	"bytes"
	"crypto/subtle"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"agentlink/internal/directory"
	_ "modernc.org/sqlite"
)

var (
	ErrMissing   = errors.New("announcement missing")
	ErrInvalid   = errors.New("announcement invalid")
	ErrConflict  = errors.New("announcement conflicts with stored sequence")
	ErrFull      = errors.New("directory capacity reached")
	ErrForbidden = errors.New("forbidden")
)

const (
	maxPerPublisher       = 128
	maxRecords            = 4096
	maxMachinesPerTeam    = 64
	maxTeamMembersPerTeam = 128
	maxMachinesGlobal     = 4096
)

type Store struct {
	db       *sql.DB
	loopback bool
	mu       sync.Mutex
}

func Open(path string, loopback bool) (*Store, error) {
	if path == "" {
		return nil, errors.New("store unavailable")
	}
	isFilePath := path != ":memory:" && !strings.HasPrefix(path, "file:")
	if isFilePath {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, errors.New("store unavailable")
		}
		_ = f.Close()
		_ = os.Chmod(path, 0600)
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, errors.New("store unavailable")
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, loopback: loopback}
	if err = s.init(); err != nil {
		_ = db.Close()
		return nil, errors.New("store unavailable")
	}
	if isFilePath {
		_ = os.Chmod(path, 0600)
	}
	return s, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.db.Close(); err != nil {
		return errors.New("store unavailable")
	}
	return nil
}

func (s *Store) init() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS announcements (
	 key TEXT NOT NULL,
	 pin TEXT NOT NULL,
	 version INTEGER NOT NULL,
	 public_key BLOB NOT NULL,
	 ip TEXT NOT NULL,
	 port INTEGER NOT NULL,
	 issued INTEGER NOT NULL,
	 until_ms INTEGER NOT NULL,
	 withdraw INTEGER NOT NULL,
	 signature BLOB NOT NULL,
	 PRIMARY KEY(key,pin)
	);
	CREATE INDEX IF NOT EXISTS announcements_pin ON announcements(pin);
	CREATE TABLE IF NOT EXISTS machines (
	 team_key TEXT NOT NULL,
	 machine_id TEXT NOT NULL,
	 machine_name TEXT NOT NULL,
	 public_key BLOB NOT NULL,
	 ip TEXT NOT NULL,
	 port INTEGER NOT NULL,
	 issued INTEGER NOT NULL,
	 until INTEGER NOT NULL,
	 withdraw INTEGER NOT NULL,
	 signature BLOB NOT NULL,
	 PRIMARY KEY(team_key, machine_id)
	);
	CREATE TABLE IF NOT EXISTS team_members (
	 team_key TEXT NOT NULL,
	 machine_id TEXT NOT NULL,
	 joined_at INTEGER NOT NULL,
	 revoked INTEGER NOT NULL DEFAULT 0,
	 PRIMARY KEY(team_key, machine_id)
	);
	CREATE TABLE IF NOT EXISTS team_invites (
	 team_key TEXT NOT NULL PRIMARY KEY,
	 invite_hash TEXT NOT NULL,
	 invite_epoch INTEGER NOT NULL,
	 admin_id TEXT NOT NULL,
	 updated_at INTEGER NOT NULL
	);
	INSERT OR IGNORE INTO team_members(team_key, machine_id, joined_at, revoked)
	SELECT team_key, machine_id, issued, 0 FROM machines WHERE withdraw=0;`)
	return err
}

func (s *Store) Publish(a directory.Announcement, now time.Time) error {
	if directory.Verify(a, a.Key, a.Pin(), now, s.loopback) != nil {
		return ErrInvalid
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return errors.New("store unavailable")
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`DELETE FROM announcements WHERE until_ms<=?`, now.UnixMilli()); err != nil {
		return errors.New("store unavailable")
	}

	var old directory.Announcement
	var oldWithdraw int
	err = tx.QueryRow(`SELECT version,public_key,ip,port,issued,until_ms,withdraw,signature
	 FROM announcements WHERE key=? AND pin=?`, a.Key, a.Pin()).Scan(
		&old.Version, &old.PublicKey, &old.IP, &old.Port, &old.Issued, &old.Until, &oldWithdraw, &old.Signature)
	if err == nil {
		old.Key = a.Key
		old.Withdraw = oldWithdraw != 0
		if a.Issued < old.Issued {
			return ErrConflict
		}
		if a.Issued == old.Issued {
			if sameContent(old, a) {
				return nil
			}
			return ErrConflict
		}
	} else if err != sql.ErrNoRows {
		return errors.New("store unavailable")
	} else {
		var count int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM announcements WHERE pin=?`, a.Pin()).Scan(&count); err != nil {
			return errors.New("store unavailable")
		}
		if count >= maxPerPublisher {
			return ErrFull
		}
		if err = tx.QueryRow(`SELECT COUNT(*) FROM announcements`).Scan(&count); err != nil {
			return errors.New("store unavailable")
		}
		if count >= maxRecords {
			return ErrFull
		}
	}

	_, err = tx.Exec(`INSERT INTO announcements(key,pin,version,public_key,ip,port,issued,until_ms,withdraw,signature)
	 VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(key,pin) DO UPDATE SET
	 version=excluded.version,public_key=excluded.public_key,ip=excluded.ip,port=excluded.port,
	 issued=excluded.issued,until_ms=excluded.until_ms,withdraw=excluded.withdraw,signature=excluded.signature`,
		a.Key, a.Pin(), a.Version, a.PublicKey, a.IP, a.Port, a.Issued, a.Until, boolInt(a.Withdraw), a.Signature)
	if err != nil {
		return errors.New("store unavailable")
	}
	if err = tx.Commit(); err != nil {
		return errors.New("store unavailable")
	}
	return nil
}

func (s *Store) Lookup(key, pin string, now time.Time) (directory.Announcement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var a directory.Announcement
	var withdrawn int
	err := s.db.QueryRow(`SELECT version,public_key,ip,port,issued,until_ms,withdraw,signature
	 FROM announcements WHERE key=? AND pin=?`, key, pin).Scan(
		&a.Version, &a.PublicKey, &a.IP, &a.Port, &a.Issued, &a.Until, &withdrawn, &a.Signature)
	if err == sql.ErrNoRows {
		return directory.Announcement{}, ErrMissing
	}
	if err != nil {
		return directory.Announcement{}, errors.New("store unavailable")
	}
	a.Key, a.Withdraw = key, withdrawn != 0
	if a.Withdraw || now.UnixMilli() >= a.Until {
		return directory.Announcement{}, ErrMissing
	}
	if directory.Verify(a, key, pin, now, s.loopback) != nil {
		return directory.Announcement{}, ErrMissing
	}
	return a, nil
}

// RegisterMachine verifies and upserts a team machine announcement.
// Strictly older Issued timestamps are rejected (ErrConflict); equal Issued
// timestamps succeed only when all signed fields match verbatim (otherwise
// ErrConflict); newer Issued timestamps replace the stored row so reboots with
// a new IP/port update the same machine_id cleanly.
func (s *Store) RegisterMachine(a directory.MachineAnnouncement, now time.Time) error {
	return s.RegisterMachineWithInvite(a, "", now)
}

// RegisterMachineWithInvite verifies and upserts a team machine announcement.
// Once a team has an active invite hash in team_invites, machines not yet
// recorded in team_members must supply a matching inviteToken, while already
// joined (non-revoked) members may re-register without an inviteToken.
func (s *Store) RegisterMachineWithInvite(a directory.MachineAnnouncement, inviteToken string, now time.Time) error {
	if directory.VerifyMachine(a, a.TeamKey, now, s.loopback) != nil {
		return ErrInvalid
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return errors.New("store unavailable")
	}
	defer tx.Rollback()

	nowMs := now.UnixMilli()
	if _, err = tx.Exec(`DELETE FROM machines WHERE until<=?`, nowMs); err != nil {
		return errors.New("store unavailable")
	}

	var memberExists bool
	var memberRevoked int
	err = tx.QueryRow(`SELECT revoked FROM team_members WHERE team_key=? AND machine_id=?`, a.TeamKey, a.MachineID).Scan(&memberRevoked)
	if err == nil {
		memberExists = true
		if memberRevoked != 0 {
			return ErrForbidden
		}
	} else if err != sql.ErrNoRows {
		return errors.New("store unavailable")
	}

	var inviteActive bool
	var expectedHash string
	err = tx.QueryRow(`SELECT invite_hash FROM team_invites WHERE team_key=?`, a.TeamKey).Scan(&expectedHash)
	if err == nil && expectedHash != "" {
		inviteActive = true
	} else if err != nil && err != sql.ErrNoRows {
		return errors.New("store unavailable")
	}

	if inviteActive && !memberExists {
		if a.Withdraw {
			return ErrForbidden
		}
		gotHash := directory.InviteHashFor(a.TeamKey, strings.TrimSpace(inviteToken))
		if gotHash == "" || subtle.ConstantTimeCompare([]byte(gotHash), []byte(expectedHash)) != 1 {
			return ErrForbidden
		}
	}

	var old directory.MachineAnnouncement
	var existingWithdraw int
	err = tx.QueryRow(`SELECT machine_name,public_key,ip,port,issued,until,withdraw,signature
	 FROM machines WHERE team_key=? AND machine_id=?`,
		a.TeamKey, a.MachineID).Scan(
		&old.MachineName, &old.PublicKey, &old.IP, &old.Port, &old.Issued, &old.Until, &existingWithdraw, &old.Signature)
	isNew := false
	if err == nil {
		old.Withdraw = existingWithdraw != 0
		if a.Issued < old.Issued {
			return ErrConflict
		}
		if a.Issued == old.Issued {
			if sameMachineContent(old, a) {
				if a.Withdraw {
					_, _ = tx.Exec(`DELETE FROM team_members WHERE team_key=? AND machine_id=?`, a.TeamKey, a.MachineID)
					if err = tx.Commit(); err != nil {
						return errors.New("store unavailable")
					}
				}
				return nil
			}
			return ErrConflict
		}
	} else if err == sql.ErrNoRows {
		isNew = true
	} else {
		return errors.New("store unavailable")
	}

	if isNew {
		var total int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM machines`).Scan(&total); err != nil {
			return errors.New("store unavailable")
		}
		if total >= maxMachinesGlobal {
			return ErrFull
		}
	}
	if !a.Withdraw && (isNew || existingWithdraw != 0) {
		var teamActive int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM machines WHERE team_key=? AND withdraw=0`, a.TeamKey).Scan(&teamActive); err != nil {
			return errors.New("store unavailable")
		}
		if teamActive >= maxMachinesPerTeam {
			return ErrFull
		}
	}
	if !a.Withdraw && !memberExists {
		var memberCount int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM team_members WHERE team_key=?`, a.TeamKey).Scan(&memberCount); err != nil {
			return errors.New("store unavailable")
		}
		if memberCount >= maxTeamMembersPerTeam {
			return ErrFull
		}
	}

	_, err = tx.Exec(`INSERT INTO machines(team_key,machine_id,machine_name,public_key,ip,port,issued,until,withdraw,signature)
	 VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(team_key,machine_id) DO UPDATE SET
	 machine_name=excluded.machine_name,public_key=excluded.public_key,ip=excluded.ip,port=excluded.port,
	 issued=excluded.issued,until=excluded.until,withdraw=excluded.withdraw,signature=excluded.signature`,
		a.TeamKey, a.MachineID, a.MachineName, a.PublicKey, a.IP, a.Port, a.Issued, a.Until, boolInt(a.Withdraw), a.Signature)
	if err != nil {
		return errors.New("store unavailable")
	}
	if a.Withdraw {
		if _, err = tx.Exec(`DELETE FROM team_members WHERE team_key=? AND machine_id=?`, a.TeamKey, a.MachineID); err != nil {
			return errors.New("store unavailable")
		}
	} else {
		if _, err = tx.Exec(`INSERT OR IGNORE INTO team_members(team_key,machine_id,joined_at,revoked) VALUES(?,?,?,0)`,
			a.TeamKey, a.MachineID, a.Issued); err != nil {
			return errors.New("store unavailable")
		}
	}
	if err = tx.Commit(); err != nil {
		return errors.New("store unavailable")
	}
	return nil
}

// RotateInvite sets or rotates the invite token hash for a team while
// preserving existing members (including offline machines passed via KeepMembers).
func (s *Store) RotateInvite(req directory.RotateInviteRequest, now time.Time) error {
	if directory.VerifyRotateInvite(req, now) != nil {
		return ErrInvalid
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return errors.New("store unavailable")
	}
	defer tx.Rollback()

	nowMs := now.UnixMilli()
	if _, err = tx.Exec(`DELETE FROM machines WHERE until<=?`, nowMs); err != nil {
		return errors.New("store unavailable")
	}

	var oldHash, adminID string
	var oldEpoch, oldUpdated int64
	err = tx.QueryRow(`SELECT invite_hash,invite_epoch,admin_id,updated_at FROM team_invites WHERE team_key=?`, req.TeamKey).
		Scan(&oldHash, &oldEpoch, &adminID, &oldUpdated)
	if err == nil {
		if adminID != req.MachineID {
			return ErrForbidden
		}
		if req.InviteEpoch < oldEpoch {
			return ErrConflict
		}
		if req.InviteEpoch == oldEpoch {
			if req.InviteHash == oldHash && req.Issued == oldUpdated {
				return nil
			}
			return ErrConflict
		}
		if req.Issued < oldUpdated {
			return ErrConflict
		}
		if _, err = tx.Exec(`UPDATE team_invites SET invite_hash=?, invite_epoch=?, updated_at=? WHERE team_key=?`,
			req.InviteHash, req.InviteEpoch, req.Issued, req.TeamKey); err != nil {
			return errors.New("store unavailable")
		}
	} else if err == sql.ErrNoRows {
		if _, err = tx.Exec(`INSERT OR IGNORE INTO team_members(team_key,machine_id,joined_at,revoked)
		 SELECT team_key,machine_id,issued,0 FROM machines WHERE team_key=? AND withdraw=0`, req.TeamKey); err != nil {
			return errors.New("store unavailable")
		}
		var callerRevoked int
		rErr := tx.QueryRow(`SELECT revoked FROM team_members WHERE team_key=? AND machine_id=?`, req.TeamKey, req.MachineID).Scan(&callerRevoked)
		callerExists := false
		if rErr == nil {
			callerExists = true
			if callerRevoked != 0 {
				return ErrForbidden
			}
		} else if rErr != sql.ErrNoRows {
			return errors.New("store unavailable")
		}
		var activeMembers int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM team_members WHERE team_key=? AND revoked=0`, req.TeamKey).Scan(&activeMembers); err != nil {
			return errors.New("store unavailable")
		}
		if activeMembers > 0 && !callerExists {
			return ErrForbidden
		}
		if _, err = tx.Exec(`INSERT INTO team_invites(team_key,invite_hash,invite_epoch,admin_id,updated_at) VALUES(?,?,?,?,?)`,
			req.TeamKey, req.InviteHash, req.InviteEpoch, req.MachineID, req.Issued); err != nil {
			return errors.New("store unavailable")
		}
	} else {
		return errors.New("store unavailable")
	}

	var memberCount int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM team_members WHERE team_key=?`, req.TeamKey).Scan(&memberCount); err != nil {
		return errors.New("store unavailable")
	}
	keepList := make([]string, 0, len(req.KeepMembers)+1)
	keepList = append(keepList, req.MachineID)
	keepList = append(keepList, req.KeepMembers...)
	for _, mid := range keepList {
		var exists int
		qErr := tx.QueryRow(`SELECT 1 FROM team_members WHERE team_key=? AND machine_id=?`, req.TeamKey, mid).Scan(&exists)
		if qErr == nil {
			continue
		}
		if qErr != sql.ErrNoRows {
			return errors.New("store unavailable")
		}
		if memberCount >= maxTeamMembersPerTeam {
			return ErrFull
		}
		if _, err = tx.Exec(`INSERT OR IGNORE INTO team_members(team_key,machine_id,joined_at,revoked) VALUES(?,?,?,0)`,
			req.TeamKey, mid, req.Issued); err != nil {
			return errors.New("store unavailable")
		}
		memberCount++
	}
	if err = tx.Commit(); err != nil {
		return errors.New("store unavailable")
	}
	return nil
}

// ListMachines returns all non-expired, non-withdrawn machine announcements
// for teamKey ordered by machine_id. The returned slice is always non-nil so
// JSON encodes [] rather than null.
func (s *Store) ListMachines(teamKey string, now time.Time) ([]directory.MachineAnnouncement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT machine_id,machine_name,public_key,ip,port,issued,until,withdraw,signature
	 FROM machines WHERE team_key=? AND withdraw=0 AND until>? ORDER BY machine_id`, teamKey, now.UnixMilli())
	if err != nil {
		return nil, errors.New("store unavailable")
	}
	defer rows.Close()

	out := make([]directory.MachineAnnouncement, 0)
	for rows.Next() {
		var m directory.MachineAnnouncement
		var withdrawn int
		if err := rows.Scan(&m.MachineID, &m.MachineName, &m.PublicKey, &m.IP, &m.Port, &m.Issued, &m.Until, &withdrawn, &m.Signature); err != nil {
			return nil, errors.New("store unavailable")
		}
		m.Version = 1
		m.TeamKey = teamKey
		m.Withdraw = withdrawn != 0
		if directory.VerifyMachine(m, teamKey, now, s.loopback) != nil {
			continue
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.New("store unavailable")
	}
	return out, nil
}

func sameContent(a, b directory.Announcement) bool {
	return a.Version == b.Version && a.Key == b.Key && a.Pin() == b.Pin() &&
		string(a.PublicKey) == string(b.PublicKey) && a.IP == b.IP && a.Port == b.Port &&
		a.Issued == b.Issued && a.Until == b.Until && a.Withdraw == b.Withdraw
}

func sameMachineContent(a, b directory.MachineAnnouncement) bool {
	return a.MachineName == b.MachineName &&
		bytes.Equal(a.PublicKey, b.PublicKey) &&
		a.IP == b.IP &&
		a.Port == b.Port &&
		a.Until == b.Until &&
		a.Withdraw == b.Withdraw &&
		bytes.Equal(a.Signature, b.Signature)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
