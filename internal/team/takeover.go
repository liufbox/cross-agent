package team

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const takeoverAuthTTLSeconds int64 = 900

func initTakeoverSchema(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS mail_work_state (
	message_id TEXT PRIMARY KEY,
	project TEXT NOT NULL,
	task_id TEXT NOT NULL DEFAULT '',
	owner_member_id TEXT NOT NULL,
	owner_alias TEXT NOT NULL DEFAULT '',
	owner_platform TEXT NOT NULL DEFAULT '',
	owner_native TEXT NOT NULL DEFAULT '',
	owner_epoch INTEGER NOT NULL DEFAULT 1,
	working_dir TEXT NOT NULL DEFAULT '',
	worktree TEXT NOT NULL DEFAULT '',
	git_branch TEXT NOT NULL DEFAULT '',
	work_stage TEXT NOT NULL DEFAULT '',
	termination_reason TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	remaining TEXT NOT NULL DEFAULT '',
	verification TEXT NOT NULL DEFAULT '',
	work_note TEXT NOT NULL DEFAULT '',
	authorized_to TEXT NOT NULL DEFAULT '',
	authorized_by TEXT NOT NULL DEFAULT '',
	authorized_epoch INTEGER NOT NULL DEFAULT 0,
	authorized_until INTEGER NOT NULL DEFAULT 0,
	escalated_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS mail_ownership_history (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	message_id TEXT NOT NULL,
	project TEXT NOT NULL,
	from_member_id TEXT NOT NULL,
	from_alias TEXT NOT NULL DEFAULT '',
	from_platform TEXT NOT NULL DEFAULT '',
	to_member_id TEXT NOT NULL,
	to_alias TEXT NOT NULL DEFAULT '',
	to_platform TEXT NOT NULL DEFAULT '',
	owner_epoch INTEGER NOT NULL,
	authorized_by TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS session_takeover_grants (
	project TEXT NOT NULL,
	from_member_id TEXT NOT NULL,
	to_member_id TEXT NOT NULL DEFAULT '',
	authorized_by TEXT NOT NULL DEFAULT '',
	authorized_until INTEGER NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	mode TEXT NOT NULL DEFAULT 'takeover',
	expected_main_epoch INTEGER NOT NULL DEFAULT 0,
	expected_lead_epoch INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY(project, from_member_id)
);
CREATE TABLE IF NOT EXISTS session_handoff_briefs (
	project TEXT NOT NULL,
	member_id TEXT NOT NULL,
	goal TEXT NOT NULL DEFAULT '',
	decisions TEXT NOT NULL DEFAULT '',
	in_flight TEXT NOT NULL DEFAULT '',
	pending_human TEXT NOT NULL DEFAULT '',
	next_steps TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL,
	PRIMARY KEY(project, member_id)
);
CREATE INDEX IF NOT EXISTS mail_work_state_project ON mail_work_state(project,owner_member_id);
CREATE INDEX IF NOT EXISTS mail_ownership_message ON mail_ownership_history(message_id,id);`)
	if err != nil {
		return err
	}
	for _, col := range []struct {
		table string
		name  string
		ddl   string
	}{
		{"members", "rotated_to_member_id", `ALTER TABLE members ADD COLUMN rotated_to_member_id TEXT NOT NULL DEFAULT ''`},
		{"session_takeover_grants", "mode", `ALTER TABLE session_takeover_grants ADD COLUMN mode TEXT NOT NULL DEFAULT 'takeover'`},
		{"session_takeover_grants", "expected_main_epoch", `ALTER TABLE session_takeover_grants ADD COLUMN expected_main_epoch INTEGER NOT NULL DEFAULT 0`},
		{"session_takeover_grants", "expected_lead_epoch", `ALTER TABLE session_takeover_grants ADD COLUMN expected_lead_epoch INTEGER NOT NULL DEFAULT 0`},
	} {
		var hasTable bool
		if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, col.table).Scan(&hasTable); err != nil {
			return err
		}
		if !hasTable {
			continue
		}
		var exists bool
		if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('`+col.table+`') WHERE name=?)`, col.name).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := db.Exec(col.ddl); err != nil {
				return err
			}
		}
	}
	return nil
}

// SanitizeWorkText scrubs common credential patterns while preserving newlines
// and truncates safely to maxBytes on a UTF-8 rune boundary.
func SanitizeWorkText(text string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = 2048
	}
	s := strings.ReplaceAll(text, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	s = auditBearerPattern.ReplaceAllString(s, "Bearer [REDACTED]")
	s = auditKeyValPattern.ReplaceAllString(s, "$1=[REDACTED]")
	s = auditOpenAIKeyRegex.ReplaceAllString(s, "sk-[REDACTED]")
	s = auditGitHubTokRegex.ReplaceAllString(s, "gh_[REDACTED]")
	if len(s) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut])
	}
	return s
}

