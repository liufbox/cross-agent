package team

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	mailRequestTTL             = 48 * time.Hour
	SystemDashboardSenderID    = "__dashboard__"
	SystemDashboardSenderAlias = "dashboard"
)

func initMail(db *sql.DB) error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS mail_messages (
	id TEXT PRIMARY KEY,
	project TEXT NOT NULL,
	seq INTEGER NOT NULL,
	sender_id TEXT NOT NULL,
	target_id TEXT NOT NULL,
	request_id TEXT NOT NULL,
	target_address TEXT NOT NULL,
	route TEXT NOT NULL CHECK(route IN ('native','center','agy_sidecar')),
	digest TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT '',
	ref TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	claim_until INTEGER NOT NULL DEFAULT 0,
	acked_at INTEGER NOT NULL DEFAULT 0,
	unknown_reason TEXT NOT NULL DEFAULT '',
	unknown_at INTEGER NOT NULL DEFAULT 0,
	unknown_from TEXT NOT NULL DEFAULT '',
	unknown_wait_seconds INTEGER NOT NULL DEFAULT 0,
	consumed_at INTEGER NOT NULL DEFAULT 0,
	expires_at INTEGER NOT NULL DEFAULT 0,
	delivery_method TEXT NOT NULL DEFAULT '',
	claimed_at INTEGER NOT NULL DEFAULT 0,
	call_ms INTEGER NOT NULL DEFAULT -1,
	result_retried INTEGER NOT NULL DEFAULT 0,
	duplicate_acks INTEGER NOT NULL DEFAULT 0,
	agy_attempt TEXT NOT NULL DEFAULT '',
	agy_read_at INTEGER NOT NULL DEFAULT 0,
	msg_type TEXT NOT NULL DEFAULT '',
	scope TEXT NOT NULL DEFAULT '',
	acceptance TEXT NOT NULL DEFAULT '',
	work_stage TEXT NOT NULL DEFAULT '',
	work_note TEXT NOT NULL DEFAULT '',
	anomaly_kind TEXT NOT NULL DEFAULT '',
	delivery_digest TEXT NOT NULL DEFAULT '',
	delivery_format TEXT NOT NULL DEFAULT '',
	task_id TEXT NOT NULL DEFAULT '',
	UNIQUE(project,sender_id,request_id),
	UNIQUE(project,seq)
);
CREATE TABLE IF NOT EXISTS mail_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	message_id TEXT NOT NULL,
	project TEXT NOT NULL,
	sender_alias TEXT NOT NULL DEFAULT '',
	target_alias TEXT NOT NULL DEFAULT '',
	event TEXT NOT NULL,
	from_state TEXT NOT NULL DEFAULT '',
	to_state TEXT NOT NULL DEFAULT '',
	disposition TEXT NOT NULL DEFAULT '',
	work_stage TEXT NOT NULL DEFAULT '',
	anomaly_kind TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	delivery_method TEXT NOT NULL DEFAULT '',
	delivery_format TEXT NOT NULL DEFAULT '',
	body_digest TEXT NOT NULL DEFAULT '',
	delivery_digest TEXT NOT NULL DEFAULT '',
	call_ms INTEGER NOT NULL DEFAULT -1,
	note TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS mail_events_message ON mail_events(message_id,id);
CREATE INDEX IF NOT EXISTS mail_events_project_time ON mail_events(project,created_at);
CREATE INDEX IF NOT EXISTS mail_recipient_queue ON mail_messages(project,target_id,route,state,seq);
CREATE INDEX IF NOT EXISTS mail_recipient_page ON mail_messages(project,target_id,consumed_at,seq);
CREATE INDEX IF NOT EXISTS mail_sender_page ON mail_messages(project,sender_id,seq);
CREATE INDEX IF NOT EXISTS mail_expiry ON mail_messages(expires_at) WHERE expires_at > 0;
CREATE INDEX IF NOT EXISTS mail_claim_expiry ON mail_messages(claim_until) WHERE claim_until > 0 AND state IN ('CLAIMED','ATTEMPTED');
CREATE INDEX IF NOT EXISTS mail_project_created ON mail_messages(project,created_at);
CREATE INDEX IF NOT EXISTS mail_status_active ON mail_messages(project,state,sender_id,target_id,seq) WHERE consumed_at=0 AND state<>'CLOSED_UNKNOWN';
CREATE INDEX IF NOT EXISTS mail_status_closed ON mail_messages(project,sender_id,target_id,seq) WHERE state='CLOSED_UNKNOWN';
CREATE TABLE IF NOT EXISTS mail_stats (
	project TEXT PRIMARY KEY,
	sent INTEGER NOT NULL DEFAULT 0,
	consumed INTEGER NOT NULL DEFAULT 0,
	center INTEGER NOT NULL DEFAULT 0,
	native INTEGER NOT NULL DEFAULT 0,
	agy_sidecar INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS member_mail_stats (
	project TEXT NOT NULL,
	member_id TEXT NOT NULL,
	sent INTEGER NOT NULL DEFAULT 0,
	consumed INTEGER NOT NULL DEFAULT 0,
	center INTEGER NOT NULL DEFAULT 0,
	native INTEGER NOT NULL DEFAULT 0,
	agy_sidecar INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY(project,member_id)
);
CREATE TABLE IF NOT EXISTS mail_late_acks (
	message_id TEXT PRIMARY KEY,
	project TEXT NOT NULL,
	receiver_id TEXT NOT NULL,
	acked_at INTEGER NOT NULL
);`)
	if err != nil {
		return err
	}
	if err := migrateAGYMailSchema(db); err != nil {
		return err
	}
	if _, err = db.Exec(`CREATE INDEX IF NOT EXISTS mail_recipient_unknown ON mail_messages(project,target_id,seq) WHERE state='UNKNOWN' AND consumed_at=0`); err != nil {
		return err
	}
	if _, err = db.Exec(`CREATE INDEX IF NOT EXISTS mail_project_task ON mail_messages(project,task_id,seq) WHERE task_id<>''`); err != nil {
		return err
	}
	if err = initTakeoverSchema(db); err != nil {
		return err
	}
	_, err = db.Exec(`UPDATE mail_messages SET state='UNKNOWN',claim_until=0,updated_at=unixepoch(),unknown_reason='SERVICE_RESTART',anomaly_kind=CASE WHEN anomaly_kind='' THEN 'SERVICE_RESTART' ELSE anomaly_kind END,unknown_at=unixepoch(),unknown_from=state,unknown_wait_seconds=MAX(0,unixepoch()-updated_at) WHERE state IN ('CLAIMED','ATTEMPTED') AND claim_until>0`)
	return err
}

func (s *Store) mail(r Request, me Member) (Response, error) {
	if me.ID == "" || me.Project == "" || (me.State != "READY" && me.State != "HANDOFF") {
		return Response{}, errors.New("mail requires an authenticated READY member")
	}
	if me.State == "HANDOFF" && r.Op != "inbox" && r.Op != "next" && r.Op != "send" && r.Op != "resolve" && r.Op != "result" && r.Op != "result-retry" && r.Op != "ack" && r.Op != "checkpoint" && r.Op != "consume" && r.Op != "close-unknown" && r.Op != "status" && r.Op != "status-id" && r.Op != "status-unknown" && r.Op != "recover" && r.Op != "takeover-escalate" {
		return Response{}, errors.New("member is in handoff; new mail operations are blocked")
	}
	var platform, state string
	if err := s.db.QueryRow(`SELECT platform,state FROM members WHERE project=? AND id=?`, me.Project, me.ID).Scan(&platform, &state); err != nil {
		return Response{}, errors.New("member is not registered in this project")
	}
	if (state != "READY" && state != "HANDOFF") || platform != me.Platform {
		return Response{}, errors.New("member is not READY for this platform")
	}
	if !knownMailPlatform(me.Platform) {
		return Response{}, errors.New("unrecognized sender platform")
	}
	if r.Project != "" && r.Project != me.Project {
		if r.Op == "status-id" || r.Op == "status-unknown" {
			return Response{}, errors.New("no visible record")
		}
		return Response{}, errors.New("project mismatch")
	}
	if r.Op == "resolve" {
		out, err := s.mailResolve(r, me)
		if err == nil {
			out.ContactMember = publicMember(me)
		}
		return out, err
	}
	if r.Op == "status-id" || r.Op == "status-unknown" {
		return s.mailDiagnostic(r, me)
	}
	if r.Op == "recover" {
		out, err := s.mailRecover(r, me)
		if err == nil {
			out.ContactMember = publicMember(me)
		}
		return out, err
	}
	if strings.EqualFold(me.Platform, "antigravity") && (r.Op == "next" || r.Op == "wait" || r.Op == "result" || r.Op == "result-retry") {
		return Response{}, errors.New("Antigravity messages use the AGY sidecar queue")
	}
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	if err := mailHousekeeping(tx, now); err != nil {
		return Response{}, err
	}
	var out Response
	var commit bool
	switch r.Op {
	case "send":
		out, err = mailSend(tx, r, me, now)
		commit = true
	case "next":
		out, err = mailNext(tx, me, now)
		commit = true
	case "inbox":
		out, err = mailInbox(tx, r, me)
		commit = true
	case "mail-inbox-batch":
		out, err = mailInboxBatch(tx, r, me)
		commit = true
	case "result":
		err = mailResult(tx, r, me, now)
		if err == nil {
			err = tx.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, r.ID).Scan(&r.State)
		}
		out = Response{Project: me.Project, ID: r.ID, State: r.State}
		commit = true
	case "result-retry":
		err = mailResultRetry(tx, r, me, now)
		if err == nil {
			err = tx.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, r.ID).Scan(&r.State)
		}
		out = Response{Project: me.Project, ID: r.ID, State: r.State}
		commit = true
	case "ack", "consume":
		out, err = mailReceipt(tx, r, me, now)
		commit = true
	case "mail-ack-batch":
		out, err = mailAckBatch(tx, r, me, now)
		commit = true
	case "checkpoint":
		out, err = mailCheckpoint(tx, r, me, now)
		commit = true
	case "takeover-preview":
		out, err = mailTakeoverPreview(tx, r, me, now)
		commit = false
	case "takeover-authorize":
		out, err = mailTakeoverAuthorize(tx, r, me, now)
		commit = true
	case "takeover":
		out, err = mailTakeoverExecute(tx, r, me, now)
		commit = true
	case "takeover-escalate":
		out, err = mailTakeoverEscalate(tx, r, me, now)
		commit = true
	case "session-takeover-preview":
		out, err = mailSessionTakeoverPreview(tx, r, me, now)
		commit = false
	case "session-takeover-authorize":
		out, err = mailSessionTakeoverAuthorize(tx, r, me, now)
		commit = true
	case "session-takeover":
		out, err = mailSessionTakeoverExecute(tx, r, me, now)
		commit = true
	case "handoff-brief":
		out, err = mailHandoffBrief(tx, r, me, now)
		commit = true
	case "session-rotate":
		out, err = mailSessionRotateExecute(tx, r, me, now)
		commit = true
	case "close-unknown":
		out, err = mailCloseUnknown(tx, r, me, now)
		commit = true
	case "status":
		out, err = mailStatus(tx, r, me)
		commit = true
	default:
		return Response{}, fmt.Errorf("unsupported mail operation %q", r.Op)
	}
	if err != nil {
		return Response{}, err
	}
	if commit {
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
	}
	if r.Op != "next" && r.Op != "result" && r.Op != "result-retry" {
		out.ContactMember = publicMember(me)
	}
	return out, nil
}

func (s *Store) mailDiagnostic(r Request, me Member) (Response, error) {
	if r.Text != "" || r.Ref != "" || r.Target != "" || r.Query != "" || r.Route != "" || r.Digest != "" || r.Reason != "" ||
		r.MsgType != "" || r.Scope != "" || r.Acceptance != "" || r.WorkStage != "" || r.AnomalyKind != "" || r.WorkNote != "" ||
		r.DeliveryDigest != "" || r.DeliveryFormat != "" ||
		r.TaskID != "" || r.Task != nil || r.WorkingDir != "" || r.Worktree != "" || r.GitBranch != "" || r.Summary != "" || r.Remaining != "" || r.Verification != "" || r.ExpectedEpoch != 0 || r.ChannelVersion != "" || r.ChannelInstance != "" {
		return Response{}, errors.New("diagnostic status does not accept message content or routing fields")
	}
	switch r.Op {
	case "status-id":
		if !uuidNative.MatchString(r.ID) || r.Cursor != "" || r.Limit != 0 || r.State != "" {
			return Response{}, errors.New("status-id requires a message UUID and does not accept filters or pagination")
		}
	case "status-unknown":
		if r.ID != "" || r.State != "" {
			return Response{}, errors.New("status-unknown does not accept an ID or state filter")
		}
	default:
		return Response{}, errors.New("unsupported diagnostic status operation")
	}

	limit := r.Limit
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	cursor := int64(0)
	if r.Cursor != "" {
		v, err := strconv.ParseInt(r.Cursor, 10, 64)
		if err != nil || v < 0 {
			return Response{}, errors.New("invalid sequence cursor")
		}
		cursor = v
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var platform, memberState, mainID string
	if err := tx.QueryRow(`SELECT m.platform,m.state,p.main_id FROM members m JOIN projects p ON p.id=m.project WHERE m.id=? AND m.project=?`, me.ID, me.Project).Scan(&platform, &memberState, &mainID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("no visible record")
		}
		return Response{}, err
	}
	if platform != me.Platform || (memberState != "READY" && memberState != "HANDOFF") {
		return Response{}, errors.New("no visible record")
	}
	query := mailDiagnosticQuery(r.Op, me.ID == mainID)
	args := []any{me.Project}
	if me.ID != mainID {
		args = append(args, me.ID, me.ID)
	}
	if r.Op == "status-id" {
		args = append(args, r.ID)
	} else {
		args = append(args, cursor, limit)
	}
	rows, err := tx.Query(query, args...)
	if err != nil {
		return Response{}, err
	}
	defer rows.Close()
	out := Response{Project: me.Project}
	for rows.Next() {
		var m Message
		var unknownWaitSeconds int64
		var callMS int64
		var resultRetried bool
		if err := rows.Scan(&m.ID, &m.Seq, &m.From, &m.To, &m.Route, &m.State,
			&m.CreatedAt, &m.UpdatedAt, &m.ClaimUntil, &m.AckedAt, &m.ConsumedAt,
			&m.UnknownReason, &m.UnknownAt, &m.UnknownFrom, &unknownWaitSeconds, &m.LateAckAt,
			&m.DeliveryMethod, &m.ClaimedAt, &callMS, &resultRetried,
			&m.MsgType, &m.BodyDigest, &m.DeliveryDigest, &m.DeliveryFormat,
			&m.WorkStage, &m.AnomalyKind, &m.WorkNote, &m.TaskID); err != nil {
			return Response{}, err
		}
		m.ResultRetried = &resultRetried
		m.DeliveryMethod = safeMailDeliveryMethod(m.DeliveryMethod)
		if !ValidDeliveryFormat(m.DeliveryFormat) {
			m.DeliveryFormat = ""
		}
		if !ValidMailType(m.MsgType) {
			m.MsgType = ""
		}
		if !ValidWorkStage(m.WorkStage) {
			m.WorkStage = ""
		}
		if !ValidAnomalyKind(m.AnomalyKind) {
			m.AnomalyKind = ""
		}
		m.WorkNote = SanitizeAuditNote(m.WorkNote)
		if m.ClaimedAt <= 0 {
			m.ClaimedAt = 0
		}
		if callMS >= 0 {
			m.CallMS = &callMS
		}
		if m.UnknownAt > 0 {
			m.UnknownWaitSeconds = &unknownWaitSeconds
		}
		out.Messages = append(out.Messages, m)
		if r.Op == "status-unknown" {
			out.Cursor = strconv.FormatInt(m.Seq, 10)
		}
	}
	if err := rows.Err(); err != nil {
		return Response{}, err
	}
	if r.Op == "status-id" && len(out.Messages) == 0 {
		_ = rows.Close()
		return Response{}, errors.New("no visible record")
	}
	if err := rows.Close(); err != nil {
		return Response{}, err
	}
	if r.Op == "status-id" && len(out.Messages) == 1 {
		events, evErr := readMailEventsTx(tx, me.Project, out.Messages[0].ID, 64)
		if evErr != nil {
			return Response{}, evErr
		}
		out.Messages[0].Events = events
		if ws, wsErr := readWorkStateTx(tx, me.Project, out.Messages[0].ID, false); wsErr == nil && ws != nil {
			out.Messages[0].OwnerEpoch = ws.OwnerEpoch
			out.Messages[0].WorkState = ws
		}
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return out, nil
}

func safeMailDeliveryMethod(method string) string {
	switch method {
	case "codex_thread", "codex_queue", "claude_send", "claude_channel", "agy_sidecar", "agy_pull":
		return method
	default:
		return ""
	}
}

func (s *Store) mailRecover(r Request, me Member) (Response, error) {
	if (r.Project != "" && r.Project != me.Project) || r.Text != "" || r.Ref != "" || r.Target != "" || r.Query != "" || r.Route != "" || r.Digest != "" || (r.State != "" && r.State != "UNKNOWN") || r.Reason != "" || r.ID != "" || r.Peer != "" || r.Alias != "" || r.Role != "" || r.Challenge != "" || r.DeliveryMethod != "" || r.CallMS != nil || r.ResultAt != 0 || r.Attempt != "" || r.EventAt != 0 ||
		r.MsgType != "" || r.Scope != "" || r.Acceptance != "" || r.WorkStage != "" || r.AnomalyKind != "" || r.WorkNote != "" ||
		r.DeliveryDigest != "" || r.DeliveryFormat != "" ||
		r.TaskID != "" || r.Task != nil || r.WorkingDir != "" || r.Worktree != "" || r.GitBranch != "" || r.Summary != "" || r.Remaining != "" || r.Verification != "" || r.ExpectedEpoch != 0 || r.ChannelVersion != "" || r.ChannelInstance != "" {
		return Response{}, errors.New("recover accepts only cursor, limit and the UNKNOWN filter for this project")
	}
	limit := r.Limit
	if limit == 0 {
		limit = 8
	}
	if limit < 1 || limit > 16 {
		return Response{}, errors.New("recover limit must be between 1 and 16")
	}
	cursor := int64(0)
	if r.Cursor != "" {
		v, err := strconv.ParseInt(r.Cursor, 10, 64)
		if err != nil || v < 0 {
			return Response{}, errors.New("invalid sequence cursor")
		}
		cursor = v
	}
	var registeredPlatform, memberState string
	if err := s.db.QueryRow(`SELECT platform,state FROM members WHERE project=? AND id=?`, me.Project, me.ID).Scan(&registeredPlatform, &memberState); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("member is not registered in this project")
		}
		return Response{}, err
	}
	if registeredPlatform != me.Platform || (memberState != "READY" && memberState != "HANDOFF") {
		return Response{}, errors.New("member is not eligible to recover messages")
	}
	out := Response{Project: me.Project, RecipientPlatform: registeredPlatform, RecipientState: me.State}
	// Keep the oldest unresolved delivery visible even when earlier ACKs fill page one.
	if cursor == 0 {
		err := s.db.QueryRow(`SELECT id FROM mail_messages WHERE project=? AND target_id=? AND state='UNKNOWN' AND consumed_at=0 ORDER BY seq LIMIT 1`, me.Project, me.ID).Scan(&out.UnknownID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Response{}, err
		}
		err = s.db.QueryRow(`SELECT id FROM mail_messages WHERE project=? AND target_id=? AND state='UNKNOWN' AND consumed_at=0 ORDER BY seq DESC LIMIT 1`, me.Project, me.ID).Scan(&out.LatestUnknownID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Response{}, err
		}
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND target_id=? AND state='UNKNOWN' AND consumed_at=0`, me.Project, me.ID).Scan(&out.UnknownCount); err != nil {
			return Response{}, err
		}
	}
	stateFilter := ""
	if r.State == "UNKNOWN" {
		stateFilter = " AND x.state='UNKNOWN'"
	}
	rows, err := s.db.Query(`SELECT x.id,x.seq,COALESCE(a.alias,CASE WHEN x.sender_id='__dashboard__' THEN 'dashboard' ELSE '' END),b.alias,x.route,x.state,x.created_at,x.updated_at,x.claim_until,x.acked_at,x.consumed_at,x.unknown_reason,x.unknown_at,(x.text<>''),x.delivery_method,x.msg_type,x.work_stage,x.anomaly_kind,x.work_note,x.task_id
	FROM mail_messages x LEFT JOIN members a ON a.id=x.sender_id AND a.project=x.project JOIN members b ON b.id=x.target_id AND b.project=x.project
	WHERE x.project=? AND x.target_id=? AND x.consumed_at=0 AND x.state<>'CLOSED_UNKNOWN' AND x.state<>'CONSUMED' AND x.seq>?`+stateFilter+` ORDER BY x.seq LIMIT ?`, me.Project, me.ID, cursor, limit)
	if err != nil {
		return Response{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Message
		var bodyAvailable bool
		if err := rows.Scan(&m.ID, &m.Seq, &m.From, &m.To, &m.Route, &m.State, &m.CreatedAt, &m.UpdatedAt, &m.ClaimUntil, &m.AckedAt, &m.ConsumedAt, &m.UnknownReason, &m.UnknownAt, &bodyAvailable, &m.DeliveryMethod, &m.MsgType, &m.WorkStage, &m.AnomalyKind, &m.WorkNote, &m.TaskID); err != nil {
			return Response{}, err
		}
		m.BodyAvailable = &bodyAvailable
		m.DeliveryMethod = safeMailDeliveryMethod(m.DeliveryMethod)
		if !ValidMailType(m.MsgType) {
			m.MsgType = ""
		}
		if !ValidWorkStage(m.WorkStage) {
			m.WorkStage = ""
		}
		if !ValidAnomalyKind(m.AnomalyKind) {
			m.AnomalyKind = ""
		}
		m.WorkNote = SanitizeAuditNote(m.WorkNote)
		out.Messages = append(out.Messages, m)
		out.Cursor = strconv.FormatInt(m.Seq, 10)
	}
	if err := rows.Err(); err != nil {
		return Response{}, err
	}
	return out, nil
}

