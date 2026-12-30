package team

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	_ "modernc.org/sqlite"
)

type joinChallenge struct {
	challenge string
	issuedAt  int64
	pointer   string
	fetched   bool
}

type Store struct {
	db         *sql.DB
	path       string
	mu         sync.Mutex
	challenges map[string]joinChallenge
}

func (s *Store) ensureChallenges() map[string]joinChallenge {
	if s.challenges == nil {
		s.challenges = make(map[string]joinChallenge)
	}
	return s.challenges
}

func storeDSN(path string) (string, error) {
	if path == "" {
		return "", errors.New("team database path is required")
	}
	if path == ":memory:" {
		return path, nil
	}
	if strings.HasPrefix(path, "file:") {
		u, err := url.Parse(path)
		if err != nil {
			return "", err
		}
		query := u.Query()
		addStorePragmas(query)
		u.RawQuery = query.Encode()
		return u.String(), nil
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p := filepath.ToSlash(filepath.Clean(absPath))
	u := url.URL{Scheme: "file"}
	if runtime.GOOS == "windows" {
		switch {
		case len(p) >= 3 && p[1] == ':' && p[2] == '/':
			u.Path = "/" + p
		case strings.HasPrefix(p, "//"):
			parts := strings.SplitN(strings.TrimPrefix(p, "//"), "/", 2)
			if len(parts) != 2 || parts[0] == "" {
				return "", errors.New("invalid UNC database path")
			}
			u.Host = parts[0]
			u.Path = "/" + parts[1]
		default:
			u.Path = p
		}
	} else {
		u.Path = p
	}
	query := url.Values{}
	addStorePragmas(query)
	u.RawQuery = query.Encode()
	return u.String(), nil
}

func addStorePragmas(query url.Values) {
	query.Add("_pragma", "busy_timeout(5000)")
	query.Add("_pragma", "foreign_keys(1)")
	query.Add("_pragma", "synchronous(FULL)")
	query.Add("_pragma", "journal_size_limit(16777216)")
}

func Open(path string) (*Store, error) {
	dsn, err := storeDSN(path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	closeOnError := func(err error) (*Store, error) {
		_ = db.Close()
		return nil, err
	}
	if _, err = db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		return closeOnError(err)
	}
	if _, err = db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		return closeOnError(err)
	}
	if _, err = db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		return closeOnError(err)
	}
	if _, err = db.Exec(`PRAGMA synchronous=FULL`); err != nil {
		return closeOnError(err)
	}
	if _, err = db.Exec(`PRAGMA journal_size_limit=16777216`); err != nil {
		return closeOnError(err)
	}
	if _, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS projects (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			main_id TEXT NOT NULL DEFAULT '',
			version INTEGER NOT NULL DEFAULT 1,
			main_epoch INTEGER NOT NULL DEFAULT 1
		);
		CREATE TABLE IF NOT EXISTS members (
			id TEXT PRIMARY KEY,
			project TEXT NOT NULL REFERENCES projects(id),
			platform TEXT NOT NULL,
			native TEXT NOT NULL,
			alias TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT '',
			peer TEXT NOT NULL DEFAULT '',
			secret TEXT NOT NULL,
			state TEXT NOT NULL CHECK(state IN ('PENDING','READY')),
			task_tracker INTEGER NOT NULL DEFAULT 0,
			UNIQUE(project, alias)
		);
		CREATE UNIQUE INDEX IF NOT EXISTS members_platform_native ON members(platform,native);
		CREATE UNIQUE INDEX IF NOT EXISTS members_platform_peer ON members(platform,peer) WHERE peer <> '';
		CREATE INDEX IF NOT EXISTS members_project_state ON members(project,state);
	`); err != nil {
		return closeOnError(err)
	}
	if err = initMemberLifecycle(db); err != nil {
		return closeOnError(err)
	}
	if err = ensureRoleTimestamp(db); err != nil {
		return closeOnError(err)
	}
	if err = ensureMainEpoch(db); err != nil {
		return closeOnError(err)
	}
	if err = ensureTaskTrackerColumn(db); err != nil {
		return closeOnError(err)
	}
	if err = initMail(db); err != nil {
		return closeOnError(err)
	}
	if err = initTasksSchema(db); err != nil {
		return closeOnError(err)
	}
	if err = initGroupsSchema(db); err != nil {
		return closeOnError(err)
	}
	if err = initLanSchema(db); err != nil {
		return closeOnError(err)
	}
	if err = migrateLegacyMasterAliases(db); err != nil {
		return closeOnError(err)
	}
	return &Store{db: db, path: path, challenges: make(map[string]joinChallenge)}, nil
}

func ensureRoleTimestamp(db *sql.DB) error {
	column, err := memberRoleUpdatedAtColumn(context.Background(), db)
	if err != nil {
		return err
	}
	if column != "0" {
		return nil
	}
	_, err = db.Exec(`ALTER TABLE members ADD COLUMN role_updated_at INTEGER NOT NULL DEFAULT 0`)
	return err
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) ReadyCodex() ([]string, error) {
	rows, err := s.db.Query(`SELECT native FROM members m WHERE platform='codex' AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN')) ORDER BY native`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) QueuedCodex() ([]string, error) {
	now := time.Now().Unix()
	rows, err := s.db.Query(`SELECT m.native FROM members m WHERE m.platform='codex' AND m.state='READY' AND m.native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('LEFT','WITHDRAWN')) AND NOT EXISTS (SELECT 1 FROM session_takeover_grants g WHERE g.project=m.project AND g.from_member_id=m.id AND g.authorized_until>=?) AND EXISTS (
		SELECT 1 FROM mail_messages q WHERE q.project=m.project AND q.target_id=m.id AND q.route='center' AND q.state='QUEUED'
	) ORDER BY m.native`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) Do(r Request) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, err := s.do(r)
	if err == nil && out.Self.ID != "" {
		out.Self = publicMember(out.Self)
	}
	if err == nil && r.Op != "events" && r.Op != "leave" && r.Platform != "" && r.Native != "" {
		switch r.Op {
		case "whoami", "members", "find", "profile", "profile-bound", "profile-member", "verify", "status", "inbox", "mail-inbox-batch", "ack", "mail-ack-batch", "checkpoint", "takeover", "takeover-authorize", "takeover-escalate", "session-takeover", "session-takeover-authorize", "handoff-brief", "session-rotate", "send", "consume", "task-create", "task-update", "task-accept", "task-list", "task-show", "task-tracker", "group-create", "group-update", "group-delete", "group-disband", "group-list", "group-lead", "group-assign", "project-tier":
			var mainProject string
			var mainEpoch int64
			e := s.db.QueryRow(`SELECT p.id,p.main_epoch FROM members m JOIN projects p ON p.id=m.project
				WHERE m.platform=? AND ((m.native=?) OR (?=1 AND lower(m.native)=?))
				AND m.state='READY' AND p.main_id=m.id
				AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))`,
				r.Platform, r.Native, boolInt(uuidNative.MatchString(r.Native)), strings.ToLower(r.Native)).Scan(&mainProject, &mainEpoch)
			if e == nil {
				out.MainEpoch = mainEpoch
				var pending int64
				if pe := s.db.QueryRow(`SELECT COUNT(*) FROM member_events WHERE project=? AND confirmed_at=0`, mainProject).Scan(&pending); pe != nil {
					return Response{}, pe
				}
				out.PendingEvents = pending
			} else if !errors.Is(e, sql.ErrNoRows) {
				return Response{}, e
			}
			if he := s.fillMasterAndLeadHints(r, &out); he != nil {
				return Response{}, he
			}
		}
	}
	return out, err
}

