package team

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var briefMarkdownRefPattern = regexp.MustCompile(`(?i)[\p{L}\p{N}_./-]+\.md`)

const (
	handoffBriefMaxBytes          = 8192
	sessionRotateMasterTTLSeconds = int64(600)
	sessionRotateMemberTTLSeconds = int64(1800)
)

func checkGrantModeConflictTx(tx *sql.Tx, project, fromID, wantMode string, now int64) error {
	var existingMode string
	var until int64
	err := tx.QueryRow(`SELECT COALESCE(mode,'takeover'),authorized_until FROM session_takeover_grants
		WHERE project=? AND from_member_id=?`, project, fromID).Scan(&existingMode, &until)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if until > now && existingMode != wantMode {
		return groupErr("takeover_grant_mode_conflict", "", "", fmt.Sprintf("an active %s grant already exists for this member; wait for it to expire or complete it before requesting %s", existingMode, wantMode))
	}
	return nil
}

func activeRotateFromAlias(q sqlRowQueryer, project, selfID string, now int64) string {
	var alias string
	err := q.QueryRow(`SELECT m.alias FROM session_takeover_grants g
		JOIN members m ON m.id=g.from_member_id AND m.project=g.project
		WHERE g.project=? AND g.mode='rotate' AND g.authorized_until>=?
		AND g.from_member_id<>? AND (g.to_member_id='' OR g.to_member_id=?)
		ORDER BY g.created_at DESC LIMIT 1`, project, now, selfID, selfID).Scan(&alias)
	if err != nil {
		return ""
	}
	return alias
}