func mailDiagnosticQuery(op string, isMain bool) string {
	from := `FROM mail_messages x`
	if op == "status-unknown" {
		from += ` INDEXED BY mail_status_active`
	}
	query := `SELECT x.id,x.seq,COALESCE(a.alias,CASE WHEN x.sender_id='__dashboard__' THEN 'dashboard' ELSE '' END),b.alias,x.route,
CASE WHEN x.consumed_at>0 THEN 'CONSUMED' ELSE x.state END,
x.created_at,x.updated_at,x.claim_until,x.acked_at,x.consumed_at,
x.unknown_reason,x.unknown_at,x.unknown_from,x.unknown_wait_seconds,
COALESCE(l.acked_at,0),x.delivery_method,x.claimed_at,x.call_ms,x.result_retried,
x.msg_type,x.digest,x.delivery_digest,x.delivery_format,x.work_stage,x.anomaly_kind,x.work_note,x.task_id
` + from + `
LEFT JOIN members a ON a.id=x.sender_id AND a.project=x.project
JOIN members b ON b.id=x.target_id AND b.project=x.project
LEFT JOIN mail_late_acks l ON l.message_id=x.id AND l.project=x.project AND l.receiver_id=x.target_id
WHERE x.project=?`
	if !isMain {
		query += ` AND (x.sender_id=? OR x.target_id=?)`
	}
	if op == "status-id" {
		return query + ` AND x.id=? LIMIT 1`
	}
	return query + ` AND x.state='UNKNOWN' AND x.state<>'CLOSED_UNKNOWN' AND x.consumed_at=0 AND x.seq>? ORDER BY x.seq LIMIT ?`
}

func mailHousekeeping(tx *sql.Tx, now int64) error {
	rows, err := tx.Query(`SELECT id,project,sender_id,target_id,state,delivery_method,delivery_format,digest,delivery_digest FROM mail_messages WHERE claim_until>0 AND claim_until<=? AND state IN ('CLAIMED','ATTEMPTED') ORDER BY claim_until LIMIT 100`, now)
	if err != nil {
		return err
	}
	type expiringRow struct {
		id, project, senderID, targetID, state, deliveryMethod, deliveryFormat, bodyDigest, deliveryDigest string
	}
	var expiring []expiringRow
	for rows.Next() {
		var row expiringRow
		if err := rows.Scan(&row.id, &row.project, &row.senderID, &row.targetID, &row.state, &row.deliveryMethod, &row.deliveryFormat, &row.bodyDigest, &row.deliveryDigest); err != nil {
			_ = rows.Close()
			return err
		}
		expiring = append(expiring, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, row := range expiring {
		reason := "CLAIM_TIMEOUT"
		if row.state == "ATTEMPTED" {
			reason = "ACK_TIMEOUT"
		}
		if _, err := tx.Exec(`UPDATE mail_messages SET state='UNKNOWN',claim_until=0,updated_at=?,unknown_at=?,unknown_reason=?,anomaly_kind=CASE WHEN anomaly_kind='' THEN ? ELSE anomaly_kind END,unknown_from=?,unknown_wait_seconds=MAX(0,?-updated_at) WHERE id=? AND state IN ('CLAIMED','ATTEMPTED')`, now, now, reason, reason, row.state, now, row.id); err != nil {
			return err
		}
		fromAlias, toAlias := lookupMailAliasesTx(tx, row.project, row.senderID, row.targetID)
		if err := recordMailEventTx(tx, MailEvent{
			MessageID: row.id, Project: row.project, From: fromAlias, To: toAlias,
			Event: "UNKNOWN", FromState: row.state, ToState: "UNKNOWN",
			AnomalyKind: reason, Reason: reason,
			DeliveryMethod: row.deliveryMethod, DeliveryFormat: row.deliveryFormat,
			BodyDigest: row.bodyDigest, DeliveryDigest: row.deliveryDigest, At: now,
		}); err != nil {
			return err
		}
	}
	expRows, err := tx.Query(`SELECT id FROM mail_messages WHERE expires_at>0 AND expires_at<=? AND (consumed_at>0 OR state='CLOSED_UNKNOWN') ORDER BY expires_at,id LIMIT 100`, now)
	if err != nil {
		return err
	}
	var expiredIDs []any
	for expRows.Next() {
		var id string
		if err := expRows.Scan(&id); err != nil {
			_ = expRows.Close()
			return err
		}
		expiredIDs = append(expiredIDs, id)
	}
	if err := expRows.Err(); err != nil {
		_ = expRows.Close()
		return err
	}
	if err := expRows.Close(); err != nil {
		return err
	}
	if len(expiredIDs) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(expiredIDs)), ",")
	for _, stmt := range []string{
		`DELETE FROM mail_events WHERE message_id IN (` + placeholders + `)`,
		`DELETE FROM mail_work_state WHERE message_id IN (` + placeholders + `)`,
		`DELETE FROM mail_ownership_history WHERE message_id IN (` + placeholders + `)`,
		`DELETE FROM mail_late_acks WHERE message_id IN (` + placeholders + `)`,
		`DELETE FROM mail_messages WHERE id IN (` + placeholders + `)`,
	} {
		if _, err := tx.Exec(stmt, expiredIDs...); err != nil {
			return err
		}
	}
	return nil
}

const walTruncateThresholdBytes int64 = 4 << 20

func (s *Store) checkpointWAL() {
	bg := context.Background()
	conn, err := s.db.Conn(bg)
	if err != nil {
		return
	}
	defer conn.Close()
	var busy, logFrames, ckptFrames int
	if err := conn.QueryRowContext(bg, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &logFrames, &ckptFrames); err != nil {
		return
	}
	if busy != 0 || ckptFrames < logFrames {
		return
	}
	needTruncate := logFrames >= 1000
	if !needTruncate && s.path != "" {
		if st, err := os.Stat(s.path + "-wal"); err == nil && st.Size() > walTruncateThresholdBytes {
			needTruncate = true
		}
	}
	if !needTruncate {
		return
	}
	if _, err := conn.ExecContext(bg, `PRAGMA busy_timeout=0`); err != nil {
		return
	}
	defer func() {
		_, _ = conn.ExecContext(bg, `PRAGMA busy_timeout=5000`)
	}()
	var tBusy, tLog, tCkpt int
	_ = conn.QueryRowContext(bg, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&tBusy, &tLog, &tCkpt)
}

// CleanupExpired transitions expired claims and deletes retained expired rows
// without running WAL checkpointing, safe to call from HTTP long-poll paths.
func (s *Store) CleanupExpired() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := mailHousekeeping(tx, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Cleanup() error {
	s.mu.Lock()
	tx, err := s.db.Begin()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
			s.mu.Unlock()
		}
	}()
	if err := mailHousekeeping(tx, time.Now().Unix()); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM member_events WHERE id IN (SELECT id FROM member_events WHERE confirmed_at>0 AND confirmed_at<=? ORDER BY confirmed_at,id LIMIT 100)`, time.Now().Unix()-int64((48*time.Hour+5*time.Minute).Seconds())); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	tx = nil
	s.mu.Unlock()
	s.checkpointWAL()
	return nil
}

func (s *Store) mailResolve(r Request, me Member) (Response, error) {
	self := me
	self.Peer = ""
	canonicalTarget, err := normalizeTargetAddress(r.Target)
	if err != nil {
		return Response{}, err
	}
	r.Target = canonicalTarget
	if r.Text != "" {
		return Response{}, errors.New("resolve does not accept message text")
	}
	if r.ID != "" {
		if len(r.ID) > 200 || len(r.Target) > 255 || len(r.Ref) > 2048 || !validDigest(r.Digest) {
			return Response{}, errors.New("resolve retry requires request ID, target, SHA-256 digest, and bounded reference")
		}
		if err := validRequestID(r.ID, time.Now().Unix()); err != nil {
			return Response{}, err
		}
		var messageID, targetID, targetAddress, route, digest, ref, oldTaskID string
		err := s.db.QueryRow(`SELECT id,target_id,target_address,route,digest,ref,task_id FROM mail_messages WHERE project=? AND sender_id=? AND request_id=?`, me.Project, me.ID, r.ID).Scan(&messageID, &targetID, &targetAddress, &route, &digest, &ref, &oldTaskID)
		if err == nil {
			reqTaskID := strings.TrimSpace(r.TaskID)
			if targetAddress != r.Target || (r.Query != "" && r.Query != targetID) || digest != r.Digest || ref != r.Ref || !strings.EqualFold(oldTaskID, reqTaskID) {
				return Response{}, errors.New("request ID was already used with different content")
			}
			return Response{Project: me.Project, ID: messageID, Target: targetID, Route: route, State: "REPLAY", Self: self}, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Response{}, err
		}
	}
	if taskID := strings.TrimSpace(r.TaskID); taskID != "" {
		if !taskIDPattern.MatchString(taskID) {
			return Response{}, taskErr("task_not_found", fmt.Sprintf("task %q not found in this project", taskID))
		}
		var exists bool
		if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks WHERE project=? AND lower(task_id)=lower(?))`, me.Project, taskID).Scan(&exists); err != nil {
			return Response{}, err
		}
		if !exists {
			return Response{}, taskErr("task_not_found", fmt.Sprintf("task %q not found in this project", taskID))
		}
	}
	if me.State == "HANDOFF" {
		return Response{}, errors.New("member is in handoff; new mail operations are blocked")
	}
	target, err := s.target(me.Project, r.Target)
	if err != nil {
		return Response{}, err
	}
	if target.ID == me.ID {
		return Response{}, errors.New("self-send is not allowed")
	}
	if !knownMailPlatform(target.Platform) {
		return Response{}, errors.New("unrecognized target platform")
	}
	hasValidRef := false
	if r.Ref != "" {
		if err := validateMailRef(s.db, me.Project, me.ID, target.ID, r.Ref, time.Now().Unix()); err != nil {
			return Response{}, err
		}
		hasValidRef = true
	}
	if err := checkTwoTierRoute(s.db, me.Project, me, target, hasValidRef, r.BypassTier); err != nil {
		return Response{}, err
	}
	sameMachine := strings.EqualFold(me.MachineID, target.MachineID)
	if sameMachine && strings.EqualFold(target.Platform, me.Platform) {
		targetNative := ""
		if strings.EqualFold(me.Platform, "antigravity") {
			_ = s.db.QueryRow(`SELECT native FROM members WHERE project=? AND id=?`, me.Project, target.ID).Scan(&targetNative)
		}
		return Response{}, samePlatformNativeError(me.Platform, target.Alias, target.Peer, targetNative)
	}
	route, peer := "center", ""
	if strings.EqualFold(target.Platform, "antigravity") {
		route = "agy_sidecar"
	}
	return Response{Project: me.Project, Target: target.ID, Route: route, Peer: peer, NativeBody: false, Self: self}, nil
}

