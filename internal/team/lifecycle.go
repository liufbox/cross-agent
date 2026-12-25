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
	ended_at INTEGER NOT NULL DEFAULT 0,
	exit_kind TEXT NOT NULL DEFAULT '',
	actor_id TEXT NOT NULL DEFAULT '',
	version INTEGER NOT NULL DEFAULT 0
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
CREATE INDEX IF NOT EXISTS member_exits_project_end ON member_exits(project,ended_at,member_id);
`)
	if err != nil {
		return err
	}
	rows, err := db.Query(`PRAGMA table_info(member_exits)`)
	if err != nil {
		return err
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, column := range []struct {
		name string
		ddl  string
	}{
		{"exit_kind", "ALTER TABLE member_exits ADD COLUMN exit_kind TEXT NOT NULL DEFAULT ''"},
		{"actor_id", "ALTER TABLE member_exits ADD COLUMN actor_id TEXT NOT NULL DEFAULT ''"},
		{"version", "ALTER TABLE member_exits ADD COLUMN version INTEGER NOT NULL DEFAULT 0"},
	} {
		if !columns[column.name] {
			if _, err := db.Exec(column.ddl); err != nil {
				return err
			}
		}
	}
	return nil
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
	now := time.Now().Unix()
	active, err := activeExitLeases(tx, me.Project, me.ID, now)
	if err != nil {
		return Response{}, err
	}
	counts["active_leases"] = active
	if r.State == "" {
		hint := "finish 仅适用于未结收发均为 0；有未结且本人明确确认移交时用 transfer。原信件、状态与双方不变，主控仅接手跟进元数据。"
		if me.Main {
			hint = "当前主控须先经本人确认执行 team main 移交主控。"
		} else if state == "PENDING" {
			hint = "待验证成员仅在明确撤销误加时使用 withdraw。"
		} else if active > 0 {
			hint = "存在未到期 CLAIMED/ATTEMPTED 租约，稍后重新预览；QUEUED、UNKNOWN、ACKED 不阻塞 transfer。"
		}
		return Response{Project: me.Project, Version: version, State: previewState(state), Self: publicMember(me), Counts: counts, RoleHint: hint}, nil
	}
	if strings.TrimSpace(r.Project) != me.Project || strings.TrimSpace(r.ID) != me.ID {
		return Response{}, errors.New("project and member ID must match authenticated member")
	}
	if r.Limit <= 0 || int64(r.Limit) != version {
		return Response{}, errors.New("stale project version")
	}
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
		if _, err := tx.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at,exit_kind,actor_id,version) VALUES(?,?,'HANDOFF',?,0,'','',0) ON CONFLICT(member_id) DO UPDATE SET state='HANDOFF',started_at=excluded.started_at,ended_at=0,exit_kind='',actor_id='',version=0`, me.ID, me.Project, now); err != nil {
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
	case "finish", "transfer":
		if state != "HANDOFF" && state != "READY" {
			return Response{}, errors.New("member is not READY")
		}
		var main string
		if err := tx.QueryRow(`SELECT main_id FROM projects WHERE id=?`, me.Project).Scan(&main); err != nil {
			return Response{}, err
		}
		if main == me.ID || main == "" {
			return Response{}, errors.New("current main must transfer first")
		}
		if strings.EqualFold(r.State, "transfer") {
			if _, err := readyCurrentMainIDTx(tx, me.Project); err != nil {
				return Response{}, err
			}
		}
		if strings.EqualFold(r.State, "finish") && counts["incoming"]+counts["outgoing"] > 0 {
			return Response{Project: me.Project, Version: version, State: "BLOCKED", Self: publicMember(me), Counts: counts}, nil
		}
		if active > 0 {
			return Response{Project: me.Project, Version: version, State: "BLOCKED", Self: publicMember(me), Counts: counts, RoleHint: "未到期 CLAIMED/ATTEMPTED 租约阻塞退出；请稍后重新预览，不要重发或清空原记录。"}, nil
		}
		exitKind := "TRANSFER"
		if strings.EqualFold(r.State, "finish") {
			exitKind = "FINISH"
		}
		me.Native = r.Native
		return commitLeftExit(tx, me, version, counts, now, exitKind, me.ID, "LEFT")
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
		if _, err := tx.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at,exit_kind,actor_id,version) VALUES(?,?,'WITHDRAWN',?,?,'WITHDRAW',?,?) ON CONFLICT(member_id) DO UPDATE SET state='WITHDRAWN',ended_at=excluded.ended_at,exit_kind='WITHDRAW',actor_id=excluded.actor_id,version=excluded.version`, me.ID, me.Project, now, now, me.ID, version+1); err != nil {
			return Response{}, err
		}
		if _, err := tx.Exec(`UPDATE members SET native=?,peer='' WHERE id=?`, "retired:"+me.ID, me.ID); err != nil {
			return Response{}, err
		}
		kind, state = "", "WITHDRAWN"
	default:
		return Response{}, errors.New("state must be begin, cancel, finish, transfer, or withdraw")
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
	if state == "WITHDRAWN" {
		delete(s.ensureChallenges(), me.ID)
	}
	me.State = state
	return Response{Project: me.Project, Version: newVersion, State: state, Self: publicMember(me), Counts: counts}, nil
}

func readyCurrentMainIDTx(tx *sql.Tx, project string) (string, error) {
	var id, state, native, exitState string
	err := tx.QueryRow(`SELECT m.id,m.state,m.native,COALESCE(x.state,'')
	FROM projects p
	JOIN members m ON m.id=p.main_id AND m.project=p.id
	LEFT JOIN member_exits x ON x.member_id=m.id AND x.project=p.id
	WHERE p.id=?`, project).Scan(&id, &state, &native, &exitState)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("a READY current main in the same project is required")
	}
	if err != nil {
		return "", err
	}
	if state != "READY" || strings.HasPrefix(native, "retired:") || exitState != "" {
		return "", errors.New("a READY current main in the same project is required")
	}
	return id, nil
}

func commitLeftExit(tx *sql.Tx, member Member, version int64, counts map[string]int64, now int64, exitKind, actorID, eventKind string) (Response, error) {
	if _, err := tx.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at,exit_kind,actor_id,version) VALUES(?,?,'LEFT',?,?,?,?,?) ON CONFLICT(member_id) DO UPDATE SET state='LEFT',ended_at=excluded.ended_at,exit_kind=excluded.exit_kind,actor_id=excluded.actor_id,version=excluded.version`, member.ID, member.Project, now, now, exitKind, actorID, version+1); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`UPDATE members SET native=?,peer='',task_tracker=0 WHERE id=? AND project=?`, "retired:"+member.ID, member.ID, member.Project); err != nil {
		return Response{}, err
	}
	result, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, member.Project, version)
	if err != nil {
		return Response{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return Response{}, err
	}
	if changed != 1 {
		return Response{}, errors.New("stale project version")
	}
	if _, err := vacateGroupLeadTx(tx, member.Project, member.ID, member.Alias, now, version+1); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version) VALUES(?,?,?,?,?,?)`, member.Project, member.ID, eventKind, member.Alias, now, version+1); err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	member.State = "LEFT"
	return Response{Project: member.Project, Version: version + 1, State: "LEFT", Self: publicMember(member), Counts: counts, ExitPlatform: member.Platform, ExitNative: member.Native}, nil
}

func activeExitLeases(tx *sql.Tx, project, member string, now int64) (int64, error) {
	var count int64
	err := tx.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND (target_id=? OR sender_id=?) AND consumed_at=0 AND state IN ('CLAIMED','ATTEMPTED') AND claim_until>?`, project, member, member, now).Scan(&count)
	return count, err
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