func (s *Store) do(r Request) (Response, error) {
	switch r.Op {
	case "create":
		return s.create(r)
	case "join":
		return s.join(r)
	case "verify":
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		if err := s.ensureProjectNotRetired(me.Project); err != nil {
			return Response{}, err
		}
		return s.verify(r, me)
	case "leave":
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		if err := s.ensureProjectNotRetired(me.Project); err != nil {
			return Response{}, err
		}
		return s.leave(r, me)
	case "remove":
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		if err := s.ensureProjectNotRetired(me.Project); err != nil {
			return Response{}, err
		}
		return s.remove(r, me)
	case "departures":
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		if !isReadOnlyTeamOp(r.Op) {
			if err := s.ensureProjectNotRetired(me.Project); err != nil {
				return Response{}, err
			}
		}
		return s.departures(r, me)
	case "events":
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		return s.events(r, me)
	case "whoami", "members", "find", "profile", "profile-bound", "profile-member":
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		if me.State != "READY" && r.Op != "whoami" {
			return Response{}, errors.New("member is not READY")
		}
		if !isReadOnlyTeamOp(r.Op) {
			if err := s.ensureProjectNotRetired(me.Project); err != nil {
				return Response{}, err
			}
		}
		return s.directory(r, me)
	case "task-create", "task-update", "task-accept", "task-list", "task-show", "task-tracker":
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		if !isReadOnlyTeamOp(r.Op) {
			if err := s.ensureProjectNotRetired(me.Project); err != nil {
				return Response{}, err
			}
		}
		return s.taskOp(r, me)
	case "group-create", "group-update", "group-delete", "group-disband", "group-list", "group-lead", "group-assign", "project-tier":
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		return s.groupOp(r, me)
	default:
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		if !isReadOnlyTeamOp(r.Op) {
			if err := s.ensureProjectNotRetired(me.Project); err != nil {
				return Response{}, err
			}
		}
		if me.Platform == "antigravity" && me.State == "PENDING" && r.Op == "inbox" && uuidNative.MatchString(r.ID) {
			challenges := s.ensureChallenges()
			ch, ok := challenges[me.ID]
			if !ok || ch.pointer != r.ID || ch.issuedAt < time.Now().Unix()-300 {
				return Response{}, errors.New("no current verification message")
			}
			ch.fetched = true
			challenges[me.ID] = ch
			return Response{Project: me.Project, ID: r.ID, State: "PENDING", Challenge: ch.challenge}, nil
		}
		return s.mail(r, me)
	}
}