func cleanSingleLineField(value string, maxBytes int) string {
	s := auditControlCharsRex.ReplaceAllString(strings.TrimSpace(value), " ")
	if maxBytes <= 0 {
		maxBytes = 512
	}
	if len(s) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut])
	}
	return s
}

// MessageOwnerBinding returns the current durable owner binding and message
// lease metadata for read-only liveness checks in the dispatcher.
func (s *Store) MessageOwnerBinding(project, messageID string) (memberID, alias, platform, native, state string, claimUntil int64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !uuidNative.MatchString(messageID) {
		return "", "", "", "", "", 0, errors.New("invalid message ID")
	}
	query := `SELECT m.id,m.alias,m.platform,m.native,x.state,x.claim_until
		FROM mail_messages x JOIN members m ON m.id=x.target_id AND m.project=x.project
		WHERE x.id=?`
	args := []any{messageID}
	if project != "" {
		query += ` AND x.project=?`
		args = append(args, project)
	}
	err = s.db.QueryRow(query, args...).Scan(&memberID, &alias, &platform, &native, &state, &claimUntil)
	return memberID, alias, platform, native, state, claimUntil, err
}

// MemberBindingByAlias returns the current non-retired member binding for
// project/@alias so the dispatcher can perform read-only liveness checks.
func (s *Store) MemberBindingByAlias(project, alias string) (memberID, resolvedAlias, platform, native, state string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clean := strings.TrimPrefix(strings.TrimSpace(alias), "@")
	if project == "" || !safeAlias.MatchString(clean) {
		return "", "", "", "", "", errors.New("invalid project or @alias")
	}
	err = s.db.QueryRow(`SELECT m.id,m.alias,m.platform,m.native,
		CASE WHEN COALESCE(e.state,'')='HANDOFF' THEN 'HANDOFF' ELSE m.state END
		FROM members m LEFT JOIN member_exits e ON e.member_id=m.id
		WHERE m.project=? AND m.alias=? AND m.native NOT LIKE 'retired:%'
		AND COALESCE(e.state,'') NOT IN ('LEFT','WITHDRAWN')`,
		project, clean).Scan(&memberID, &resolvedAlias, &platform, &native, &state)
	return memberID, resolvedAlias, platform, native, state, err
}

