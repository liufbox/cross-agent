package team

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

const agyClaimLease = 120 * time.Second
const agyAttemptLease = 600 * time.Second

// PullAGY atomically advances the oldest unresolved AGY delivery for the
// authenticated recipient. It returns no message body; callers must recover
// the item through the existing exact-ID inbox operation.
func (s *Store) PullAGY(r Request) (Response, error) {
	conditional := r.Op == "pull-id"
	if r.Op != "pull" && !conditional {
		return Response{}, errors.New("invalid AGY pull operation")
	}
	allowed := Request{
		Op: r.Op, Platform: r.Platform, Native: r.Native, Secret: r.Secret,
		MachineID: r.MachineID, MachineName: r.MachineName,
	}
	if conditional {
		if !uuidNative.MatchString(r.ID) {
			return Response{}, errors.New("AGY conditional pull requires a message UUID")
		}
		allowed.ID = r.ID
		if r.MachineID != "" {
			allowed.Project = r.Project
		}
	} else {
		allowed.Project = r.Project
	}
	if r != allowed {
		return Response{}, errors.New("AGY pull accepts only the requested ID and Antigravity identity credentials")
	}
	if r.Platform != "antigravity" || !uuidNative.MatchString(r.Native) || r.Secret == "" {
		return Response{}, errors.New("invalid Antigravity identity")
	}
	var rawAttempt [24]byte
	if _, err := rand.Read(rawAttempt[:]); err != nil {
		return Response{}, err
	}
	attempt := hex.EncodeToString(rawAttempt[:])

	s.mu.Lock()
	defer s.mu.Unlock()
	me, err := s.authenticate(r)
	if err != nil {
		return Response{}, err
	}
	if me.Platform != "antigravity" || me.State != "READY" {
		return Response{}, errors.New("AGY member is not active or is exited")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	var project, native, digest, state, exitState string
	err = tx.QueryRow(`SELECT m.project,m.native,m.secret,m.state,COALESCE(x.state,'') FROM members m LEFT JOIN member_exits x ON x.member_id=m.id WHERE m.id=? AND lower(m.platform)='antigravity'`, me.ID).Scan(&project, &native, &digest, &state, &exitState)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{}, errors.New("authentication failed")
		}
		return Response{}, err
	}
	if (project != me.Project) || (r.Project != "" && r.Project != project) ||
		!(native == r.Native || (uuidNative.MatchString(r.Native) && strings.EqualFold(native, r.Native))) ||
		!secretMatches(digest, r.Secret) || state != "READY" || strings.HasPrefix(native, "retired:") ||
		exitState != "" {
		return Response{}, errors.New("AGY member is not active, bound, or authenticated")
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	if !conditional {
		if err := mailHousekeeping(tx, now); err != nil {
			return Response{}, err
		}
	}
	out := Response{Project: project, Self: publicMember(me)}
	if paused, err := hasActiveSessionTakeoverGrantTx(tx, project, me.ID, now); err != nil {
		return Response{}, err
	} else if paused {
		out.State = "EMPTY"
		out.AwaitingConsumption = awaitingConsumptionCountTx(tx, project, me.ID)
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		return out, nil
	}
	var id, headState string
	err = tx.QueryRow(`SELECT id,state FROM mail_messages WHERE project=? AND target_id=? AND route='agy_sidecar' AND consumed_at=0 AND state NOT IN ('CONSUMED','CLOSED_UNKNOWN','ACKED') ORDER BY seq LIMIT 1`, project, me.ID).Scan(&id, &headState)
	if errors.Is(err, sql.ErrNoRows) {
		out.State = "EMPTY"
		out.AwaitingConsumption = awaitingConsumptionCountTx(tx, project, me.ID)
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		return out, nil
	}
	if err != nil {
		return Response{}, err
	}
	if conditional && !strings.EqualFold(id, r.ID) {
		out.State = "BLOCKED"
		out.AwaitingConsumption = awaitingConsumptionCountTx(tx, project, me.ID)
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		return out, nil
	}
	if headState != "QUEUED" {
		out.State = "BLOCKED"
		out.AwaitingConsumption = awaitingConsumptionCountTx(tx, project, me.ID)
		if headState == "UNKNOWN" {
			out.UnknownID, out.LatestUnknownID, out.UnknownCount = unknownSummaryTx(tx, project, me.ID)
			out.QueuedRemaining = agyQueuedCountTx(tx, project, me.ID)
		}
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		return out, nil
	}
	res, err := tx.Exec(`UPDATE mail_messages SET state='ATTEMPTED',claim_until=?,claimed_at=?,updated_at=?,delivery_method='agy_pull',agy_attempt=?,call_ms=-1 WHERE id=? AND project=? AND target_id=? AND route='agy_sidecar' AND state='QUEUED' AND consumed_at=0 AND agy_attempt=''`, now+int64(agyAttemptLease.Seconds()), now, now, attempt, id, project, me.ID)
	if err != nil {
		return Response{}, err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return Response{}, err
	}
	if changed != 1 {
		out.State = "BLOCKED"
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		return out, nil
	}
	var senderID, bodyDigest string
	_ = tx.QueryRow(`SELECT sender_id,digest FROM mail_messages WHERE id=?`, id).Scan(&senderID, &bodyDigest)
	fromAlias, toAlias := lookupMailAliasesTx(tx, project, senderID, me.ID)
	if err := recordMailEventTx(tx, MailEvent{
		MessageID: id, Project: project, From: fromAlias, To: toAlias,
		Event: "ATTEMPTED", FromState: "QUEUED", ToState: "ATTEMPTED",
		DeliveryMethod: "agy_pull", BodyDigest: bodyDigest, At: now,
	}); err != nil {
		return Response{}, err
	}
	out.QueuedRemaining = agyQueuedCountTx(tx, project, me.ID)
	out.AwaitingConsumption = awaitingConsumptionCountTx(tx, project, me.ID)
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	out.ID, out.State = id, "ATTEMPTED"
	return out, nil
}

