package team

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

func (s *Store) remove(r Request, me Member) (Response, error) {
	allowed := Request{Op: r.Op, Project: r.Project, Platform: r.Platform, Native: r.Native, Secret: r.Secret, AdminSecret: r.AdminSecret, Target: r.Target, ID: r.ID, Limit: r.Limit}
	if r != allowed {
		return Response{}, errors.New("remove accepts only project, target, target ID, version and credentials")
	}
	if me.State != "READY" || !me.Main || !uuidNative.MatchString(me.Project) || r.Project != me.Project {
		return Response{}, errors.New("not authorized to remove members")
	}
	alias := strings.TrimPrefix(r.Target, "@")
	if r.Target != "@"+alias || !safeAlias.MatchString(alias) || alias == "master" {
		return Response{}, errors.New("remove requires an exact personal @address")
	}
	if (r.ID == "") != (r.Limit == 0) {
		return Response{}, errors.New("remove target ID and version must be supplied together")
	}
	if r.ID != "" && (!uuidNative.MatchString(r.ID) || r.AdminSecret == "") {
		return Response{}, errors.New("remove requires administrator approval and a target member UUID")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	version, err := currentVersion(tx, me.Project)
	if err != nil {
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, me.Project); err != nil {
		return Response{}, err
	}
	var target Member
	err = tx.QueryRow(`SELECT id,project,platform,native,alias,role,peer,state,role_updated_at FROM members WHERE project=? AND alias=?`, me.Project, alias).
		Scan(&target.ID, &target.Project, &target.Platform, &target.Native, &target.Alias, &target.Role, &target.Peer, &target.State, &target.RoleUpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Response{}, errors.New("target member not found")
	}
	if err != nil {
		return Response{}, err
	}
	mainID, err := readyCurrentMainIDTx(tx, me.Project)
	if err != nil || mainID != me.ID {
		return Response{}, errors.New("not authorized to remove members")
	}
	if target.ID == me.ID || target.ID == mainID {
		return Response{}, errors.New("cannot remove yourself or the current main")
	}
	exitState, err := lifecycleStateTx(tx, target.ID)
	if err != nil {
		return Response{}, err
	}
	if exitState == "LEFT" || exitState == "WITHDRAWN" || target.State != "READY" {
		return Response{}, errors.New("target member is not active")
	}
	if exitState == "HANDOFF" {
		target.State = "HANDOFF"
	}
	target.Main = target.ID == mainID
	counts, err := unsettledCounts(tx, target.Project, target.ID)
	if err != nil {
		return Response{}, err
	}
	now := time.Now().Unix()
	active, err := activeExitLeases(tx, target.Project, target.ID, now)
	if err != nil {
		return Response{}, err
	}
	counts["active_leases"] = active
	if r.ID == "" {
		hint := "预览不是移除确认。核对目标 UUID、未结收发与版本；正式移除仍需本人 Windows 明确确认，原消息保留且由当前主控跟进。"
		if active > 0 {
			hint = "目标存在未到期 CLAIMED/ATTEMPTED 租约，稍后重新预览；不要清空或改投原消息。"
		}
		return Response{Project: target.Project, Version: version, State: "PREVIEW", Target: target.ID, Self: publicMember(target), Counts: counts, RoleHint: hint}, nil
	}
	if r.ID != target.ID || int64(r.Limit) != version {
		return Response{}, errors.New("stale project version or target member ID")
	}
	if active > 0 {
		return Response{Project: target.Project, Version: version, State: "BLOCKED", Target: target.ID, Self: publicMember(target), Counts: counts, RoleHint: "未到期 CLAIMED/ATTEMPTED 租约阻塞移除；请稍后重新预览。"}, nil
	}
	return commitLeftExit(tx, target, version, counts, now, "REMOVE", me.ID, "REMOVED")
}

// AdminRemove lets the local machine administrator (holding main-admin.key and
// having approved via a native desktop dialog) preview or execute removal of an
// offline/legacy READY or HANDOFF member, or withdraw a stray PENDING member.
// All historical messages and handoff metadata are preserved.
func (s *Store) AdminRemove(project, memberID string, expectedVersion int64, preview bool) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !uuidNative.MatchString(project) || !uuidNative.MatchString(memberID) {
		return Response{}, errors.New("admin remove requires valid project and member UUIDs")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Response{}, err
	}
	defer tx.Rollback()
	var version int64
	var mainID string
	err = tx.QueryRow(`SELECT version,main_id FROM projects WHERE id=?`, project).Scan(&version, &mainID)
	if errors.Is(err, sql.ErrNoRows) {
		return Response{}, errors.New("project not found")
	}
	if err != nil {
		return Response{}, err
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return Response{}, err
	}
	var target Member
	err = tx.QueryRow(`SELECT id,project,platform,native,alias,role,peer,state,role_updated_at FROM members WHERE project=? AND id=?`, project, memberID).
		Scan(&target.ID, &target.Project, &target.Platform, &target.Native, &target.Alias, &target.Role, &target.Peer, &target.State, &target.RoleUpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Response{}, errors.New("target member not found")
	}
	if err != nil {
		return Response{}, err
	}
	if target.ID == mainID {
		return Response{}, errors.New("cannot remove the current main; transfer main first")
	}
	exitState, err := lifecycleStateTx(tx, target.ID)
	if err != nil {
		return Response{}, err
	}
	if exitState == "LEFT" || exitState == "WITHDRAWN" {
		return Response{}, errors.New("target member is not active")
	}
	if exitState == "HANDOFF" {
		target.State = "HANDOFF"
	}
	counts, err := unsettledCounts(tx, target.Project, target.ID)
	if err != nil {
		return Response{}, err
	}
	now := time.Now().Unix()
	active, err := activeExitLeases(tx, target.Project, target.ID, now)
	if err != nil {
		return Response{}, err
	}
	counts["active_leases"] = active
	if target.State == "PENDING" {
		if preview {
			return Response{
				Project:  project,
				Version:  version,
				State:    "PREVIEW",
				Target:   target.ID,
				Self:     publicMember(target),
				Counts:   counts,
				RoleHint: "未验证成员撤回预览；确认后将撤回该待验证登记，不删除任何消息。",
			}, nil
		}
		if expectedVersion != version {
			return Response{}, errors.New("stale project version or target member ID")
		}
		if _, err := tx.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at,exit_kind,actor_id,version) VALUES(?,?,'WITHDRAWN',?,?,'WITHDRAW','local-admin',?) ON CONFLICT(member_id) DO UPDATE SET state='WITHDRAWN',ended_at=excluded.ended_at,exit_kind='WITHDRAW',actor_id='local-admin',version=excluded.version`, target.ID, target.Project, now, now, version+1); err != nil {
			return Response{}, err
		}
		if _, err := tx.Exec(`UPDATE members SET native=?,peer='',task_tracker=0 WHERE id=? AND project=?`, "retired:"+target.ID, target.ID, target.Project); err != nil {
			return Response{}, err
		}
		result, err := tx.Exec(`UPDATE projects SET version=version+1 WHERE id=? AND version=?`, target.Project, version)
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
		if err := tx.Commit(); err != nil {
			return Response{}, err
		}
		delete(s.ensureChallenges(), target.ID)
		origPlatform, origNative := target.Platform, target.Native
		target.State = "WITHDRAWN"
		return Response{Project: project, Version: version + 1, State: "WITHDRAWN", Target: target.ID, Self: publicMember(target), Counts: counts, ExitPlatform: origPlatform, ExitNative: origNative}, nil
	}
	if preview {
		hint := "预览不是移除确认。核对成员、未结收发与版本；确认后将立即使旧身份失效，原消息和交接元数据全部保留，由当前主控跟进。"
		if active > 0 {
			hint = "目标存在未到期 CLAIMED/ATTEMPTED 租约，暂不能移出；请稍后重新预览，不要清空或改投原消息。"
		}
		return Response{Project: project, Version: version, State: "PREVIEW", Target: target.ID, Self: publicMember(target), Counts: counts, RoleHint: hint}, nil
	}
	if expectedVersion != version {
		return Response{}, errors.New("stale project version or target member ID")
	}
	if active > 0 {
		return Response{Project: project, Version: version, State: "BLOCKED", Target: target.ID, Self: publicMember(target), Counts: counts, RoleHint: "未到期 CLAIMED/ATTEMPTED 租约阻塞移除；请稍后重新预览。"}, nil
	}
	if _, err := readyCurrentMainIDTx(tx, project); err != nil {
		return Response{}, err
	}
	return commitLeftExit(tx, target, version, counts, now, "REMOVE", "local-admin", "REMOVED")
}
