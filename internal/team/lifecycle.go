package team

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

var ErrRetiredCredential = errors.New("credential is retired")

func initMemberLifecycle(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS member_exits (
	member_id TEXT PRIMARY KEY,
	project TEXT NOT NULL,
	state TEXT NOT NULL CHECK(state IN ('HANDOFF','LEFT','WITHDRAWN')),
	started_at INTEGER NOT NULL,
	ended_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS member_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	project TEXT NOT NULL,
	member_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	alias TEXT NOT NULL,
	at INTEGER NOT NULL,
	version INTEGER NOT NULL,
	confirmed_at INTEGER NOT NULL DEFAULT 0,
	confirmed_by TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS member_events_pending ON member_events(project,confirmed_at,id);
CREATE INDEX IF NOT EXISTS member_events_recent ON member_events(project,id);
CREATE INDEX IF NOT EXISTS member_events_confirmed_expiry ON member_events(confirmed_at) WHERE confirmed_at>0;
CREATE INDEX IF NOT EXISTS members_retired_secret ON members(secret) WHERE native LIKE 'retired:%';
`)
	return err
}

func (s *Store) leave(r Request, me Member) (Response, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	version, err := currentVersion(tx, me.Project)
	if err != nil {
		return Response{}, err
	}
	state := me.State
	var exitState string
	err = tx.QueryRow(`SELECT state FROM member_exits WHERE member_id=?`, me.ID).Scan(&exitState)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Response{}, err
	}
	if exitState != "" {
		state = exitState
	}
	counts, err := unsettledCounts(tx, me.Project, me.ID)
	if err != nil {
		return Response{}, err
	}
	if r.State == "" {
		return Response{Project: me.Project, Version: version, State: previewState(state), Self: publicMember(me), Counts: counts}, nil
	}
	if strings.TrimSpace(r.Project) != me.Project || strings.TrimSpace(r.ID) != me.ID {
		return Response{}, errors.New("project and member ID must match authenticated member")
	}
	if r.Limit <= 0 || int64(r.Limit) != version {
		return Response{}, errors.New("stale project version")
	}
	now := time.Now().Unix()
	kind := ""
	switch strings.ToLower(r.State) {
	case "begin":
		if state != "READY" {
			return Response{}, errors.New("member is not READY")
		}
		var main string
		if err := tx.QueryRow(`SELECT main_id FROM projects WHERE id=?`, me.Project).Scan(&main); err != nil {
			return Response{}, err
		}
		if main == me.ID {
			return Response{}, errors.New("current main must transfer first")
		}
		if _, err := tx.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at) VALUES(?,?,'HANDOFF',?,0) ON CONFLICT(member_id) DO UPDATE SET state='HANDOFF',started_at=excluded.started_at,ended_at=0`, me.ID, me.Project, now); err != nil {
			return Response{}, err
		}
		kind, state = "HANDOFF", "HANDOFF"
	case "cancel":
		if state != "HANDOFF" {
			return Response{}, errors.New("member is not in handoff")
		}
		if _, err := tx.Exec(`DELETE FROM member_exits WHERE member_id=? AND state='HANDOFF'`, me.ID); err != nil {
			return Response{}, err
		}
		kind, state = "HANDOFF_CANCELLED", "READY"
	case "finish":
		if state != "HANDOFF" && state != "READY" {
			return Response{}, errors.New("member is not READY")
		}
		var main string
		if err := tx.QueryRow(`SELECT main_id FROM projects WHERE id=?`, me.Project).Scan(&main); err != nil {
			return Response{}, err
		}
		if main == me.ID {
			return Response{}, errors.New("current main must transfer first")
		}
		if counts["incoming"]+counts["outgoing"] > 0 {
			return Response{Project: me.Project, Version: version, State: "BLOCKED", Self: publicMember(me), Counts: counts}, nil
		}
		if _, err := tx.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at) VALUES(?,?,'LEFT',?,?) ON CONFLICT(member_id) DO UPDATE SET state='LEFT',ended_at=excluded.ended_at`, me.ID, me.Project, now, now); err != nil {
			return Response{}, err
		}
		if _, err := tx.Exec(`UPDATE members SET native=?,peer='' WHERE id=?`, "retired:"+me.ID, me.ID); err != nil {
			return Response{}, err
		}
		kind, state = "LEFT", "LEFT"
	case "withdraw":
		var main string
		if err := tx.QueryRow(`SELECT main_id FROM projects WHERE id=?`, me.Project).Scan(&main); err != nil {
			return Response{}, err
		}
		if main == me.ID {
			return Response{}, errors.New("current main must transfer first")
		}
		if state != "PENDING" {
			return Response{}, errors.New("only a pending member can withdraw")
		}
		if _, err := tx.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at) VALUES(?,?,'WITHDRAWN',?,?) ON CONFLICT(member_id) DO UPDATE SET state='WITHDRAWN',ended_at=excluded.ended_at`, me.ID, me.Project, now, now); err != nil {
			return Response{}, err
		}
		if _, err := tx.Exec(`UPDATE members SET native=?,peer='' WHERE id=?`, "retired:"+me.ID, me.ID); err != nil {
			return Response{}, err
		}
		if _, err := tx.Exec(`DELETE FROM join_challenges WHERE member_id=?`, me.ID); err != nil {
			return Response{}, err
		}
		kind, state = "", "WITHDRAWN"
	default:
		return Response{}, errors.New("state must be begin, cancel, finish, or withdraw")
	}
	if _, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, me.Project, version); err != nil {
		return Response{}, err
	}
	newVersion := version + 1
	if kind != "" {
		if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,?,?,?,?)`, me.Project, me.ID, kind, me.Alias, now, newVersion); err != nil {
			return Response{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	me.State = state
	return Response{Project: me.Project, Version: newVersion, State: state, Self: publicMember(me), Counts: counts}, nil
}

func previewState(state string) string {
	switch state {
	case "HANDOFF":
		return "HANDOFF"
	case "LEFT":
		return "LEFT"
	case "WITHDRAWN":
		return "WITHDRAWN"
	default:
		return "PREVIEW"
	}
}

func currentVersion(tx *sql.Tx, project string) (int64, error) {
	var v int64
	err := tx.QueryRow(`SELECT version FROM projects WHERE id=?`, project).Scan(&v)
	return v, err
}

func unsettledCounts(tx *sql.Tx, project, member string) (map[string]int64, error) {
	counts := map[string]int64{"incoming": 0, "outgoing": 0}
	var incoming, outgoing int64
	err := tx.QueryRow(`SELECT
	COALESCE(SUM(CASE WHEN target_id=? THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN sender_id=? THEN 1 ELSE 0 END),0)
	FROM mail_messages WHERE project=? AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED' AND (target_id=? OR sender_id=?)`, member, member, project, member, member).Scan(&incoming, &outgoing)
	counts["incoming"], counts["outgoing"] = incoming, outgoing
	return counts, err
}