func recordTaskMemberEventTx(tx *sql.Tx, project, memberID, kind, label string, at int64) error {
	if project == "" || kind == "" {
		return nil
	}
	ver, err := currentVersion(tx, project)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version,confirmed_at,confirmed_by) VALUES(?,?,?,?,?,?,0,'')`,
		project, memberID, kind, cleanSingleLineField(label, 128), at, ver)
	return err
}

type workStateUpdate struct {
	MessageID         string
	Project           string
	TaskID            string
	OwnerMemberID     string
	OwnerAlias        string
	OwnerPlatform     string
	OwnerNative       string
	WorkingDir        string
	Worktree          string
	GitBranch         string
	WorkStage         string
	TerminationReason string
	Summary           string
	Remaining         string
	Verification      string
	WorkNote          string
	EscalatedAt       int64
	UpdatedAt         int64
}

func upsertWorkStateTx(tx *sql.Tx, u workStateUpdate) (*WorkState, error) {
	if u.MessageID == "" || u.Project == "" || u.OwnerMemberID == "" {
		return nil, nil
	}
	if u.UpdatedAt == 0 {
		u.UpdatedAt = time.Now().Unix()
	}
	taskID := cleanSingleLineField(u.TaskID, 128)
	workingDir := cleanSingleLineField(u.WorkingDir, 512)
	worktree := cleanSingleLineField(u.Worktree, 512)
	gitBranch := cleanSingleLineField(u.GitBranch, 256)
	summary := SanitizeWorkText(u.Summary, 2048)
	remaining := SanitizeWorkText(u.Remaining, 2048)
	verification := SanitizeWorkText(u.Verification, 2048)
	workNote := SanitizeAuditNote(u.WorkNote)
	termReason := cleanSingleLineField(u.TerminationReason, 64)

	initTaskID := taskID
	if initTaskID == "" {
		initTaskID = u.MessageID
	}
	if u.OwnerNative == "" {
		_ = tx.QueryRow(`SELECT native FROM members WHERE project=? AND id=?`, u.Project, u.OwnerMemberID).Scan(&u.OwnerNative)
	}
	_, err := tx.Exec(`INSERT INTO mail_work_state(
		message_id,project,task_id,owner_member_id,owner_alias,owner_platform,owner_native,
		owner_epoch,working_dir,worktree,git_branch,work_stage,termination_reason,
		summary,remaining,verification,work_note,escalated_at,updated_at
	) VALUES(?,?,?,?,?,?,?,1,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(message_id) DO UPDATE SET
		task_id=CASE WHEN excluded.task_id<>'' AND ?<>'' AND (mail_work_state.task_id='' OR mail_work_state.task_id=mail_work_state.message_id OR ?<>mail_work_state.task_id) THEN excluded.task_id ELSE mail_work_state.task_id END,
		owner_member_id=CASE WHEN mail_work_state.owner_member_id='' THEN excluded.owner_member_id ELSE mail_work_state.owner_member_id END,
		owner_alias=CASE WHEN mail_work_state.owner_alias='' THEN excluded.owner_alias ELSE mail_work_state.owner_alias END,
		owner_platform=CASE WHEN mail_work_state.owner_platform='' THEN excluded.owner_platform ELSE mail_work_state.owner_platform END,
		owner_native=CASE WHEN mail_work_state.owner_native='' THEN excluded.owner_native ELSE mail_work_state.owner_native END,
		working_dir=CASE WHEN excluded.working_dir<>'' THEN excluded.working_dir ELSE mail_work_state.working_dir END,
		worktree=CASE WHEN excluded.worktree<>'' THEN excluded.worktree ELSE mail_work_state.worktree END,
		git_branch=CASE WHEN excluded.git_branch<>'' THEN excluded.git_branch ELSE mail_work_state.git_branch END,
		work_stage=CASE WHEN excluded.work_stage<>'' THEN excluded.work_stage ELSE mail_work_state.work_stage END,
		termination_reason=CASE WHEN excluded.termination_reason<>'' THEN excluded.termination_reason ELSE mail_work_state.termination_reason END,
		summary=CASE WHEN excluded.summary<>'' THEN excluded.summary ELSE mail_work_state.summary END,
		remaining=CASE WHEN excluded.remaining<>'' THEN excluded.remaining ELSE mail_work_state.remaining END,
		verification=CASE WHEN excluded.verification<>'' THEN excluded.verification ELSE mail_work_state.verification END,
		work_note=CASE WHEN excluded.work_note<>'' THEN excluded.work_note ELSE mail_work_state.work_note END,
		escalated_at=CASE WHEN excluded.escalated_at>0 THEN excluded.escalated_at ELSE mail_work_state.escalated_at END,
		updated_at=excluded.updated_at`,
		u.MessageID, u.Project, initTaskID, u.OwnerMemberID, u.OwnerAlias, u.OwnerPlatform, u.OwnerNative,
		workingDir, worktree, gitBranch, u.WorkStage, termReason,
		summary, remaining, verification, workNote, u.EscalatedAt, u.UpdatedAt,
		taskID, taskID,
	)
	if err != nil {
		return nil, err
	}
	return readWorkStateTx(tx, u.Project, u.MessageID, true)
}

func readWorkStateTx(tx *sql.Tx, project, messageID string, includeSession bool) (*WorkState, error) {
	var ws WorkState
	var authTo string
	err := tx.QueryRow(`SELECT message_id,project,task_id,owner_alias,owner_platform,owner_native,owner_epoch,
		working_dir,worktree,git_branch,work_stage,termination_reason,summary,remaining,verification,work_note,
		authorized_to,authorized_until,escalated_at,updated_at
		FROM mail_work_state WHERE project=? AND message_id=?`, project, messageID).Scan(
		&ws.MessageID, &ws.Project, &ws.TaskID, &ws.OwnerAlias, &ws.OwnerPlatform, &ws.OwnerSession, &ws.OwnerEpoch,
		&ws.WorkingDir, &ws.Worktree, &ws.GitBranch, &ws.WorkStage, &ws.TerminationReason, &ws.Summary, &ws.Remaining,
		&ws.Verification, &ws.WorkNote, &authTo, &ws.AuthorizedUntil, &ws.EscalatedAt, &ws.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !includeSession {
		ws.OwnerSession = ""
	}
	if authTo != "" {
		_ = tx.QueryRow(`SELECT alias FROM members WHERE project=? AND id=?`, project, authTo).Scan(&ws.AuthorizedToAlias)
	}
	ws.WorkNote = SanitizeAuditNote(ws.WorkNote)
	ws.Summary = SanitizeWorkText(ws.Summary, 2048)
	ws.Remaining = SanitizeWorkText(ws.Remaining, 2048)
	ws.Verification = SanitizeWorkText(ws.Verification, 2048)
	return &ws, nil
}

func readOwnershipHistoryTx(tx *sql.Tx, project, messageID string) ([]OwnershipChange, error) {
	rows, err := tx.Query(`SELECT id,message_id,from_alias,from_platform,to_alias,to_platform,owner_epoch,authorized_by,reason,created_at
		FROM mail_ownership_history WHERE project=? AND message_id=? ORDER BY id LIMIT 64`, project, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OwnershipChange
	for rows.Next() {
		var item OwnershipChange
		if err := rows.Scan(&item.ID, &item.MessageID, &item.FromAlias, &item.FromPlatform,
			&item.ToAlias, &item.ToPlatform, &item.OwnerEpoch, &item.AuthorizedBy, &item.Reason, &item.At); err != nil {
			return nil, err
		}
		item.Reason = SanitizeAuditNote(item.Reason)
		out = append(out, item)
	}
	return out, rows.Err()
}

// ownershipFencingErrorTx returns a descriptive fencing error when a previous
// owner attempts to access, ACK, checkpoint, or consume a message after another
// session has taken over ownership.
func ownershipFencingErrorTx(tx *sql.Tx, project, messageID, memberID string) error {
	var existed bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM mail_ownership_history WHERE project=? AND message_id=? AND from_member_id=?)`,
		project, messageID, memberID).Scan(&existed); err != nil || !existed {
		return nil
	}
	var curOwner string
	var curEpoch int64
	_ = tx.QueryRow(`SELECT m.alias,COALESCE(w.owner_epoch,1)
		FROM mail_messages x JOIN members m ON m.id=x.target_id AND m.project=x.project
		LEFT JOIN mail_work_state w ON w.message_id=x.id
		WHERE x.project=? AND x.id=?`, project, messageID).Scan(&curOwner, &curEpoch)
	if curOwner != "" {
		return fmt.Errorf("message %s ownership was taken over by @%s (owner_epoch=%d); stop immediately and do not duplicate work", messageID, curOwner, curEpoch)
	}
	return fmt.Errorf("message %s ownership was taken over by another session; stop immediately and do not duplicate work", messageID)
}