func agyQueuedCountTx(tx *sql.Tx, project, memberID string) int64 {
	var count int64
	if err := tx.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND target_id=? AND route='agy_sidecar' AND state='QUEUED' AND consumed_at=0`, project, memberID).Scan(&count); err != nil {
		return 0
	}
	return count
}

// AGYQueuedCount returns the number of QUEUED, unconsumed agy_sidecar messages
// for an active READY Antigravity member without claiming any message.
func (s *Store) AGYQueuedCount(ctx context.Context, memberID string) (int64, error) {
	if strings.TrimSpace(memberID) == "" || len(memberID) > 200 {
		return 0, errors.New("invalid Antigravity member")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var count int64
	err := s.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM mail_messages x
		JOIN members m ON m.id=x.target_id AND m.project=x.project
		LEFT JOIN member_exits e ON e.member_id=m.id
		WHERE m.id=? AND lower(m.platform)='antigravity' AND m.state='READY'
		AND m.native NOT LIKE 'retired:%' AND COALESCE(e.state,'')=''
		AND x.route='agy_sidecar' AND x.state='QUEUED' AND x.consumed_at=0`, memberID).Scan(&count)
	return count, err
}

// AGYQueueHead performs one bounded read for the optional busy notification.
// It deliberately does no housekeeping and never reads the message body.
func (s *Store) AGYQueueHead(ctx context.Context, memberID string) (string, string, error) {
	if strings.TrimSpace(memberID) == "" || len(memberID) > 200 {
		return "", "", errors.New("invalid Antigravity member")
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	var id, state string
	err := s.db.QueryRowContext(context.Background(), `SELECT x.id,x.state FROM mail_messages x
		JOIN members m ON m.id=x.target_id AND m.project=x.project
		LEFT JOIN member_exits e ON e.member_id=m.id
		WHERE m.id=? AND lower(m.platform)='antigravity' AND m.state='READY'
		AND m.native NOT LIKE 'retired:%' AND COALESCE(e.state,'')=''
		AND x.route='agy_sidecar' AND x.consumed_at=0
		AND x.state NOT IN ('CONSUMED','CLOSED_UNKNOWN','ACKED')
		ORDER BY x.seq LIMIT 1`, memberID).Scan(&id, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return id, state, err
}

// AGYQueueHeadWithAge returns the queue head ID, state, and created_at epoch
// seconds without claiming the message or reading its body.
func (s *Store) AGYQueueHeadWithAge(ctx context.Context, memberID string) (string, string, int64, error) {
	if strings.TrimSpace(memberID) == "" || len(memberID) > 200 {
		return "", "", 0, errors.New("invalid Antigravity member")
	}
	if err := ctx.Err(); err != nil {
		return "", "", 0, err
	}
	var id, state string
	var createdAt int64
	err := s.db.QueryRowContext(context.Background(), `SELECT x.id,x.state,x.created_at FROM mail_messages x
		JOIN members m ON m.id=x.target_id AND m.project=x.project
		LEFT JOIN member_exits e ON e.member_id=m.id
		WHERE m.id=? AND lower(m.platform)='antigravity' AND m.state='READY'
		AND m.native NOT LIKE 'retired:%' AND COALESCE(e.state,'')=''
		AND x.route='agy_sidecar' AND x.consumed_at=0
		AND x.state NOT IN ('CONSUMED','CLOSED_UNKNOWN','ACKED')
		ORDER BY x.seq LIMIT 1`, memberID).Scan(&id, &state, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", 0, nil
	}
	return id, state, createdAt, err
}

// AGYBackgroundHead rechecks the exact queue head and durable binding without
// claiming the message or reading its body.
func (s *Store) AGYBackgroundHead(ctx context.Context, memberID, native, id string) (bool, error) {
	if strings.TrimSpace(memberID) == "" || len(memberID) > 200 || !uuidNative.MatchString(native) || !uuidNative.MatchString(id) {
		return false, errors.New("invalid Antigravity background hint")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var current bool
	err := s.db.QueryRowContext(context.Background(), `SELECT EXISTS(SELECT 1 FROM mail_messages x
		JOIN members m ON m.id=x.target_id AND m.project=x.project
		LEFT JOIN member_exits e ON e.member_id=m.id
		WHERE m.id=? AND lower(m.native)=lower(?) AND lower(m.platform)='antigravity'
		AND m.state='READY' AND m.native NOT LIKE 'retired:%' AND COALESCE(e.state,'')=''
		AND x.id=? AND x.route='agy_sidecar' AND x.state='QUEUED' AND x.consumed_at=0
		AND NOT EXISTS(SELECT 1 FROM mail_messages p WHERE p.project=x.project AND p.target_id=m.id
			AND p.route='agy_sidecar' AND p.seq<x.seq AND p.consumed_at=0
			AND p.state NOT IN ('CONSUMED','CLOSED_UNKNOWN','ACKED')))`, memberID, native, id).Scan(&current)
	return current, err
}

// AGYUnknownHeadInfo performs one bounded read returning the queue head when it
// is UNKNOWN together with its unknown_at timestamp and whether any QUEUED item
// waits behind it. It performs no housekeeping and never reads message bodies.
func (s *Store) AGYUnknownHeadInfo(ctx context.Context, memberID string) (string, int64, bool, error) {
	if strings.TrimSpace(memberID) == "" || len(memberID) > 200 {
		return "", 0, false, errors.New("invalid Antigravity member")
	}
	if err := ctx.Err(); err != nil {
		return "", 0, false, err
	}
	var id, state string
	var unknownAt int64
	var hasQueued bool
	err := s.db.QueryRowContext(context.Background(), `SELECT x.id,x.state,x.unknown_at,
		EXISTS(SELECT 1 FROM mail_messages q WHERE q.project=x.project AND q.target_id=m.id
			AND q.route='agy_sidecar' AND q.seq>x.seq AND q.consumed_at=0 AND q.state='QUEUED')
		FROM mail_messages x
		JOIN members m ON m.id=x.target_id AND m.project=x.project
		LEFT JOIN member_exits e ON e.member_id=m.id
		WHERE m.id=? AND lower(m.platform)='antigravity' AND m.state='READY'
		AND m.native NOT LIKE 'retired:%' AND COALESCE(e.state,'')=''
		AND x.route='agy_sidecar' AND x.consumed_at=0
		AND x.state NOT IN ('CONSUMED','CLOSED_UNKNOWN','ACKED')
		ORDER BY x.seq LIMIT 1`, memberID).Scan(&id, &state, &unknownAt, &hasQueued)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	if state != "UNKNOWN" {
		return "", 0, false, nil
	}
	return id, unknownAt, hasQueued, nil
}

// AGYUnknownHeadWithQueue rechecks that id is still the exact UNKNOWN queue head
// for this active READY Antigravity member with at least one QUEUED message
// waiting behind it.
func (s *Store) AGYUnknownHeadWithQueue(ctx context.Context, memberID, native, id string) (bool, error) {
	if strings.TrimSpace(memberID) == "" || len(memberID) > 200 || !uuidNative.MatchString(native) || !uuidNative.MatchString(id) {
		return false, errors.New("invalid Antigravity unknown-head hint")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var current bool
	err := s.db.QueryRowContext(context.Background(), `SELECT EXISTS(SELECT 1 FROM mail_messages x
		JOIN members m ON m.id=x.target_id AND m.project=x.project
		LEFT JOIN member_exits e ON e.member_id=m.id
		WHERE m.id=? AND lower(m.native)=lower(?) AND lower(m.platform)='antigravity'
		AND m.state='READY' AND m.native NOT LIKE 'retired:%' AND COALESCE(e.state,'')=''
		AND lower(x.id)=lower(?) AND x.route='agy_sidecar' AND x.state='UNKNOWN' AND x.consumed_at=0
		AND NOT EXISTS(SELECT 1 FROM mail_messages p WHERE p.project=x.project AND p.target_id=m.id
			AND p.route='agy_sidecar' AND p.seq<x.seq AND p.consumed_at=0
			AND p.state NOT IN ('CONSUMED','CLOSED_UNKNOWN','ACKED'))
		AND EXISTS(SELECT 1 FROM mail_messages q WHERE q.project=x.project AND q.target_id=m.id
			AND q.route='agy_sidecar' AND q.seq>x.seq AND q.consumed_at=0 AND q.state='QUEUED'))`, memberID, native, id).Scan(&current)
	return current, err
}

func migrateAGYMailSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, column := range []struct{ name, definition string }{
		{"acked_at", `INTEGER NOT NULL DEFAULT 0`},
		{"unknown_reason", `TEXT NOT NULL DEFAULT ''`},
		{"unknown_at", `INTEGER NOT NULL DEFAULT 0`},
		{"unknown_from", `TEXT NOT NULL DEFAULT ''`},
		{"unknown_wait_seconds", `INTEGER NOT NULL DEFAULT 0`},
		{"delivery_method", `TEXT NOT NULL DEFAULT ''`},
		{"claimed_at", `INTEGER NOT NULL DEFAULT 0`},
		{"call_ms", `INTEGER NOT NULL DEFAULT -1`},
		{"result_retried", `INTEGER NOT NULL DEFAULT 0`},
		{"duplicate_acks", `INTEGER NOT NULL DEFAULT 0`},
		{"agy_attempt", `TEXT NOT NULL DEFAULT ''`},
		{"agy_read_at", `INTEGER NOT NULL DEFAULT 0`},
		{"msg_type", `TEXT NOT NULL DEFAULT ''`},
		{"scope", `TEXT NOT NULL DEFAULT ''`},
		{"acceptance", `TEXT NOT NULL DEFAULT ''`},
		{"work_stage", `TEXT NOT NULL DEFAULT ''`},
		{"work_note", `TEXT NOT NULL DEFAULT ''`},
		{"anomaly_kind", `TEXT NOT NULL DEFAULT ''`},
		{"delivery_digest", `TEXT NOT NULL DEFAULT ''`},
		{"delivery_format", `TEXT NOT NULL DEFAULT ''`},
		{"task_id", `TEXT NOT NULL DEFAULT ''`},
	} {
		if err := ensureMailColumnTx(tx, column.name, column.definition); err != nil {
			return err
		}
	}
	if err := ensureStatsColumnTx(tx, "mail_stats", "agy_sidecar"); err != nil {
		return err
	}
	if err := ensureStatsColumnTx(tx, "member_mail_stats", "agy_sidecar"); err != nil {
		return err
	}

	var schema string
	if err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='mail_messages'`).Scan(&schema); err != nil {
		return err
	}
	if !strings.Contains(strings.ToLower(schema), "'agy_sidecar'") {
		if _, err := tx.Exec(`CREATE TABLE mail_messages_agy_new (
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
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO mail_messages_agy_new SELECT id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at,claim_until,acked_at,unknown_reason,unknown_at,unknown_from,unknown_wait_seconds,consumed_at,expires_at,delivery_method,claimed_at,call_ms,result_retried,duplicate_acks,agy_attempt,agy_read_at,msg_type,scope,acceptance,work_stage,work_note,anomaly_kind,delivery_digest,delivery_format,task_id FROM mail_messages`); err != nil {
			return err
		}
		if _, err := tx.Exec(`DROP TABLE mail_messages`); err != nil {
			return err
		}
		if _, err := tx.Exec(`ALTER TABLE mail_messages_agy_new RENAME TO mail_messages`); err != nil {
			return err
		}
		for _, statement := range []string{
			`CREATE INDEX mail_recipient_queue ON mail_messages(project,target_id,route,state,seq)`,
			`CREATE INDEX mail_recipient_page ON mail_messages(project,target_id,consumed_at,seq)`,
			`CREATE INDEX mail_sender_page ON mail_messages(project,sender_id,seq)`,
			`CREATE INDEX mail_expiry ON mail_messages(expires_at) WHERE expires_at > 0`,
			`CREATE INDEX mail_claim_expiry ON mail_messages(claim_until) WHERE claim_until > 0 AND state IN ('CLAIMED','ATTEMPTED')`,
			`CREATE INDEX mail_project_created ON mail_messages(project,created_at)`,
			`CREATE INDEX mail_status_active ON mail_messages(project,state,sender_id,target_id,seq) WHERE consumed_at=0 AND state<>'CLOSED_UNKNOWN'`,
			`CREATE INDEX mail_status_closed ON mail_messages(project,sender_id,target_id,seq) WHERE state='CLOSED_UNKNOWN'`,
		} {
			if _, err := tx.Exec(statement); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func ensureMailColumnTx(tx *sql.Tx, name, definition string) error {
	var found bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('mail_messages') WHERE name=?)`, name).Scan(&found); err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err := tx.Exec(`ALTER TABLE mail_messages ADD COLUMN ` + name + ` ` + definition)
	return err
}

func ensureStatsColumnTx(tx *sql.Tx, table, column string) error {
	var found bool
	query := `SELECT EXISTS(SELECT 1 FROM pragma_table_info('` + table + `') WHERE name=?)`
	if err := tx.QueryRow(query, column).Scan(&found); err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err := tx.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` INTEGER NOT NULL DEFAULT 0`)
	return err
}

func (s *Store) ClaimAGY(memberID, attempt string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(memberID) == "" || strings.TrimSpace(attempt) == "" || len(attempt) > 200 {
		return "", errors.New("AGY claim requires member ID and bounded attempt ID")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	var project, memberState, native, exitState string
	err = tx.QueryRow(`SELECT m.project,m.state,m.native,COALESCE(x.state,'') FROM members m LEFT JOIN member_exits x ON x.member_id=m.id WHERE m.id=? AND lower(m.platform)='antigravity'`, memberID).Scan(&project, &memberState, &native, &exitState)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("AGY member is not registered")
		}
		return "", err
	}
	if memberState != "READY" || strings.HasPrefix(native, "retired:") || (exitState != "" && exitState != "HANDOFF") {
		return "", errors.New("AGY member is not active or is exited")
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return "", err
	}
	if err := mailHousekeeping(tx, now); err != nil {
		return "", err
	}
	if paused, err := hasActiveSessionTakeoverGrantTx(tx, project, memberID, now); err != nil {
		return "", err
	} else if paused {
		if err := tx.Commit(); err != nil {
			return "", err
		}
		return "", nil
	}
	var id, state string
	err = tx.QueryRow(`SELECT id,state FROM mail_messages WHERE project=? AND target_id=? AND route='agy_sidecar' AND consumed_at=0 AND state NOT IN ('CONSUMED','CLOSED_UNKNOWN','ACKED') ORDER BY seq LIMIT 1`, project, memberID).Scan(&id, &state)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.Commit(); err != nil {
			return "", err
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if state != "QUEUED" {
		if err := tx.Commit(); err != nil {
			return "", err
		}
		return "", nil
	}
	res, err := tx.Exec(`UPDATE mail_messages SET state='CLAIMED',claim_until=?,claimed_at=?,updated_at=?,delivery_method='agy_sidecar',agy_attempt=? WHERE id=? AND state='QUEUED' AND consumed_at=0 AND agy_attempt=''`, now+int64(agyClaimLease.Seconds()), now, now, attempt, id)
	if err != nil {
		return "", err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if changed != 1 {
		return "", nil
	}
	var senderID, digest string
	_ = tx.QueryRow(`SELECT sender_id,digest FROM mail_messages WHERE id=?`, id).Scan(&senderID, &digest)
	fromAlias, toAlias := lookupMailAliasesTx(tx, project, senderID, memberID)
	if err := recordMailEventTx(tx, MailEvent{
		MessageID: id, Project: project, From: fromAlias, To: toAlias,
		Event: "CLAIMED", FromState: "QUEUED", ToState: "CLAIMED",
		DeliveryMethod: "agy_sidecar", BodyDigest: digest, At: now,
	}); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

// AGYGrantCurrent checks the durable recipient and receipt immediately before
// dispatch. A recipient may have recovered the item since the worker claimed it.
func (s *Store) AGYGrantCurrent(memberID, native, id, attempt string, control bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var current bool
	var err error
	if control {
		ch, ok := s.ensureChallenges()[memberID]
		if !ok || ch.pointer != id || ch.fetched || ch.issuedAt < time.Now().Unix()-300 {
			return false, nil
		}
		err = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM members WHERE id=? AND native=? AND platform='antigravity' AND state='PENDING')`, memberID, native).Scan(&current)
	} else {
		err = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM mail_messages x JOIN members m ON m.id=x.target_id AND m.project=x.project
   LEFT JOIN member_exits e ON e.member_id=m.id
   WHERE m.id=? AND m.native=? AND m.platform='antigravity' AND m.state='READY' AND COALESCE(e.state,'HANDOFF')='HANDOFF'
    AND x.id=? AND x.agy_attempt=? AND x.route='agy_sidecar' AND x.state='CLAIMED'
    AND x.claim_until>unixepoch() AND x.agy_read_at=0 AND x.acked_at=0 AND x.consumed_at=0
    AND NOT EXISTS(SELECT 1 FROM mail_messages p WHERE p.project=x.project AND p.target_id=m.id
     AND p.route='agy_sidecar' AND p.seq<x.seq AND p.consumed_at=0 AND p.state NOT IN ('CONSUMED','CLOSED_UNKNOWN','ACKED')))`, memberID, native, id, attempt).Scan(&current)
	}
	return current, err
}

func (s *Store) FinishAGY(memberID, id, attempt, state string, callMS int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(memberID) == "" || strings.TrimSpace(id) == "" || strings.TrimSpace(attempt) == "" || len(attempt) > 200 {
		return errors.New("AGY result requires member, message, and bounded attempt IDs")
	}
	if state != "ATTEMPTED" && state != "UNKNOWN" && state != "QUEUED" {
		return errors.New("AGY result state must be ATTEMPTED, UNKNOWN, or QUEUED")
	}
	if callMS < -1 || (state == "QUEUED" && callMS != -1 && callMS != 0) {
		return errors.New("invalid AGY call duration")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	var project, memberState, native, exitState string
	err = tx.QueryRow(`SELECT m.project,m.state,m.native,COALESCE(x.state,'') FROM members m LEFT JOIN member_exits x ON x.member_id=m.id WHERE m.id=? AND lower(m.platform)='antigravity'`, memberID).Scan(&project, &memberState, &native, &exitState)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("AGY member is not registered")
		}
		return err
	}
	if memberState != "READY" || strings.HasPrefix(native, "retired:") || (exitState != "" && exitState != "HANDOFF") {
		return errors.New("AGY member is not active or is exited")
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return err
	}
	if err := mailHousekeeping(tx, now); err != nil {
		return err
	}
	var target, route, currentState, storedAttempt string
	var claimUntil, claimedAt, consumedAt int64
	var acked bool
	err = tx.QueryRow(`SELECT target_id,route,state,agy_attempt,claim_until,claimed_at,consumed_at,(acked_at>0) FROM mail_messages WHERE id=? AND project=?`, id, project).Scan(&target, &route, &currentState, &storedAttempt, &claimUntil, &claimedAt, &consumedAt, &acked)
	if err != nil {
		return err
	}
	if target != memberID || route != "agy_sidecar" || storedAttempt != attempt {
		return errors.New("AGY result does not match the current target attempt")
	}
	if acked || consumedAt > 0 || currentState == "CONSUMED" || currentState == "CLOSED_UNKNOWN" || currentState == "UNKNOWN" {
		if state == "QUEUED" {
			if err := tx.Commit(); err != nil {
				return err
			}
			return errors.New("only an unread, unacknowledged, unconsumed CLAIMED AGY message can be released")
		}
		return tx.Commit()
	}
	var senderID, digest string
	_ = tx.QueryRow(`SELECT sender_id,digest FROM mail_messages WHERE id=? AND project=?`, id, project).Scan(&senderID, &digest)
	fromAlias, toAlias := lookupMailAliasesTx(tx, project, senderID, memberID)
	switch state {
	case "ATTEMPTED":
		if currentState != "CLAIMED" || claimUntil <= now || claimedAt <= 0 {
			return fmt.Errorf("ATTEMPTED result requires an unexpired CLAIMED state, got %s", currentState)
		}
		_, err = tx.Exec(`UPDATE mail_messages SET state='ATTEMPTED',claim_until=?,updated_at=?,call_ms=CASE WHEN ?>=0 THEN ? ELSE call_ms END WHERE id=? AND state='CLAIMED' AND agy_attempt=? AND acked_at=0 AND consumed_at=0`, now+int64(agyAttemptLease.Seconds()), now, callMS, callMS, id, attempt)
		if err == nil {
			err = recordMailEventTx(tx, MailEvent{
				MessageID: id, Project: project, From: fromAlias, To: toAlias,
				Event: "ATTEMPTED", FromState: "CLAIMED", ToState: "ATTEMPTED",
				DeliveryMethod: "agy_sidecar", BodyDigest: digest, CallMS: optionalCallMS(callMS), At: now,
			})
		}
	case "UNKNOWN":
		if currentState != "CLAIMED" || claimUntil <= now {
			return fmt.Errorf("UNKNOWN result requires an unexpired CLAIMED AGY attempt, got %s", currentState)
		}
		_, err = tx.Exec(`UPDATE mail_messages SET state='UNKNOWN',claim_until=0,updated_at=?,unknown_reason='AGY_CALL_UNKNOWN',anomaly_kind=CASE WHEN anomaly_kind='' THEN 'DELIVERY_FAILED' ELSE anomaly_kind END,unknown_at=?,unknown_from='CLAIMED',unknown_wait_seconds=MAX(0,?-updated_at),call_ms=CASE WHEN ?>=0 THEN ? ELSE call_ms END WHERE id=? AND state='CLAIMED' AND agy_attempt=? AND acked_at=0 AND consumed_at=0`, now, now, now, callMS, callMS, id, attempt)
		if err == nil {
			err = recordMailEventTx(tx, MailEvent{
				MessageID: id, Project: project, From: fromAlias, To: toAlias,
				Event: "UNKNOWN", FromState: "CLAIMED", ToState: "UNKNOWN",
				AnomalyKind: "DELIVERY_FAILED", Reason: "AGY_CALL_UNKNOWN",
				DeliveryMethod: "agy_sidecar", BodyDigest: digest, CallMS: optionalCallMS(callMS), At: now,
			})
		}
	case "QUEUED":
		res, updateErr := tx.Exec(`UPDATE mail_messages SET state='QUEUED',claim_until=0,claimed_at=0,updated_at=?,agy_attempt='',call_ms=-1 WHERE id=? AND state='CLAIMED' AND agy_attempt=? AND claimed_at>0 AND claim_until>unixepoch() AND acked_at=0 AND consumed_at=0 AND agy_read_at=0`, now, id, attempt)
		if updateErr != nil {
			return updateErr
		}
		changed, rowsErr := res.RowsAffected()
		if rowsErr != nil {
			return rowsErr
		}
		if changed != 1 {
			if err := mailHousekeeping(tx, time.Now().Unix()); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return err
			}
			return errors.New("only an unread, unacknowledged, unconsumed, unexpired CLAIMED AGY message can be released")
		}
		err = recordMailEventTx(tx, MailEvent{
			MessageID: id, Project: project, From: fromAlias, To: toAlias,
			Event: "RELEASED", FromState: "CLAIMED", ToState: "QUEUED",
			DeliveryMethod: "agy_sidecar", BodyDigest: digest, At: now,
		})
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

// ReadyAGYMembers returns active, un-exited Antigravity bindings for restoring
// dispatcher lifecycle metadata after a Team service restart.
func (s *Store) ReadyAGYMembers() ([]Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT m.id,m.project,m.platform,m.alias,m.native,m.state FROM members m LEFT JOIN member_exits x ON x.member_id=m.id WHERE lower(m.platform)='antigravity' AND m.state='READY' AND x.member_id IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ID, &m.Project, &m.Platform, &m.Alias, &m.Native, &m.State); err != nil {
			return nil, err
		}
		if strings.HasPrefix(m.Native, "retired:") {
			continue
		}
		m.Native = strings.ToLower(m.Native)
		out = append(out, m)
	}
	return out, rows.Err()
}
