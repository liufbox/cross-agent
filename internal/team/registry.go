package team

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct{ db *sql.DB }

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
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
	if _, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS projects (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			main_id TEXT NOT NULL DEFAULT '',
			version INTEGER NOT NULL DEFAULT 1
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
			UNIQUE(project, alias)
		);
		CREATE UNIQUE INDEX IF NOT EXISTS members_platform_native ON members(platform,native);
		CREATE UNIQUE INDEX IF NOT EXISTS members_platform_peer ON members(platform,peer) WHERE peer <> '';
		CREATE INDEX IF NOT EXISTS members_project_state ON members(project,state);
		CREATE TEMP TABLE IF NOT EXISTS join_challenges (
			member_id TEXT PRIMARY KEY,
			challenge TEXT NOT NULL,
			issued_at INTEGER NOT NULL
		);
	`); err != nil {
		return closeOnError(err)
	}
	if err = initMail(db); err != nil {
		return closeOnError(err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) ReadyCodex() ([]string, error) {
	rows, err := s.db.Query(`SELECT native FROM members WHERE platform='codex' AND state='READY' ORDER BY native`)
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
	rows, err := s.db.Query(`SELECT m.native FROM members m WHERE m.platform='codex' AND m.state='READY' AND EXISTS (
		SELECT 1 FROM mail_messages q WHERE q.project=m.project AND q.target_id=m.id AND q.route='center' AND q.state='QUEUED'
	) ORDER BY m.native`)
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
		return s.verify(r, me)
	case "whoami", "members", "find", "profile":
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		if me.State != "READY" && r.Op != "whoami" {
			return Response{}, errors.New("member is not READY")
		}
		return s.directory(r, me)
	default:
		me, err := s.authenticate(r)
		if err != nil {
			return Response{}, err
		}
		return s.mail(r, me)
	}
}

func (s *Store) create(r Request) (Response, error) {
	if r.Project == "" || r.Platform == "" || r.Native == "" || r.Secret == "" {
		return Response{}, errors.New("create requires project, platform, native, and secret")
	}
	if existing, err := s.memberByNative(r.Platform, r.Native); err == nil {
		var name string
		if err := s.db.QueryRow(`SELECT name FROM projects WHERE id=?`, existing.Project).Scan(&name); err != nil {
			return Response{}, err
		}
		digest, err := existingSecret(s.db, existing.ID)
		if err != nil {
			return Response{}, err
		}
		if name != r.Project || !secretMatches(digest, r.Secret) {
			return Response{}, errors.New("native identity is already registered")
		}
		if existing.State == "READY" {
			return Response{Project: existing.Project, Name: name, Self: publicMember(existing)}, nil
		}
		return s.pendingResponse(existing, name)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Response{}, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	projectID, memberID := uid(), uid()
	alias, err := allocateAlias(tx, projectID, r.Alias, true)
	if err != nil {
		return Response{}, err
	}
	if _, err = tx.Exec(`INSERT INTO projects(id,name,main_id,version) VALUES(?,?,?,1)`, projectID, r.Project, memberID); err != nil {
		return Response{}, err
	}
	peer, err := peerFor(r)
	if err != nil {
		return Response{}, err
	}
	if _, err = tx.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES(?,?,?,?,?,?,?,?, 'PENDING')`, memberID, projectID, r.Platform, r.Native, alias, r.Role, peer, secretDigest(r.Secret)); err != nil {
		return Response{}, err
	}
	if err = tx.Commit(); err != nil {
		return Response{}, err
	}
	member := Member{ID: memberID, Project: projectID, Platform: r.Platform, Alias: alias, Role: r.Role, Peer: r.Peer, State: "PENDING", Main: true}
	return s.pendingResponse(member, r.Project)
}

func (s *Store) join(r Request) (Response, error) {
	if r.Project == "" || r.Platform == "" || r.Native == "" || r.Secret == "" {
		return Response{}, errors.New("join requires project, platform, native, and secret")
	}
	var projectName string
	if err := s.db.QueryRow(`SELECT name FROM projects WHERE id=?`, r.Project).Scan(&projectName); err != nil {
		return Response{}, errors.New("project not found")
	}
	if existing, err := s.memberByNative(r.Platform, r.Native); err == nil {
		digest, err := existingSecret(s.db, existing.ID)
		if err != nil {
			return Response{}, err
		}
		if existing.Project != r.Project || !secretMatches(digest, r.Secret) {
			return Response{}, errors.New("native identity is already registered")
		}
		if existing.State == "READY" {
			return Response{Project: r.Project, Name: projectName, Self: publicMember(existing)}, nil
		}
		return s.pendingResponse(existing, projectName)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Response{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	memberID := uid()
	alias, err := allocateAlias(tx, r.Project, r.Alias, false)
	if err != nil {
		return Response{}, err
	}
	peer, err := peerFor(r)
	if err != nil {
		return Response{}, err
	}
	if _, err = tx.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES(?,?,?,?,?,?,?,?, 'PENDING')`, memberID, r.Project, r.Platform, r.Native, alias, r.Role, peer, secretDigest(r.Secret)); err != nil {
		return Response{}, err
	}
	if _, err = tx.Exec(`UPDATE projects SET version=version+1 WHERE id=?`, r.Project); err != nil {
		return Response{}, err
	}
	if err = tx.Commit(); err != nil {
		return Response{}, err
	}
	member := Member{ID: memberID, Project: r.Project, Platform: r.Platform, Alias: alias, Role: r.Role, Peer: r.Peer, State: "PENDING"}
	return s.pendingResponse(member, projectName)
}

func (s *Store) verify(r Request, me Member) (Response, error) {
	if me.State == "READY" {
		return Response{}, errors.New("member is already READY")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var challenge string
	var issued int64
	if err := tx.QueryRow(`SELECT challenge,issued_at FROM join_challenges WHERE member_id=?`, me.ID).Scan(&challenge, &issued); err != nil || r.Challenge == "" || challenge != r.Challenge || issued < time.Now().Unix()-300 {
		return Response{}, errors.New("invalid or expired challenge")
	}
	if _, err := tx.Exec(`UPDATE members SET state='READY' WHERE id=? AND state='PENDING'`, me.ID); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=?`, me.Project); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`DELETE FROM join_challenges WHERE member_id=?`, me.ID); err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	me.State = "READY"
	version, err := s.version(me.Project)
	if err != nil {
		return Response{}, err
	}
	return Response{Project: me.Project, Self: publicMember(me), Version: version}, nil
}