func currentOwnerEpochTx(tx *sql.Tx, messageID string) int64 {
	var epoch int64
	if err := tx.QueryRow(`SELECT owner_epoch FROM mail_work_state WHERE message_id=?`, messageID).Scan(&epoch); err != nil || epoch <= 0 {
		return 1
	}
	return epoch
}

type takeoverSnapshot struct {
	Project        string
	ProjectName    string
	SenderID       string
	SenderAlias    string
	OwnerID        string
	OwnerAlias     string
	OwnerPlatform  string
	OwnerNative    string
	State          string
	MsgType        string
	Text           string
	Scope          string
	Acceptance     string
	BodyDigest     string
	DeliveryMethod string
	DeliveryFormat string
	DeliveryDigest string
	WorkStage      string
	AnomalyKind    string
	UnknownReason  string
	WorkNote       string
	ClaimUntil     int64
	ConsumedAt     int64
	TaskID         string
	OwnerEpoch     int64
	AuthTo         string
	AuthBy         string
	AuthEpoch      int64
	AuthUntil      int64
	WS             *WorkState
}

func loadTakeoverSnapshotTx(tx *sql.Tx, project, messageID string) (*takeoverSnapshot, error) {
	var snap takeoverSnapshot
	err := tx.QueryRow(`SELECT x.project,p.name,x.sender_id,COALESCE(a.alias,CASE WHEN x.sender_id='__dashboard__' THEN 'dashboard' ELSE '' END),x.target_id,b.alias,b.platform,b.native,
		x.state,x.msg_type,COALESCE(x.text,''),COALESCE(x.scope,''),COALESCE(x.acceptance,''),x.digest,
		x.delivery_method,x.delivery_format,x.delivery_digest,x.work_stage,x.anomaly_kind,x.unknown_reason,x.work_note,
		x.claim_until,x.consumed_at,x.task_id
		FROM mail_messages x
		JOIN projects p ON p.id=x.project
		LEFT JOIN members a ON a.id=x.sender_id AND a.project=x.project
		JOIN members b ON b.id=x.target_id AND b.project=x.project
		WHERE x.id=? AND x.project=?`, messageID, project).Scan(
		&snap.Project, &snap.ProjectName, &snap.SenderID, &snap.SenderAlias,
		&snap.OwnerID, &snap.OwnerAlias, &snap.OwnerPlatform, &snap.OwnerNative,
		&snap.State, &snap.MsgType, &snap.Text, &snap.Scope, &snap.Acceptance, &snap.BodyDigest,
		&snap.DeliveryMethod, &snap.DeliveryFormat, &snap.DeliveryDigest,
		&snap.WorkStage, &snap.AnomalyKind, &snap.UnknownReason, &snap.WorkNote,
		&snap.ClaimUntil, &snap.ConsumedAt, &snap.TaskID,
	)
	if err != nil {
		return nil, err
	}
	snap.OwnerEpoch = 1
	ws, err := readWorkStateTx(tx, project, messageID, true)
	if err != nil {
		return nil, err
	}
	if ws != nil {
		snap.WS = ws
		if ws.OwnerEpoch > 0 {
			snap.OwnerEpoch = ws.OwnerEpoch
		}
		_ = tx.QueryRow(`SELECT authorized_to,authorized_by,authorized_epoch,authorized_until FROM mail_work_state WHERE message_id=?`, messageID).Scan(
			&snap.AuthTo, &snap.AuthBy, &snap.AuthEpoch, &snap.AuthUntil,
		)
	}
	return &snap, nil
}