func releaseAttemptedLeasesTx(tx *sql.Tx, project, fromID string, now int64, note string) error {
	type attemptedRow struct {
		id             string
		senderID       string
		deliveryMethod string
		deliveryFormat string
		bodyDigest     string
		deliveryDigest string
		updatedAt      int64
	}
	rows, err := tx.Query(`SELECT id,sender_id,delivery_method,delivery_format,digest,delivery_digest,updated_at
		FROM mail_messages
		WHERE project=? AND target_id=? AND state='ATTEMPTED' AND claim_until>? AND consumed_at=0`,
		project, fromID, now)
	if err != nil {
		return err
	}
	var attempted []attemptedRow
	for rows.Next() {
		var row attemptedRow
		if err := rows.Scan(&row.id, &row.senderID, &row.deliveryMethod, &row.deliveryFormat, &row.bodyDigest, &row.deliveryDigest, &row.updatedAt); err != nil {
			rows.Close()
			return err
		}
		attempted = append(attempted, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, row := range attempted {
		res, err := tx.Exec(`UPDATE mail_messages SET state='UNKNOWN', claim_until=0, updated_at=?, unknown_at=?, unknown_reason='TAKEOVER_LEASE_RELEASED', anomaly_kind=CASE WHEN anomaly_kind='' THEN 'SESSION_INTERRUPTED' ELSE anomaly_kind END, unknown_from='ATTEMPTED', unknown_wait_seconds=MAX(0, ?-updated_at) WHERE id=? AND project=? AND target_id=? AND state='ATTEMPTED' AND claim_until>? AND consumed_at=0`,
			now, now, now, row.id, project, fromID, now)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return fmt.Errorf("lease release conflict: message %s changed concurrently", row.id)
		}
		fromAliasMsg, toAliasMsg := lookupMailAliasesTx(tx, project, row.senderID, fromID)
		if err := recordMailEventTx(tx, MailEvent{
			MessageID:      row.id,
			Project:        project,
			From:           fromAliasMsg,
			To:             toAliasMsg,
			Event:          "UNKNOWN",
			FromState:      "ATTEMPTED",
			ToState:        "UNKNOWN",
			Reason:         "TAKEOVER_LEASE_RELEASED",
			AnomalyKind:    "SESSION_INTERRUPTED",
			DeliveryMethod: row.deliveryMethod,
			DeliveryFormat: row.deliveryFormat,
			BodyDigest:     row.bodyDigest,
			DeliveryDigest: row.deliveryDigest,
			Note:           note,
			At:             now,
		}); err != nil {
			return err
		}
	}
	return nil
}

func mailHandoffBrief(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	if me.State != "READY" {
		return Response{}, errors.New("handoff-brief requires a READY member")
	}
	if exitState, err := lifecycleStateTx(tx, me.ID); err != nil {
		return Response{}, err
	} else if exitState != "" && exitState != "HANDOFF" {
		return Response{}, errors.New("handoff-brief requires an active member")
	}
	goal := SanitizeWorkText(r.Goal, handoffBriefMaxBytes)
	decisions := SanitizeWorkText(r.Decisions, handoffBriefMaxBytes)
	inFlight := SanitizeWorkText(r.InFlight, handoffBriefMaxBytes)
	pendingHuman := SanitizeWorkText(r.PendingHuman, handoffBriefMaxBytes)
	nextSteps := SanitizeWorkText(r.NextSteps, handoffBriefMaxBytes)
	total := len(goal) + len(decisions) + len(inFlight) + len(pendingHuman) + len(nextSteps)
	if total == 0 {
		return Response{}, errors.New("handoff-brief requires at least one non-empty field (--goal, --decisions, --in-flight, --pending-human, or --next-steps)")
	}
	if total > handoffBriefMaxBytes {
		return Response{}, fmt.Errorf("handoff-brief exceeds %d bytes (%d bytes); keep it concise", handoffBriefMaxBytes, total)
	}
	if _, err := tx.Exec(`INSERT INTO session_handoff_briefs(project,member_id,goal,decisions,in_flight,pending_human,next_steps,updated_at)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(project,member_id) DO UPDATE SET
			goal=excluded.goal,
			decisions=excluded.decisions,
			in_flight=excluded.in_flight,
			pending_human=excluded.pending_human,
			next_steps=excluded.next_steps,
			updated_at=excluded.updated_at`,
		me.Project, me.ID, goal, decisions, inFlight, pendingHuman, nextSteps, now); err != nil {
		return Response{}, err
	}
	brief := &HandoffBrief{
		Project:      me.Project,
		MemberAlias:  me.Alias,
		Goal:         goal,
		Decisions:    decisions,
		InFlight:     inFlight,
		PendingHuman: pendingHuman,
		NextSteps:    nextSteps,
		UpdatedAt:    now,
	}
	return Response{Project: me.Project, State: "SAVED", HandoffBrief: brief}, nil
}

func loadOrSynthesizeHandoffBriefTx(tx *sql.Tx, project string, from Member, now int64) (*HandoffBrief, error) {
	var b HandoffBrief
	err := tx.QueryRow(`SELECT goal,decisions,in_flight,pending_human,next_steps,updated_at
		FROM session_handoff_briefs WHERE project=? AND member_id=?`, project, from.ID).
		Scan(&b.Goal, &b.Decisions, &b.InFlight, &b.PendingHuman, &b.NextSteps, &b.UpdatedAt)
	if err == nil {
		b.Project = project
		b.MemberAlias = from.Alias
		return &b, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// Synthesize a compact metadata-only brief (ZERO message bodies, <= 8 KiB).
	var ledgerRefs []string
	seenLedger := map[string]bool{}
	for _, match := range briefMarkdownRefPattern.FindAllString(from.Role, -1) {
		if len(ledgerRefs) >= 8 {
			break
		}
		clean := strings.TrimSpace(match)
		key := strings.ToLower(clean)
		if clean == "" || seenLedger[key] {
			continue
		}
		seenLedger[key] = true
		ledgerRefs = append(ledgerRefs, clean)
	}

	var gitPointers []string
	seenGit := map[string]bool{}
	wRows, wErr := tx.Query(`SELECT worktree,working_dir,git_branch FROM mail_work_state
		WHERE project=? AND owner_member_id=? AND (worktree<>'' OR working_dir<>'' OR git_branch<>'')
		ORDER BY updated_at DESC LIMIT 16`, project, from.ID)
	if wErr == nil {
		for wRows.Next() {
			if len(gitPointers) >= 4 {
				break
			}
			var wt, wd, br string
			if sErr := wRows.Scan(&wt, &wd, &br); sErr != nil {
				continue
			}
			loc := strings.TrimSpace(wt)
			if loc == "" {
				loc = strings.TrimSpace(wd)
			}
			entry := loc
			if strings.TrimSpace(br) != "" {
				if entry != "" {
					entry += " (branch=" + strings.TrimSpace(br) + ")"
				} else {
					entry = "branch=" + strings.TrimSpace(br)
				}
			}
			if entry == "" || seenGit[entry] {
				continue
			}
			seenGit[entry] = true
			gitPointers = append(gitPointers, cleanSingleLineField(entry, 200))
		}
		wRows.Close()
	}

	var gLines []string
	gRows, gErr := tx.Query(`SELECT group_id,name FROM groups WHERE project=? ORDER BY group_id LIMIT 16`, project)
	if gErr == nil {
		for gRows.Next() {
			var gid, gname string
			if sErr := gRows.Scan(&gid, &gname); sErr == nil {
				gLines = append(gLines, FormatGroupDisplay(gid, gname))
			}
		}
		gRows.Close()
	}

	var tLines []string
	tRows, tErr := tx.Query(`SELECT task_id,state,title FROM tasks WHERE project=? AND state NOT IN ('DONE','CANCELLED') AND (owner_id=? OR reviewer_id=?) ORDER BY task_id LIMIT 20`, project, from.ID, from.ID)
	if tErr == nil {
		for tRows.Next() {
			var tid, tst, ttitle string
			if sErr := tRows.Scan(&tid, &tst, &ttitle); sErr == nil {
				tLines = append(tLines, fmt.Sprintf("%s [%s] %s", tid, tst, cleanSingleLineField(ttitle, 80)))
			}
		}
		tRows.Close()
	}

	var unsettledCount int
	var mLines []string
	mRows, mErr := tx.Query(`SELECT x.id,x.state,COALESCE(a.alias,''),COALESCE(x.task_id,'')
		FROM mail_messages x LEFT JOIN members a ON a.id=x.sender_id AND a.project=x.project
		WHERE x.project=? AND x.target_id=? AND x.consumed_at=0 AND x.state NOT IN ('CONSUMED','CLOSED_UNKNOWN')
		ORDER BY x.seq ASC`, project, from.ID)
	if mErr == nil {
		for mRows.Next() {
			var mid, mst, sender, tid string
			if sErr := mRows.Scan(&mid, &mst, &sender, &tid); sErr == nil {
				unsettledCount++
				if len(mLines) < 12 {
					entry := fmt.Sprintf("%s (%s from @%s", mid, mst, sender)
					if tid != "" {
						entry += " task=" + tid
					}
					entry += ")"
					mLines = append(mLines, entry)
				}
			}
		}
		mRows.Close()
	}

	goal := SanitizeWorkText("Auto-synthesized brief for @"+from.Alias+" (role: "+from.Role+")", 512)
	var decisionParts []string
	if len(gLines) > 0 {
		decisionParts = append(decisionParts, "Active groups: "+strings.Join(gLines, ", "))
	}
	if len(ledgerRefs) > 0 {
		decisionParts = append(decisionParts, "Referenced ledgers: "+strings.Join(ledgerRefs, ", "))
	}
	if len(gitPointers) > 0 {
		decisionParts = append(decisionParts, "Local worktrees/branches (do NOT delete): "+strings.Join(gitPointers, "; "))
	}
	decisions := SanitizeWorkText(strings.Join(decisionParts, "\n"), 1800)
	var inFlightParts []string
	if len(tLines) > 0 {
		inFlightParts = append(inFlightParts, "Unsettled tasks:\n- "+strings.Join(tLines, "\n- "))
	}
	if unsettledCount > 0 {
		inFlightParts = append(inFlightParts, fmt.Sprintf("Unsettled mail count: %d\n- %s", unsettledCount, strings.Join(mLines, "\n- ")))
	}
	inFlight := SanitizeWorkText(strings.Join(inFlightParts, "\n"), 4096)
	nextSteps := SanitizeWorkText("Read any referenced local ledger .md files and review migrated tasks/messages before dispatching new work. Do NOT read previous session logs and do NOT delete unconfirmed local branches or .worktrees.", 512)
	return &HandoffBrief{
		Project:     project,
		MemberAlias: from.Alias,
		Goal:        goal,
		Decisions:   decisions,
		InFlight:    inFlight,
		NextSteps:   nextSteps,
		UpdatedAt:   now,
		Synthesized: true,
	}, nil
}

// AdminSessionRotatePreview returns metadata-only eligibility for proactively
// rotating a session without reading previous logs.
func (s *Store) AdminSessionRotatePreview(project, fromAlias string) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(project) == "" {
		return Response{}, errors.New("invalid project ID")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	pv, _, _, err := loadSessionTakeoverPreviewTx(tx, project, fromAlias, "", time.Now().Unix())
	if err != nil {
		return Response{}, err
	}
	return Response{
		Project:                pv.Project,
		Name:                   pv.ProjectName,
		MasterAlias:            pv.MasterAlias,
		SessionTakeoverPreview: pv,
	}, nil
}

// AdminSessionRotateAuthorize issues a single-use mode='rotate' grant (10m TTL
// for @master, 30m TTL for group leads and members) and snapshots expected
// main_epoch / lead_epoch for CAS protection.
func (s *Store) AdminSessionRotateAuthorize(project, fromAlias, toAlias, reason string, releaseAttemptedLease bool) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(project) == "" {
		return Response{}, errors.New("invalid project ID")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	now := time.Now().Unix()
	_ = mailHousekeeping(tx, now)
	pv, from, fromIsMaster, err := loadSessionTakeoverPreviewTx(tx, project, fromAlias, "", now)
	if err != nil {
		return Response{}, err
	}
	if !pv.CanTakeover && releaseAttemptedLease && pv.BlockReason == "ACTIVE_DELIVERY_LEASE" && pv.ActiveClaimedLeaseCount == 0 && pv.ActiveAttemptedLeaseCount > 0 {
		if err := releaseAttemptedLeasesTx(tx, project, from.ID, now, "dashboard_rotate_release_attempted_lease"); err != nil {
			return Response{}, err
		}
		pv, from, fromIsMaster, err = loadSessionTakeoverPreviewTx(tx, project, fromAlias, "", now)
		if err != nil {
			return Response{}, err
		}
		if !pv.CanTakeover {
			return Response{}, fmt.Errorf("session rotation cannot be authorized after lease release (%s)", pv.BlockReason)
		}
	}
	if !pv.CanTakeover {
		return Response{}, fmt.Errorf("session rotation cannot be authorized (%s)", pv.BlockReason)
	}
	if err := checkGrantModeConflictTx(tx, project, from.ID, "rotate", now); err != nil {
		return Response{}, err
	}
	toMemberID := ""
	toDisplay := "(any READY member)"
	if cleanTo := strings.TrimPrefix(strings.TrimSpace(toAlias), "@"); cleanTo != "" {
		if !safeAlias.MatchString(cleanTo) || cleanTo == "master" {
			return Response{}, errors.New("invalid target --to @alias for session rotation")
		}
		var tid, talias string
		if err := tx.QueryRow(`SELECT id,alias FROM members
			WHERE project=? AND alias=? AND state='READY' AND native NOT LIKE 'retired:%'
			AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))`,
			project, cleanTo).Scan(&tid, &talias); err != nil {
			return Response{}, errors.New("target rotation member is not an active READY member")
		}
		if tid == from.ID {
			return Response{}, errors.New("target rotation member must differ from predecessor")
		}
		toMemberID = tid
		toDisplay = talias
	}
	ttl := sessionRotateMemberTTLSeconds
	expMainEpoch := int64(0)
	expLeadEpoch := int64(0)
	if fromIsMaster {
		ttl = sessionRotateMasterTTLSeconds
		expMainEpoch = pv.FromMainEpoch
	}
	if pv.FromIsLead {
		expLeadEpoch = pv.FromLeadEpoch
	}
	until := now + ttl
	cleanReason := SanitizeAuditNote(reason)
	if cleanReason == "" {
		cleanReason = "DASHBOARD_ROTATE"
	}
	if _, err := tx.Exec(`INSERT INTO session_takeover_grants(project,from_member_id,to_member_id,authorized_by,authorized_until,reason,created_at,mode,expected_main_epoch,expected_lead_epoch)
		VALUES(?,?,?,?,?,?,?,'rotate',?,?)
		ON CONFLICT(project,from_member_id) DO UPDATE SET
			to_member_id=excluded.to_member_id,
			authorized_by=excluded.authorized_by,
			authorized_until=excluded.authorized_until,
			reason=excluded.reason,
			created_at=excluded.created_at,
			mode='rotate',
			expected_main_epoch=excluded.expected_main_epoch,
			expected_lead_epoch=excluded.expected_lead_epoch`,
		project, from.ID, toMemberID, "dashboard", until, cleanReason, now, expMainEpoch, expLeadEpoch); err != nil {
		return Response{}, err
	}
	if err := recordTaskMemberEventTx(tx, project, from.ID, "SESSION_ROTATE_AUTHORIZED", from.Alias, now); err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	pv.AuthorizedToAlias = toDisplay
	pv.AuthorizedUntil = until
	pv.AuthorizedMode = "rotate"
	return Response{
		Project:                pv.Project,
		Name:                   pv.ProjectName,
		State:                  "AUTHORIZED",
		MasterAlias:            pv.MasterAlias,
		SessionTakeoverPreview: pv,
	}, nil
}

// AdminSessionRotateRevoke cancels an open mode='rotate' grant (used to roll
// back if launching the replacement Claude window fails).
func (s *Store) AdminSessionRotateRevoke(project, fromAlias string) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(project) == "" {
		return Response{}, errors.New("invalid project ID")
	}
	cleanAlias := strings.TrimPrefix(strings.TrimSpace(fromAlias), "@")
	if cleanAlias == "" {
		return Response{}, errors.New("from alias is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	var fromID string
	if err := tx.QueryRow(`SELECT id FROM members WHERE project=? AND alias=?`, project, cleanAlias).Scan(&fromID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Response{Project: project, State: "NOOP"}, nil
		}
		return Response{}, err
	}
	res, err := tx.Exec(`DELETE FROM session_takeover_grants WHERE project=? AND from_member_id=? AND mode='rotate'`, project, fromID)
	if err != nil {
		return Response{}, err
	}
	deleted, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Project: project, State: "REVOKED", Counts: map[string]int64{"revoked": deleted}}, nil
}

func mailSessionRotateExecute(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	if me.State != "READY" {
		return Response{}, errors.New("session rotation requires a READY member")
	}
	if exitState, err := lifecycleStateTx(tx, me.ID); err != nil {
		return Response{}, err
	} else if exitState != "" {
		return Response{}, errors.New("session rotation requires an active member not in handoff or exit")
	}
	pv, from, fromIsMaster, err := loadSessionTakeoverPreviewTx(tx, me.Project, r.Target, me.ID, now)
	if err != nil {
		return Response{}, err
	}
	if !pv.CanTakeover {
		return Response{}, fmt.Errorf("session rotation blocked (%s)", pv.BlockReason)
	}

	var grantTo, grantBy string
	var grantUntil, expMainEpoch, expLeadEpoch int64
	grantErr := tx.QueryRow(`SELECT to_member_id,authorized_by,authorized_until,COALESCE(expected_main_epoch,0),COALESCE(expected_lead_epoch,0)
		FROM session_takeover_grants
		WHERE project=? AND from_member_id=? AND mode='rotate' AND authorized_until>=?`,
		me.Project, from.ID, now).Scan(&grantTo, &grantBy, &grantUntil, &expMainEpoch, &expLeadEpoch)
	if grantErr != nil || (grantTo != "" && grantTo != me.ID) {
		return Response{}, errors.New("session rotation requires an active dashboard rotate authorization (click 「瘦身换班」 in Dashboard)")
	}
	if fromIsMaster && pv.FromMainEpoch != expMainEpoch {
		return Response{}, groupErr("stale_version", "", "", fmt.Sprintf("master epoch changed since rotation authorization (expected %d, current %d)", expMainEpoch, pv.FromMainEpoch))
	}
	if pv.FromIsLead && pv.FromLeadEpoch != expLeadEpoch {
		return Response{}, groupErr("stale_version", pv.FromGroupID, "", fmt.Sprintf("group lead epoch changed since rotation authorization (expected %d, current %d)", expLeadEpoch, pv.FromLeadEpoch))
	}

	// Step 3 eligibility checks BEFORE consuming grant or mutating mail.
	var meGroupID string
	var meTaskTracker bool
	if err := tx.QueryRow(`SELECT group_id,task_tracker FROM members WHERE project=? AND id=?`, me.Project, me.ID).Scan(&meGroupID, &meTaskTracker); err != nil {
		return Response{}, err
	}
	var currentMainID string
	var projVersion int64
	if err := tx.QueryRow(`SELECT main_id,version FROM projects WHERE id=?`, me.Project).Scan(&currentMainID, &projVersion); err != nil {
		return Response{}, err
	}
	if currentMainID == me.ID {
		return Response{}, groupErr("group_lead_conflict", "", "", "successor is already the current project master")
	}
	var meLeadGroupID string
	if err := tx.QueryRow(`SELECT group_id FROM groups WHERE project=? AND lead_member_id=?`, me.Project, me.ID).Scan(&meLeadGroupID); err == nil && meLeadGroupID != "" {
		return Response{}, groupErr("group_lead_conflict", meLeadGroupID, "", fmt.Sprintf("successor already leads another group @group:%s", meLeadGroupID))
	}
	if meGroupID != "" && meGroupID != from.GroupID {
		return Response{}, groupErr("group_lead_conflict", meGroupID, "", fmt.Sprintf("successor belongs to a different group @group:%s", meGroupID))
	}
	if meTaskTracker && meGroupID == "" && from.GroupID != "" {
		return Response{}, groupErr("group_lead_conflict", from.GroupID, "", "ungrouped task_tracker assistant cannot rotate into a tier-2 group")
	}

	// Atomically consume the single-use mode='rotate' grant.
	delRes, err := tx.Exec(`DELETE FROM session_takeover_grants
		WHERE project=? AND from_member_id=? AND mode='rotate' AND authorized_until>=? AND (to_member_id='' OR to_member_id=?)`,
		me.Project, from.ID, now, me.ID)
	if err != nil {
		return Response{}, err
	}
	if n, _ := delRes.RowsAffected(); n != 1 {
		return Response{}, errors.New("session rotation conflict: authorization grant was already used concurrently")
	}
	authorizedBy := grantBy
	if authorizedBy == "" {
		authorizedBy = "dashboard"
	}

	brief, err := loadOrSynthesizeHandoffBriefTx(tx, me.Project, from, now)
	if err != nil {
		return Response{}, err
	}

	reason := SanitizeAuditNote(r.Reason)
	if reason == "" {
		reason = "SESSION_ROTATION"
	}

	// Step 2: transfer unsettled incoming mail (preserving @group: target_address).
	type pendingRow struct {
		id             string
		senderAlias    string
		msgType        string
		state          string
		text           string
		scope          string
		acceptance     string
		bodyDigest     string
		deliveryMethod string
		deliveryFormat string
		deliveryDigest string
		workStage      string
		anomalyKind    string
		unknownReason  string
		workNote       string
		taskID         string
	}
	rows, err := tx.Query(`SELECT x.id,COALESCE(a.alias,''),x.msg_type,x.state,COALESCE(x.text,''),
		COALESCE(x.scope,''),COALESCE(x.acceptance,''),x.digest,
		x.delivery_method,x.delivery_format,x.delivery_digest,
		x.work_stage,x.anomaly_kind,x.unknown_reason,x.work_note,x.task_id
		FROM mail_messages x
		LEFT JOIN members a ON a.id=x.sender_id AND a.project=x.project
		WHERE x.project=? AND x.target_id=? AND x.consumed_at=0 AND x.state NOT IN ('CONSUMED','CLOSED_UNKNOWN')
		ORDER BY x.seq ASC`, me.Project, from.ID)
	if err != nil {
		return Response{}, err
	}
	var pending []pendingRow
	for rows.Next() {
		var row pendingRow
		if err := rows.Scan(&row.id, &row.senderAlias, &row.msgType, &row.state, &row.text,
			&row.scope, &row.acceptance, &row.bodyDigest,
			&row.deliveryMethod, &row.deliveryFormat, &row.deliveryDigest,
			&row.workStage, &row.anomalyKind, &row.unknownReason, &row.workNote, &row.taskID); err != nil {
			rows.Close()
			return Response{}, err
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Response{}, err
	}
	rows.Close()

	crossMachine := normalizeMachineID(from.MachineID) != normalizeMachineID(me.MachineID)
	prevMachineName := strings.TrimSpace(from.MachineName)
	newMachineName := strings.TrimSpace(me.MachineName)
	if crossMachine {
		if prevMachineName == "" {
			prevMachineName = "旧机器"
		}
		if newMachineName == "" {
			newMachineName = "新机器"
		}
	}

	bundle := &SessionRotateBundle{
		Project:                me.Project,
		ProjectName:            pv.ProjectName,
		PreviousOwnerAlias:     from.Alias,
		PreviousOwnerPlatform:  from.Platform,
		PreviousOwnerRole:      from.Role,
		PreviousMachineName:    prevMachineName,
		PreviousOwnerWasMaster: fromIsMaster,
		PreviousOwnerWasLead:   pv.FromIsLead,
		PreviousGroupID:        from.GroupID,
		NewOwnerAlias:          me.Alias,
		NewOwnerPlatform:       me.Platform,
		NewOwnerRole:           me.Role,
		NewMachineName:         newMachineName,
		CrossMachine:           crossMachine,
		InheritedGroupID:       from.GroupID,
		AuthorizedBy:           authorizedBy,
		MasterAlias:            pv.MasterAlias,
		HandoffBrief:           brief,
	}

	var warnings []string
	if crossMachine {
		warnings = append(warnings, fmt.Sprintf("本次为跨机交接（%s → %s），旧机本地日志不可访问；请以 handoff_brief、任务账本、未结消息及 Git 分支现场为准。", prevMachineName, newMachineName))
	}
	for _, row := range pending {
		if row.state == "UNKNOWN" && row.text == "" {
			bundle.SkippedCount++
			continue
		}
		prevEpoch := currentOwnerEpochTx(tx, row.id)
		prevWS, err := readWorkStateTx(tx, me.Project, row.id, true)
		if err != nil {
			return Response{}, err
		}
		newEpoch := prevEpoch + 1

		res, err := tx.Exec(`UPDATE mail_messages SET target_id=?,target_address=CASE WHEN lower(target_address) LIKE '@group:%' THEN target_address ELSE ? END,state='ACKED',claim_until=0,
			acked_at=CASE WHEN acked_at>0 THEN acked_at ELSE ? END,
			agy_read_at=CASE WHEN route='agy_sidecar' AND agy_read_at=0 THEN ? ELSE agy_read_at END,
			work_stage=CASE WHEN work_stage IN ('','RECEIVED','INTERRUPTED','ESCALATED') THEN 'IN_PROGRESS' ELSE work_stage END,
			updated_at=?
			WHERE id=? AND project=? AND target_id=? AND consumed_at=0 AND state NOT IN ('CONSUMED','CLOSED_UNKNOWN')`,
			me.ID, "@"+me.Alias, now, now, now, row.id, me.Project, from.ID)
		if err != nil {
			return Response{}, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return Response{}, fmt.Errorf("session rotation conflict: message %s changed concurrently", row.id)
		}

		taskID := row.id
		if row.taskID != "" {
			taskID = row.taskID
		}
		nextStage := row.workStage
		termReason := row.anomalyKind
		if termReason == "" {
			termReason = row.unknownReason
		}
		summary, remaining, verification, workNote := "", "", "", SanitizeAuditNote(row.workNote)
		workingDir, worktree, gitBranch := "", "", ""
		if prevWS != nil {
			if prevWS.TaskID != "" && (prevWS.TaskID != row.id || row.taskID == "") {
				taskID = prevWS.TaskID
			}
			workingDir, worktree, gitBranch = prevWS.WorkingDir, prevWS.Worktree, prevWS.GitBranch
			if prevWS.WorkStage != "" {
				nextStage = prevWS.WorkStage
			}
			if prevWS.TerminationReason != "" {
				termReason = prevWS.TerminationReason
			}
			summary, remaining, verification = prevWS.Summary, prevWS.Remaining, prevWS.Verification
			if prevWS.WorkNote != "" {
				workNote = SanitizeAuditNote(prevWS.WorkNote)
			}
		}
		if nextStage == "" || nextStage == "RECEIVED" || nextStage == "INTERRUPTED" || nextStage == "ESCALATED" {
			nextStage = "IN_PROGRESS"
		}
		if prevWS != nil {
			resWS, err := tx.Exec(`UPDATE mail_work_state SET
				task_id=?,owner_member_id=?,owner_alias=?,owner_platform=?,owner_native=?,owner_epoch=?,
				working_dir=?,worktree=?,git_branch=?,work_stage=?,
				authorized_to='',authorized_by='',authorized_epoch=0,authorized_until=0,
				escalated_at=0,updated_at=?
				WHERE message_id=? AND project=? AND owner_epoch=?`,
				taskID, me.ID, me.Alias, me.Platform, me.Native, newEpoch,
				workingDir, worktree, gitBranch, nextStage,
				now, row.id, me.Project, prevEpoch)
			if err != nil {
				return Response{}, err
			}
			if n, _ := resWS.RowsAffected(); n != 1 {
				return Response{}, fmt.Errorf("session rotation conflict: owner_epoch changed concurrently for %s", row.id)
			}
		} else {
			if _, err := tx.Exec(`INSERT INTO mail_work_state(
				message_id,project,task_id,owner_member_id,owner_alias,owner_platform,owner_native,owner_epoch,
				working_dir,worktree,git_branch,work_stage,termination_reason,summary,remaining,verification,work_note,updated_at
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				row.id, me.Project, taskID, me.ID, me.Alias, me.Platform, me.Native, newEpoch,
				workingDir, worktree, gitBranch, nextStage, termReason, summary, remaining, verification, workNote, now); err != nil {
				return Response{}, err
			}
		}
		if _, err := tx.Exec(`INSERT INTO mail_ownership_history(
			message_id,project,from_member_id,from_alias,from_platform,to_member_id,to_alias,to_platform,owner_epoch,authorized_by,reason,created_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			row.id, me.Project, from.ID, from.Alias, from.Platform,
			me.ID, me.Alias, me.Platform, newEpoch, authorizedBy, reason, now); err != nil {
			return Response{}, err
		}
		if err := recordMailEventTx(tx, MailEvent{
			MessageID: row.id, Project: me.Project, From: from.Alias, To: me.Alias,
			Event: "TAKEOVER", FromState: row.state, ToState: "ACKED",
			WorkStage: nextStage, AnomalyKind: row.anomalyKind,
			DeliveryMethod: row.deliveryMethod, DeliveryFormat: row.deliveryFormat,
			BodyDigest: row.bodyDigest, DeliveryDigest: row.deliveryDigest,
			Note: fmt.Sprintf("session_rotate epoch=%d by=%s reason=%s", newEpoch, authorizedBy, reason), At: now,
		}); err != nil {
			return Response{}, err
		}
		bundle.Tasks = append(bundle.Tasks, SessionTakeoverTask{
			MessageID:         row.id,
			TaskID:            taskID,
			OriginalFrom:      row.senderAlias,
			MsgType:           row.msgType,
			State:             "ACKED",
			WorkStage:         nextStage,
			TerminationReason: termReason,
			AnomalyKind:       row.anomalyKind,
			OwnerEpoch:        newEpoch,
			WorkingDir:        workingDir,
			Worktree:          worktree,
			GitBranch:         gitBranch,
			BodyDigest:        row.bodyDigest,
			Text:              row.text,
			Scope:             row.scope,
			Acceptance:        row.acceptance,
			Summary:           summary,
			Remaining:         remaining,
			Verification:      verification,
			WorkNote:          workNote,
		})
		bundle.TransferredCount++
	}

	// Step 3: inherit role, group_id, task_tracker.
	newTracker := from.TaskTracker || meTaskTracker
	bundle.InheritedTaskTracker = newTracker
	if isUnassignedRole(me.Role) && !isUnassignedRole(from.Role) {
		if _, err := tx.Exec(`UPDATE members SET role=?,role_updated_at=?,group_id=?,task_tracker=? WHERE id=? AND project=?`,
			from.Role, now, from.GroupID, boolInt(newTracker), me.ID, me.Project); err != nil {
			return Response{}, err
		}
		bundle.AdoptedRole = true
		bundle.NewOwnerRole = from.Role
	} else {
		if _, err := tx.Exec(`UPDATE members SET group_id=?,task_tracker=? WHERE id=? AND project=?`,
			from.GroupID, boolInt(newTracker), me.ID, me.Project); err != nil {
			return Response{}, err
		}
		if !isUnassignedRole(from.Role) && !isUnassignedRole(me.Role) && me.Role != from.Role {
			warnings = append(warnings, fmt.Sprintf("Successor kept explicit role %q instead of predecessor role %q.", me.Role, from.Role))
		}
	}

	// Step 4: atomically transfer master / group lead with CAS.
	versionBumped := false
	if fromIsMaster {
		res, err := tx.Exec(`UPDATE projects SET main_id=?,version=version+1,main_epoch=main_epoch+1 WHERE id=? AND main_id=? AND version=?`,
			me.ID, me.Project, from.ID, projVersion)
		if err != nil {
			return Response{}, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return Response{}, groupErr("stale_version", "", "", "project master changed concurrently during rotation")
		}
		projVersion++
		versionBumped = true
		bundle.NewMainEpoch = pv.FromMainEpoch + 1
		bundle.MasterAlias = me.Alias
		if err := recordTaskMemberEventTx(tx, me.Project, me.ID, "MAIN_CHANGED", from.Alias+"->"+me.Alias, now); err != nil {
			return Response{}, err
		}
	}
	if pv.FromIsLead && from.GroupID != "" {
		var gVer int64
		if err := tx.QueryRow(`SELECT version FROM groups WHERE project=? AND group_id=? AND lead_member_id=?`, me.Project, from.GroupID, from.ID).Scan(&gVer); err != nil {
			return Response{}, groupErr("stale_version", from.GroupID, "", "group lead changed concurrently during rotation")
		}
		res, err := tx.Exec(`UPDATE groups SET lead_member_id=?,version=version+1,lead_epoch=lead_epoch+1 WHERE project=? AND group_id=? AND lead_member_id=? AND version=?`,
			me.ID, me.Project, from.GroupID, from.ID, gVer)
		if err != nil {
			return Response{}, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return Response{}, groupErr("stale_version", from.GroupID, "", "group lead changed concurrently during rotation")
		}
		bundle.NewLeadEpoch = pv.FromLeadEpoch + 1
		if err := recordTaskMemberEventTx(tx, me.Project, me.ID, "GROUP_LEAD_CHANGED", from.GroupID+":"+me.Alias, now); err != nil {
			return Response{}, err
		}
	}

	// Step 5: default migrate unsettled tasks with anti-self-review guard.
	if !r.NoMigrateTasks {
		type taskMove struct {
			taskID, ownerID, reviewerID string
			version                     int64
		}
		tRows, err := tx.Query(`SELECT task_id,owner_id,reviewer_id,version FROM tasks
			WHERE project=? AND state NOT IN ('DONE','CANCELLED') AND (owner_id=? OR reviewer_id=?)
			ORDER BY task_id ASC`, me.Project, from.ID, from.ID)
		if err != nil {
			return Response{}, err
		}
		var moves []taskMove
		for tRows.Next() {
			var tm taskMove
			if err := tRows.Scan(&tm.taskID, &tm.ownerID, &tm.reviewerID, &tm.version); err != nil {
				tRows.Close()
				return Response{}, err
			}
			moves = append(moves, tm)
		}
		if err := tRows.Err(); err != nil {
			tRows.Close()
			return Response{}, err
		}
		tRows.Close()
		for _, tm := range moves {
			newOwner := tm.ownerID
			newReviewer := tm.reviewerID
			if newOwner == from.ID {
				newOwner = me.ID
			}
			if newReviewer == from.ID {
				newReviewer = me.ID
			}
			detail := fmt.Sprintf("rotated %s->%s", from.Alias, me.Alias)
			if newOwner != "" && newOwner == newReviewer {
				newReviewer = ""
				detail += " (reviewer cleared to prevent self-review)"
				warnings = append(warnings, fmt.Sprintf("Task %s reviewer was cleared to prevent self-review; please assign an independent reviewer.", tm.taskID))
			}
			res, err := tx.Exec(`UPDATE tasks SET owner_id=?,reviewer_id=?,version=version+1,updated_by=?,updated_at=?
				WHERE project=? AND task_id=? AND version=?`,
				newOwner, newReviewer, me.ID, now, me.Project, tm.taskID, tm.version)
			if err != nil {
				return Response{}, err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return Response{}, groupErr("stale_version", "", "", fmt.Sprintf("task %s changed concurrently during rotation", tm.taskID))
			}
			if err := recordTaskEventTx(tx, me.Project, tm.taskID, me.ID, "TASK_UPDATED", detail, tm.version+1, now); err != nil {
				return Response{}, err
			}
			bundle.MigratedTaskIDs = append(bundle.MigratedTaskIDs, tm.taskID)
		}
	}

	// Step 6: atomically retire predecessor (including old master & old lead) and link successor.
	if !versionBumped {
		projVersion++
		if _, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=?`, me.Project); err != nil {
			return Response{}, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at,exit_kind,actor_id,version)
		VALUES(?,?,'LEFT',?,?,'SESSION_ROTATION',?,?)
		ON CONFLICT(member_id) DO UPDATE SET state='LEFT',ended_at=excluded.ended_at,exit_kind='SESSION_ROTATION',actor_id=excluded.actor_id,version=excluded.version`,
		from.ID, me.Project, now, now, me.ID, projVersion); err != nil {
		return Response{}, err
	}
	if _, err := tx.Exec(`UPDATE members SET native=?,peer='',task_tracker=0,rotated_to_member_id=? WHERE id=? AND project=?`,
		"retired:"+from.ID, me.ID, from.ID, me.Project); err != nil {
		return Response{}, err
	}
	bundle.PreviousOwnerRetired = true

	// Step 7: audit member event.
	if err := recordTaskMemberEventTx(tx, me.Project, me.ID, "SESSION_ROTATED", from.Alias+"->"+me.Alias, now); err != nil {
		return Response{}, err
	}
	if bundle.SkippedCount > 0 {
		warnings = append(warnings, fmt.Sprintf("%d UNKNOWN message(s) without preserved body remain on retired @%s; inspect via `team departures`.", bundle.SkippedCount, from.Alias))
	}
	bundle.Warning = strings.Join(warnings, " ")

	me.GroupID = from.GroupID
	me.TaskTracker = newTracker
	if bundle.AdoptedRole {
		me.Role = bundle.NewOwnerRole
	}
	if fromIsMaster {
		me.Main = true
	}
	return Response{
		Project:       me.Project,
		Name:          pv.ProjectName,
		State:         "ROTATED",
		MasterAlias:   bundle.MasterAlias,
		Self:          publicMember(me),
		FromNative:    from.Native,
		SessionRotate: bundle,
	}, nil
}