func (s *Store) create(r Request) (Response, error) {
	var err error
	r, err = normalizeRegistration(r, true)
	if err != nil {
		return Response{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	if existing, err := memberByNativeTx(tx, r.Platform, r.Native); err == nil {
		var name, digest string
		if err := tx.QueryRow(`SELECT p.name,m.secret FROM projects p JOIN members m ON m.project=p.id WHERE m.id=?`, existing.ID).Scan(&name, &digest); err != nil {
			return Response{}, err
		}
		if !secretMatches(digest, r.Secret) {
			if err := retiredCredential(tx, r.Secret); err != nil {
				return Response{}, err
			}
		}
		if exitState, err := lifecycleStateTx(tx, existing.ID); err != nil {
			return Response{}, err
		} else if exitState == "HANDOFF" {
			return Response{}, errors.New("member is in handoff")
		}
		if name != r.Project || !secretMatches(digest, r.Secret) {
			return Response{}, errors.New("native identity is already registered")
		}
		if err := checkMachineOwnership(existing.MachineID, r.MachineID); err != nil {
			return Response{}, err
		}
		if err := updateReconnectPeer(tx, existing, r); err != nil {
			return Response{}, err
		}
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		if existing.State == "READY" {
			return Response{Project: existing.Project, Name: name, Self: publicMember(existing)}, nil
		}
		return s.pendingResponse(existing, name)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Response{}, err
	} else if err := retiredCredential(tx, r.Secret); err != nil {
		return Response{}, err
	}
	peer, err := peerFor(r)
	if err != nil {
		return Response{}, err
	}
	if err := ensurePeerAvailable(tx, r.Platform, peer); err != nil {
		return Response{}, err
	}
	projectID, memberID := uid(), uid()
	alias, err := allocateAlias(tx, projectID, r.Alias, true)
	if err != nil {
		return Response{}, err
	}
	if _, err = tx.Exec(`INSERT INTO projects(id,name,main_id,version) VALUES(?,?,?,1)`, projectID, r.Project, memberID); err != nil {
		return Response{}, err
	}
	if _, err = tx.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state,machine_id,machine_name) VALUES(?,?,?,?,?,?,?,?, 'PENDING',?,?)`, memberID, projectID, r.Platform, r.Native, alias, r.Role, peer, secretDigest(r.Secret), r.MachineID, r.MachineName); err != nil {
		return Response{}, err
	}
	if err = tx.Commit(); err != nil {
		return Response{}, err
	}
	member := Member{ID: memberID, Project: projectID, Platform: r.Platform, Alias: alias, Role: r.Role, Peer: peer, State: "PENDING", Main: true, MachineID: r.MachineID, MachineName: r.MachineName}
	member = applyRoleProjection(member)
	return s.pendingResponse(member, r.Project)
}

func (s *Store) join(r Request) (Response, error) {
	var err error
	r, err = normalizeRegistration(r, false)
	if err != nil {
		return Response{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	projectID, projectName, err := resolveProject(tx, r.Project)
	if err != nil {
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, projectID); err != nil {
		return Response{}, err
	}
	if existing, err := memberByNativeTx(tx, r.Platform, r.Native); err == nil {
		var digest string
		if err := tx.QueryRow(`SELECT secret FROM members WHERE id=?`, existing.ID).Scan(&digest); err != nil {
			return Response{}, err
		}
		if !secretMatches(digest, r.Secret) {
			if err := retiredCredential(tx, r.Secret); err != nil {
				return Response{}, err
			}
		}
		if exitState, err := lifecycleStateTx(tx, existing.ID); err != nil {
			return Response{}, err
		} else if exitState == "HANDOFF" {
			return Response{}, errors.New("member is in handoff")
		}
		if existing.Project != projectID || !secretMatches(digest, r.Secret) {
			return Response{}, errors.New("native identity is already registered")
		}
		if err := checkMachineOwnership(existing.MachineID, r.MachineID); err != nil {
			return Response{}, err
		}
		if r.GroupID != "" && r.GroupID != existing.GroupID {
			return Response{}, groupErr("group_reassign_rejected", r.GroupID, "", "cannot change group via team join; use team group assign or the dashboard")
		}
		if err := updateReconnectPeer(tx, existing, r); err != nil {
			return Response{}, err
		}
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		if existing.State == "READY" {
			return Response{Project: projectID, Name: projectName, Self: publicMember(existing)}, nil
		}
		return s.pendingResponse(existing, projectName)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Response{}, err
	} else if err := retiredCredential(tx, r.Secret); err != nil {
		return Response{}, err
	}
	if r.GroupID != "" {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM groups WHERE project=? AND group_id=?)`, projectID, r.GroupID).Scan(&exists); err != nil {
			return Response{}, err
		}
		if !exists {
			return Response{}, groupErr("group_not_found", r.GroupID, "", fmt.Sprintf("group @group:%s was not found in this project", r.GroupID))
		}
	}
	memberID := uid()
	alias, err := allocateAlias(tx, projectID, r.Alias, false)
	if err != nil {
		return Response{}, err
	}
	peer, err := peerFor(r)
	if err != nil {
		return Response{}, err
	}
	if err := ensurePeerAvailable(tx, r.Platform, peer); err != nil {
		return Response{}, err
	}
	if _, err = tx.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state,group_id,machine_id,machine_name) VALUES(?,?,?,?,?,?,?,?, 'PENDING',?,?,?)`, memberID, projectID, r.Platform, r.Native, alias, r.Role, peer, secretDigest(r.Secret), r.GroupID, r.MachineID, r.MachineName); err != nil {
		return Response{}, err
	}
	if _, err = tx.Exec(`UPDATE projects SET version=version+1 WHERE id=?`, projectID); err != nil {
		return Response{}, err
	}
	if err = tx.Commit(); err != nil {
		return Response{}, err
	}
	member := Member{ID: memberID, Project: projectID, Platform: r.Platform, Alias: alias, Role: r.Role, Peer: peer, State: "PENDING", GroupID: r.GroupID, MachineID: r.MachineID, MachineName: r.MachineName}
	member = applyRoleProjection(member)
	return s.pendingResponse(member, projectName)
}

func (s *Store) SetMain(project, target string, expected int64) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	if project == "" {
		return Response{}, errors.New("project not found")
	}
	if !strings.HasPrefix(target, "@") || strings.EqualFold(strings.TrimSpace(target), "@master") {
		return Response{}, errors.New("target not found or not READY")
	}
	alias := target[1:]
	if !safeAlias.MatchString(alias) || alias == "master" || len([]rune(alias)) > maxAliasRunes {
		return Response{}, errors.New("target not found or not READY")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var name, currentMain string
	var version, mainEpoch int64
	if err := tx.QueryRow(`SELECT name,version,main_id,main_epoch FROM projects WHERE id=?`, project).Scan(&name, &version, &currentMain, &mainEpoch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("project not found")
		}
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	if version != expected {
		return Response{}, errors.New("stale project version")
	}
	var member Member
	err = tx.QueryRow(`SELECT id,project,platform,alias,role,peer,state,role_updated_at,task_tracker,group_id,machine_id,machine_name FROM members WHERE project=? AND alias=? AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state='HANDOFF')`, project, alias).
		Scan(&member.ID, &member.Project, &member.Platform, &member.Alias, &member.Role, &member.Peer, &member.State, &member.RoleUpdatedAt, &member.TaskTracker, &member.GroupID, &member.MachineID, &member.MachineName)
	if errors.Is(err, sql.ErrNoRows) {
		return Response{}, errors.New("target not found or not READY")
	}
	if err != nil {
		return Response{}, err
	}
	if currentMain == member.ID {
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		member.Main = true
		return Response{Project: project, Name: name, ID: member.ID, State: "MAIN_SET", Version: version, MainEpoch: mainEpoch, Self: publicMember(member)}, nil
	}
	previousMain := ""
	if currentMain != "" {
		_ = tx.QueryRow(`SELECT alias FROM members WHERE id=? AND project=?`, currentMain, project).Scan(&previousMain)
	}
	now := time.Now().Unix()
	nextEpoch := mainEpoch + 1
	res, err := tx.Exec(`UPDATE projects SET main_id=?,version=version+1,main_epoch=? WHERE id=? AND version=?`, member.ID, nextEpoch, project, expected)
	if err != nil {
		return Response{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Response{}, err
	} else if n != 1 {
		return Response{}, errors.New("stale project version")
	}
	if _, err := vacateGroupLeadTx(tx, project, member.ID, member.Alias, now, version+1); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`UPDATE members SET group_id='' WHERE id=? AND project=?`, member.ID, project); err != nil {
		return Response{}, err
	}
	member.GroupID = ""
	if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,'MAIN_CHANGED',?,?,?)`, project, member.ID, member.Alias, now, version+1); err != nil {
		return Response{}, err
	}
	var pendingEvents, pendingMail, unknownMail int64
	if err := tx.QueryRow(`SELECT COUNT(*) FROM member_events WHERE project=? AND confirmed_at=0`, project).Scan(&pendingEvents); err != nil {
		return Response{}, err
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED'`, project).Scan(&pendingMail); err != nil {
		return Response{}, err
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND state='UNKNOWN' AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED'`, project).Scan(&unknownMail); err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	member.Main = true
	return Response{
		Project:       project,
		Name:          name,
		ID:            member.ID,
		State:         "MAIN_SET",
		Version:       version + 1,
		MainEpoch:     nextEpoch,
		PreviousMain:  previousMain,
		PendingEvents: pendingEvents,
		Counts:        map[string]int64{"pending": pendingMail, "unknown": unknownMail},
		Self:          publicMember(member),
	}, nil
}