func evaluateTakeoverEligibility(snap *takeoverSnapshot, callerID string, now int64) (bool, string) {
	if snap.ConsumedAt > 0 || snap.State == "CONSUMED" || snap.State == "CLOSED_UNKNOWN" {
		return false, "ALREADY_CLOSED"
	}
	if snap.State == "QUEUED" {
		return false, "NOT_YET_DISPATCHED"
	}
	if (snap.State == "CLAIMED" || snap.State == "ATTEMPTED") && snap.ClaimUntil > now {
		return false, "ACTIVE_DELIVERY_LEASE"
	}
	if snap.State == "UNKNOWN" && snap.Text == "" {
		return false, "BODY_UNAVAILABLE"
	}
	if callerID != "" && snap.OwnerID == callerID {
		return false, "ALREADY_OWNER"
	}
	return true, ""
}

func mailTakeoverPreview(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	if me.State != "READY" {
		return Response{}, errors.New("takeover preview requires a READY member")
	}
	if !uuidNative.MatchString(r.ID) {
		return Response{}, errors.New("takeover preview requires a message UUID")
	}
	snap, err := loadTakeoverSnapshotTx(tx, me.Project, r.ID)
	if err != nil {
		return Response{}, err
	}
	can, block := evaluateTakeoverEligibility(snap, me.ID, now)
	preview := &TakeoverPreview{
		MessageID:         r.ID,
		Project:           snap.Project,
		ProjectName:       snap.ProjectName,
		State:             snap.State,
		CanTakeover:       can,
		BlockReason:       block,
		OwnerAlias:        snap.OwnerAlias,
		OwnerPlatform:     snap.OwnerPlatform,
		OwnerEpoch:        snap.OwnerEpoch,
		WorkStage:         snap.WorkStage,
		TerminationReason: snap.AnomalyKind,
	}
	if preview.TerminationReason == "" {
		preview.TerminationReason = snap.UnknownReason
	}
	if snap.WS != nil {
		preview.TaskID = snap.WS.TaskID
		preview.WorkingDir = snap.WS.WorkingDir
		preview.Worktree = snap.WS.Worktree
		preview.GitBranch = snap.WS.GitBranch
		if snap.WS.WorkStage != "" {
			preview.WorkStage = snap.WS.WorkStage
		}
		if snap.WS.TerminationReason != "" {
			preview.TerminationReason = snap.WS.TerminationReason
		}
		if snap.AuthUntil >= now {
			preview.AuthorizedToAlias = snap.WS.AuthorizedToAlias
			preview.AuthorizedUntil = snap.AuthUntil
		}
	}
	return Response{Project: snap.Project, Name: snap.ProjectName, ID: r.ID, State: snap.State, TakeoverPreview: preview}, nil
}