// SamePlatformNativeError reports a refused same-machine, same-agent route
// together with the recipient's native addressing metadata so the HTTP service
// can forward actionable guidance without leaking arbitrary error strings.
type SamePlatformNativeError struct {
	Platform string
	Alias    string
	Peer     string
	Native   string
}

func (e *SamePlatformNativeError) Error() string {
	return FormatSamePlatformNativeMessage(e.Platform, e.Alias, e.Peer, e.Native)
}

func FormatSamePlatformNativeMessage(platform, alias, peer, native string) string {
	cleanPlatform := strings.ToLower(strings.TrimSpace(platform))
	cleanAlias := strings.TrimPrefix(strings.TrimSpace(alias), "@")
	targetLabel := "@" + cleanAlias
	if cleanAlias == "" {
		targetLabel = cleanPlatform
		if targetLabel == "" {
			targetLabel = "target"
		}
	}
	switch cleanPlatform {
	case "codex":
		if peer != "" {
			return fmt.Sprintf("same-machine same-agent communication (codex -> %s) must use native Codex messaging (send_message_to_thread, threadId=%s) directly instead of agentlink team send", targetLabel, peer)
		}
		return fmt.Sprintf("same-machine same-agent communication (codex -> %s) must use native Codex messaging directly instead of agentlink team send", targetLabel)
	case "claude":
		if peer != "" {
			return fmt.Sprintf("same-machine same-agent communication (claude -> %s) must use native Claude messaging (ListAgents / SendMessage, peer=%s) directly instead of agentlink team send", targetLabel, peer)
		}
		return fmt.Sprintf("same-machine same-agent communication (claude -> %s) must use native Claude messaging directly instead of agentlink team send", targetLabel)
	case "antigravity":
		if native != "" {
			return fmt.Sprintf("same-machine same-agent communication (antigravity -> %s) must use native Antigravity messaging (send_message, conversation_id=%s) directly instead of agentlink team send", targetLabel, native)
		}
		return fmt.Sprintf("same-machine same-agent communication (antigravity -> %s) must use native Antigravity messaging directly instead of agentlink team send", targetLabel)
	default:
		if cleanPlatform == "" {
			cleanPlatform = "same-agent"
		}
		return fmt.Sprintf("same-machine same-agent communication (%s -> %s) must use native messaging directly instead of agentlink team send", cleanPlatform, targetLabel)
	}
}

func samePlatformNativeError(platform, alias, peer, native string) error {
	return &SamePlatformNativeError{
		Platform: strings.ToLower(strings.TrimSpace(platform)),
		Alias:    alias,
		Peer:     peer,
		Native:   native,
	}
}

func normalizeDynamicMasterAddress(address string) (string, error) {
	if strings.EqualFold(address, "master") {
		return "", errors.New("master target must use @master")
	}
	if !strings.EqualFold(address, "@master") {
		return address, nil
	}
	if len(address) != len("@master") {
		return "", errors.New("@master must use ASCII case variation only")
	}
	for i := range address {
		if address[i] >= 0x80 {
			return "", errors.New("@master must use ASCII case variation only")
		}
	}
	return "@master", nil
}

func knownMailPlatform(platform string) bool {
	switch strings.ToLower(platform) {
	case "codex", "claude", "antigravity":
		return true
	default:
		return false
	}
}

func mailSend(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	canonicalTarget, err := normalizeTargetAddress(r.Target)
	if err != nil {
		return Response{}, err
	}
	r.Target = canonicalTarget
	if r.ID == "" || r.Target == "" {
		return Response{}, errors.New("send requires request ID and target")
	}
	if len(r.ID) > 200 || len(r.Target) > 255 || len(r.Ref) > 2048 {
		return Response{}, errors.New("request ID, target, or reference is too long")
	}
	if err := validRequestID(r.ID, now); err != nil {
		return Response{}, err
	}
	if r.Route != "native" && r.Route != "center" && r.Route != "agy_sidecar" {
		return Response{}, errors.New("route must be native, center, or agy_sidecar")
	}
	if r.CallMS != nil || r.ResultAt != 0 {
		return Response{}, errors.New("send does not accept result timing fields")
	}
	msgType := strings.ToLower(strings.TrimSpace(r.MsgType))
	if !ValidMailType(msgType) {
		return Response{}, errors.New("msg_type must be task, update, review, or notification")
	}
	if len([]byte(r.Scope)) > 2048 || !utf8.ValidString(r.Scope) {
		return Response{}, errors.New("scope must be valid UTF-8 up to 2048 bytes")
	}
	if len([]byte(r.Acceptance)) > 2048 || !utf8.ValidString(r.Acceptance) {
		return Response{}, errors.New("acceptance must be valid UTF-8 up to 2048 bytes")
	}
	wantDigest := r.Digest
	if r.Route == "native" {
		if !validDigest(r.Digest) || (r.Text != "" && (len([]byte(r.Text)) > 8192 || !utf8.ValidString(r.Text))) {
			return Response{}, errors.New("native messages require SHA-256 digest and valid UTF-8 text up to 8192 bytes")
		}
		if r.Text != "" {
			h := sha256.Sum256([]byte(r.Text))
			if !strings.EqualFold(hex.EncodeToString(h[:]), r.Digest) {
				return Response{}, errors.New("native text does not match SHA-256 digest")
			}
		}
	} else {
		if len([]byte(r.Text)) == 0 || len([]byte(r.Text)) > 8192 || r.Digest != "" {
			return Response{}, errors.New("center messages require 1..8192 bytes of text and no native digest")
		}
		h := sha256.Sum256([]byte(r.Text))
		wantDigest = hex.EncodeToString(h[:])
	}
	reqTaskID := strings.TrimSpace(r.TaskID)
	var oldID string
	var oldTargetID string
	var oldTargetAddress, oldRoute, oldDigest, oldRef, oldMsgType, oldScope, oldAcceptance, oldTaskID string
	err = tx.QueryRow(`SELECT id,target_id,target_address,route,digest,ref,msg_type,scope,acceptance,task_id FROM mail_messages WHERE project=? AND sender_id=? AND request_id=?`, me.Project, me.ID, r.ID).Scan(&oldID, &oldTargetID, &oldTargetAddress, &oldRoute, &oldDigest, &oldRef, &oldMsgType, &oldScope, &oldAcceptance, &oldTaskID)
	if err == nil {
		if oldTargetAddress != r.Target || (r.Query != "" && oldTargetID != r.Query) || oldRoute != r.Route || oldDigest != wantDigest || oldRef != r.Ref || oldMsgType != msgType || oldScope != r.Scope || oldAcceptance != r.Acceptance || !strings.EqualFold(oldTaskID, reqTaskID) {
			return Response{}, errors.New("request ID was already used with different content")
		}
		return Response{Project: me.Project, ID: oldID, Route: r.Route, State: "REPLAY"}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Response{}, err
	}
	linkedTaskID := ""
	if reqTaskID != "" {
		linkedTaskID, err = resolveTaskByIDCaseInsensitiveTx(tx, me.Project, reqTaskID)
		if err != nil {
			return Response{}, err
		}
	}
	if me.State == "HANDOFF" {
		return Response{}, errors.New("member is in handoff; new mail operations are blocked")
	}
	target, err := mailTarget(tx, me.Project, r.Target)
	if err != nil {
		return Response{}, err
	}
	if target.ID == me.ID {
		return Response{}, errors.New("self-send is not allowed")
	}
	if !knownMailPlatform(target.Platform) {
		return Response{}, errors.New("unrecognized target platform")
	}
	hasValidRef := false
	if r.Ref != "" {
		if err := validateMailRef(tx, me.Project, me.ID, target.ID, r.Ref, now); err != nil {
			return Response{}, err
		}
		hasValidRef = true
	}
	if err := checkTwoTierRoute(tx, me.Project, me, target, hasValidRef, r.BypassTier); err != nil {
		return Response{}, err
	}
	sameMachine := strings.EqualFold(me.MachineID, target.MachineID)
	if sameMachine && strings.EqualFold(target.Platform, me.Platform) {
		targetNative := ""
		if strings.EqualFold(me.Platform, "antigravity") {
			_ = tx.QueryRow(`SELECT native FROM members WHERE project=? AND id=?`, me.Project, target.ID).Scan(&targetNative)
		}
		return Response{}, samePlatformNativeError(me.Platform, target.Alias, target.Peer, targetNative)
	}
	if r.Query != "" && r.Query != target.ID {
		return Response{}, errors.New("resolved target changed; resolve the address again")
	}
	route := "center"
	if strings.EqualFold(target.Platform, "antigravity") {
		route = "agy_sidecar"
	}
	if r.Route != route {
		return Response{}, errors.New("route does not match target platform; resolve the address again")
	}
	if route == "native" && target.Peer == "" {
		return Response{}, errors.New("native target has no verified peer address")
	}
	deliveryMethod := ""
	if route == "agy_sidecar" {
		if r.DeliveryMethod != "" {
			return Response{}, errors.New("delivery method is assigned by the AGY sidecar")
		}
		deliveryMethod = "agy_sidecar"
	} else if route == "center" {
		deliveryMethod = mailCenterDeliveryMethod(target.Platform)
		if r.DeliveryMethod != "" {
			return Response{}, errors.New("delivery method is not accepted for center messages")
		}
	} else {
		switch strings.ToLower(me.Platform) {
		case "codex":
			if r.DeliveryMethod != "" && r.DeliveryMethod != "codex_queue" && r.DeliveryMethod != "codex_thread" {
				return Response{}, errors.New("invalid Codex native delivery method")
			}
			deliveryMethod = r.DeliveryMethod
		case "claude":
			if r.DeliveryMethod != "" {
				return Response{}, errors.New("Claude native delivery method is assigned by the service")
			}
			deliveryMethod = "claude_send"
		default:
			if r.DeliveryMethod != "" {
				return Response{}, errors.New("delivery method is not supported for this native platform")
			}
		}
	}
	var seq int64
	if err := tx.QueryRow(`SELECT MAX(COALESCE((SELECT sent FROM mail_stats WHERE project=?),0), COALESCE((SELECT MAX(seq) FROM mail_messages WHERE project=?),0)) + 1`, me.Project, me.Project).Scan(&seq); err != nil {
		return Response{}, err
	}
	serverID := uid()
	state, body := "QUEUED", r.Text
	peer := ""
	if route == "native" {
		state, peer = "CLAIMED", target.Peer
	}
	digest := wantDigest
	claimUntil := int64(0)
	claimedAt := int64(0)
	if route == "native" {
		claimUntil = now + 300
		claimedAt = now
	}
	if _, err := tx.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at,claim_until,claimed_at,delivery_method,msg_type,scope,acceptance,task_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, serverID, me.Project, seq, me.ID, target.ID, r.ID, r.Target, route, digest, body, r.Ref, state, now, now, claimUntil, claimedAt, deliveryMethod, msgType, r.Scope, r.Acceptance, linkedTaskID); err != nil {
		return Response{}, err
	}
	if err := recordMailEventTx(tx, MailEvent{
		MessageID: serverID, Project: me.Project, From: me.Alias, To: target.Alias,
		Event: "SENT", ToState: state, DeliveryMethod: deliveryMethod, BodyDigest: digest, At: now,
	}); err != nil {
		return Response{}, err
	}
	statCol := "center"
	if route == "native" {
		statCol = "native"
	} else if route == "agy_sidecar" {
		statCol = "agy_sidecar"
	}
	if _, err := tx.Exec(`INSERT INTO mail_stats(project,sent,consumed,center,native,agy_sidecar) VALUES(?,1,0,?,?,?) ON CONFLICT(project) DO UPDATE SET sent=sent+1,`+statCol+`=`+statCol+`+1`, me.Project, boolInt(route == "center"), boolInt(route == "native"), boolInt(route == "agy_sidecar")); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`INSERT INTO member_mail_stats(project,member_id,sent,center,native,agy_sidecar) VALUES(?,?,1,?,?,?) ON CONFLICT(project,member_id) DO UPDATE SET sent=sent+1,`+statCol+`=`+statCol+`+1`, me.Project, me.ID, boolInt(route == "center"), boolInt(route == "native"), boolInt(route == "agy_sidecar")); err != nil {
		return Response{}, err
	}
	unknownID, latestUnknownID, unknownCount := unknownSummaryTx(tx, me.Project, me.ID)
	var targetAckTimeouts int64
	_ = tx.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND target_id=? AND state='UNKNOWN' AND consumed_at=0 AND unknown_reason='ACK_TIMEOUT' AND unknown_at>0 AND unknown_at>=?`, me.Project, target.ID, now-86400).Scan(&targetAckTimeouts)
	warning := ""
	if targetAckTimeouts >= 2 {
		warning = fmt.Sprintf("Target @%s has %d unrecovered ACK_TIMEOUT message(s) in the last 24h and may be awaiting confirmation, unresponsive, or refusing delivery; check the dashboard or target session (do not resend existing message IDs).", target.Alias, targetAckTimeouts)
		if strings.EqualFold(target.Platform, "claude") {
			if sd, sdErr := claudeSilentDropStateTx(tx, me.Project, target.ID, now, 0); sdErr == nil && sd.ConsecutiveTimeouts >= 2 {
				warning += " Claude channel delivery is paused (message remains safely QUEUED) until the session responds or is recovered."
			}
		}
	}
	return Response{Project: me.Project, ID: serverID, Route: route, Peer: peer, State: state, Warning: warning, UnknownID: unknownID, LatestUnknownID: latestUnknownID, UnknownCount: unknownCount}, nil
}

func unknownSummaryTx(tx *sql.Tx, project, targetID string) (oldestID, latestID string, count int64) {
	if err := tx.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND target_id=? AND state='UNKNOWN' AND consumed_at=0`, project, targetID).Scan(&count); err != nil || count <= 0 {
		return "", "", 0
	}
	_ = tx.QueryRow(`SELECT id FROM mail_messages WHERE project=? AND target_id=? AND state='UNKNOWN' AND consumed_at=0 ORDER BY seq LIMIT 1`, project, targetID).Scan(&oldestID)
	_ = tx.QueryRow(`SELECT id FROM mail_messages WHERE project=? AND target_id=? AND state='UNKNOWN' AND consumed_at=0 ORDER BY seq DESC LIMIT 1`, project, targetID).Scan(&latestID)
	return oldestID, latestID, count
}