const (
	maxProjectNameRunes = 128
	maxRoleRunes        = 256
	maxAliasRunes       = 64
	maxNativeBytes      = 512
	maxSecretBytes      = 4096
)

var safeClaudePeer = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
var hexNative = regexp.MustCompile(`^[a-f0-9]+$`)
var uuidNative = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var safeAlias = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func normalizeRegistration(r Request, creating bool) (Request, error) {
	r.Platform = strings.ToLower(strings.TrimSpace(r.Platform))
	if !IsKnownPlatform(r.Platform) {
		return Request{}, errors.New("unsupported platform")
	}
	r.Native = strings.TrimSpace(r.Native)
	if r.Native == "" || len(r.Native) > maxNativeBytes || strings.IndexFunc(r.Native, unicode.IsControl) >= 0 {
		return Request{}, errors.New("invalid native identity")
	}
	if strings.HasPrefix(strings.ToLower(r.Native), "retired:") {
		return Request{}, errors.New("invalid native identity")
	}
	if uuidNative.MatchString(r.Native) {
		r.Native = strings.ToLower(r.Native)
	}
	if err := validatePlatformNativeID(r.Platform, r.Native); err != nil {
		return Request{}, err
	}
	if r.Secret == "" || len(r.Secret) > maxSecretBytes {
		return Request{}, errors.New("invalid member secret")
	}
	var err error
	r.Role, err = cleanField(r.Role, maxRoleRunes, false)
	if err != nil {
		return Request{}, errors.New("profile is too long")
	}
	if creating {
		if strings.TrimSpace(r.GroupID) != "" {
			return Request{}, groupErr("group_invalid_field", "", "", "team create does not accept --group")
		}
		r.Project, err = cleanField(r.Project, maxProjectNameRunes, true)
	} else {
		r.Project = strings.TrimSpace(r.Project)
		if r.Project == "" || len([]rune(r.Project)) > maxProjectNameRunes {
			err = errors.New("invalid project")
		}
		if err == nil && strings.TrimSpace(r.GroupID) != "" {
			gid, gErr := normalizeGroupIDInput(r.GroupID)
			if gErr != nil {
				return Request{}, gErr
			}
			r.GroupID = gid
		}
	}
	if err != nil {
		return Request{}, errors.New("invalid project name")
	}
	if strings.TrimSpace(r.Alias) != "" {
		r.Alias = normalizeAlias(r.Alias)
		if len([]rune(r.Alias)) > maxAliasRunes {
			return Request{}, errors.New("alias is too long")
		}
	}
	r.Peer = strings.TrimSpace(r.Peer)
	if _, err := peerFor(r); err != nil {
		return Request{}, err
	}
	r.MachineID = normalizeMachineID(r.MachineID)
	if len(r.MachineID) > 128 || strings.IndexFunc(r.MachineID, unicode.IsControl) >= 0 {
		return Request{}, errors.New("invalid machine_id")
	}
	r.MachineName, err = cleanField(r.MachineName, 128, false)
	if err != nil {
		return Request{}, errors.New("invalid machine_name")
	}
	return r, nil
}

func cleanField(value string, maxRunes int, required bool) (string, error) {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	if required && value == "" {
		return "", errors.New("field is required")
	}
	if len([]rune(value)) > maxRunes {
		return "", errors.New("field is too long")
	}
	return value, nil
}

func resolveProject(tx *sql.Tx, value string) (id, name string, err error) {
	if value == "" {
		return "", "", errors.New("project not found")
	}
	err = tx.QueryRow(`SELECT id,name FROM projects WHERE id=?`, value).Scan(&id, &name)
	if err == nil {
		return id, name, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	cleaned, cleanErr := cleanField(value, maxProjectNameRunes, true)
	if cleanErr != nil {
		return "", "", errors.New("project not found")
	}
	rows, err := tx.Query(`SELECT id,name FROM projects WHERE name=? COLLATE NOCASE ORDER BY id LIMIT 2`, cleaned)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return "", "", err
		}
		return "", "", errors.New("project not found")
	}
	if err := rows.Scan(&id, &name); err != nil {
		return "", "", err
	}
	if rows.Next() {
		return "", "", errors.New("project name is ambiguous")
	}
	if err := rows.Err(); err != nil {
		return "", "", err
	}
	return id, name, nil
}

func memberByNativeTx(tx *sql.Tx, platform, native string) (Member, error) {
	var m Member
	err := tx.QueryRow(`SELECT id,project,platform,alias,role,peer,state,role_updated_at,task_tracker,group_id,machine_id,machine_name FROM members WHERE platform=? AND native=?`, platform, native).
		Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State, &m.RoleUpdatedAt, &m.TaskTracker, &m.GroupID, &m.MachineID, &m.MachineName)
	if err == nil && uuidNative.MatchString(native) {
		var matches int
		if countErr := tx.QueryRow(`SELECT COUNT(*) FROM members WHERE platform=? AND lower(native)=? AND native NOT LIKE 'retired:%'`, platform, strings.ToLower(native)).Scan(&matches); countErr != nil {
			return Member{}, countErr
		}
		if matches > 1 {
			return Member{}, errors.New("native UUID identity is ambiguous")
		}
	}
	if errors.Is(err, sql.ErrNoRows) && uuidNative.MatchString(native) {
		rows, queryErr := tx.Query(`SELECT id,project,platform,alias,role,peer,state,role_updated_at,task_tracker,group_id,machine_id,machine_name FROM members WHERE platform=? AND lower(native)=? AND native NOT LIKE 'retired:%' ORDER BY id LIMIT 2`, platform, strings.ToLower(native))
		if queryErr != nil {
			return Member{}, queryErr
		}
		defer rows.Close()
		if !rows.Next() {
			if rows.Err() != nil {
				return Member{}, rows.Err()
			}
			return Member{}, sql.ErrNoRows
		}
		if err := rows.Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State, &m.RoleUpdatedAt, &m.TaskTracker, &m.GroupID, &m.MachineID, &m.MachineName); err != nil {
			return Member{}, err
		}
		if rows.Next() {
			return Member{}, errors.New("native UUID identity is ambiguous")
		}
		if err := rows.Err(); err != nil {
			return Member{}, err
		}
		err = nil
	}
	if err != nil {
		return Member{}, err
	}
	var main string
	if err := tx.QueryRow(`SELECT main_id FROM projects WHERE id=?`, m.Project).Scan(&main); err != nil {
		return Member{}, err
	}
	m.Main = main == m.ID
	m = applyRoleProjection(m)
	return m, nil
}

