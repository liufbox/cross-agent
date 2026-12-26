package team

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const sessionTakeoverGrantTTLSeconds int64 = 1800

func hasActiveSessionTakeoverGrantTx(tx *sql.Tx, project, memberID string, now int64) (bool, error) {
	var exists bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM session_takeover_grants
		WHERE project=? AND from_member_id=? AND authorized_until>=?)`,
		project, memberID, now).Scan(&exists)
	return exists, err
}

func isUnassignedRole(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "", "default", "待分配", "未分配", "unassigned", "unset", "未设置", "未设置职责":
		return true
	}
	return false
}

func loadSessionTakeoverPreviewTx(tx *sql.Tx, project, rawFromAlias, callerID string, now int64) (*SessionTakeoverPreview, Member, bool, error) {
	fromAlias := strings.TrimPrefix(strings.TrimSpace(rawFromAlias), "@")
	if fromAlias == "" || !safeAlias.MatchString(fromAlias) {
		return nil, Member{}, false, errors.New("session takeover requires an exact --from @address")
	}
	var from Member
	var exitState string
	err := tx.QueryRow(`SELECT m.id,m.project,m.platform,m.native,m.alias,m.role,m.state,m.group_id,m.task_tracker,COALESCE(m.machine_id,''),COALESCE(m.machine_name,''),COALESCE(e.state,'')
		FROM members m LEFT JOIN member_exits e ON e.member_id=m.id
		WHERE m.project=? AND m.alias=? AND m.native NOT LIKE 'retired:%'
		AND COALESCE(e.state,'') NOT IN ('LEFT','WITHDRAWN')`,
		project, fromAlias).Scan(&from.ID, &from.Project, &from.Platform, &from.Native, &from.Alias, &from.Role, &from.State, &from.GroupID, &from.TaskTracker, &from.MachineID, &from.MachineName, &exitState)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, Member{}, false, fmt.Errorf("member @%s not found or already retired in project", fromAlias)
	}
	if err != nil {
		return nil, Member{}, false, err
	}
	if from.State != "READY" {
		return nil, Member{}, false, fmt.Errorf("member @%s is not READY (state=%s)", from.Alias, from.State)
	}
	effectiveState := from.State
	if exitState == "HANDOFF" {
		effectiveState = "HANDOFF"
	}

	var projName, mainID, masterAlias string
	var mainEpoch int64
	if err := tx.QueryRow(`SELECT p.name,p.main_id,COALESCE(mm.alias,''),p.main_epoch
		FROM projects p LEFT JOIN members mm ON mm.id=p.main_id AND mm.project=p.id
		WHERE p.id=?`, project).Scan(&projName, &mainID, &masterAlias, &mainEpoch); err != nil {
		return nil, Member{}, false, err
	}
	fromIsMaster := mainID != "" && mainID == from.ID

	var leadGroupID string
	var leadEpoch int64
	leadErr := tx.QueryRow(`SELECT group_id,lead_epoch FROM groups WHERE project=? AND lead_member_id=?`, project, from.ID).Scan(&leadGroupID, &leadEpoch)
	fromIsLead := leadErr == nil && leadGroupID != ""

	var briefUpdatedAt int64
	_ = tx.QueryRow(`SELECT updated_at FROM session_handoff_briefs WHERE project=? AND member_id=?`, project, from.ID).Scan(&briefUpdatedAt)
	var unsettledTaskCount int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM tasks WHERE project=? AND state NOT IN ('DONE','CANCELLED') AND (owner_id=? OR reviewer_id=?)`, project, from.ID, from.ID).Scan(&unsettledTaskCount)

	preview := &SessionTakeoverPreview{
		Project:               project,
		ProjectName:           projName,
		FromAlias:             from.Alias,
		FromPlatform:          from.Platform,
		FromState:             effectiveState,
		FromRole:              from.Role,
		FromIsMaster:          fromIsMaster,
		FromGroupID:           from.GroupID,
		FromIsLead:            fromIsLead,
		FromMainEpoch:         mainEpoch,
		FromLeadEpoch:         leadEpoch,
		HasHandoffBrief:       briefUpdatedAt > 0,
		HandoffBriefUpdatedAt: briefUpdatedAt,
		UnsettledTaskCount:    unsettledTaskCount,
		MasterAlias:           masterAlias,
		CanTakeover:           true,
	}

	rows, err := tx.Query(`SELECT x.id,COALESCE(NULLIF(NULLIF(w.task_id,''),x.id),NULLIF(x.task_id,''),x.id),COALESCE(a.alias,''),x.msg_type,x.state,
		COALESCE(NULLIF(w.work_stage,''),x.work_stage),
		COALESCE(NULLIF(w.termination_reason,''),NULLIF(x.anomaly_kind,''),x.unknown_reason),
		x.anomaly_kind,COALESCE(w.owner_epoch,1),
		COALESCE(w.working_dir,''),COALESCE(w.worktree,''),COALESCE(w.git_branch,''),
		x.digest,x.claim_until,COALESCE(w.updated_at,0)
		FROM mail_messages x
		LEFT JOIN members a ON a.id=x.sender_id AND a.project=x.project
		LEFT JOIN mail_work_state w ON w.message_id=x.id
		WHERE x.project=? AND x.target_id=? AND x.consumed_at=0 AND x.state NOT IN ('CONSUMED','CLOSED_UNKNOWN')
		ORDER BY x.seq ASC`, project, from.ID)
	if err != nil {
		return nil, Member{}, false, err
	}
	defer rows.Close()

	var latestCtxAt int64
	for rows.Next() {
		var task SessionTakeoverTask
		var claimUntil, wsUpdatedAt int64
		if err := rows.Scan(&task.MessageID, &task.TaskID, &task.OriginalFrom, &task.MsgType, &task.State,
			&task.WorkStage, &task.TerminationReason, &task.AnomalyKind, &task.OwnerEpoch,
			&task.WorkingDir, &task.Worktree, &task.GitBranch, &task.BodyDigest, &claimUntil, &wsUpdatedAt); err != nil {
			return nil, Member{}, false, err
		}
		if task.OwnerEpoch <= 0 {
			task.OwnerEpoch = 1
		}
		preview.UnsettledCount++
		switch task.State {
		case "ACKED":
			preview.AckedCount++
		case "QUEUED":
			preview.QueuedCount++
		case "UNKNOWN":
			preview.UnknownCount++
		case "CLAIMED", "ATTEMPTED":
			if claimUntil > now {
				preview.ActiveLeaseCount++
				if task.State == "CLAIMED" {
					preview.ActiveClaimedLeaseCount++
				} else {
					preview.ActiveAttemptedLeaseCount++
				}
				if claimUntil > preview.ActiveLeaseMaxUntil {
					preview.ActiveLeaseMaxUntil = claimUntil
				}
			}
		}
		if (task.WorkingDir != "" || task.Worktree != "" || task.GitBranch != "") && wsUpdatedAt >= latestCtxAt {
			latestCtxAt = wsUpdatedAt
			if task.WorkingDir != "" {
				preview.WorkingDir = task.WorkingDir
			}
			if task.Worktree != "" {
				preview.Worktree = task.Worktree
			}
			if task.GitBranch != "" {
				preview.GitBranch = task.GitBranch
			}
		}
		preview.Tasks = append(preview.Tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, Member{}, false, err
	}
	if preview.ActiveLeaseMaxUntil > now {
		preview.ActiveLeaseRemainingSeconds = preview.ActiveLeaseMaxUntil - now
	}

	var grantTo, grantMode string
	var grantUntil int64
	if err := tx.QueryRow(`SELECT to_member_id,authorized_until,COALESCE(mode,'takeover') FROM session_takeover_grants
		WHERE project=? AND from_member_id=? AND authorized_until>=?`, project, from.ID, now).Scan(&grantTo, &grantUntil, &grantMode); err == nil {
		preview.AuthorizedUntil = grantUntil
		preview.AuthorizedMode = grantMode
		if grantTo == "" {
			preview.AuthorizedToAlias = "(any READY member)"
		} else {
			var toAlias string
			_ = tx.QueryRow(`SELECT alias FROM members WHERE project=? AND id=?`, project, grantTo).Scan(&toAlias)
			preview.AuthorizedToAlias = toAlias
		}
	}

	switch {
	case callerID != "" && from.ID == callerID:
		preview.CanTakeover = false
		preview.BlockReason = "ALREADY_OWNER"
	case preview.ActiveLeaseCount > 0:
		preview.CanTakeover = false
		preview.BlockReason = "ACTIVE_DELIVERY_LEASE"
		preview.CanReleaseAttemptedLease = preview.ActiveClaimedLeaseCount == 0 && preview.ActiveAttemptedLeaseCount > 0
	}
	return preview, from, fromIsMaster, nil
}