func awaitingConsumptionCountTx(tx *sql.Tx, project, memberID string) int64 {
	var count int64
	if err := tx.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND target_id=? AND state='ACKED' AND consumed_at=0`, project, memberID).Scan(&count); err != nil {
		return 0
	}
	return count
}

// ClaudeUnknownHintInfo summarizes recent 24h ACK_TIMEOUT UNKNOWN deliveries
// waiting for a Claude Channel session to self-recover via `team recover`.
type ClaudeUnknownHintInfo struct {
	OldestID        string
	LatestID        string
	Count           int64
	OldestUnknownAt int64
}

// ClaudeAckTimeoutUnknown returns metadata for unrecovered center ACK_TIMEOUT
// UNKNOWN messages from the last 24h when no center message is currently in flight.
func (s *Store) ClaudeAckTimeoutUnknown(project, memberID string, now int64) (ClaudeUnknownHintInfo, error) {
	if project == "" || memberID == "" {
		return ClaudeUnknownHintInfo{}, nil
	}
	if now <= 0 {
		now = time.Now().Unix()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var inFlight bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM mail_messages WHERE project=? AND target_id=? AND route='center' AND consumed_at=0 AND state IN ('CLAIMED','ATTEMPTED'))`, project, memberID).Scan(&inFlight); err != nil {
		return ClaudeUnknownHintInfo{}, err
	}
	if inFlight {
		return ClaudeUnknownHintInfo{}, nil
	}
	cutoff := now - 86400
	var info ClaudeUnknownHintInfo
	var minUnknownAt sql.NullInt64
	if err := s.db.QueryRow(`SELECT COUNT(*), MIN(unknown_at) FROM mail_messages WHERE project=? AND target_id=? AND route='center' AND state='UNKNOWN' AND consumed_at=0 AND unknown_reason='ACK_TIMEOUT' AND unknown_at>0 AND unknown_at>=?`, project, memberID, cutoff).Scan(&info.Count, &minUnknownAt); err != nil || info.Count <= 0 {
		return ClaudeUnknownHintInfo{}, err
	}
	if minUnknownAt.Valid {
		info.OldestUnknownAt = minUnknownAt.Int64
	}
	_ = s.db.QueryRow(`SELECT id FROM mail_messages WHERE project=? AND target_id=? AND route='center' AND state='UNKNOWN' AND consumed_at=0 AND unknown_reason='ACK_TIMEOUT' AND unknown_at>0 AND unknown_at>=? ORDER BY seq ASC LIMIT 1`, project, memberID, cutoff).Scan(&info.OldestID)
	_ = s.db.QueryRow(`SELECT id FROM mail_messages WHERE project=? AND target_id=? AND route='center' AND state='UNKNOWN' AND consumed_at=0 AND unknown_reason='ACK_TIMEOUT' AND unknown_at>0 AND unknown_at>=? ORDER BY seq DESC LIMIT 1`, project, memberID, cutoff).Scan(&info.LatestID)
	return info, nil
}

// ClaudeSilentDropInfo summarizes consecutive unrecovered ACK_TIMEOUTs after
// the last observed sign of life from a Claude session.
type ClaudeSilentDropInfo struct {
	ConsecutiveTimeouts int64
	OldestTimeoutAt     int64
	LatestTimeoutAt     int64
	InFlight            int64
	ExpiredInFlight     int64
	LastLifeAt          int64
}

type sqlRowQueryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

func claudeSilentDropStateTx(q sqlRowQueryer, project, memberID string, now, lastInboundHealAt int64) (ClaudeSilentDropInfo, error) {
	if project == "" || memberID == "" {
		return ClaudeSilentDropInfo{}, nil
	}
	if now <= 0 {
		now = time.Now().Unix()
	}
	// Only real inbound ACK evidence (or an explicit new channel instance /
	// recovery timestamp passed via lastInboundHealAt) proves the inbound
	// MCP channel works. Outbound send/consume/CLI calls do NOT heal it.
	var lastAck int64
	if err := q.QueryRow(`SELECT COALESCE(MAX(acked_at),0) FROM mail_messages WHERE project=? AND target_id=? AND acked_at>0`, project, memberID).Scan(&lastAck); err != nil {
		return ClaudeSilentDropInfo{}, err
	}
	lastLifeAt := lastInboundHealAt
	if lastAck > lastLifeAt {
		lastLifeAt = lastAck
	}
	cutoff := now - 86400
	minUnknownAt := cutoff
	if lastLifeAt >= minUnknownAt {
		minUnknownAt = lastLifeAt + 1
	}
	info := ClaudeSilentDropInfo{LastLifeAt: lastLifeAt}
	// Separate new-channel isolation (lastInboundHealAt) from last observed
	// inbound ACK (lastAck) so concurrent in-flight deliveries on the SAME
	// channel instance are not masked when one message ACKs before another
	// times out.
	if err := q.QueryRow(`SELECT COUNT(*), COALESCE(MIN(unknown_at),0), COALESCE(MAX(unknown_at),0)
		FROM mail_messages
		WHERE project=? AND target_id=? AND route='center'
		  AND state='UNKNOWN' AND consumed_at=0
		  AND unknown_reason='ACK_TIMEOUT'
		  AND unknown_at>0 AND unknown_at>=?
		  AND (claimed_at=0 OR claimed_at>?)`, project, memberID, minUnknownAt, lastInboundHealAt).Scan(&info.ConsecutiveTimeouts, &info.OldestTimeoutAt, &info.LatestTimeoutAt); err != nil {
		return ClaudeSilentDropInfo{}, err
	}
	// Active unexpired InFlight must NOT be hidden by an inbound ACK on an older
	// UNKNOWN message (superseded old-channel rows are already released by
	// ReleaseSupersededClaudeInFlight when a new ChannelInstance connects).
	if err := q.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN claim_until=0 OR claim_until>? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN state='ATTEMPTED' AND claim_until>0 AND claim_until<=? AND claim_until>? AND (claimed_at=0 OR claimed_at>?) THEN 1 ELSE 0 END),0)
		FROM mail_messages
		WHERE project=? AND target_id=? AND route='center'
		  AND consumed_at=0 AND state IN ('CLAIMED','ATTEMPTED')`, now, now, lastLifeAt, lastInboundHealAt, project, memberID).Scan(&info.InFlight, &info.ExpiredInFlight); err != nil {
		return ClaudeSilentDropInfo{}, err
	}
	info.ConsecutiveTimeouts += info.ExpiredInFlight
	return info, nil
}

// ClaudeSilentDropState computes whether a Claude session's MCP channel appears
// to be silently dropping deliveries (consecutive ACK_TIMEOUTs after last life sign).
func (s *Store) ClaudeSilentDropState(project, memberID string, now, lastContact int64) (ClaudeSilentDropInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return claudeSilentDropStateTx(s.db, project, memberID, now, lastContact)
}

// ReleaseSupersededClaudeInFlight transitions stranded CLAIMED/ATTEMPTED center
// deliveries claimed by a previous Claude channel instance (claimed_at<=beforeUnix)
// into UNKNOWN(SESSION_INTERRUPTED) so the replacement channel can immediately
// receive new QUEUED messages without ever re-queuing ATTEMPTED deliveries.
func (s *Store) ReleaseSupersededClaudeInFlight(project, memberID string, beforeUnix, now int64) (int64, error) {
	if project == "" || memberID == "" {
		return 0, nil
	}
	if now <= 0 {
		now = time.Now().Unix()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id,sender_id,target_id,state,delivery_method,delivery_format,digest,delivery_digest
		FROM mail_messages
		WHERE project=? AND target_id=? AND route='center'
		  AND consumed_at=0 AND state IN ('CLAIMED','ATTEMPTED')
		  AND (claimed_at=0 OR claimed_at<=?)`, project, memberID, beforeUnix)
	if err != nil {
		return 0, err
	}
	type strandedRow struct {
		id, senderID, targetID, state, deliveryMethod, deliveryFormat, bodyDigest, deliveryDigest string
	}
	var stranded []strandedRow
	for rows.Next() {
		var row strandedRow
		if err := rows.Scan(&row.id, &row.senderID, &row.targetID, &row.state, &row.deliveryMethod, &row.deliveryFormat, &row.bodyDigest, &row.deliveryDigest); err != nil {
			_ = rows.Close()
			return 0, err
		}
		stranded = append(stranded, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	for _, row := range stranded {
		if _, err := tx.Exec(`UPDATE mail_messages SET state='UNKNOWN',claim_until=0,updated_at=?,unknown_at=?,unknown_reason='SESSION_INTERRUPTED',anomaly_kind=CASE WHEN anomaly_kind='' THEN 'SESSION_INTERRUPTED' ELSE anomaly_kind END,unknown_from=?,unknown_wait_seconds=MAX(0,?-updated_at) WHERE id=? AND state IN ('CLAIMED','ATTEMPTED') AND consumed_at=0`, now, now, row.state, now, row.id); err != nil {
			return 0, err
		}
		fromAlias, toAlias := lookupMailAliasesTx(tx, project, row.senderID, row.targetID)
		if err := recordMailEventTx(tx, MailEvent{
			MessageID: row.id, Project: project, From: fromAlias, To: toAlias,
			Event: "UNKNOWN", FromState: row.state, ToState: "UNKNOWN",
			AnomalyKind: "SESSION_INTERRUPTED", Reason: "SESSION_INTERRUPTED",
			DeliveryMethod: row.deliveryMethod, DeliveryFormat: row.deliveryFormat,
			BodyDigest: row.bodyDigest, DeliveryDigest: row.deliveryDigest, At: now,
		}); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int64(len(stranded)), nil
}

func mailTarget(tx *sql.Tx, project, address string) (Member, error) {
	var target Member
	var mainID string
	if len(address) >= 7 && strings.EqualFold(address[:7], "@group:") {
		gid := strings.ToLower(strings.TrimSpace(address[7:]))
		return resolveGroupLeadTargetTx(tx, project, gid)
	}
	if address == "@master" {
		if err := tx.QueryRow(`SELECT main_id FROM projects WHERE id=?`, project).Scan(&mainID); err != nil {
			return Member{}, fmt.Errorf("target not found or not READY: %w", err)
		}
		if mainID == "" {
			return Member{}, errors.New("target not found or not READY: project has no master")
		}
		err := tx.QueryRow(`SELECT id,project,platform,alias,role,peer,state,group_id,machine_id,machine_name FROM members WHERE project=? AND id=? AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state='HANDOFF')`, project, mainID).Scan(&target.ID, &target.Project, &target.Platform, &target.Alias, &target.Role, &target.Peer, &target.State, &target.GroupID, &target.MachineID, &target.MachineName)
		if err != nil {
			return Member{}, fmt.Errorf("target not found or not READY: %w", err)
		}
		target.Main = true
		return target, nil
	}
	if !strings.HasPrefix(address, "@") || len(address) == 1 {
		return Member{}, errors.New("target must be @master or a member address")
	}
	err := tx.QueryRow(`SELECT id,project,platform,alias,role,peer,state,group_id,machine_id,machine_name FROM members WHERE project=? AND alias=? AND state='READY' AND native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state='HANDOFF')`, project, strings.TrimPrefix(address, "@")).Scan(&target.ID, &target.Project, &target.Platform, &target.Alias, &target.Role, &target.Peer, &target.State, &target.GroupID, &target.MachineID, &target.MachineName)
	if err != nil {
		return Member{}, fmt.Errorf("target not found or not READY: %w", err)
	}
	_ = tx.QueryRow(`SELECT main_id FROM projects WHERE id=?`, project).Scan(&mainID)
	target.Main = mainID != "" && target.ID == mainID
	return target, nil
}

func isSameOrRotatedSuccessor(q sqlRowQueryer, project, origID, currentID string) bool {
	if origID == "" || currentID == "" {
		return false
	}
	if origID == currentID {
		return true
	}
	visited := map[string]bool{origID: true}
	cur := origID
	for hop := 0; hop < 16; hop++ {
		var next string
		if err := q.QueryRow(`SELECT COALESCE(rotated_to_member_id,'') FROM members WHERE project=? AND id=?`, project, cur).Scan(&next); err != nil || next == "" {
			return false
		}
		if next == currentID {
			return true
		}
		if visited[next] {
			return false
		}
		visited[next] = true
		cur = next
	}
	return false
}

func validateMailRef(tx sqlRowQueryer, project, senderID, targetID, ref string, now int64) error {
	var refProject, refSender, refTarget, refState string
	var expiresAt int64
	err := tx.QueryRow(`SELECT project,sender_id,target_id,state,expires_at FROM mail_messages WHERE id=?`, ref).Scan(&refProject, &refSender, &refTarget, &refState, &expiresAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("reference is missing or expired")
		}
		return err
	}
	if refProject != project || !isSameOrRotatedSuccessor(tx, project, refSender, targetID) || !isSameOrRotatedSuccessor(tx, project, refTarget, senderID) {
		return errors.New("reference must point to a reverse-direction message in this project")
	}
	if refState == "CLOSED_UNKNOWN" || (expiresAt > 0 && expiresAt <= now) {
		return errors.New("reference is no longer an active or retained message")
	}
	switch refState {
	case "QUEUED", "CLAIMED", "ATTEMPTED", "UNKNOWN", "ACKED", "CONSUMED":
		return nil
	default:
		return errors.New("reference is not a business message")
	}
}

func validRequestID(id string, now int64) error {
	stamp, suffix, ok := strings.Cut(id, "-")
	if !ok || suffix == "" {
		return errors.New("request ID must be Unix-seconds followed by a unique suffix")
	}
	sec, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || sec <= 0 || sec < now-int64(mailRequestTTL.Seconds()) || sec > now+300 {
		return errors.New("request ID is expired or has an invalid timestamp")
	}
	return nil
}

func validDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func mailCenterDeliveryMethod(platform string) string {
	switch strings.ToLower(platform) {
	case "codex":
		return "codex_queue"
	case "claude":
		return "claude_channel"
	default:
		return ""
	}
}

func mailNext(tx *sql.Tx, me Member, now int64) (Response, error) {
	if paused, err := hasActiveSessionTakeoverGrantTx(tx, me.Project, me.ID, now); err != nil {
		return Response{}, err
	} else if paused {
		return Response{Project: me.Project}, nil
	}
	var id string
	err := tx.QueryRow(`SELECT id FROM mail_messages WHERE project=? AND target_id=? AND route='center' AND state='QUEUED' AND consumed_at=0 ORDER BY seq LIMIT 1`, me.Project, me.ID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Response{Project: me.Project}, nil
	}
	if err != nil {
		return Response{}, err
	}
	deliveryMethod := mailCenterDeliveryMethod(me.Platform)
	if _, err := tx.Exec(`UPDATE mail_messages SET state='CLAIMED',claim_until=?,claimed_at=?,updated_at=?,delivery_method=CASE WHEN delivery_method='' THEN ? ELSE delivery_method END WHERE id=? AND state='QUEUED'`, now+300, now, now, deliveryMethod, id); err != nil {
		return Response{}, err
	}
	msg, err := mailMessage(tx, id, true)
	if err != nil {
		return Response{}, err
	}
	var projectName string
	_ = tx.QueryRow(`SELECT name FROM projects WHERE id=?`, me.Project).Scan(&projectName)
	if err := recordMailEventTx(tx, MailEvent{
		MessageID: id, Project: me.Project, From: msg.From, To: msg.To,
		Event: "CLAIMED", FromState: "QUEUED", ToState: "CLAIMED",
		DeliveryMethod: deliveryMethod, BodyDigest: msg.BodyDigest, At: now,
	}); err != nil {
		return Response{}, err
	}
	return Response{Project: me.Project, Name: projectName, ID: id, Route: msg.Route, State: msg.State, Messages: []Message{msg}}, nil
}

func mailInbox(tx *sql.Tx, r Request, me Member) (Response, error) {
	limit := r.Limit
	if r.ID != "" {
		if len(r.ID) > 200 {
			return Response{}, errors.New("message ID is too long")
		}
		limit = 1
	} else if limit <= 0 || limit > 16 {
		limit = 16
	}
	cursor := int64(0)
	if r.Cursor != "" {
		v, err := strconv.ParseInt(r.Cursor, 10, 64)
		if err != nil || v < 0 {
			return Response{}, errors.New("invalid sequence cursor")
		}
		cursor = v
	}
	query := `SELECT x.id,x.seq,COALESCE(a.alias,CASE WHEN x.sender_id='__dashboard__' THEN 'dashboard' ELSE '' END),b.alias,x.route,COALESCE(x.text,''),x.state,x.ref,x.msg_type,x.scope,x.acceptance,x.digest,x.work_stage,x.anomaly_kind,x.work_note,x.delivery_digest,x.delivery_format,x.task_id FROM mail_messages x LEFT JOIN members a ON a.id=x.sender_id AND a.project=x.project JOIN members b ON b.id=x.target_id AND b.project=x.project WHERE x.project=? AND x.target_id=? AND x.consumed_at=0 AND x.state<>'CLOSED_UNKNOWN' AND x.state<>'CONSUMED'`
	args := []any{me.Project, me.ID}
	if r.ID != "" {
		query += ` AND x.id=?`
		args = append(args, r.ID)
	} else {
		query += ` AND x.seq>? ORDER BY x.seq`
		args = append(args, cursor)
	}
	query += ` LIMIT ?`
	args = append(args, limit)
	if r.ID != "" {
		var route, state string
		if err := tx.QueryRow(`SELECT route,state FROM mail_messages WHERE project=? AND target_id=? AND id=? AND consumed_at=0 AND state NOT IN ('CLOSED_UNKNOWN','CONSUMED')`, me.Project, me.ID, r.ID).Scan(&route, &state); err == nil {
			if route == "agy_sidecar" {
				if state == "QUEUED" {
					return Response{}, errors.New("AGY message must be claimed before it can be read")
				}
				if _, err := tx.Exec(`UPDATE mail_messages SET agy_read_at=CASE WHEN agy_read_at=0 THEN unixepoch() ELSE agy_read_at END WHERE id=? AND project=? AND target_id=? AND route='agy_sidecar' AND state<>'QUEUED'`, r.ID, me.Project, me.ID); err != nil {
					return Response{}, err
				}
			}
		} else if errors.Is(err, sql.ErrNoRows) {
			if fenceErr := ownershipFencingErrorTx(tx, me.Project, r.ID, me.ID); fenceErr != nil {
				return Response{}, fenceErr
			}
		} else {
			return Response{}, err
		}
	}
	rows, err := tx.Query(query, args...)
	if err != nil {
		return Response{}, err
	}
	defer rows.Close()
	var projectName string
	_ = tx.QueryRow(`SELECT name FROM projects WHERE id=?`, me.Project).Scan(&projectName)
	out := Response{Project: me.Project, Name: projectName, Self: publicMember(me)}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Seq, &m.From, &m.To, &m.Route, &m.Text, &m.State, &m.Ref, &m.MsgType, &m.Scope, &m.Acceptance, &m.BodyDigest, &m.WorkStage, &m.AnomalyKind, &m.WorkNote, &m.DeliveryDigest, &m.DeliveryFormat, &m.TaskID); err != nil {
			return Response{}, err
		}
		if (m.Route == "native" || m.Route == "agy_sidecar") && r.ID == "" {
			m.Text = ""
			m.Scope = ""
			m.Acceptance = ""
		}
		m.WorkNote = SanitizeAuditNote(m.WorkNote)
		out.Messages = append(out.Messages, m)
		out.Cursor = strconv.FormatInt(m.Seq, 10)
	}
	if err := rows.Err(); err != nil {
		return Response{}, err
	}
	for {
		encoded, err := json.Marshal(out)
		if err != nil {
			return Response{}, err
		}
		if len(encoded) < 1<<20 {
			return out, nil
		}
		if len(out.Messages) == 0 {
			return Response{}, errors.New("inbox entry exceeds the 1 MiB response limit")
		}
		out.Messages = out.Messages[:len(out.Messages)-1]
		if len(out.Messages) == 0 {
			out.Cursor = r.Cursor
		} else {
			out.Cursor = strconv.FormatInt(out.Messages[len(out.Messages)-1].Seq, 10)
		}
	}
}