func ensurePeerAvailable(tx *sql.Tx, platform, peer string) error {
	if peer == "" {
		return nil
	}
	var exists int
	err := tx.QueryRow(`SELECT 1 FROM members WHERE platform=? AND peer=? AND native NOT LIKE 'retired:%'`, platform, peer).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("peer is already registered")
}

func updateReconnectPeer(tx *sql.Tx, existing Member, r Request) error {
	peer, changed, err := reconnectPeer(tx, existing, r)
	if err != nil || !changed {
		return err
	}
	if err := ensurePeerAvailable(tx, existing.Platform, peer); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE members SET peer=? WHERE id=?`, peer, existing.ID); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE projects SET version=version+1 WHERE id=?`, existing.Project)
	return err
}

func reconnectPeer(tx *sql.Tx, existing Member, r Request) (string, bool, error) {
	if existing.Platform != "claude" || r.Peer == "" || r.Peer == existing.Peer {
		return "", false, nil
	}
	if existing.Peer != "" {
		return "", false, errors.New("member peer cannot be changed")
	}
	if _, err := peerFor(Request{Platform: existing.Platform, Native: r.Native, Peer: r.Peer}); err != nil {
		return "", false, err
	}
	var native string
	if err := tx.QueryRow(`SELECT native FROM members WHERE id=?`, existing.ID).Scan(&native); err != nil {
		return "", false, err
	}
	want := claudePeerForNative(native)
	if want == "" || r.Peer != want {
		return "", false, errors.New("peer does not match native identity")
	}
	return r.Peer, true, nil
}