func (s *Store) directory(r Request, me Member) (Response, error) {
	name := ""
	version, err := s.version(me.Project)
	if err != nil {
		return Response{}, err
	}
	out := Response{Project: me.Project, Version: version, Self: publicMember(me)}
	_ = s.db.QueryRow(`SELECT name FROM projects WHERE id=?`, me.Project).Scan(&name)
	out.Name = name
	if r.Op == "whoami" || r.Op == "profile" {
		if r.Op == "profile" {
			if me.State != "READY" {
				return Response{}, errors.New("member is not READY")
			}
			tx, err := s.db.Begin()
			if err != nil {
				return Response{}, err
			}
			defer tx.Rollback()
			if _, err := tx.Exec(`UPDATE members SET role=? WHERE id=?`, r.Role, me.ID); err != nil {
				return Response{}, err
			}
			if _, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=?`, me.Project); err != nil {
				return Response{}, err
			}
			if err := tx.Commit(); err != nil {
				return Response{}, err
			}
			out.Self.Role = r.Role
			out.Version++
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
	rows, err := s.db.Query(`SELECT id,project,platform,alias,role,peer,state FROM members WHERE project=? AND state='READY' ORDER BY alias`, me.Project)
	if err != nil {
		return Response{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State); err != nil {
			return Response{}, err
		}
		m.Main = m.ID == main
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
	err := s.db.QueryRow(`SELECT id,project,platform,alias,role,peer,state,secret FROM members WHERE platform=? AND native=?`, r.Platform, r.Native).Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State, &digest)
	if err != nil || !secretMatches(digest, r.Secret) || (r.Project != "" && r.Project != m.Project) {
		return Member{}, errors.New("authentication failed")
	}
	main, err := mainID(s.db, m.Project)
	if err != nil {
		return Member{}, err
	}
	m.Main = main == m.ID
	return m, nil
}

func (s *Store) pendingResponse(m Member, name string) (Response, error) {
	challenge := uid()
	if _, err := s.db.Exec(`INSERT INTO join_challenges(member_id,challenge,issued_at) VALUES(?,?,unixepoch()) ON CONFLICT(member_id) DO UPDATE SET challenge=excluded.challenge,issued_at=excluded.issued_at`, m.ID, challenge); err != nil {
		return Response{}, err
	}
	version, err := s.version(m.Project)
	if err != nil {
		return Response{}, err
	}
	return Response{Project: m.Project, Name: name, Self: publicMember(m), Challenge: challenge, Version: version}, nil
}

func (s *Store) memberByNative(platform, native string) (Member, error) {
	var m Member
	err := s.db.QueryRow(`SELECT id,project,platform,alias,role,peer,state FROM members WHERE platform=? AND native=?`, platform, native).Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State)
	if err == nil {
		main, err := mainID(s.db, m.Project)
		if err != nil {
			return Member{}, err
		}
		m.Main = main == m.ID
	}
	return m, err
}

func (s *Store) target(project, alias string) (Member, error) {
	var m Member
	var err error
	if strings.EqualFold(strings.TrimPrefix(alias, "@"), "master") {
		var main string
		if err = s.db.QueryRow(`SELECT main_id FROM projects WHERE id=?`, project).Scan(&main); err == nil {
			err = s.db.QueryRow(`SELECT id,project,platform,alias,role,peer,state FROM members WHERE id=? AND project=? AND state='READY'`, main, project).Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State)
		}
	} else {
		alias = strings.TrimPrefix(alias, "@")
		err = s.db.QueryRow(`SELECT id,project,platform,alias,role,peer,state FROM members WHERE project=? AND alias=? AND state='READY'`, project, alias).Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Role, &m.Peer, &m.State)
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
	if base == "master" && !creating || !creating && requested == "" {
		base = "member"
	}
	if creating && strings.TrimSpace(requested) == "" {
		base = "master"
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

func publicMember(m Member) Member { m.Peer = ""; return m }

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

func peerFor(r Request) (string, error) {
	switch strings.ToLower(r.Platform) {
	case "codex":
		return r.Native, nil
	case "claude":
		return r.Peer, nil
	default:
		return r.Peer, nil
	}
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