func mailTakeoverAuthorize(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	if me.State != "READY" {
		return Response{}, errors.New("takeover authorization requires the active READY master")
	}
	mainID, err := readyCurrentMainIDTx(tx, me.Project)
	if err != nil || mainID != me.ID {
		return Response{}, errors.New("only the current project master may authorize a session takeover")
	}
	if !uuidNative.MatchString(r.ID) {
		return Response{}, errors.New("takeover authorization requires a message UUID")
	}
	alias := strings.TrimPrefix(strings.TrimSpace(r.Target), "@")
	if alias == "" || !safeAlias.MatchString(alias) || alias == "master" {
		return Response{}, errors.New("takeover authorization requires an exact target @address")
	}
	var target Member
	if err := tx.QueryRow(`SELECT id,project,platform,alias,state FROM members WHERE project=? AND alias=? AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))`,
		me.Project, alias).Scan(&target.ID, &target.Project, &target.Platform, &target.Alias, &target.State); err != nil {
		return Response{}, errors.New("target takeover member is not an active READY member")
	}
	snap, err := loadTakeoverSnapshotTx(tx, me.Project, r.ID)
	if err != nil {
		return Response{}, err
	}
	if r.ExpectedEpoch > 0 && r.ExpectedEpoch != snap.OwnerEpoch {
		return Response{}, fmt.Errorf("stale owner_epoch: expected %d, current %d", r.ExpectedEpoch, snap.OwnerEpoch)
	}
	can, block := evaluateTakeoverEligibility(snap, target.ID, now)
	if !can {
		return Response{}, fmt.Errorf("takeover cannot be authorized (%s)", block)
	}
	until := now + takeoverAuthTTLSeconds
	reason := SanitizeAuditNote(r.Reason)
	if _, err := upsertWorkStateTx(tx, workStateUpdate{
		MessageID:     r.ID,
		Project:       snap.Project,
		OwnerMemberID: snap.OwnerID,
		OwnerAlias:    snap.OwnerAlias,
		OwnerPlatform: snap.OwnerPlatform,
		OwnerNative:   snap.OwnerNative,
		WorkStage:     snap.WorkStage,
		UpdatedAt:     now,
	}); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`UPDATE mail_work_state SET authorized_to=?,authorized_by=?,authorized_epoch=?,authorized_until=?,updated_at=? WHERE message_id=? AND project=? AND owner_epoch=?`,
		target.ID, me.ID, snap.OwnerEpoch, until, now, r.ID, snap.Project, snap.OwnerEpoch); err != nil {
		return Response{}, err
	}
	if err := recordMailEventTx(tx, MailEvent{
		MessageID: r.ID, Project: snap.Project, From: snap.OwnerAlias, To: target.Alias,
		Event: "TAKEOVER_AUTHORIZED", FromState: snap.State, ToState: snap.State,
		WorkStage: snap.WorkStage, BodyDigest: snap.BodyDigest, Note: reason, At: now,
	}); err != nil {
		return Response{}, err
	}
	ws, err := readWorkStateTx(tx, snap.Project, r.ID, false)
	if err != nil {
		return Response{}, err
	}
	return Response{Project: snap.Project, ID: r.ID, State: snap.State, WorkState: ws}, nil
}