func ensureMainEpoch(db *sql.DB) error {
	var exists bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('projects') WHERE name='main_epoch')`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := db.Exec(`ALTER TABLE projects ADD COLUMN main_epoch INTEGER NOT NULL DEFAULT 1`)
	return err
}

func migrateLegacyMasterAliases(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id,project FROM members WHERE alias='master' ORDER BY project,id`)
	if err != nil {
		return err
	}
	type legacyAlias struct{ member, project string }
	var legacy []legacyAlias
	for rows.Next() {
		var item legacyAlias
		if err := rows.Scan(&item.member, &item.project); err != nil {
			rows.Close()
			return err
		}
		legacy = append(legacy, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range legacy {
		alias, err := allocateAlias(tx, item.project, "creator", true)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE members SET alias=? WHERE id=?`, alias, item.member); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=?`, item.project); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func claudePeerForNative(native string) string {
	compact := strings.ReplaceAll(strings.ToLower(native), "-", "")
	if len(compact) < 12 || !hexNative.MatchString(compact) {
		return ""
	}
	return "al-" + compact[:12]
}

func (s *Store) verify(r Request, me Member) (Response, error) {
	if me.State == "READY" {
		return Response{}, errors.New("member is already READY")
	}
	if me.State != "PENDING" {
		return Response{}, errors.New("member is not PENDING")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	ch, ok := s.ensureChallenges()[me.ID]
	if !ok || (ch.pointer != "" && !ch.fetched) || r.Challenge == "" || ch.challenge != r.Challenge || ch.issuedAt < time.Now().Unix()-300 {
		return Response{}, errors.New("invalid or expired challenge")
	}
	r.Peer = strings.TrimSpace(r.Peer)
	peer, peerChanged, err := reconnectPeer(tx, me, r)
	if err != nil {
		return Response{}, err
	}
	if peerChanged {
		if err := ensurePeerAvailable(tx, me.Platform, peer); err != nil {
			return Response{}, err
		}
		if _, err := tx.Exec(`UPDATE members SET peer=? WHERE id=?`, peer, me.ID); err != nil {
			return Response{}, err
		}
	}
	var updatedAt int64
	if err := tx.QueryRow(`UPDATE members SET state='READY', role_updated_at=CASE WHEN role_updated_at=0 THEN unixepoch() ELSE role_updated_at END WHERE id=? AND state='PENDING' RETURNING role_updated_at`, me.ID).Scan(&updatedAt); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=?`, me.Project); err != nil {
		return Response{}, err
	}
	var joinedVersion int64
	if err := tx.QueryRow(`SELECT version FROM projects WHERE id=?`, me.Project).Scan(&joinedVersion); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,'JOINED',?,unixepoch(),?)`, me.Project, me.ID, me.Alias, joinedVersion); err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	delete(s.ensureChallenges(), me.ID)
	me.State = "READY"
	me.RoleUpdatedAt = updatedAt
	me = applyRoleProjection(me)
	version, err := s.version(me.Project)
	if err != nil {
		return Response{}, err
	}
	out := Response{Project: me.Project, Self: publicMember(me), Version: version}
	if fromAlias := activeRotateFromAlias(s.db, me.Project, me.ID, time.Now().Unix()); fromAlias != "" {
		out.Warning = fmt.Sprintf("Active session-rotate authorization for @%s: immediately run `team session-rotate --from @%s` in this same turn to complete handoff and retire @%s.", fromAlias, fromAlias, fromAlias)
	}
	return out, nil
}

func (s *Store) directory(r Request, me Member) (Response, error) {
	version, err := s.version(me.Project)
	if err != nil {
		return Response{}, err
	}
	out := Response{Project: me.Project, Version: version, Self: publicMember(me)}
	var name string
	if err := s.db.QueryRow(`SELECT name FROM projects WHERE id=?`, me.Project).Scan(&name); err != nil {
		return Response{}, err
	}
	out.Name = name
	if r.Op == "whoami" || r.Op == "profile" || r.Op == "profile-bound" || r.Op == "profile-member" {
		out.Self = applyRoleProjection(out.Self)
		if r.Op == "profile" || r.Op == "profile-bound" {
			if me.State != "READY" {
				return Response{}, errors.New("member is not READY")
			}
			if r.Op == "profile-bound" && (r.Project == "" || r.Alias == "") {
				return Response{}, errors.New("profile project and alias are required")
			}
			if r.Op == "profile-bound" && (r.Project != me.Project || strings.TrimSpace(r.Alias) != r.Alias || strings.Contains(r.Alias, "@") || r.Alias != me.Alias) {
				return Response{}, errors.New("profile scope does not match authenticated member")
			}
			if r.Op == "profile" && r.Alias != "" && (strings.TrimSpace(r.Alias) != r.Alias || strings.Contains(r.Alias, "@") || r.Alias != me.Alias) {
				return Response{}, errors.New("profile scope does not match authenticated member")
			}
			role, err := cleanField(r.Role, maxRoleRunes, false)
			if err != nil {
				return Response{}, errors.New("profile role exceeds 256 characters")
			}
			if role == "" {
				return Response{}, errors.New("profile role cannot be empty")
			}
			tx, err := s.db.Begin()
			if err != nil {
				return Response{}, err
			}
			defer tx.Rollback()
			var currentVersion int64
			if err := tx.QueryRow(`SELECT version FROM projects WHERE id=?`, me.Project).Scan(&currentVersion); err != nil {
				return Response{}, err
			}
			if r.Limit > 0 && currentVersion != int64(r.Limit) {
				return Response{}, errors.New("stale project version")
			}
			var raw string
			if err := tx.QueryRow(`SELECT role FROM members WHERE id=?`, me.ID).Scan(&raw); err != nil {
				return Response{}, err
			}
			old, _ := cleanField(raw, maxRoleRunes, false)
			if equivalentRoleInput(old, role) {
				if err := tx.Commit(); err != nil {
					return Response{}, err
				}
				out.Version = currentVersion
				return out, nil
			}
			var roleAt int64
			if err := tx.QueryRow(`UPDATE members SET role=?,role_updated_at=unixepoch() WHERE id=? RETURNING role_updated_at`, role, me.ID).Scan(&roleAt); err != nil {
				return Response{}, err
			}
			res, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, me.Project, currentVersion)
			if err != nil {
				return Response{}, err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return Response{}, errors.New("stale project version")
			}
			if err := tx.Commit(); err != nil {
				return Response{}, err
			}
			out.Self.Role = role
			out.Self.RoleSource = ""
			out.Self.RoleUpdatedAt = roleAt
			out.Self = applyRoleProjection(out.Self)
			out.Version = currentVersion + 1
		}
		if r.Op == "profile-member" {
			if me.State != "READY" {
				return Response{}, errors.New("member is not READY")
			}
			if r.Project == "" || r.Alias == "" {
				return Response{}, errors.New("profile project and alias are required")
			}
			if r.Project != me.Project {
				return Response{}, errors.New("profile scope does not match authenticated member")
			}
			if strings.TrimSpace(r.Alias) != r.Alias || strings.Contains(r.Alias, "@") || !safeAlias.MatchString(r.Alias) || r.Alias == "master" {
				return Response{}, errors.New("profile target alias must be an exact personal alias")
			}
			if !me.Main {
				if r.Alias == me.Alias {
					return Response{}, errors.New("scoped self profile update requires --self-only")
				}
				return Response{}, errors.New("only the current project master may update another member's role")
			}
			role, err := cleanField(r.Role, maxRoleRunes, false)
			if err != nil {
				return Response{}, errors.New("profile role exceeds 256 characters")
			}
			if role == "" {
				return Response{}, errors.New("profile role cannot be empty")
			}
			tx, err := s.db.Begin()
			if err != nil {
				return Response{}, err
			}
			defer tx.Rollback()
			var currentVersion int64
			var currentMain string
			if err := tx.QueryRow(`SELECT version,main_id FROM projects WHERE id=?`, me.Project).Scan(&currentVersion, &currentMain); err != nil {
				return Response{}, err
			}
			if currentMain != me.ID {
				return Response{}, errors.New("only the current project master may update another member's role")
			}
			if r.Limit > 0 && currentVersion != int64(r.Limit) {
				return Response{}, errors.New("stale project version")
			}
			var target Member
			err = tx.QueryRow(`SELECT id,project,platform,alias,role,peer,state,role_updated_at,task_tracker,group_id,machine_id,machine_name FROM members WHERE project=? AND alias=? AND native NOT LIKE 'retired:%'`, me.Project, r.Alias).
				Scan(&target.ID, &target.Project, &target.Platform, &target.Alias, &target.Role, &target.Peer, &target.State, &target.RoleUpdatedAt, &target.TaskTracker, &target.GroupID, &target.MachineID, &target.MachineName)
			if errors.Is(err, sql.ErrNoRows) {
				return Response{}, errors.New("target member not found")
			}
			if err != nil {
				return Response{}, err
			}
			exitState, err := lifecycleStateTx(tx, target.ID)
			if err != nil {
				return Response{}, err
			}
			if exitState == "LEFT" || exitState == "WITHDRAWN" {
				return Response{}, errors.New("target member not found")
			}
			if exitState == "HANDOFF" {
				return Response{}, errors.New("target member is in handoff")
			}
			if target.State != "READY" {
				return Response{}, errors.New("target not found or not READY")
			}
			target.Main = target.ID == currentMain
			old, _ := cleanField(target.Role, maxRoleRunes, false)
			if equivalentRoleInput(old, role) {
				if err := tx.Commit(); err != nil {
					return Response{}, err
				}
				target = applyRoleProjection(target)
				if target.ID == me.ID {
					out.Self = publicMember(target)
				}
				return Response{
					Project: me.Project,
					Name:    name,
					Version: currentVersion,
					Target:  "@" + target.Alias,
					Self:    out.Self,
					Members: []Member{publicMember(target)},
				}, nil
			}
			var roleAt int64
			if err := tx.QueryRow(`UPDATE members SET role=?,role_updated_at=unixepoch() WHERE id=? AND project=? RETURNING role_updated_at`, role, target.ID, me.Project).Scan(&roleAt); err != nil {
				return Response{}, err
			}
			res, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, me.Project, currentVersion)
			if err != nil {
				return Response{}, err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return Response{}, errors.New("stale project version")
			}
			if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,'ROLE_UPDATED',?,unixepoch(),?)`, me.Project, target.ID, target.Alias, currentVersion+1); err != nil {
				return Response{}, err
			}
			if err := tx.Commit(); err != nil {
				return Response{}, err
			}
			target.Role = role
			target.RoleSource = ""
			target.RoleUpdatedAt = roleAt
			target = applyRoleProjection(target)
			if target.ID == me.ID {
				out.Self = publicMember(target)
			}
			return Response{
				Project: me.Project,
				Name:    name,
				Version: currentVersion + 1,
				Target:  "@" + target.Alias,
				Self:    out.Self,
				Members: []Member{publicMember(target)},
			}, nil
		}
		if r.Op == "whoami" && me.State == "READY" {
			if sum, sumErr := taskSummaryForMemberTx(s.db, me.Project, me); sumErr == nil && sum != nil {
				out.TaskSummary = sum
			}
			if me.GroupID != "" {
				st, stErr := lookupGroupLeadState(s.db, me.Project, me.GroupID)
				if stErr == nil && st.exists {
					out.Self.GroupName = st.name
					if st.leadReady && st.leadAlias != "" {
						out.Self.GroupLeadAlias = st.leadAlias
					}
					if st.leadID == me.ID {
						out.Self.GroupLead = true
					}
				}
			}
		}
		return out, nil
	}
	if me.State != "READY" {
		return Response{}, errors.New("member is not READY")
	}
	main, err := mainID(s.db, me.Project)
	if err != nil {
		return Response{}, err
	}
	leadInfo := make(map[string]struct {
		id    string
		epoch int64
		name  string
	})
	if gRows, gErr := s.db.Query(`SELECT group_id,name,lead_member_id,lead_epoch FROM groups WHERE project=?`, me.Project); gErr == nil {
		for gRows.Next() {
			var gid, gname, lid string
			var epoch int64
			if sErr := gRows.Scan(&gid, &gname, &lid, &epoch); sErr == nil {
				leadInfo[gid] = struct {
					id    string
					epoch int64
					name  string
				}{id: lid, epoch: epoch, name: gname}
			}
		}
		_ = gRows.Close()
	}
	rows, err := s.db.Query(`SELECT id,project,platform,alias,role,peer,state,role_updated_at,task_tracker,group_id,machine_id,machine_name FROM members WHERE project=? AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state='HANDOFF') ORDER BY alias`, me.Project)
	if err != nil {
		return Response{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State, &m.RoleUpdatedAt, &m.TaskTracker, &m.GroupID, &m.MachineID, &m.MachineName); err != nil {
			return Response{}, err
		}
		m.Main = m.ID == main
		if m.GroupID != "" {
			if gi, ok := leadInfo[m.GroupID]; ok {
				m.GroupName = gi.name
				if gi.id == m.ID {
					m.GroupLead = true
					m.LeadEpoch = gi.epoch
				}
			}
		}
		m = applyRoleProjection(m)
		if r.Op == "find" && !matchesQuery(m, r.Query) {
			continue
		}
		m.Peer = ""
		out.Members = append(out.Members, m)
	}
	return out, rows.Err()
}

func (s *Store) authenticate(r Request) (Member, error) {
	if r.Platform == "" || r.Native == "" || r.Secret == "" {
		return Member{}, errors.New("platform, native, and secret are required")
	}
	var m Member
	var digest string
	rows, err := s.db.Query(`SELECT id,project,platform,native,alias,role,peer,state,secret,role_updated_at,task_tracker,group_id,machine_id,machine_name FROM members WHERE platform=? AND ((native=?) OR (?=1 AND lower(native)=?)) AND native NOT LIKE 'retired:%' ORDER BY CASE WHEN native=? THEN 0 ELSE 1 END LIMIT 2`, r.Platform, r.Native, boolInt(uuidNative.MatchString(r.Native)), strings.ToLower(r.Native), r.Native)
	if err != nil {
		return Member{}, err
	}
	if !rows.Next() {
		rows.Close()
		return Member{}, errors.New("authentication failed")
	}
	err = rows.Scan(&m.ID, &m.Project, &m.Platform, &m.Native, &m.Alias, &m.Role, &m.Peer, &m.State, &digest, &m.RoleUpdatedAt, &m.TaskTracker, &m.GroupID, &m.MachineID, &m.MachineName)
	if err != nil {
		rows.Close()
		return Member{}, err
	}
	if rows.Next() {
		rows.Close()
		return Member{}, errors.New("authentication failed")
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Member{}, err
	}
	if err := rows.Close(); err != nil {
		return Member{}, err
	}
	if err != nil || !secretMatches(digest, r.Secret) || (r.Project != "" && r.Project != m.Project) {
		return Member{}, errors.New("authentication failed")
	}
	if err := checkMachineOwnership(m.MachineID, r.MachineID); err != nil {
		return Member{}, err
	}
	exitState, err := lifecycleState(s.db, m.ID)
	if err != nil {
		return Member{}, err
	}
	if exitState == "LEFT" || exitState == "WITHDRAWN" {
		return Member{}, errors.New("authentication failed")
	}
	if exitState == "HANDOFF" {
		m.State = "HANDOFF"
	}
	main, err := mainID(s.db, m.Project)
	if err != nil {
		return Member{}, err
	}
	m.Main = main == m.ID
	return m, nil
}

func (s *Store) pendingResponse(m Member, name string) (Response, error) {
	version, err := s.version(m.Project)
	if err != nil {
		return Response{}, err
	}
	var challenge string
	challenges := s.ensureChallenges()
	if m.Platform == "antigravity" {
		// Start the five-minute window when the Sidecar claims this control message.
		delete(challenges, m.ID)
	} else {
		now := time.Now().Unix()
		ch, ok := challenges[m.ID]
		if !ok || ch.issuedAt < now-300 {
			challenge = uid()
			challenges[m.ID] = joinChallenge{challenge: challenge, issuedAt: now}
		} else {
			challenge = ch.challenge
		}
	}
	return Response{Project: m.Project, Name: name, Self: publicMember(m), Challenge: challenge, Version: version}, nil
}

// BeginAGYChallenge returns only the lookup ID to the dispatch process.
func (s *Store) BeginAGYChallenge(memberID string) (string, error) {
	return s.beginAGYChallenge(memberID, "", "")
}

// BeginAGYChallengeForMachine starts an Antigravity join challenge for a
// pending remote member owned by machineID in project and returns only the
// opaque lookup pointer ID.
func (s *Store) BeginAGYChallengeForMachine(project, memberID, machineID string) (string, error) {
	project = strings.TrimSpace(project)
	machineID = normalizeMachineID(machineID)
	if project == "" || machineID == "" {
		return "", errors.New("project and machine ID are required")
	}
	return s.beginAGYChallenge(memberID, project, machineID)
}

func (s *Store) beginAGYChallenge(memberID, project, machineID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var active bool
	var err error
	if project != "" && machineID != "" {
		err = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM members WHERE id=? AND project=? AND lower(machine_id)=lower(?) AND platform='antigravity' AND state='PENDING' AND native NOT LIKE 'retired:%')`, memberID, project, machineID).Scan(&active)
	} else {
		err = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM members WHERE id=? AND platform='antigravity' AND state='PENDING' AND native NOT LIKE 'retired:%')`, memberID).Scan(&active)
	}
	if err != nil {
		return "", err
	}
	if !active {
		return "", errors.New("inactive Antigravity binding")
	}
	pointer := uid()
	s.ensureChallenges()[memberID] = joinChallenge{
		challenge: uid(),
		issuedAt:  time.Now().Unix(),
		pointer:   pointer,
		fetched:   false,
	}
	return pointer, nil
}

// CancelAGYChallenge removes only the still-unread, current challenge pointer
// for this pending Antigravity member.
func (s *Store) CancelAGYChallenge(memberID, native, pointer string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if memberID == "" || !uuidNative.MatchString(native) || pointer == "" {
		return errors.New("invalid Antigravity challenge cancellation")
	}
	challenges := s.ensureChallenges()
	ch, ok := challenges[memberID]
	if !ok || ch.pointer == "" || ch.pointer != pointer || ch.fetched || ch.issuedAt < time.Now().Unix()-300 {
		return errors.New("Antigravity challenge is no longer cancellable")
	}
	var pending bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM members WHERE id=? AND native=? AND platform='antigravity' AND state='PENDING')`, memberID, native).Scan(&pending); err != nil {
		return err
	}
	if !pending {
		return errors.New("Antigravity challenge is no longer cancellable")
	}
	delete(challenges, memberID)
	return nil
}