func mailSessionTakeoverPreview(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	if me.State != "READY" {
		return Response{}, errors.New("session takeover preview requires a READY member")
	}
	pv, _, _, err := loadSessionTakeoverPreviewTx(tx, me.Project, r.Target, me.ID, now)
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

// AdminSessionTakeoverPreview returns a metadata-only preview of transferring
// an entire stopped session for the local dashboard.
func (s *Store) AdminSessionTakeoverPreview(project, fromAlias string) (Response, error) {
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

func mailSessionTakeoverAuthorize(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	if me.State != "READY" {
		return Response{}, errors.New("session takeover authorization requires the active READY master")
	}
	mainID, err := readyCurrentMainIDTx(tx, me.Project)
	if err != nil || mainID != me.ID {
		return Response{}, errors.New("only the current project master may authorize a session takeover")
	}
	fromRaw := r.Ref
	if strings.TrimSpace(fromRaw) == "" {
		fromRaw = r.Alias
	}
	toAlias := strings.TrimPrefix(strings.TrimSpace(r.Target), "@")
	if toAlias == "" || !safeAlias.MatchString(toAlias) || toAlias == "master" {
		return Response{}, errors.New("session takeover --authorize requires an exact target --to @address")
	}
	var target Member
	if err := tx.QueryRow(`SELECT id,project,platform,alias,state FROM members
		WHERE project=? AND alias=? AND state='READY' AND native NOT LIKE 'retired:%'
		AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=members.id AND x.state IN ('HANDOFF','LEFT','WITHDRAWN'))`,
		me.Project, toAlias).Scan(&target.ID, &target.Project, &target.Platform, &target.Alias, &target.State); err != nil {
		return Response{}, errors.New("target takeover member is not an active READY member")
	}
	pv, from, _, err := loadSessionTakeoverPreviewTx(tx, me.Project, fromRaw, target.ID, now)
	if err != nil {
		return Response{}, err
	}
	if !pv.CanTakeover {
		return Response{}, fmt.Errorf("session takeover cannot be authorized (%s)", pv.BlockReason)
	}
	if err := checkGrantModeConflictTx(tx, me.Project, from.ID, "takeover", now); err != nil {
		return Response{}, err
	}
	until := now + sessionTakeoverGrantTTLSeconds
	reason := SanitizeAuditNote(r.Reason)
	if _, err := tx.Exec(`INSERT INTO session_takeover_grants(project,from_member_id,to_member_id,authorized_by,authorized_until,reason,created_at,mode,expected_main_epoch,expected_lead_epoch)
		VALUES(?,?,?,?,?,?,?,'takeover',0,0)
		ON CONFLICT(project,from_member_id) DO UPDATE SET
			to_member_id=excluded.to_member_id,
			authorized_by=excluded.authorized_by,
			authorized_until=excluded.authorized_until,
			reason=excluded.reason,
			created_at=excluded.created_at,
			mode='takeover',
			expected_main_epoch=0,
			expected_lead_epoch=0`,
		me.Project, from.ID, target.ID, "@"+me.Alias, until, reason, now); err != nil {
		return Response{}, err
	}
	if err := recordTaskMemberEventTx(tx, me.Project, from.ID, "SESSION_TAKEOVER_AUTHORIZED", from.Alias+" -> "+target.Alias, now); err != nil {
		return Response{}, err
	}
	pv.AuthorizedToAlias = target.Alias
	pv.AuthorizedUntil = until
	return Response{
		Project:                pv.Project,
		Name:                   pv.ProjectName,
		State:                  "AUTHORIZED",
		MasterAlias:            pv.MasterAlias,
		SessionTakeoverPreview: pv,
	}, nil
}

// AdminSessionTakeoverAuthorize issues a single-use open grant (30m TTL) when
// the user clicks Copy Takeover Prompt or Launch Claude Takeover in Dashboard.
func (s *Store) AdminSessionTakeoverAuthorize(project, fromAlias, reason string) (Response, error) {
	return s.AdminSessionTakeoverAuthorizeWithOptions(project, fromAlias, reason, false)
}

// AdminSessionTakeoverAuthorizeWithOptions issues a single-use open grant (30m TTL)
// for a stopped session, optionally releasing active ATTEMPTED delivery leases
// to UNKNOWN (never QUEUED) when no CLAIMED leases remain.
func (s *Store) AdminSessionTakeoverAuthorizeWithOptions(project, fromAlias, reason string, releaseAttemptedLease bool) (Response, error) {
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
	pv, from, _, err := loadSessionTakeoverPreviewTx(tx, project, fromAlias, "", now)
	if err != nil {
		return Response{}, err
	}
	if !pv.CanTakeover && releaseAttemptedLease && pv.BlockReason == "ACTIVE_DELIVERY_LEASE" && pv.ActiveClaimedLeaseCount == 0 && pv.ActiveAttemptedLeaseCount > 0 {
		if err := releaseAttemptedLeasesTx(tx, project, from.ID, now, "dashboard_takeover_release_attempted_lease"); err != nil {
			return Response{}, err
		}
		pv, from, _, err = loadSessionTakeoverPreviewTx(tx, project, fromAlias, "", now)
		if err != nil {
			return Response{}, err
		}
		if !pv.CanTakeover {
			return Response{}, fmt.Errorf("session takeover cannot be authorized after lease release (%s)", pv.BlockReason)
		}
	}
	if !pv.CanTakeover {
		return Response{}, fmt.Errorf("session takeover cannot be authorized (%s)", pv.BlockReason)
	}
	if err := checkGrantModeConflictTx(tx, project, from.ID, "takeover", now); err != nil {
		return Response{}, err
	}
	until := now + sessionTakeoverGrantTTLSeconds
	cleanReason := SanitizeAuditNote(reason)
	if cleanReason == "" {
		cleanReason = "DASHBOARD_TAKEOVER"
	}
	if _, err := tx.Exec(`INSERT INTO session_takeover_grants(project,from_member_id,to_member_id,authorized_by,authorized_until,reason,created_at,mode,expected_main_epoch,expected_lead_epoch)
		VALUES(?,?,?,?,?,?,?,'takeover',0,0)
		ON CONFLICT(project,from_member_id) DO UPDATE SET
			to_member_id=excluded.to_member_id,
			authorized_by=excluded.authorized_by,
			authorized_until=excluded.authorized_until,
			reason=excluded.reason,
			created_at=excluded.created_at,
			mode='takeover',
			expected_main_epoch=0,
			expected_lead_epoch=0`,
		project, from.ID, "", "dashboard", until, cleanReason, now); err != nil {
		return Response{}, err
	}
	if err := recordTaskMemberEventTx(tx, project, from.ID, "SESSION_TAKEOVER_AUTHORIZED", from.Alias, now); err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	pv.AuthorizedToAlias = "(any READY member)"
	pv.AuthorizedUntil = until
	return Response{
		Project:                pv.Project,
		Name:                   pv.ProjectName,
		State:                  "AUTHORIZED",
		MasterAlias:            pv.MasterAlias,
		SessionTakeoverPreview: pv,
	}, nil
}

func mailSessionTakeoverExecute(tx *sql.Tx, r Request, me Member, now int64) (Response, error) {
	if me.State != "READY" {
		return Response{}, errors.New("session takeover requires a READY member")
	}
	if exitState, err := lifecycleStateTx(tx, me.ID); err != nil {
		return Response{}, err
	} else if exitState != "" {
		return Response{}, errors.New("session takeover requires an active member not in handoff or exit")
	}
	pv, from, fromIsMaster, err := loadSessionTakeoverPreviewTx(tx, me.Project, r.Target, me.ID, now)
	if err != nil {
		return Response{}, err
	}
	if !pv.CanTakeover {
		return Response{}, fmt.Errorf("session takeover blocked (%s)", pv.BlockReason)
	}

	authorizedBy := ""
	var grantTo, grantBy string
	var grantUntil int64
	grantErr := tx.QueryRow(`SELECT to_member_id,authorized_by,authorized_until FROM session_takeover_grants
		WHERE project=? AND from_member_id=? AND mode='takeover' AND authorized_until>=?`,
		me.Project, from.ID, now).Scan(&grantTo, &grantBy, &grantUntil)
	if grantErr == nil && (grantTo == "" || grantTo == me.ID) {
		res, delErr := tx.Exec(`DELETE FROM session_takeover_grants
			WHERE project=? AND from_member_id=? AND mode='takeover' AND authorized_until>=? AND (to_member_id='' OR to_member_id=?)`,
			me.Project, from.ID, now, me.ID)
		if delErr != nil {
			return Response{}, delErr
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return Response{}, errors.New("session takeover conflict: authorization grant was already used concurrently")
		}
		authorizedBy = grantBy
		if authorizedBy == "" {
			authorizedBy = "grant"
		}
	} else if r.AdminSecret != "" {
		authorizedBy = "local_admin"
	} else {
		if pv.MasterAlias != "" {
			return Response{}, fmt.Errorf("session takeover requires dashboard pre-authorization or master authorization; click 「复制接管」 in Dashboard or notify @%s to authorize: team takeover --project %s --from @%s --authorize --to @%s", pv.MasterAlias, me.Project, from.Alias, me.Alias)
		}
		return Response{}, errors.New("session takeover requires dashboard pre-authorization (click 「复制接管」 in Dashboard)")
	}

	reason := SanitizeAuditNote(r.Reason)
	if reason == "" {
		reason = "SESSION_TAKEOVER"
	}

	// Load all unsettled incoming messages for `from`.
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

	reqWD := cleanSingleLineField(r.WorkingDir, 512)
	reqWT := cleanSingleLineField(r.Worktree, 512)
	reqBR := cleanSingleLineField(r.GitBranch, 256)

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

	bundle := &SessionTakeoverBundle{
		Project:                me.Project,
		ProjectName:            pv.ProjectName,
		PreviousOwnerAlias:     from.Alias,
		PreviousOwnerPlatform:  from.Platform,
		PreviousOwnerRole:      from.Role,
		PreviousMachineName:    prevMachineName,
		PreviousOwnerWasMaster: fromIsMaster,
		NewOwnerAlias:          me.Alias,
		NewOwnerPlatform:       me.Platform,
		NewOwnerRole:           me.Role,
		NewMachineName:         newMachineName,
		CrossMachine:           crossMachine,
		AuthorizedBy:           authorizedBy,
		MasterAlias:            pv.MasterAlias,
		WorkingDir:             pv.WorkingDir,
		Worktree:               pv.Worktree,
		GitBranch:              pv.GitBranch,
	}
	if crossMachine {
		// Cross-machine takeover cannot read host-local paths/logs; clear them and attach a compact brief.
		bundle.WorkingDir = ""
		bundle.Worktree = ""
		if brief, bErr := loadOrSynthesizeHandoffBriefTx(tx, me.Project, from, now); bErr == nil {
			bundle.HandoffBrief = brief
		}
	} else {
		if bundle.WorkingDir == "" {
			bundle.WorkingDir = reqWD
		}
		if bundle.Worktree == "" {
			bundle.Worktree = reqWT
		}
	}
	if bundle.GitBranch == "" {
		bundle.GitBranch = reqBR
	}

	var safetyWarnings []string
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
			return Response{}, fmt.Errorf("session takeover conflict: message %s changed concurrently", row.id)
		}

		workingDir, worktree, gitBranch := reqWD, reqWT, reqBR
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
		if prevWS != nil {
			if prevWS.TaskID != "" && (prevWS.TaskID != row.id || row.taskID == "") {
				taskID = prevWS.TaskID
			}
			if prevWS.WorkingDir != "" {
				workingDir = prevWS.WorkingDir
			}
			if prevWS.Worktree != "" {
				worktree = prevWS.Worktree
			}
			if prevWS.GitBranch != "" {
				gitBranch = prevWS.GitBranch
			}
			if prevWS.WorkStage != "" {
				nextStage = prevWS.WorkStage
			}
			if prevWS.TerminationReason != "" {
				termReason = prevWS.TerminationReason
			}
			summary = prevWS.Summary
			remaining = prevWS.Remaining
			verification = prevWS.Verification
			if prevWS.WorkNote != "" {
				workNote = SanitizeAuditNote(prevWS.WorkNote)
			}
		}
		if nextStage == "" || nextStage == "RECEIVED" || nextStage == "INTERRUPTED" || nextStage == "ESCALATED" {
			nextStage = "IN_PROGRESS"
		}
		if workingDir != "" {
			bundle.WorkingDir = workingDir
		}
		if worktree != "" {
			bundle.Worktree = worktree
		}
		if gitBranch != "" {
			bundle.GitBranch = gitBranch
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
				return Response{}, fmt.Errorf("session takeover conflict: owner_epoch changed concurrently for %s", row.id)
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
			Note: fmt.Sprintf("session_takeover epoch=%d by=%s reason=%s", newEpoch, authorizedBy, reason), At: now,
		}); err != nil {
			return Response{}, err
		}

		taskWarning := ""
		if termReason == "RESPONSE_BLOCKED" || termReason == "MODEL_REFUSAL" {
			taskWarning = fmt.Sprintf("Previous session stopped due to %s. Do NOT auto-loop or retry unchanged prompts.", termReason)
			safetyWarnings = append(safetyWarnings, fmt.Sprintf("%s (%s)", row.id, termReason))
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
			Warning:           taskWarning,
		})
		bundle.TransferredCount++
	}

	// Inherit role when the successor does not yet have an explicit role.
	if isUnassignedRole(me.Role) && !isUnassignedRole(from.Role) {
		if _, err := tx.Exec(`UPDATE members SET role=?,role_updated_at=? WHERE id=? AND project=?`,
			from.Role, now, me.ID, me.Project); err != nil {
			return Response{}, err
		}
		bundle.AdoptedRole = true
		bundle.NewOwnerRole = from.Role
	}

	// Retire non-master predecessor so it cannot receive duplicate dispatches.
	var warnings []string
	if !fromIsMaster {
		ver, err := currentVersion(tx, me.Project)
		if err != nil {
			return Response{}, err
		}
		if _, err := tx.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at,exit_kind,actor_id,version)
			VALUES(?,?,'LEFT',?,?,'SESSION_TAKEOVER',?,?)
			ON CONFLICT(member_id) DO UPDATE SET state='LEFT',ended_at=excluded.ended_at,exit_kind='SESSION_TAKEOVER',actor_id=excluded.actor_id,version=excluded.version`,
			from.ID, me.Project, now, now, me.ID, ver+1); err != nil {
			return Response{}, err
		}
		if _, err := tx.Exec(`UPDATE members SET native=?,peer='',task_tracker=0 WHERE id=? AND project=?`,
			"retired:"+from.ID, from.ID, me.Project); err != nil {
			return Response{}, err
		}
		if _, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`,
			me.Project, ver); err != nil {
			return Response{}, err
		}
		if _, err := vacateGroupLeadTx(tx, me.Project, from.ID, from.Alias, now, ver+1); err != nil {
			return Response{}, err
		}
		bundle.PreviousOwnerRetired = true
	} else {
		warnings = append(warnings, fmt.Sprintf("@%s is the current project master and was kept registered; ask the user to switch master via Dashboard 「复制设为主控提示」 if needed.", from.Alias))
	}
	if len(safetyWarnings) > 0 {
		warnings = append(warnings, "Safety-restricted interruption recorded on: "+strings.Join(safetyWarnings, ", ")+". Do NOT auto-loop or retry unchanged prompts.")
	}
	if unsettledTasks, tErr := memberUnsettledTaskIDsTx(tx, me.Project, from.ID); tErr != nil {
		return Response{}, tErr
	} else if len(unsettledTasks) > 0 {
		bundle.UnsettledTaskIDs = unsettledTasks
		warnings = append(warnings, fmt.Sprintf("@%s still owns unsettled task ledger item(s): %s. Task ownership is NOT auto-transferred; notify @master to reassign via `team task update --id <TASK_ID> --owner @%s`.", from.Alias, strings.Join(unsettledTasks, ", "), me.Alias))
	}
	if bundle.SkippedCount > 0 {
		warnings = append(warnings, fmt.Sprintf("%d UNKNOWN message(s) without preserved body were left untouched on @%s.", bundle.SkippedCount, from.Alias))
	}
	if bundle.CrossMachine {
		warnings = append(warnings, fmt.Sprintf("本次为跨机交接（%s → %s），旧机本地日志不可访问；请以 handoff_brief、任务账本、未结消息及 Git 分支现场为准。", bundle.PreviousMachineName, bundle.NewMachineName))
	}
	bundle.Warning = strings.Join(warnings, " ")

	if err := recordTaskMemberEventTx(tx, me.Project, me.ID, "SESSION_TAKEOVER", from.Alias+" -> "+me.Alias, now); err != nil {
		return Response{}, err
	}
	return Response{
		Project:         me.Project,
		Name:            pv.ProjectName,
		State:           "ACKED",
		MasterAlias:     pv.MasterAlias,
		Self:            publicMember(me),
		FromNative:      from.Native,
		SessionTakeover: bundle,
	}, nil
}