func mailTakeoverExecute(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	if me.State != "READY" {
		return Response{}, errors.New("takeover requires a READY member")
	}
	if !uuidNative.MatchString(r.ID) {
		return Response{}, errors.New("takeover requires a message UUID")
	}
	snap, err := loadTakeoverSnapshotTx(tx, me.Project, r.ID)
	if err != nil {
		return Response{}, err
	}
	if r.ExpectedEpoch <= 0 || r.ExpectedEpoch != snap.OwnerEpoch {
		return Response{}, fmt.Errorf("owner_epoch mismatch (expected %d, current %d); refresh takeover --preview before retrying", r.ExpectedEpoch, snap.OwnerEpoch)
	}
	can, block := evaluateTakeoverEligibility(snap, me.ID, now)
	if !can {
		return Response{}, fmt.Errorf("takeover blocked (%s)", block)
	}
	authorizedBy := ""
	if snap.AuthTo == me.ID && snap.AuthEpoch == snap.OwnerEpoch && snap.AuthUntil >= now {
		var masterAlias string
		_ = tx.QueryRow(`SELECT alias FROM members WHERE project=? AND id=?`, snap.Project, snap.AuthBy).Scan(&masterAlias)
		if masterAlias != "" {
			authorizedBy = "@" + masterAlias
		} else {
			authorizedBy = "master"
		}
	} else if r.AdminSecret != "" {
		authorizedBy = "local_admin"
	} else {
		return Response{}, errors.New("takeover requires master authorization or explicit user confirmation")
	}

	newEpoch := snap.OwnerEpoch + 1
	reason := SanitizeAuditNote(r.Reason)
	if reason == "" {
		reason = "SESSION_TAKEOVER"
	}
	// Transition ownership atomically while keeping state=ACKED so the message
	// is NEVER re-queued or re-dispatched.
	res, err := tx.Exec(`UPDATE mail_messages SET target_id=?,target_address=CASE WHEN lower(target_address) LIKE '@group:%' THEN target_address ELSE ? END,state='ACKED',claim_until=0,
		acked_at=CASE WHEN acked_at>0 THEN acked_at ELSE ? END,
		agy_read_at=CASE WHEN route='agy_sidecar' AND agy_read_at=0 THEN ? ELSE agy_read_at END,
		work_stage=CASE WHEN work_stage IN ('','RECEIVED','INTERRUPTED','ESCALATED') THEN 'IN_PROGRESS' ELSE work_stage END,
		updated_at=?
		WHERE id=? AND project=? AND target_id=? AND consumed_at=0 AND state NOT IN ('CONSUMED','CLOSED_UNKNOWN')`,
		me.ID, "@"+me.Alias, now, now, now, r.ID, snap.Project, snap.OwnerID)
	if err != nil {
		return Response{}, err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return Response{}, err
	}
	if changed != 1 {
		return Response{}, errors.New("takeover conflict: message state or owner changed concurrently")
	}

	var prevWS WorkState
	if snap.WS != nil {
		prevWS = *snap.WS
	}
	workingDir := cleanSingleLineField(r.WorkingDir, 512)
	if workingDir == "" {
		workingDir = prevWS.WorkingDir
	}
	worktree := cleanSingleLineField(r.Worktree, 512)
	if worktree == "" {
		worktree = prevWS.Worktree
	}
	gitBranch := cleanSingleLineField(r.GitBranch, 256)
	if gitBranch == "" {
		gitBranch = prevWS.GitBranch
	}
	nextStage := prevWS.WorkStage
	if nextStage == "" {
		nextStage = snap.WorkStage
	}
	if nextStage == "" || nextStage == "RECEIVED" || nextStage == "INTERRUPTED" || nextStage == "ESCALATED" {
		nextStage = "IN_PROGRESS"
	}
	taskID := prevWS.TaskID
	if (taskID == "" || taskID == r.ID) && snap.TaskID != "" {
		taskID = snap.TaskID
	}
	if taskID == "" {
		taskID = r.ID
	}
	termReason := prevWS.TerminationReason
	if termReason == "" {
		termReason = snap.AnomalyKind
	}
	if termReason == "" {
		termReason = snap.UnknownReason
	}
	if snap.WS != nil {
		resWS, err := tx.Exec(`UPDATE mail_work_state SET
			task_id=?,owner_member_id=?,owner_alias=?,owner_platform=?,owner_native=?,owner_epoch=?,
			working_dir=?,worktree=?,git_branch=?,work_stage=?,
			authorized_to='',authorized_by='',authorized_epoch=0,authorized_until=0,
			escalated_at=0,updated_at=?
			WHERE message_id=? AND project=? AND owner_epoch=?`,
			taskID, me.ID, me.Alias, me.Platform, me.Native, newEpoch,
			workingDir, worktree, gitBranch, nextStage,
			now, r.ID, snap.Project, snap.OwnerEpoch)
		if err != nil {
			return Response{}, err
		}
		if n, _ := resWS.RowsAffected(); n != 1 {
			return Response{}, errors.New("takeover conflict: owner_epoch changed concurrently")
		}
	} else {
		if _, err := tx.Exec(`INSERT INTO mail_work_state(
			message_id,project,task_id,owner_member_id,owner_alias,owner_platform,owner_native,owner_epoch,
			working_dir,worktree,git_branch,work_stage,termination_reason,summary,remaining,verification,work_note,updated_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.ID, snap.Project, taskID, me.ID, me.Alias, me.Platform, me.Native, newEpoch,
			workingDir, worktree, gitBranch, nextStage, termReason, "", "", "", SanitizeAuditNote(snap.WorkNote), now); err != nil {
			return Response{}, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO mail_ownership_history(
		message_id,project,from_member_id,from_alias,from_platform,to_member_id,to_alias,to_platform,owner_epoch,authorized_by,reason,created_at
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, snap.Project, snap.OwnerID, snap.OwnerAlias, snap.OwnerPlatform,
		me.ID, me.Alias, me.Platform, newEpoch, authorizedBy, reason, now); err != nil {
		return Response{}, err
	}
	if err := recordMailEventTx(tx, MailEvent{
		MessageID: r.ID, Project: snap.Project, From: snap.OwnerAlias, To: me.Alias,
		Event: "TAKEOVER", FromState: snap.State, ToState: "ACKED",
		WorkStage: nextStage, AnomalyKind: snap.AnomalyKind,
		DeliveryMethod: snap.DeliveryMethod, DeliveryFormat: snap.DeliveryFormat,
		BodyDigest: snap.BodyDigest, DeliveryDigest: snap.DeliveryDigest,
		Note: fmt.Sprintf("epoch=%d by=%s reason=%s", newEpoch, authorizedBy, reason), At: now,
	}); err != nil {
		return Response{}, err
	}
	if err := recordTaskMemberEventTx(tx, snap.Project, me.ID, "TASK_TAKEOVER", me.Alias, now); err != nil {
		return Response{}, err
	}
	events, err := readMailEventsTx(tx, snap.Project, r.ID, 16)
	if err != nil {
		return Response{}, err
	}
	history, err := readOwnershipHistoryTx(tx, snap.Project, r.ID)
	if err != nil {
		return Response{}, err
	}
	warning := ""
	if termReason == "RESPONSE_BLOCKED" || termReason == "MODEL_REFUSAL" {
		warning = fmt.Sprintf("Previous session stopped due to %s. Do NOT auto-loop or retry unchanged prompts; review the preserved task and continue carefully within authorization.", termReason)
	}
	bundle := &TakeoverBundle{
		MessageID:             r.ID,
		TaskID:                taskID,
		Project:               snap.Project,
		ProjectName:           snap.ProjectName,
		State:                 "ACKED",
		PreviousOwnerAlias:    snap.OwnerAlias,
		PreviousOwnerPlatform: snap.OwnerPlatform,
		NewOwnerAlias:         me.Alias,
		NewOwnerPlatform:      me.Platform,
		OwnerEpoch:            newEpoch,
		AuthorizedBy:          authorizedBy,
		OriginalFrom:          snap.SenderAlias,
		MsgType:               snap.MsgType,
		Text:                  snap.Text,
		Scope:                 snap.Scope,
		Acceptance:            snap.Acceptance,
		BodyDigest:            snap.BodyDigest,
		WorkingDir:            workingDir,
		Worktree:              worktree,
		GitBranch:             gitBranch,
		WorkStage:             nextStage,
		TerminationReason:     termReason,
		AnomalyKind:           snap.AnomalyKind,
		Summary:               prevWS.Summary,
		Remaining:             prevWS.Remaining,
		Verification:          prevWS.Verification,
		WorkNote:              SanitizeAuditNote(prevWS.WorkNote),
		Warning:               warning,
		RecentEvents:          events,
		OwnershipHistory:      history,
	}
	return Response{Project: snap.Project, Name: snap.ProjectName, ID: r.ID, State: "ACKED", WorkStage: nextStage, Takeover: bundle}, nil
}

func mailTakeoverEscalate(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	if !uuidNative.MatchString(r.ID) {
		return Response{}, errors.New("takeover escalation requires a message UUID")
	}
	snap, err := loadTakeoverSnapshotTx(tx, me.Project, r.ID)
	if err != nil {
		return Response{}, err
	}
	var mainID, mainAlias string
	_ = tx.QueryRow(`SELECT p.main_id,COALESCE(m.alias,'') FROM projects p LEFT JOIN members m ON m.id=p.main_id AND m.project=p.id WHERE p.id=?`, snap.Project).Scan(&mainID, &mainAlias)
	if me.ID != snap.OwnerID && me.ID != snap.SenderID && me.ID != mainID {
		return Response{}, errors.New("only the owner, original sender, or current master may escalate this task")
	}
	if snap.ConsumedAt > 0 || snap.State == "CONSUMED" || snap.State == "CLOSED_UNKNOWN" {
		return Response{}, errors.New("cannot escalate a CONSUMED or CLOSED_UNKNOWN message")
	}
	reason := SanitizeAuditNote(r.Reason)
	if reason == "" {
		reason = "UNRECOVERABLE_SESSION"
	}
	termReason := r.AnomalyKind
	if termReason == "" {
		if snap.AnomalyKind != "" {
			termReason = snap.AnomalyKind
		} else if snap.UnknownReason != "" {
			termReason = snap.UnknownReason
		}
	}
	if _, err := tx.Exec(`UPDATE mail_messages SET work_stage='ESCALATED',work_note=?,updated_at=? WHERE id=? AND project=? AND consumed_at=0`,
		reason, now, r.ID, snap.Project); err != nil {
		return Response{}, err
	}
	ws, err := upsertWorkStateTx(tx, workStateUpdate{
		MessageID:         r.ID,
		Project:           snap.Project,
		OwnerMemberID:     snap.OwnerID,
		OwnerAlias:        snap.OwnerAlias,
		OwnerPlatform:     snap.OwnerPlatform,
		OwnerNative:       snap.OwnerNative,
		WorkingDir:        r.WorkingDir,
		Worktree:          r.Worktree,
		GitBranch:         r.GitBranch,
		WorkStage:         "ESCALATED",
		TerminationReason: termReason,
		WorkNote:          reason,
		EscalatedAt:       now,
		UpdatedAt:         now,
	})
	if err != nil {
		return Response{}, err
	}
	if err := recordMailEventTx(tx, MailEvent{
		MessageID: r.ID, Project: snap.Project, From: me.Alias, To: mainAlias,
		Event: "ESCALATED", FromState: snap.State, ToState: snap.State,
		WorkStage: "ESCALATED", AnomalyKind: termReason,
		BodyDigest: snap.BodyDigest, Note: reason, At: now,
	}); err != nil {
		return Response{}, err
	}
	if err := recordTaskMemberEventTx(tx, snap.Project, snap.OwnerID, "TASK_ESCALATED", snap.OwnerAlias, now); err != nil {
		return Response{}, err
	}
	return Response{Project: snap.Project, ID: r.ID, State: snap.State, WorkStage: "ESCALATED", MasterAlias: mainAlias, WorkState: ws}, nil
}