func mailMessage(tx *sql.Tx, id string, includeText bool) (Message, error) {
	var m Message
	var sender, target string
	query := `SELECT id,seq,sender_id,target_id,route,text,state,ref,msg_type,scope,acceptance,digest,work_stage,anomaly_kind,work_note,delivery_digest,delivery_format,task_id FROM mail_messages WHERE id=?`
	if !includeText {
		query = `SELECT id,seq,sender_id,target_id,route,'' AS text,state,ref,msg_type,'' AS scope,'' AS acceptance,digest,work_stage,anomaly_kind,work_note,delivery_digest,delivery_format,task_id FROM mail_messages WHERE id=?`
	}
	err := tx.QueryRow(query, id).Scan(&m.ID, &m.Seq, &sender, &target, &m.Route, &m.Text, &m.State, &m.Ref, &m.MsgType, &m.Scope, &m.Acceptance, &m.BodyDigest, &m.WorkStage, &m.AnomalyKind, &m.WorkNote, &m.DeliveryDigest, &m.DeliveryFormat, &m.TaskID)
	if err != nil {
		return Message{}, err
	}
	if sender == SystemDashboardSenderID {
		m.From = SystemDashboardSenderAlias
	} else if err := tx.QueryRow(`SELECT alias FROM members WHERE id=?`, sender).Scan(&m.From); err != nil {
		return Message{}, err
	}
	if err := tx.QueryRow(`SELECT alias FROM members WHERE id=?`, target).Scan(&m.To); err != nil {
		return Message{}, err
	}
	return m, nil
}