// AGYMember checks a lifecycle signal without recording it as a mailbox action.
func (s *Store) AGYMember(r Request) (Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Platform != "antigravity" || !uuidNative.MatchString(r.Native) {
		return Member{}, errors.New("invalid Antigravity identity")
	}
	return s.authenticate(r)
}

func (s *Store) target(project, alias string) (Member, error) {
	var m Member
	var err error
	if len(alias) >= 7 && strings.EqualFold(alias[:7], "@group:") {
		gid := strings.ToLower(strings.TrimSpace(alias[7:]))
		return resolveGroupLeadTargetTx(s.db, project, gid)
	}
	if strings.EqualFold(strings.TrimPrefix(alias, "@"), "master") {
		var main string
		if err = s.db.QueryRow(`SELECT main_id FROM projects WHERE id=?`, project).Scan(&main); err == nil {
			err = s.db.QueryRow(`SELECT id,project,platform,alias,role,peer,state,group_id,machine_id,machine_name FROM members WHERE id=? AND project=? AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state='HANDOFF')`, main, project).Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State, &m.GroupID, &m.MachineID, &m.MachineName)
		}
	} else {
		alias = strings.TrimPrefix(alias, "@")
		err = s.db.QueryRow(`SELECT id,project,platform,alias,role,peer,state,group_id,machine_id,machine_name FROM members WHERE project=? AND alias=? AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state='HANDOFF')`, project, alias).Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State, &m.GroupID, &m.MachineID, &m.MachineName)
	}
	if err != nil {
		return Member{}, fmt.Errorf("target not found or not READY: %w", err)
	}
	main, err := mainID(s.db, project)
	if err != nil {
		return Member{}, err
	}
	m.Main = main == m.ID
	return m, nil
}