func (s *Store) events(r Request, me Member) (Response, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var main string
	if err := tx.QueryRow(`SELECT main_id FROM projects WHERE id=?`, me.Project).Scan(&main); err != nil {
		return Response{}, err
	}
	if main != me.ID || me.State != "READY" {
		return Response{}, errors.New("not authorized to confirm member events")
	}
	if r.ID != "" {
		id, err := strconv.ParseInt(r.ID, 10, 64)
		if err != nil || id <= 0 {
			return Response{}, errors.New("event ID must be numeric")
		}
		res, err := tx.Exec(`UPDATE member_events SET confirmed_at=unixepoch(),confirmed_by=? WHERE project=? AND id=? AND confirmed_at=0`, me.ID, me.Project, id)
		if err != nil {
			return Response{}, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return Response{}, err
		}
		if n == 0 {
			var exists int
			if err := tx.QueryRow(`SELECT 1 FROM member_events WHERE project=? AND id=? AND confirmed_at>0`, me.Project, id).Scan(&exists); err != nil {
				return Response{}, errors.New("event not found")
			}
		}
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		return Response{Project: me.Project, State: "CONFIRMED", ID: r.ID}, nil
	}
	limit := r.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	var cursor int64
	if r.Cursor != "" {
		cursor, err = strconv.ParseInt(r.Cursor, 10, 64)
		if err != nil || cursor <= 0 {
			return Response{}, errors.New("event cursor must be a positive event ID")
		}
	}
	var pending int64
	if err := tx.QueryRow(`SELECT COUNT(*) FROM member_events WHERE project=? AND confirmed_at=0`, me.Project).Scan(&pending); err != nil {
		return Response{}, err
	}
	rows, err := tx.Query(`SELECT id,kind,alias,at,version FROM member_events WHERE project=? AND confirmed_at=0 AND id>? ORDER BY id LIMIT ?`, me.Project, cursor, limit+1)
	if err != nil {
		return Response{}, err
	}
	defer rows.Close()
	out := Response{Project: me.Project, State: "PENDING", PendingEvents: pending, Events: make([]MemberEvent, 0)}
	for rows.Next() {
		var ev MemberEvent
		if err := rows.Scan(&ev.ID, &ev.Kind, &ev.Alias, &ev.At, &ev.Version); err != nil {
			return Response{}, err
		}
		out.Events = append(out.Events, ev)
	}
	if err := rows.Err(); err != nil {
		return Response{}, err
	}
	if len(out.Events) > limit {
		out.Events = out.Events[:limit]
		out.Cursor = strconv.FormatInt(out.Events[len(out.Events)-1].ID, 10)
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return out, nil
}

func retiredCredential(tx *sql.Tx, secret string) error {
	var exists int
	err := tx.QueryRow(`SELECT 1 FROM members WHERE secret=? AND native LIKE 'retired:%' LIMIT 1`, secretDigest(secret)).Scan(&exists)
	if err == nil {
		return ErrRetiredCredential
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
}

func lifecycleState(db *sql.DB, member string) (string, error) {
	var state string
	err := db.QueryRow(`SELECT state FROM member_exits WHERE member_id=?`, member).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return state, err
}

func lifecycleStateTx(tx *sql.Tx, member string) (string, error) {
	var state string
	err := tx.QueryRow(`SELECT state FROM member_exits WHERE member_id=?`, member).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return state, err
}