func mailResult(tx *sql.Tx, r Request, me Member, now int64) error {
	if r.ResultAt != 0 || r.DeliveryMethod != "" {
		return errors.New("result does not accept result-retry or delivery method fields")
	}
	callMS := int64(-1)
	if r.CallMS != nil {
		if *r.CallMS < 0 {
			return errors.New("call_ms must be non-negative")
		}
		callMS = *r.CallMS
	}
	if r.State != "ATTEMPTED" && r.State != "UNKNOWN" {
		return errors.New("result state must be ATTEMPTED or UNKNOWN")
	}
	if r.State == "ATTEMPTED" && r.Reason != "" {
		return errors.New("ATTEMPTED result cannot include an unknown reason")
	}
	if r.DeliveryDigest != "" && !validDigest(r.DeliveryDigest) {
		return errors.New("delivery_digest must be a 64-hex SHA-256 digest")
	}
	if !ValidDeliveryFormat(r.DeliveryFormat) {
		return errors.New("invalid delivery_format")
	}
	if !ValidAnomalyKind(r.AnomalyKind) {
		return errors.New("invalid anomaly_kind")
	}
	var project, sender, target, route, state, deliveryMethod, bodyDigest, msgTaskID string
	var claimUntil int64
	if err := tx.QueryRow(`SELECT project,sender_id,target_id,route,state,delivery_method,claim_until,digest,task_id FROM mail_messages WHERE id=?`, r.ID).Scan(&project, &sender, &target, &route, &state, &deliveryMethod, &claimUntil, &bodyDigest, &msgTaskID); err != nil {
		return err
	}
	if route == "agy_sidecar" {
		return errors.New("AGY delivery results must use FinishAGY")
	}
	if project != me.Project || (route == "native" && sender != me.ID) || (route == "center" && target != me.ID) {
		return errors.New("member is not authorized to report this delivery")
	}
	if callMS >= 0 && !((route == "center" && (deliveryMethod == "codex_queue" || deliveryMethod == "claude_channel")) || (route == "native" && me.Platform == "codex" && deliveryMethod == "codex_queue")) {
		return errors.New("call_ms is only supported for measured queue or channel delivery paths")
	}
	reason, unknownFrom := "", state
	if r.State == "UNKNOWN" {
		var reasonErr error
		reason, reasonErr = mailUnknownReason(r.Reason, route, sender, target, me)
		if reasonErr != nil {
			return reasonErr
		}
	}
	if state == "ACKED" || state == "CONSUMED" || state == "CLOSED_UNKNOWN" {
		return nil
	}
	if state != "CLAIMED" {
		return fmt.Errorf("delivery result requires CLAIMED state, got %s", state)
	}
	if claimUntil <= now {
		return errors.New("delivery result arrived after the claim expired")
	}
	nextClaimUntil := int64(0)
	if r.State == "ATTEMPTED" {
		nextClaimUntil = now + mailAttemptLeaseSeconds(deliveryMethod)
	}
	var result sql.Result
	var err error
	anomalyKind := r.AnomalyKind
	if r.State == "UNKNOWN" && anomalyKind == "" {
		anomalyKind = anomalyFromReason(reason)
	}
	if r.State == "ATTEMPTED" {
		result, err = tx.Exec(`UPDATE mail_messages SET state=?,claim_until=?,updated_at=?,call_ms=CASE WHEN ?>=0 THEN ? ELSE call_ms END,delivery_digest=CASE WHEN ?<>'' THEN ? ELSE delivery_digest END,delivery_format=CASE WHEN ?<>'' THEN ? ELSE delivery_format END WHERE id=? AND state='CLAIMED' AND consumed_at=0`, r.State, nextClaimUntil, now, callMS, callMS, r.DeliveryDigest, r.DeliveryDigest, r.DeliveryFormat, r.DeliveryFormat, r.ID)
	} else {
		result, err = tx.Exec(`UPDATE mail_messages SET state='UNKNOWN',claim_until=0,updated_at=?,unknown_reason=?,anomaly_kind=CASE WHEN ?<>'' THEN ? ELSE anomaly_kind END,work_stage=CASE WHEN ? IN ('RESPONSE_BLOCKED','MODEL_REFUSAL') THEN 'NEEDS_VERIFICATION' ELSE work_stage END,unknown_at=?,unknown_from=?,unknown_wait_seconds=MAX(0,?-updated_at),call_ms=CASE WHEN ?>=0 THEN ? ELSE call_ms END,delivery_digest=CASE WHEN ?<>'' THEN ? ELSE delivery_digest END,delivery_format=CASE WHEN ?<>'' THEN ? ELSE delivery_format END WHERE id=? AND state='CLAIMED' AND consumed_at=0`, now, reason, anomalyKind, anomalyKind, anomalyKind, now, unknownFrom, now, callMS, callMS, r.DeliveryDigest, r.DeliveryDigest, r.DeliveryFormat, r.DeliveryFormat, r.ID)
	}
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return errors.New("delivery state changed before result was recorded")
	}
	fromAlias, toAlias := lookupMailAliasesTx(tx, project, sender, target)
	if r.State == "UNKNOWN" && (anomalyKind == "RESPONSE_BLOCKED" || anomalyKind == "MODEL_REFUSAL") {
		var targetPlatform, targetNative string
		_ = tx.QueryRow(`SELECT platform,native FROM members WHERE project=? AND id=?`, project, target).Scan(&targetPlatform, &targetNative)
		if _, err := upsertWorkStateTx(tx, workStateUpdate{
			MessageID: r.ID, Project: project, TaskID: msgTaskID, OwnerMemberID: target,
			OwnerAlias: toAlias, OwnerPlatform: targetPlatform, OwnerNative: targetNative,
			WorkStage: "NEEDS_VERIFICATION", TerminationReason: anomalyKind, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := recordTaskMemberEventTx(tx, project, target, "TASK_BLOCKED", toAlias, now); err != nil {
			return err
		}
	}
	return recordMailEventTx(tx, MailEvent{
		MessageID: r.ID, Project: project, From: fromAlias, To: toAlias,
		Event: r.State, FromState: state, ToState: r.State,
		AnomalyKind: anomalyKind, Reason: reason,
		DeliveryMethod: deliveryMethod, DeliveryFormat: r.DeliveryFormat,
		BodyDigest: bodyDigest, DeliveryDigest: r.DeliveryDigest,
		CallMS: optionalCallMS(callMS), At: now,
	})
}

func mailAttemptLeaseSeconds(deliveryMethod string) int64 {
	if deliveryMethod == "codex_queue" || deliveryMethod == "claude_channel" {
		return 600
	}
	return 300
}

func mailUnknownReason(input, route, sender, target string, me Member) (string, error) {
	reason := input
	if reason == "" {
		if route == "native" {
			reason = "SENDER_REPORTED_UNKNOWN"
		} else {
			reason = "CENTER_REPORTED_UNKNOWN"
		}
	}
	switch reason {
	case "SENDER_REPORTED_UNKNOWN":
		if route != "native" || sender != me.ID {
			return "", errors.New("unknown reason is not valid for this reporter and route")
		}
	case "CENTER_REPORTED_UNKNOWN":
		if route != "center" || target != me.ID {
			return "", errors.New("unknown reason is not valid for this reporter and route")
		}
	case "CODEX_QUEUE_TIMEOUT", "CODEX_QUEUE_FAILED":
		if me.Platform != "codex" || !((route == "native" && sender == me.ID) || (route == "center" && target == me.ID)) {
			return "", errors.New("unknown reason is not valid for this reporter and route")
		}
	case "CLAUDE_CHANNEL_FAILED":
		if route != "center" || target != me.ID || me.Platform != "claude" {
			return "", errors.New("unknown reason is not valid for this reporter and route")
		}
	case "MODEL_REFUSAL", "RESPONSE_BLOCKED", "SESSION_INTERRUPTED", "AGENT_CRASHED":
		if !((route == "native" && sender == me.ID) || (route == "center" && target == me.ID)) {
			return "", errors.New("unknown reason is not valid for this reporter and route")
		}
	default:
		return "", errors.New("unknown reason is not supported")
	}
	return reason, nil
}

func mailResultRetry(tx *sql.Tx, r Request, me Member, now int64) error {
	if r.Project != me.Project || r.Text != "" || r.Ref != "" || r.Target != "" || r.Query != "" || r.Route != "" || r.Digest != "" || r.Peer != "" || r.Alias != "" || r.Role != "" || r.Challenge != "" || r.Cursor != "" || r.Limit != 0 || r.DeliveryMethod != "" ||
		r.MsgType != "" || r.Scope != "" || r.Acceptance != "" || r.WorkStage != "" || r.WorkNote != "" ||
		r.TaskID != "" || r.Task != nil || r.WorkingDir != "" || r.Worktree != "" || r.GitBranch != "" || r.Summary != "" || r.Remaining != "" || r.Verification != "" || r.ExpectedEpoch != 0 || r.ChannelVersion != "" || r.ChannelInstance != "" {
		return errors.New("result-retry requires the exact project and accepts only original result fields")
	}
	if r.DeliveryDigest != "" && !validDigest(r.DeliveryDigest) {
		return errors.New("delivery_digest must be a 64-hex SHA-256 digest")
	}
	if !ValidDeliveryFormat(r.DeliveryFormat) {
		return errors.New("invalid delivery_format")
	}
	if !ValidAnomalyKind(r.AnomalyKind) {
		return errors.New("invalid anomaly_kind")
	}
	if !uuidNative.MatchString(r.ID) || r.ResultAt <= 0 || r.ResultAt > now {
		return errors.New("result-retry requires a message UUID and valid result_at")
	}
	if r.State != "ATTEMPTED" && r.State != "UNKNOWN" {
		return errors.New("result state must be ATTEMPTED or UNKNOWN")
	}
	if r.State == "ATTEMPTED" && r.Reason != "" {
		return errors.New("ATTEMPTED result cannot include an unknown reason")
	}
	callMS := int64(-1)
	if r.CallMS != nil {
		if *r.CallMS < 0 {
			return errors.New("call_ms must be non-negative")
		}
		callMS = *r.CallMS
	}
	var project, sender, target, route, state, deliveryMethod, bodyDigest, msgTaskID string
	var claimedAt, claimUntil, consumedAt int64
	if err := tx.QueryRow(`SELECT project,sender_id,target_id,route,state,delivery_method,claimed_at,claim_until,consumed_at,digest,task_id FROM mail_messages WHERE id=?`, r.ID).Scan(&project, &sender, &target, &route, &state, &deliveryMethod, &claimedAt, &claimUntil, &consumedAt, &bodyDigest, &msgTaskID); err != nil {
		return err
	}
	if route == "agy_sidecar" {
		return errors.New("AGY delivery results must use FinishAGY")
	}
	if project != me.Project || route != "center" || target != me.ID || sender == me.ID {
		return errors.New("only the actual center recipient may retry this result")
	}
	if callMS >= 0 && deliveryMethod != "codex_queue" && deliveryMethod != "claude_channel" {
		return errors.New("call_ms is only supported for measured center delivery paths")
	}
	if state != "CLAIMED" || consumedAt != 0 || claimedAt <= 0 || claimedAt > r.ResultAt || r.ResultAt > now || claimUntil <= now {
		return errors.New("delivery result is no longer eligible for retry")
	}
	reason := ""
	if r.State == "UNKNOWN" {
		var reasonErr error
		reason, reasonErr = mailUnknownReason(r.Reason, route, sender, target, me)
		if reasonErr != nil {
			return reasonErr
		}
	}
	claimUntilNext := int64(0)
	if r.State == "ATTEMPTED" {
		claimUntilNext = r.ResultAt + mailAttemptLeaseSeconds(deliveryMethod)
	}
	anomalyKind := r.AnomalyKind
	if r.State == "UNKNOWN" && anomalyKind == "" {
		anomalyKind = anomalyFromReason(reason)
	}
	result, err := tx.Exec(`UPDATE mail_messages SET state=?,claim_until=?,updated_at=?,result_retried=1,
	unknown_reason=CASE WHEN ?='UNKNOWN' THEN ? ELSE unknown_reason END,
	anomaly_kind=CASE WHEN ?='UNKNOWN' AND ?<>'' THEN ? ELSE anomaly_kind END,
	work_stage=CASE WHEN ?='UNKNOWN' AND ? IN ('RESPONSE_BLOCKED','MODEL_REFUSAL') THEN 'NEEDS_VERIFICATION' ELSE work_stage END,
	unknown_at=CASE WHEN ?='UNKNOWN' THEN ? ELSE unknown_at END,
	unknown_from=CASE WHEN ?='UNKNOWN' THEN 'CLAIMED' ELSE unknown_from END,
	unknown_wait_seconds=CASE WHEN ?='UNKNOWN' THEN MAX(0,?-updated_at) ELSE unknown_wait_seconds END,
	call_ms=CASE WHEN ?>=0 THEN ? ELSE call_ms END,
	delivery_digest=CASE WHEN ?<>'' THEN ? ELSE delivery_digest END,
	delivery_format=CASE WHEN ?<>'' THEN ? ELSE delivery_format END
	WHERE id=? AND project=? AND target_id=? AND route='center' AND state='CLAIMED' AND consumed_at=0 AND claimed_at>0 AND claimed_at<=? AND claim_until>?`,
		r.State, claimUntilNext, r.ResultAt, r.State, reason, r.State, anomalyKind, anomalyKind, r.State, anomalyKind, r.State, r.ResultAt, r.State, r.State, r.ResultAt, callMS, callMS, r.DeliveryDigest, r.DeliveryDigest, r.DeliveryFormat, r.DeliveryFormat,
		r.ID, me.Project, me.ID, r.ResultAt, now)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return errors.New("delivery state changed before result was retried")
	}
	fromAlias, toAlias := lookupMailAliasesTx(tx, project, sender, target)
	if r.State == "UNKNOWN" && (anomalyKind == "RESPONSE_BLOCKED" || anomalyKind == "MODEL_REFUSAL") {
		var targetPlatform, targetNative string
		_ = tx.QueryRow(`SELECT platform,native FROM members WHERE project=? AND id=?`, project, target).Scan(&targetPlatform, &targetNative)
		if _, err := upsertWorkStateTx(tx, workStateUpdate{
			MessageID: r.ID, Project: project, TaskID: msgTaskID, OwnerMemberID: target,
			OwnerAlias: toAlias, OwnerPlatform: targetPlatform, OwnerNative: targetNative,
			WorkStage: "NEEDS_VERIFICATION", TerminationReason: anomalyKind, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := recordTaskMemberEventTx(tx, project, target, "TASK_BLOCKED", toAlias, now); err != nil {
			return err
		}
	}
	return recordMailEventTx(tx, MailEvent{
		MessageID: r.ID, Project: project, From: fromAlias, To: toAlias,
		Event: r.State + "_RETRIED", FromState: state, ToState: r.State,
		AnomalyKind: anomalyKind, Reason: reason,
		DeliveryMethod: deliveryMethod, DeliveryFormat: r.DeliveryFormat,
		BodyDigest: bodyDigest, DeliveryDigest: r.DeliveryDigest,
		CallMS: optionalCallMS(callMS), At: r.ResultAt,
	})
}

func mailReceipt(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	var project, sender, target, state, route, workStage, anomalyKind, workNote, bodyDigest, deliveryMethod, deliveryFormat, deliveryDigest, msgTaskID string
	var consumedAt, agyReadAt int64
	if err := tx.QueryRow(`SELECT project,sender_id,target_id,state,consumed_at,route,agy_read_at,work_stage,anomaly_kind,work_note,digest,delivery_method,delivery_format,delivery_digest,task_id FROM mail_messages WHERE id=?`, r.ID).Scan(&project, &sender, &target, &state, &consumedAt, &route, &agyReadAt, &workStage, &anomalyKind, &workNote, &bodyDigest, &deliveryMethod, &deliveryFormat, &deliveryDigest, &msgTaskID); err != nil {
		return Response{}, err
	}
	if project != me.Project || target != me.ID {
		if project == me.Project {
			if fenceErr := ownershipFencingErrorTx(tx, project, r.ID, me.ID); fenceErr != nil {
				return Response{}, fenceErr
			}
		}
		return Response{}, errors.New("only the actual recipient may acknowledge or consume this message")
	}
	fromAlias, toAlias := lookupMailAliasesTx(tx, project, sender, target)
	if state == "CLOSED_UNKNOWN" {
		if r.Op == "consume" {
			return Response{}, errors.New("CLOSED_UNKNOWN cannot be consumed as a delivered message")
		}
		if _, err := tx.Exec(`INSERT INTO mail_late_acks(message_id,project,receiver_id,acked_at) VALUES(?,?,?,?) ON CONFLICT(message_id) DO NOTHING`, r.ID, project, me.ID, now); err != nil {
			return Response{}, err
		}
		if err := recordMailEventTx(tx, MailEvent{
			MessageID: r.ID, Project: project, From: fromAlias, To: toAlias,
			Event: "LATE_ACK", FromState: state, ToState: state, Disposition: "closed",
			DeliveryMethod: deliveryMethod, DeliveryFormat: deliveryFormat,
			BodyDigest: bodyDigest, DeliveryDigest: deliveryDigest, At: now,
		}); err != nil {
			return Response{}, err
		}
		return Response{Project: project, ID: r.ID, State: "CLOSED_UNKNOWN", Disposition: "closed"}, nil
	}
	if consumedAt > 0 || state == "CONSUMED" {
		return Response{Project: project, ID: r.ID, State: "CONSUMED", Disposition: "consumed", WorkStage: workStage}, nil
	}
	if route == "agy_sidecar" {
		if state == "QUEUED" {
			return Response{}, errors.New("QUEUED AGY message cannot be acknowledged or consumed")
		}
		if agyReadAt == 0 {
			return Response{}, errors.New("AGY message must be read by exact ID before acknowledgment")
		}
		if r.Op == "consume" && state != "ACKED" {
			return Response{}, errors.New("AGY message must be acknowledged before consumption")
		}
	}
	if r.Op == "consume" {
		if workStage == "BLOCKED" || workStage == "NEEDS_VERIFICATION" || workStage == "INTERRUPTED" || workStage == "ESCALATED" {
			return Response{}, fmt.Errorf("cannot consume message while work_stage is %s; verify and update checkpoint to SAVED first", workStage)
		}
		if _, err := tx.Exec(`UPDATE mail_messages SET state=CASE WHEN state='ACKED' THEN state ELSE 'ACKED' END,text='',scope='',acceptance='',consumed_at=?,expires_at=?,claim_until=0,updated_at=? WHERE id=? AND consumed_at=0`, now, now+int64(mailRequestTTL.Seconds())+300, now, r.ID); err != nil {
			return Response{}, err
		}
		if sender != SystemDashboardSenderID {
			if _, err := tx.Exec(`INSERT INTO mail_stats(project,sent,consumed) VALUES(?,0,1) ON CONFLICT(project) DO UPDATE SET consumed=consumed+1`, project); err != nil {
				return Response{}, err
			}
			if _, err := tx.Exec(`INSERT INTO member_mail_stats(project,member_id,consumed) VALUES(?,?,1) ON CONFLICT(project,member_id) DO UPDATE SET consumed=consumed+1`, project, me.ID); err != nil {
				return Response{}, err
			}
		}
		if err := recordMailEventTx(tx, MailEvent{
			MessageID: r.ID, Project: project, From: fromAlias, To: toAlias,
			Event: "CONSUMED", FromState: state, ToState: "CONSUMED", Disposition: "consumed",
			WorkStage: workStage, AnomalyKind: anomalyKind,
			DeliveryMethod: deliveryMethod, DeliveryFormat: deliveryFormat,
			BodyDigest: bodyDigest, DeliveryDigest: deliveryDigest, At: now,
		}); err != nil {
			return Response{}, err
		}
		var queuedRemaining int64
		if route == "agy_sidecar" {
			queuedRemaining = agyQueuedCountTx(tx, project, me.ID)
		}
		unknownID, latestUnknownID, unknownCount := unknownSummaryTx(tx, project, me.ID)
		unackedCount, unackedIDs := unackedAttemptedSummaryTx(tx, project, me.ID, r.ID)
		return Response{Project: project, ID: r.ID, State: "CONSUMED", Disposition: "consumed", WorkStage: workStage, QueuedRemaining: queuedRemaining, UnknownID: unknownID, LatestUnknownID: latestUnknownID, UnknownCount: unknownCount, UnackedAttemptedCount: unackedCount, UnackedAttemptedIDs: unackedIDs}, nil
	}
	if r.Op == "ack" && state == "ACKED" {
		if _, err := tx.Exec(`UPDATE mail_messages SET duplicate_acks=duplicate_acks+1 WHERE id=? AND consumed_at=0 AND state='ACKED'`, r.ID); err != nil {
			return Response{}, err
		}
		if err := recordMailEventTx(tx, MailEvent{
			MessageID: r.ID, Project: project, From: fromAlias, To: toAlias,
			Event: "DUPLICATE_ACK", FromState: state, ToState: state, Disposition: "already_acked",
			WorkStage: workStage, AnomalyKind: anomalyKind,
			DeliveryMethod: deliveryMethod, DeliveryFormat: deliveryFormat,
			BodyDigest: bodyDigest, DeliveryDigest: deliveryDigest, At: now,
		}); err != nil {
			return Response{}, err
		}
		var queuedRemaining int64
		if route == "agy_sidecar" {
			queuedRemaining = agyQueuedCountTx(tx, project, me.ID)
		}
		unknownID, latestUnknownID, unknownCount := unknownSummaryTx(tx, project, me.ID)
		awaitingCount := awaitingConsumptionCountTx(tx, project, me.ID)
		unackedCount, unackedIDs := unackedAttemptedSummaryTx(tx, project, me.ID, r.ID)
		return Response{Project: project, ID: r.ID, State: "ACKED", Disposition: "already_acked", WorkStage: workStage, AnomalyKind: anomalyKind, WorkNote: SanitizeAuditNote(workNote), QueuedRemaining: queuedRemaining, UnknownID: unknownID, LatestUnknownID: latestUnknownID, UnknownCount: unknownCount, AwaitingConsumption: awaitingCount, UnackedAttemptedCount: unackedCount, UnackedAttemptedIDs: unackedIDs}, nil
	}
	prevState := state
	var ws *WorkState
	if r.Op == "ack" {
		if workStage == "" {
			workStage = "RECEIVED"
		}
		if _, err := tx.Exec(`UPDATE mail_messages SET state='ACKED',claim_until=0,acked_at=CASE WHEN state='ACKED' OR acked_at>0 THEN acked_at ELSE ? END,work_stage=CASE WHEN work_stage='' THEN 'RECEIVED' ELSE work_stage END,updated_at=? WHERE id=? AND consumed_at=0`, now, now, r.ID); err != nil {
			return Response{}, err
		}
		state = "ACKED"
		wsTaskID := r.TaskID
		if wsTaskID == "" {
			wsTaskID = msgTaskID
		}
		var wsErr error
		ws, wsErr = upsertWorkStateTx(tx, workStateUpdate{
			MessageID: r.ID, Project: project, TaskID: wsTaskID,
			OwnerMemberID: me.ID, OwnerAlias: toAlias, OwnerPlatform: me.Platform, OwnerNative: me.Native,
			WorkingDir: r.WorkingDir, Worktree: r.Worktree, GitBranch: r.GitBranch,
			WorkStage: workStage, UpdatedAt: now,
		})
		if wsErr != nil {
			return Response{}, wsErr
		}
		if err := recordMailEventTx(tx, MailEvent{
			MessageID: r.ID, Project: project, From: fromAlias, To: toAlias,
			Event: "ACKED", FromState: prevState, ToState: "ACKED", Disposition: "first",
			WorkStage: workStage, AnomalyKind: anomalyKind,
			DeliveryMethod: deliveryMethod, DeliveryFormat: deliveryFormat,
			BodyDigest: bodyDigest, DeliveryDigest: deliveryDigest, At: now,
		}); err != nil {
			return Response{}, err
		}
	}
	var queuedRemaining int64
	if route == "agy_sidecar" {
		queuedRemaining = agyQueuedCountTx(tx, project, me.ID)
	}
	unknownID, latestUnknownID, unknownCount := unknownSummaryTx(tx, project, me.ID)
	awaitingCount := awaitingConsumptionCountTx(tx, project, me.ID)
	unackedCount, unackedIDs := unackedAttemptedSummaryTx(tx, project, me.ID, r.ID)
	return Response{Project: project, ID: r.ID, State: state, Disposition: "first", WorkStage: workStage, AnomalyKind: anomalyKind, WorkNote: SanitizeAuditNote(workNote), WorkState: ws, QueuedRemaining: queuedRemaining, UnknownID: unknownID, LatestUnknownID: latestUnknownID, UnknownCount: unknownCount, AwaitingConsumption: awaitingCount, UnackedAttemptedCount: unackedCount, UnackedAttemptedIDs: unackedIDs}, nil
}

const (
	maxBatchInboxItems = 8
	maxBatchAckItems   = 16
	maxBatchInboxBytes = 256 << 10
	maxUnackedIDsShow  = 8
)

func unackedAttemptedSummaryTx(tx *sql.Tx, project, targetID, excludeID string) (int, []string) {
	rows, err := tx.Query(`SELECT id FROM mail_messages WHERE project=? AND target_id=? AND state='ATTEMPTED' AND consumed_at=0 ORDER BY seq ASC`, project, targetID)
	if err != nil {
		return 0, nil
	}
	defer rows.Close()
	total := 0
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			continue
		}
		if excludeID != "" && strings.EqualFold(id, excludeID) {
			continue
		}
		total++
		if len(ids) < maxUnackedIDsShow {
			ids = append(ids, id)
		}
	}
	if total == 0 {
		return 0, nil
	}
	return total, ids
}