func allocateAlias(tx *sql.Tx, project, requested string, creating bool) (string, error) {
	base := normalizeAlias(requested)
	if base == "master" && creating {
		base = "creator"
	} else if base == "master" || !creating && requested == "" {
		base = "member"
	}
	if creating && strings.TrimSpace(requested) == "" {
		base = "creator"
	}
	for n := 1; ; n++ {
		candidate := base
		if n > 1 {
			candidate = fmt.Sprintf("%s-%d", base, n)
		}
		var exists int
		err := tx.QueryRow(`SELECT 1 FROM members WHERE project=? AND alias=?`, project, candidate).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
	}
}

var aliasInvalid = regexp.MustCompile(`[^a-z0-9]+`)
var aliasDashes = regexp.MustCompile(`-+`)

func normalizeAlias(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.TrimLeft(value, "@")
	value = aliasInvalid.ReplaceAllString(value, "-")
	value = strings.Trim(aliasDashes.ReplaceAllString(value, "-"), "-")
	if value == "" {
		return "member"
	}
	return value
}

func matchesQuery(m Member, query string) bool {
	query = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(query), "@"))
	if query == "" {
		return true
	}
	return strings.Contains(strings.ToLower(m.Alias+" "+m.Role+" "+m.Platform), query)
}

func applyRoleProjection(m Member) Member {
	if m.RoleSource != "" {
		return m
	}
	m.Role, m.RoleSource = projectRole(m.Role, m.Main)
	if m.RoleSource == "main_default" {
		m.RoleUpdatedAt = 0
	}
	return m
}

func equivalentRoleInput(old, next string) bool {
	if old == next {
		return true
	}
	_, oldSource := projectRole(old, false)
	_, nextSource := projectRole(next, false)
	return oldSource == "unassigned" && nextSource == "unassigned"
}

func publicMember(m Member) Member { m = applyRoleProjection(m); m.Peer = ""; return m }

func (s *Store) version(project string) (int64, error) {
	var v int64
	err := s.db.QueryRow(`SELECT version FROM projects WHERE id=?`, project).Scan(&v)
	return v, err
}

func mainID(db *sql.DB, project string) (string, error) {
	var id string
	err := db.QueryRow(`SELECT main_id FROM projects WHERE id=?`, project).Scan(&id)
	return id, err
}

func secretDigest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func secretMatches(digest, secret string) bool { return digest != "" && digest == secretDigest(secret) }

// IsRetiredSecret reports whether the supplied platform/secret matches a
// retired member row (native LIKE 'retired:%') so channel long-polls can stop
// spinning after session rotation.
func (s *Store) IsRetiredSecret(platform, secret string) bool {
	if platform == "" || secret == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var exists bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM members WHERE platform=? AND native LIKE 'retired:%' AND secret=?)`, platform, secretDigest(secret)).Scan(&exists); err != nil {
		return false
	}
	return exists
}

func peerFor(r Request) (string, error) {
	return validatePlatformPeer(r)
}

func existingSecret(db *sql.DB, id string) (string, error) {
	var secret string
	err := db.QueryRow(`SELECT secret FROM members WHERE id=?`, id).Scan(&secret)
	return secret, err
}

func uid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