func parseBatchUUIDs(raw string, minCount, maxCount int) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("batch_ids must contain between %d and %d UUIDs", minCount, maxCount)
	}
	parts := strings.Split(trimmed, ",")
	if len(parts) < minCount || len(parts) > maxCount {
		return nil, fmt.Errorf("batch_ids must contain between %d and %d UUIDs", minCount, maxCount)
	}
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		id := strings.ToLower(strings.TrimSpace(p))
		if !uuidNative.MatchString(id) {
			return nil, fmt.Errorf("invalid message UUID in batch_ids: %q", p)
		}
		if seen[id] {
			return nil, fmt.Errorf("duplicate message UUID in batch_ids: %s", id)
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, nil
}

func mailInboxBatch(tx *sql.Tx, r Request, me Member) (Response, error) {
	ids, err := parseBatchUUIDs(r.BatchIDs, 1, maxBatchInboxItems)
	if err != nil {
		return Response{}, err
	}
	var projectName string
	_ = tx.QueryRow(`SELECT name FROM projects WHERE id=?`, me.Project).Scan(&projectName)
	out := Response{
		Project:       me.Project,
		Name:          projectName,
		Self:          publicMember(me),
		BatchInbox:    make([]BatchInboxItem, 0, len(ids)),
		ContactMember: publicMember(me),
	}
	for i, id := range ids {
		subResp, subErr := mailInbox(tx, Request{Op: "inbox", ID: id}, me)
		var item BatchInboxItem
		if subErr != nil {
			item = BatchInboxItem{ID: id, OK: false, Error: subErr.Error()}
		} else if len(subResp.Messages) == 0 {
			item = BatchInboxItem{ID: id, OK: false, Error: "message not found or already consumed"}
		} else {
			msg := subResp.Messages[0]
			checked := me.State == "READY" && msg.ID == id && msg.To == me.Alias && msg.To != "" && msg.Text != "" && (msg.State == "CLAIMED" || msg.State == "ATTEMPTED")
			item = BatchInboxItem{
				ID:               id,
				OK:               true,
				RecipientChecked: checked,
				Message:          &msg,
			}
		}
		out.BatchInbox = append(out.BatchInbox, item)
		encoded, mErr := json.Marshal(out)
		if mErr != nil {
			return Response{}, mErr
		}
		if len(encoded) > maxBatchInboxBytes {
			if i == 0 {
				out.BatchInbox[0] = BatchInboxItem{
					ID:    id,
					OK:    false,
					Error: "message exceeds 256 KiB batch limit; use inbox(id=...)",
				}
			} else {
				out.BatchInbox = out.BatchInbox[:len(out.BatchInbox)-1]
			}
			out.BatchTruncated = true
			break
		}
	}
	return out, nil
}

func mailAckBatch(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	ids, err := parseBatchUUIDs(r.BatchIDs, 1, maxBatchAckItems)
	if err != nil {
		return Response{}, err
	}
	out := Response{
		Project:       me.Project,
		Self:          publicMember(me),
		BatchAck:      make([]BatchAckItem, 0, len(ids)),
		ContactMember: publicMember(me),
	}
	for _, id := range ids {
		subReq := Request{
			Op:         "ack",
			ID:         id,
			WorkingDir: r.WorkingDir,
			Worktree:   r.Worktree,
			GitBranch:  r.GitBranch,
		}
		subResp, subErr := mailReceipt(tx, subReq, me, now)
		if subErr != nil {
			out.BatchAck = append(out.BatchAck, BatchAckItem{
				ID:    id,
				OK:    false,
				Error: subErr.Error(),
			})
			continue
		}
		out.BatchAck = append(out.BatchAck, BatchAckItem{
			ID:          id,
			OK:          true,
			State:       subResp.State,
			Disposition: subResp.Disposition,
			WorkStage:   subResp.WorkStage,
			AnomalyKind: subResp.AnomalyKind,
			WorkNote:    subResp.WorkNote,
		})
	}
	out.UnknownID, out.LatestUnknownID, out.UnknownCount = unknownSummaryTx(tx, me.Project, me.ID)
	out.AwaitingConsumption = awaitingConsumptionCountTx(tx, me.Project, me.ID)
	out.UnackedAttemptedCount, out.UnackedAttemptedIDs = unackedAttemptedSummaryTx(tx, me.Project, me.ID, "")
	return out, nil
}

func mailCloseUnknown(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	var project, sender, target, state, bodyDigest, deliveryMethod, deliveryFormat, deliveryDigest string
	if err := tx.QueryRow(`SELECT project,sender_id,target_id,state,digest,delivery_method,delivery_format,delivery_digest FROM mail_messages WHERE id=?`, r.ID).Scan(&project, &sender, &target, &state, &bodyDigest, &deliveryMethod, &deliveryFormat, &deliveryDigest); err != nil {
		return Response{}, err
	}
	if project != me.Project || sender != me.ID {
		return Response{}, errors.New("only the original sender may close this notification")
	}
	if state != "UNKNOWN" {
		return Response{}, errors.New("only UNKNOWN notifications can be closed")
	}
	expires := now + int64(mailRequestTTL.Seconds()) + 300
	result, err := tx.Exec(`UPDATE mail_messages SET state='CLOSED_UNKNOWN',text='',scope='',acceptance='',claim_until=0,expires_at=?,updated_at=? WHERE id=? AND project=? AND sender_id=? AND state='UNKNOWN' AND consumed_at=0`, expires, now, r.ID, me.Project, me.ID)
	if err != nil {
		return Response{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return Response{}, err
	}
	if changed != 1 {
		return Response{}, errors.New("notification state changed before close")
	}
	fromAlias, toAlias := lookupMailAliasesTx(tx, project, sender, target)
	if err := recordMailEventTx(tx, MailEvent{
		MessageID: r.ID, Project: project, From: fromAlias, To: toAlias,
		Event: "CLOSED_UNKNOWN", FromState: state, ToState: "CLOSED_UNKNOWN",
		DeliveryMethod: deliveryMethod, DeliveryFormat: deliveryFormat,
		BodyDigest: bodyDigest, DeliveryDigest: deliveryDigest, At: now,
	}); err != nil {
		return Response{}, err
	}
	return Response{Project: project, ID: r.ID, State: "CLOSED_UNKNOWN"}, nil
}

// AdminCloseHistoricalUnknown closes UNKNOWN messages older than 24 hours
// (using unknown_at when recorded, otherwise created_at) as CLOSED_UNKNOWN
// with an explicit audit mail_events entry. When targetAlias is empty, it
// closes all eligible non-departed recipients in the project.
func (s *Store) AdminCloseHistoricalUnknown(project, targetAlias string) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	if project == "" {
		return Response{}, errors.New("project is required")
	}
	target := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(targetAlias), "@"))
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRow(`SELECT 1 FROM projects WHERE id=?`, project).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("project not found")
		}
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	targetID := ""
	if target != "" {
		err := tx.QueryRow(`SELECT m.id FROM members m
			WHERE m.project=? AND lower(m.alias)=? AND m.native NOT LIKE 'retired:%'
			AND NOT EXISTS (SELECT 1 FROM member_exits d WHERE d.member_id=m.id AND d.state IN ('LEFT','WITHDRAWN'))`, project, target).Scan(&targetID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return Response{}, fmt.Errorf("active member @%s not found in project", target)
			}
			return Response{}, err
		}
	}
	now := time.Now().Unix()
	cutoff := now - anomalyRecentSeconds
	expires := now + int64(mailRequestTTL.Seconds()) + 300
	type pendingRow struct {
		id, senderID, targetID, bodyDigest, deliveryMethod, deliveryFormat, deliveryDigest string
	}
	query := `SELECT id,sender_id,target_id,digest,delivery_method,delivery_format,delivery_digest
		FROM mail_messages
		WHERE project=? AND state='UNKNOWN' AND consumed_at=0
		AND ((unknown_at>0 AND unknown_at<?) OR (unknown_at<=0 AND created_at<?))`
	args := []any{project, cutoff, cutoff}
	if targetID != "" {
		query += ` AND target_id=?`
		args = append(args, targetID)
	} else {
		query += ` AND NOT EXISTS (SELECT 1 FROM member_exits d WHERE d.member_id=mail_messages.target_id AND d.state IN ('LEFT','WITHDRAWN'))`
	}
	query += ` ORDER BY created_at, seq`
	rows, err := tx.Query(query, args...)
	if err != nil {
		return Response{}, err
	}
	var matches []pendingRow
	for rows.Next() {
		var row pendingRow
		if err := rows.Scan(&row.id, &row.senderID, &row.targetID, &row.bodyDigest, &row.deliveryMethod, &row.deliveryFormat, &row.deliveryDigest); err != nil {
			rows.Close()
			return Response{}, err
		}
		matches = append(matches, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Response{}, err
	}
	rows.Close()
	closed := make([]Message, 0, len(matches))
	for _, row := range matches {
		res, err := tx.Exec(`UPDATE mail_messages SET state='CLOSED_UNKNOWN',text='',scope='',acceptance='',claim_until=0,expires_at=?,updated_at=? WHERE id=? AND project=? AND state='UNKNOWN' AND consumed_at=0`, expires, now, row.id, project)
		if err != nil {
			return Response{}, err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return Response{}, err
		}
		if changed != 1 {
			continue
		}
		fromAlias, toAlias := lookupMailAliasesTx(tx, project, row.senderID, row.targetID)
		if err := recordMailEventTx(tx, MailEvent{
			MessageID: row.id, Project: project, From: fromAlias, To: toAlias,
			Event: "CLOSED_UNKNOWN", FromState: "UNKNOWN", ToState: "CLOSED_UNKNOWN",
			Disposition:    "admin_historical_close",
			Reason:         "dashboard_admin_close_historical",
			DeliveryMethod: row.deliveryMethod, DeliveryFormat: row.deliveryFormat,
			BodyDigest: row.bodyDigest, DeliveryDigest: row.deliveryDigest, At: now,
		}); err != nil {
			return Response{}, err
		}
		closed = append(closed, Message{
			ID: row.id, From: fromAlias, To: toAlias, State: "CLOSED_UNKNOWN",
		})
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{
		Project:  project,
		State:    "CLOSED_UNKNOWN",
		Messages: closed,
		Counts:   map[string]int64{"closed": int64(len(closed))},
	}, nil
}

func mailStatus(tx *sql.Tx, r Request, me Member) (Response, error) {
	var mainID string
	if err := tx.QueryRow(`SELECT main_id FROM projects WHERE id=?`, me.Project).Scan(&mainID); err != nil {
		return Response{}, err
	}
	statTable, statScope := "mail_stats", "project=?"
	statArgs := []any{me.Project}
	if me.ID != mainID {
		statTable, statScope = "member_mail_stats", "project=? AND member_id=?"
		statArgs = append(statArgs, me.ID)
	}
	var sent, consumed, center, native, agySidecar int64
	if err := tx.QueryRow(`SELECT sent,consumed,center,native,agy_sidecar FROM `+statTable+` WHERE `+statScope, statArgs...).Scan(&sent, &consumed, &center, &native, &agySidecar); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Response{}, err
	}
	out := Response{Project: me.Project, Self: publicMember(me), Counts: map[string]int64{"sent": sent, "consumed": consumed, "center": center, "native": native, "agy_sidecar": agySidecar}}
	for _, pair := range []struct{ key, where string }{
		{"pending", `consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED'`},
		{"unknown", `state='UNKNOWN' AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED'`},
		{"closed_unknown", `state='CLOSED_UNKNOWN'`},
	} {
		q := `SELECT COUNT(*) FROM mail_messages WHERE project=? AND ` + pair.where
		args := []any{me.Project}
		if me.ID != mainID {
			q += ` AND (sender_id=? OR target_id=?)`
			args = append(args, me.ID, me.ID)
		}
		var count int64
		if err := tx.QueryRow(q, args...).Scan(&count); err != nil {
			return Response{}, err
		}
		out.Counts[pair.key] = count
	}
	limit := r.Limit
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	cursor := int64(0)
	if r.Cursor != "" {
		v, err := strconv.ParseInt(r.Cursor, 10, 64)
		if err != nil || v < 0 {
			return Response{}, errors.New("invalid sequence cursor")
		}
		cursor = v
	}
	q := `SELECT x.id,x.seq,COALESCE(a.alias,CASE WHEN x.sender_id='__dashboard__' THEN 'dashboard' ELSE '' END),b.alias,x.route,'' AS text,CASE WHEN x.consumed_at>0 THEN 'CONSUMED' ELSE x.state END,x.ref,x.task_id FROM mail_messages x LEFT JOIN members a ON a.id=x.sender_id AND a.project=x.project JOIN members b ON b.id=x.target_id AND b.project=x.project WHERE x.project=? AND x.seq>?`
	args := []any{me.Project, cursor}
	if me.ID != mainID {
		q += ` AND (x.sender_id=? OR x.target_id=?)`
		args = append(args, me.ID, me.ID)
	}
	q += ` ORDER BY x.seq LIMIT ?`
	args = append(args, limit)
	rows, err := tx.Query(q, args...)
	if err != nil {
		return Response{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Seq, &m.From, &m.To, &m.Route, &m.Text, &m.State, &m.Ref, &m.TaskID); err != nil {
			return Response{}, err
		}
		out.Messages = append(out.Messages, m)
		out.Cursor = strconv.FormatInt(m.Seq, 10)
	}
	if err := rows.Err(); err != nil {
		return Response{}, err
	}
	if me.State == "READY" {
		if sum, sumErr := taskSummaryForMemberTx(tx, me.Project, me); sumErr == nil && sum != nil {
			out.TaskSummary = sum
		}
	}
	return out, nil
}

var (
	auditBearerPattern   = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{6,}`)
	auditKeyValPattern   = regexp.MustCompile(`(?i)\b(password|passwd|pwd|token|secret|cookie|set-cookie|api[_-]?key|authorization)\s*[:=]\s*("[^"]*"|'[^']*'|[^\s;,]+)`)
	auditOpenAIKeyRegex  = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)
	auditGitHubTokRegex  = regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{8,}`)
	auditControlCharsRex = regexp.MustCompile(`[\x00-\x1f\x7f]+`)
)

// ValidMailType checks optional structured message types.
func ValidMailType(value string) bool {
	switch value {
	case "", "task", "update", "review", "notification":
		return true
	default:
		return false
	}
}

// ValidWorkStage checks recipient execution/recovery checkpoints.
func ValidWorkStage(value string) bool {
	switch value {
	case "", "RECEIVED", "IN_PROGRESS", "BLOCKED", "NEEDS_VERIFICATION", "INTERRUPTED", "ESCALATED", "SAVED":
		return true
	default:
		return false
	}
}

// ValidAnomalyKind checks known delivery or execution anomaly classifications.
func ValidAnomalyKind(value string) bool {
	switch value {
	case "", "MODEL_REFUSAL", "RESPONSE_BLOCKED", "SESSION_INTERRUPTED", "AGENT_CRASHED",
		"PROCESS_EXITED", "CONTEXT_ERROR", "QUOTA_EXHAUSTED",
		"DELIVERY_TIMEOUT", "DELIVERY_FAILED", "ACK_TIMEOUT", "CLAIM_TIMEOUT", "SERVICE_RESTART":
		return true
	default:
		return false
	}
}

// ValidDeliveryFormat checks delivery envelope formats.
func ValidDeliveryFormat(value string) bool {
	switch value {
	case "", "structured_v1", "pointer_v1", "legacy_v0":
		return true
	default:
		return false
	}
}

// SanitizeAuditNote removes control characters and common credential patterns
// and bounds the note to 256 UTF-8 bytes so audit records never leak secrets.
func SanitizeAuditNote(note string) string {
	s := auditControlCharsRex.ReplaceAllString(strings.TrimSpace(note), " ")
	if s == "" {
		return ""
	}
	s = auditBearerPattern.ReplaceAllString(s, "Bearer [REDACTED]")
	s = auditKeyValPattern.ReplaceAllString(s, "$1=[REDACTED]")
	s = auditOpenAIKeyRegex.ReplaceAllString(s, "sk-[REDACTED]")
	s = auditGitHubTokRegex.ReplaceAllString(s, "gh_[REDACTED]")
	const maxBytes = 256
	if len(s) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut])
	}
	return s
}

func anomalyFromReason(reason string) string {
	switch reason {
	case "MODEL_REFUSAL", "RESPONSE_BLOCKED", "SESSION_INTERRUPTED", "AGENT_CRASHED", "ACK_TIMEOUT", "CLAIM_TIMEOUT", "SERVICE_RESTART":
		return reason
	case "CODEX_QUEUE_TIMEOUT":
		return "DELIVERY_TIMEOUT"
	case "CODEX_QUEUE_FAILED", "CLAUDE_CHANNEL_FAILED":
		return "DELIVERY_FAILED"
	default:
		return ""
	}
}

func checkpointUnknownReason(anomaly string) string {
	switch anomaly {
	case "MODEL_REFUSAL", "RESPONSE_BLOCKED", "SESSION_INTERRUPTED", "AGENT_CRASHED", "PROCESS_EXITED", "CONTEXT_ERROR", "QUOTA_EXHAUSTED":
		return anomaly
	default:
		return "CENTER_REPORTED_UNKNOWN"
	}
}

func optionalCallMS(callMS int64) *int64 {
	if callMS < 0 {
		return nil
	}
	v := callMS
	return &v
}

func lookupMailAliasesTx(tx *sql.Tx, project, senderID, targetID string) (from, to string) {
	if senderID == SystemDashboardSenderID {
		from = SystemDashboardSenderAlias
	} else if senderID != "" {
		_ = tx.QueryRow(`SELECT alias FROM members WHERE project=? AND id=?`, project, senderID).Scan(&from)
	}
	if targetID != "" {
		_ = tx.QueryRow(`SELECT alias FROM members WHERE project=? AND id=?`, project, targetID).Scan(&to)
	}
	return from, to
}

func recordMailEventTx(tx *sql.Tx, ev MailEvent) error {
	if ev.MessageID == "" || ev.Project == "" || ev.Event == "" {
		return nil
	}
	if ev.At == 0 {
		ev.At = time.Now().Unix()
	}
	ev.Note = SanitizeAuditNote(ev.Note)
	ev.Reason = strings.TrimSpace(ev.Reason)
	ev.DeliveryMethod = safeMailDeliveryMethod(ev.DeliveryMethod)
	if !ValidDeliveryFormat(ev.DeliveryFormat) {
		ev.DeliveryFormat = ""
	}
	if !ValidWorkStage(ev.WorkStage) {
		ev.WorkStage = ""
	}
	if !ValidAnomalyKind(ev.AnomalyKind) {
		ev.AnomalyKind = ""
	}
	callMS := int64(-1)
	if ev.CallMS != nil && *ev.CallMS >= 0 {
		callMS = *ev.CallMS
	}
	_, err := tx.Exec(`INSERT INTO mail_events(
		message_id,project,sender_alias,target_alias,event,from_state,to_state,
		disposition,work_stage,anomaly_kind,reason,delivery_method,delivery_format,
		body_digest,delivery_digest,call_ms,note,created_at
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		ev.MessageID, ev.Project, ev.From, ev.To, ev.Event, ev.FromState, ev.ToState,
		ev.Disposition, ev.WorkStage, ev.AnomalyKind, ev.Reason, ev.DeliveryMethod, ev.DeliveryFormat,
		ev.BodyDigest, ev.DeliveryDigest, callMS, ev.Note, ev.At,
	)
	return err
}

func readMailEventsTx(tx *sql.Tx, project, messageID string, limit int) ([]MailEvent, error) {
	if limit <= 0 || limit > 100 {
		limit = 64
	}
	rows, err := tx.Query(`SELECT id,message_id,project,sender_alias,target_alias,event,from_state,to_state,disposition,work_stage,anomaly_kind,reason,delivery_method,delivery_format,body_digest,delivery_digest,call_ms,note,created_at
	FROM mail_events WHERE message_id=? AND project=? ORDER BY id LIMIT ?`, messageID, project, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []MailEvent
	for rows.Next() {
		var ev MailEvent
		var callMS int64
		if err := rows.Scan(&ev.ID, &ev.MessageID, &ev.Project, &ev.From, &ev.To, &ev.Event, &ev.FromState, &ev.ToState,
			&ev.Disposition, &ev.WorkStage, &ev.AnomalyKind, &ev.Reason, &ev.DeliveryMethod, &ev.DeliveryFormat,
			&ev.BodyDigest, &ev.DeliveryDigest, &callMS, &ev.Note, &ev.At); err != nil {
			return nil, err
		}
		if callMS >= 0 {
			v := callMS
			ev.CallMS = &v
		}
		ev.Note = SanitizeAuditNote(ev.Note)
		events = append(events, ev)
	}
	return events, rows.Err()
}

func mailCheckpoint(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	if r.Text != "" || r.Ref != "" || r.Target != "" || r.Query != "" || r.Route != "" || r.Digest != "" ||
		r.Peer != "" || r.Alias != "" || r.Role != "" || r.Challenge != "" || r.Cursor != "" || r.Limit != 0 ||
		r.DeliveryMethod != "" || r.DeliveryDigest != "" || r.DeliveryFormat != "" || r.CallMS != nil || r.ResultAt != 0 ||
		r.MsgType != "" || r.Scope != "" || r.Acceptance != "" || r.State != "" || r.Reason != "" || r.ExpectedEpoch != 0 || r.Task != nil {
		return Response{}, errors.New("checkpoint accepts only id, work_stage, anomaly_kind, work_note, and workspace/progress fields")
	}
	if !uuidNative.MatchString(r.ID) {
		return Response{}, errors.New("checkpoint requires a message UUID")
	}
	if r.WorkStage == "" || !ValidWorkStage(r.WorkStage) {
		return Response{}, errors.New("work_stage must be RECEIVED, IN_PROGRESS, BLOCKED, NEEDS_VERIFICATION, INTERRUPTED, ESCALATED, or SAVED")
	}
	if !ValidAnomalyKind(r.AnomalyKind) {
		return Response{}, errors.New("invalid anomaly_kind")
	}
	note := SanitizeAuditNote(r.WorkNote)
	var project, sender, target, state, route, prevStage, prevAnomaly, bodyDigest, deliveryMethod, deliveryFormat, deliveryDigest, msgTaskID string
	var consumedAt int64
	if err := tx.QueryRow(`SELECT project,sender_id,target_id,state,route,consumed_at,work_stage,anomaly_kind,digest,delivery_method,delivery_format,delivery_digest,task_id FROM mail_messages WHERE id=?`, r.ID).Scan(
		&project, &sender, &target, &state, &route, &consumedAt, &prevStage, &prevAnomaly, &bodyDigest, &deliveryMethod, &deliveryFormat, &deliveryDigest, &msgTaskID,
	); err != nil {
		return Response{}, err
	}
	if project != me.Project || target != me.ID {
		if project == me.Project {
			if fenceErr := ownershipFencingErrorTx(tx, project, r.ID, me.ID); fenceErr != nil {
				return Response{}, fenceErr
			}
		}
		return Response{}, errors.New("only the actual recipient may record a checkpoint for this message")
	}
	if consumedAt > 0 || state == "CONSUMED" {
		return Response{}, errors.New("CONSUMED message cannot accept new checkpoints")
	}
	if state == "CLOSED_UNKNOWN" {
		return Response{}, errors.New("CLOSED_UNKNOWN message cannot accept new checkpoints")
	}
	if state == "QUEUED" || state == "CLAIMED" {
		return Response{}, fmt.Errorf("checkpoint requires ATTEMPTED, UNKNOWN, or ACKED state, got %s", state)
	}
	newState := state
	newAnomaly := r.AnomalyKind
	eventName := "CHECKPOINT"
	reason := ""
	switch state {
	case "ATTEMPTED":
		if r.WorkStage != "BLOCKED" && r.WorkStage != "NEEDS_VERIFICATION" && r.WorkStage != "INTERRUPTED" && r.WorkStage != "ESCALATED" {
			return Response{}, errors.New("unacknowledged ATTEMPTED message may only record BLOCKED, NEEDS_VERIFICATION, INTERRUPTED, or ESCALATED")
		}
		newState = "UNKNOWN"
		if newAnomaly == "" {
			newAnomaly = prevAnomaly
		}
		reason = checkpointUnknownReason(newAnomaly)
		eventName = "UNKNOWN"
		if _, err := tx.Exec(`UPDATE mail_messages SET state='UNKNOWN',claim_until=0,unknown_reason=?,anomaly_kind=?,unknown_at=?,unknown_from='ATTEMPTED',unknown_wait_seconds=MAX(0,?-updated_at),work_stage=?,work_note=?,updated_at=? WHERE id=? AND project=? AND target_id=? AND state='ATTEMPTED' AND consumed_at=0`,
			reason, newAnomaly, now, now, r.WorkStage, note, now, r.ID, project, me.ID); err != nil {
			return Response{}, err
		}
	case "UNKNOWN":
		if r.WorkStage != "BLOCKED" && r.WorkStage != "NEEDS_VERIFICATION" && r.WorkStage != "INTERRUPTED" && r.WorkStage != "ESCALATED" {
			return Response{}, errors.New("unacknowledged UNKNOWN message may only record BLOCKED, NEEDS_VERIFICATION, INTERRUPTED, or ESCALATED")
		}
		if newAnomaly == "" {
			newAnomaly = prevAnomaly
		}
		if _, err := tx.Exec(`UPDATE mail_messages SET work_stage=?,anomaly_kind=?,work_note=?,updated_at=? WHERE id=? AND project=? AND target_id=? AND state='UNKNOWN' AND consumed_at=0`,
			r.WorkStage, newAnomaly, note, now, r.ID, project, me.ID); err != nil {
			return Response{}, err
		}
	case "ACKED":
		if (prevStage == "BLOCKED" || prevStage == "NEEDS_VERIFICATION" || prevStage == "INTERRUPTED" || prevStage == "ESCALATED") && (r.WorkStage == "IN_PROGRESS" || r.WorkStage == "SAVED") && r.AnomalyKind == "" {
			newAnomaly = ""
			eventName = "RECOVERED"
		} else if newAnomaly == "" {
			newAnomaly = prevAnomaly
		}
		if _, err := tx.Exec(`UPDATE mail_messages SET work_stage=?,anomaly_kind=?,work_note=?,updated_at=? WHERE id=? AND project=? AND target_id=? AND state='ACKED' AND consumed_at=0`,
			r.WorkStage, newAnomaly, note, now, r.ID, project, me.ID); err != nil {
			return Response{}, err
		}
	default:
		return Response{}, fmt.Errorf("checkpoint does not support state %s", state)
	}
	fromAlias, toAlias := lookupMailAliasesTx(tx, project, sender, target)
	var escalatedAt int64
	if r.WorkStage == "ESCALATED" {
		escalatedAt = now
	}
	wsTaskID := r.TaskID
	if wsTaskID == "" {
		wsTaskID = msgTaskID
	}
	ws, err := upsertWorkStateTx(tx, workStateUpdate{
		MessageID: r.ID, Project: project, TaskID: wsTaskID,
		OwnerMemberID: me.ID, OwnerAlias: toAlias, OwnerPlatform: me.Platform, OwnerNative: me.Native,
		WorkingDir: r.WorkingDir, Worktree: r.Worktree, GitBranch: r.GitBranch,
		WorkStage: r.WorkStage, TerminationReason: newAnomaly,
		Summary: r.Summary, Remaining: r.Remaining, Verification: r.Verification, WorkNote: note,
		EscalatedAt: escalatedAt, UpdatedAt: now,
	})
	if err != nil {
		return Response{}, err
	}
	if r.WorkStage == "ESCALATED" {
		if err := recordTaskMemberEventTx(tx, project, me.ID, "TASK_ESCALATED", toAlias, now); err != nil {
			return Response{}, err
		}
	}
	if err := recordMailEventTx(tx, MailEvent{
		MessageID: r.ID, Project: project, From: fromAlias, To: toAlias,
		Event: eventName, FromState: state, ToState: newState,
		WorkStage: r.WorkStage, AnomalyKind: newAnomaly, Reason: reason,
		DeliveryMethod: deliveryMethod, DeliveryFormat: deliveryFormat,
		BodyDigest: bodyDigest, DeliveryDigest: deliveryDigest, Note: note, At: now,
	}); err != nil {
		return Response{}, err
	}
	return Response{Project: project, ID: r.ID, State: newState, WorkStage: r.WorkStage, AnomalyKind: newAnomaly, WorkNote: note, WorkState: ws}, nil
}
