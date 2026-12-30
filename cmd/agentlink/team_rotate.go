package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"agentlink/internal/team"
)

func (c *command) teamHandoffBrief(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team handoff-brief", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	goal := fs.String("goal", "", "current goal")
	decisions := fs.String("decisions", "", "locked decisions")
	inFlight := fs.String("in-flight", "", "in-flight items")
	pendingHuman := fs.String("pending-human", "", "items waiting for human confirmation")
	nextSteps := fs.String("next-steps", "", "immediate next steps for successor")
	platformFlag := fs.String("platform", "", "native platform when multiple identities are available")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: agentlink team handoff-brief --goal \"...\" [--decisions \"...\"] [--in-flight \"...\"] [--pending-human \"...\"] [--next-steps \"...\"]")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	if strings.TrimSpace(*platformFlag) != "" {
		req.Platform = strings.TrimSpace(*platformFlag)
	}
	req.Op = "handoff-brief"
	req.Goal = *goal
	req.Decisions = *decisions
	req.InFlight = *inFlight
	req.PendingHuman = *pendingHuman
	req.NextSteps = *nextSteps
	resp, err := teamCallCLI(ctx, home, req)
	if err != nil {
		return err
	}
	return json.NewEncoder(c.stdout).Encode(resp)
}

func (c *command) teamSessionRotate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team session-rotate", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	from := fs.String("from", "", "predecessor @alias to rotate from")
	noMigrate := fs.Bool("no-migrate-tasks", false, "do not migrate unsettled task ledger ownership")
	reason := fs.String("reason", "", "optional rotation reason")
	platformFlag := fs.String("platform", "", "native platform when multiple identities are available")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cleanFrom := strings.TrimPrefix(strings.TrimSpace(*from), "@")
	if fs.NArg() != 0 || cleanFrom == "" {
		return errors.New("usage: agentlink team session-rotate --from @<alias> [--no-migrate-tasks]")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	if strings.TrimSpace(*platformFlag) != "" {
		req.Platform = strings.TrimSpace(*platformFlag)
	}
	req.Op = "session-rotate"
	req.Target = "@" + cleanFrom
	req.NoMigrateTasks = *noMigrate
	req.Reason = *reason
	resp, err := teamCallCLI(ctx, home, req)
	if err != nil {
		return err
	}
	return json.NewEncoder(c.stdout).Encode(resp)
}

func buildDashboardHandoffBriefPrompt(_, project, alias string) string {
	return fmt.Sprintf(
		"用户准备对你执行「主动瘦身换班」（新会话故意不读旧日志，请精简落盘交接简报）。%s 请使用 $EXE 执行 team handoff-brief --goal '...' --decisions '...' --in-flight '...' --pending-human '...' --next-steps '...'（合计 <= 8 KiB，只写当前项目 %s / @%s 的关键上下文、已定决策、在途项和下一步，勿贴日志原文）。请务必顺带列出：① 核心台账/进度 .md 文件路径（如 ledger-*.md、PROGRESS.md、REPORT.md）；② 尚未推送远端或标记 parked 的本地 git 分支 / .worktrees 路径（提醒继任者勿误删）；③ 原生持续调度清单（如 Claude 的 /loop 周期与指令、Codex 的 goal 目标与退出条件、Antigravity 的 /schedule cron 与 /goal）：如有请写入 --next-steps，并在退出前先取消旧的常驻定时任务（如 IsDaemon=true 的 cron）以防双跑；若无则写「无」；④ 若准备跨机器交接，请先将未提交改动提交并推送到约定 Git 分支，在简报中写明分支名、commit 与仓库内关键文档相对路径（严禁传大日志或本机绝对路径）。落盘成功并回复「简报已存盘」后，请等待用户退出本会话。",
		promptLocalExeLockClause, project, alias,
	)
}

// buildDashboardClaudeRotatePrompt builds a quote-free initial prompt (no double
// quotes '"') for a newly launched Claude successor window so cleanInitialPromptArg
// preserves every character intact, explicitly stating the multi-turn boundary.
func buildDashboardClaudeRotatePrompt(_, project, fromAlias, groupID string) string {
	joinCmd := fmt.Sprintf("$EXE team join --project %s", project)
	if strings.TrimSpace(groupID) != "" {
		joinCmd += " --group " + strings.ToLower(strings.TrimSpace(groupID))
	}
	return fmt.Sprintf(
		"我授权你作为 @%s 的主动瘦身接班会话（故意不读取旧会话日志）。%s 请严格按两回合完成接班：第 1 回合运行 %s ；若返回 PENDING，立即结束本回合等待 AgentLink Channel 推送验证挑战。第 2 回合收到验证挑战后，执行 team verify 变为 READY，并在同一回合内紧接着立刻执行 $EXE team session-rotate --from @%s 完成过户并退役旧会话（不要停在 READY 等用户催）。成功后立即阅读返回的精简 handoff_brief 及其引用的本地台账 .md 文件（结合 groups、tasks 与未结消息无缝接续）；若 handoff_brief 中记录了原会话的 /loop、goal 或定时任务，接班后按本平台能力向用户确认后重建（不擅自开启未授权的后台常驻循环）。严禁读取旧会话大日志文件，也不要误删未确认的本地分支或 .worktrees 目录。最终只报 ROTATED 结果或真实错误。",
		fromAlias, promptLocalExeLockClauseNoDoubleQuote, joinCmd, fromAlias,
	)
}

func resolveRotateSessionName(ctx context.Context, home, project, alias, requested string) string {
	clean := cleanWindowTitle(requested)
	if clean != "" && !teamClaudeMetadataLaunchName.MatchString(clean) {
		return clean
	}
	projects, err := teamDashboardRead(ctx, filepath.Join(home, "team.db"))
	if err != nil {
		return ""
	}
	for _, p := range projects {
		if !strings.EqualFold(p.Project, project) {
			continue
		}
		for _, m := range p.Members {
			if strings.EqualFold(m.Alias, alias) && m.NameSource != "agy_role" {
				cand := cleanWindowTitle(m.SessionName)
				if cand != "" && !teamClaudeMetadataLaunchName.MatchString(cand) {
					return cand
				}
			}
		}
	}
	return ""
}

func buildDashboardDesktopRotatePrompt(_, project, fromAlias, fromPlatform, groupID, sessionName string) string {
	joinCmd := fmt.Sprintf("$EXE team join --project %s", project)
	if strings.TrimSpace(groupID) != "" {
		joinCmd += " --group " + strings.ToLower(strings.TrimSpace(groupID))
	}
	nameStep := ""
	if clean := cleanWindowTitle(sessionName); clean != "" && !teamClaudeMetadataLaunchName.MatchString(clean) {
		nameStep = fmt.Sprintf("（若是 Antigravity 接班会话，紧接着执行 $EXE team session-name --name %s 沿用原显示名，方便看板识别）", psSingleQuote(clean))
	}
	return fmt.Sprintf(
		"我授权你作为 @%s（原 %s）的主动瘦身接班会话（故意不读取旧会话日志）。%s 请按序执行：1) 先用 $EXE 查 team health（仅 service_compatible=false 或 executable_match=false 停止）；2) 执行 %s（Antigravity 根会话加 --verify-now），PENDING 期间按正常协议完成 verify 变为 READY；3) 变为 READY 后执行 $EXE team session-rotate --from @%s %s；4) 成功后立即阅读返回的精简 handoff_brief 及其引用的本地台账 .md 文件（结合 groups、tasks 与未结消息无缝接续）；若 handoff_brief 中记录了原会话的 /loop、goal 或定时任务，接班后按当前平台对应机制（Codex goal / Antigravity /schedule 或 /goal）向用户确认后重建，且勿在旧会话未停前双跑。严禁读取旧会话大日志文件，也不要误删未确认的本地分支或 .worktrees 目录。只报 ROTATED 结果或真实错误。",
		fromAlias, fromPlatform, promptLocalExeLockClause, joinCmd, fromAlias, nameStep,
	)
}

func handleDashboardSessionRotatePreview(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
		Alias   string `json:"alias"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || strings.TrimSpace(req.Alias) == "" || strings.ContainsAny(req.Alias, "\r\n\x00") {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	resp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:      "admin-session-rotate-preview",
		Project: strings.ToLower(req.Project),
		Target:  "@" + strings.TrimPrefix(strings.TrimSpace(req.Alias), "@"),
	})
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	if resp.SessionTakeoverPreview == nil {
		writeDashboardJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "UNSUPPORTED_SERVICE", "error": "当前后台服务版本过旧，请先重启 AgentLink 服务。"})
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"preview": resp.SessionTakeoverPreview,
	})
}

func handleDashboardSessionRotateNotifyBrief(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
		Alias   string `json:"alias"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	cleanAlias := strings.TrimPrefix(strings.TrimSpace(req.Alias), "@")
	if !uuidPattern.MatchString(req.Project) || cleanAlias == "" || strings.ContainsAny(cleanAlias, "\r\n\x00") {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	exePath := teamDashboardExePath()
	fallbackPrompt := buildDashboardHandoffBriefPrompt(exePath, strings.ToLower(req.Project), cleanAlias)
	snap, err := readTeamDashboardSnapshot(ctx, home, teamDashboardNow())
	if err != nil {
		writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "pushed": false, "reason": "snapshot_unavailable", "fallback_prompt": fallbackPrompt})
		return
	}
	var targetMember *team.DashboardMember
	for i := range snap.Projects {
		if strings.EqualFold(snap.Projects[i].Project, req.Project) {
			for j := range snap.Projects[i].Members {
				if strings.EqualFold(snap.Projects[i].Members[j].Alias, cleanAlias) {
					targetMember = &snap.Projects[i].Members[j]
					break
				}
			}
			break
		}
	}
	if targetMember == nil || targetMember.State != "READY" || targetMember.Handoff {
		writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "pushed": false, "reason": "member_not_ready", "fallback_prompt": fallbackPrompt})
		return
	}
	online := false
	if !team.IsKnownPlatform(targetMember.Platform) {
		online = false
	} else if targetMember.MachineID != "" {
		online = targetMember.State == "READY" && !targetMember.Handoff
	} else {
		switch strings.ToLower(targetMember.Platform) {
		case "claude":
			online = snap.PresenceOK && targetMember.SessionStatus == "CHANNEL"
		case "antigravity":
			online = snap.PresenceOK && (targetMember.SessionStatus == "IDLE" || targetMember.SessionStatus == "BUSY" || targetMember.SessionStatus == "DELIVERING")
		case "codex":
			online = targetMember.State == "READY" && !targetMember.Handoff
		default:
			online = false
		}
	}
	if !online {
		writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "pushed": false, "reason": "member_offline", "fallback_prompt": fallbackPrompt})
		return
	}
	resp, callErr := callTeamAdminOp(ctx, home, team.Request{
		Op:            "admin-group-notify",
		Project:       strings.ToLower(req.Project),
		MemberAliases: targetMember.Alias,
		Text:          fallbackPrompt,
	})
	if callErr != nil {
		writeDashboardJSON(w, http.StatusOK, map[string]any{
			"ok":              false,
			"pushed":          false,
			"reason":          "notify_failed",
			"error":           callErr.Error(),
			"fallback_prompt": fallbackPrompt,
		})
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"pushed":          len(resp.Messages) > 0,
		"fallback_prompt": fallbackPrompt,
	})
}

func dashboardRotatePrecheck(w http.ResponseWriter, r *http.Request, home, project, alias string, releaseAttemptedLease, requireDirAndScript bool) (*team.SessionTakeoverPreview, string, bool) {
	exePath := teamDashboardExePath()
	project = strings.ToLower(strings.TrimSpace(project))
	cleanAlias := strings.TrimPrefix(strings.TrimSpace(alias), "@")

	// P1-3: validate dir & Start-TeamClaude.ps1 BEFORE popping any desktop confirmation dialog or issuing a grant.
	preDir := ""
	if requireDirAndScript {
		if _, err := teamDashboardResolveStartScript(exePath); err != nil {
			writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": false, "code": "SCRIPT_MISSING", "error": err.Error()})
			return nil, "", false
		}
		ctxDir, cancelDir := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
		nativeByID, _ := readTeamDashboardNativeMembers(ctxDir, filepath.Join(home, "team.db"))
		cancelDir()
		var claudeIDs []string
		for _, item := range nativeByID {
			if strings.EqualFold(item.Project, project) && strings.EqualFold(item.Platform, "claude") {
				claudeIDs = append(claudeIDs, item.Native)
			}
		}
		d, _ := resolveProjectDefaultDir(home, project, claudeIDs)
		cleaned, ok := cleanOrdinaryLocalDir(d)
		if !ok {
			writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": false, "code": "DIR_REQUIRED", "error": "尚未记录该项目的本地目录，请先在项目设置中保存默认目录。"})
			return nil, "", false
		}
		preDir = cleaned
	}

	preCtx, cancelPre := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	pvResp, err := callTeamAdminOp(preCtx, home, team.Request{
		Op:      "admin-session-rotate-preview",
		Project: project,
		Target:  "@" + cleanAlias,
	})
	cancelPre()
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return nil, "", false
	}
	pv := pvResp.SessionTakeoverPreview
	if pv == nil {
		writeDashboardJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "UNSUPPORTED_SERVICE", "error": "当前后台服务版本过旧，请先重启 AgentLink 服务。"})
		return nil, "", false
	}
	if !pv.CanTakeover {
		if pv.BlockReason == "ACTIVE_DELIVERY_LEASE" && releaseAttemptedLease && pv.CanReleaseAttemptedLease {
			// User explicitly confirmed releasing ATTEMPTED lease.
		} else if pv.BlockReason == "ACTIVE_DELIVERY_LEASE" {
			msg := fmt.Sprintf("原会话 @%s 有 %d 条未到期投递租约（剩余约 %s），请稍候或确认原会话已停止后释放租约。", pv.FromAlias, pv.ActiveLeaseCount, formatTakeoverLeaseRemaining(pv.ActiveLeaseRemainingSeconds))
			writeDashboardJSON(w, http.StatusOK, dashboardTakeoverErrorJSON("ACTIVE_DELIVERY_LEASE", msg, pv))
			return nil, "", false
		} else {
			msg := fmt.Sprintf("暂不能瘦身换班 @%s（%s）。", pv.FromAlias, pv.BlockReason)
			if strings.HasPrefix(pv.BlockReason, "OWNER_STILL_RUNNING") {
				msg = fmt.Sprintf("原会话 @%s 仍在运行（%s），请先退出原会话后再接班。", pv.FromAlias, strings.TrimSpace(strings.TrimPrefix(pv.BlockReason, "OWNER_STILL_RUNNING:")))
			}
			writeDashboardJSON(w, http.StatusOK, dashboardTakeoverErrorJSON(pv.BlockReason, msg, nil))
			return nil, "", false
		}
	}
	if requireDirAndScript && preDir == "" {
		d := resolveDashboardTakeoverDir(r.Context(), home, project, pv)
		cleaned, ok := cleanOrdinaryLocalDir(d)
		if !ok {
			writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": false, "code": "DIR_REQUIRED", "error": "尚未记录该项目的本地目录，请先在项目设置中保存默认目录。"})
			return nil, "", false
		}
		preDir = cleaned
	}
	if pv.FromIsMaster {
		fromName := resolveProjectNameLookupCLI(r.Context(), home, project, []string{pv.FromAlias}, nil).alias(pv.FromAlias)
		fromLabel := formatConfirmMemberTargetWithName(pv.FromAlias, fromName)
		clearDashboardWriteDeadline(w)
		confirmErr := teamDashboardConfirmMainRotate(pv.ProjectName, fromLabel, pv.FromMainEpoch, 10, pv.UnsettledCount)
		restoreDashboardWriteDeadline(w)
		if confirmErr != nil {
			writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": false, "code": "CANCELLED", "error": "已取消总控瘦身换班确认。"})
			return nil, "", false
		}
	}
	return pv, preDir, true
}

func handleDashboardSessionRotateAuthorize(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project               string `json:"project"`
		Alias                 string `json:"alias"`
		ToAlias               string `json:"to_alias"`
		SessionName           string `json:"session_name"`
		ReleaseAttemptedLease bool   `json:"release_attempted_lease"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || strings.TrimSpace(req.Alias) == "" || strings.ContainsAny(req.Alias, "\r\n\x00") {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	pv, _, ok := dashboardRotatePrecheck(w, r, home, req.Project, req.Alias, req.ReleaseAttemptedLease, false)
	if !ok {
		return
	}
	postCtx, cancelPost := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancelPost()
	authResp, err := callTeamAdminOp(postCtx, home, team.Request{
		Op:                    "admin-session-rotate-authorize",
		Project:               strings.ToLower(req.Project),
		Target:                "@" + pv.FromAlias,
		ToAlias:               strings.TrimSpace(req.ToAlias),
		Reason:                "DASHBOARD_ROTATE",
		ReleaseAttemptedLease: req.ReleaseAttemptedLease,
	})
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	if authResp.SessionTakeoverPreview != nil {
		pv = authResp.SessionTakeoverPreview
	}
	exePath := teamDashboardExePath()
	reuseName := resolveRotateSessionName(postCtx, home, strings.ToLower(req.Project), pv.FromAlias, req.SessionName)
	prompt := buildDashboardDesktopRotatePrompt(exePath, strings.ToLower(req.Project), pv.FromAlias, pv.FromPlatform, pv.FromGroupID, reuseName)
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"prompt":       prompt,
		"from_alias":   pv.FromAlias,
		"group_id":     pv.FromGroupID,
		"session_name": reuseName,
		"expires_at":   pv.AuthorizedUntil,
		"is_master":    pv.FromIsMaster,
	})
}

func handleDashboardSessionRotateLaunchClaude(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project               string `json:"project"`
		Alias                 string `json:"alias"`
		SessionName           string `json:"session_name"`
		ReleaseAttemptedLease bool   `json:"release_attempted_lease"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || strings.TrimSpace(req.Alias) == "" || strings.ContainsAny(req.Alias, "\r\n\x00") {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	project := strings.ToLower(req.Project)
	pv, dir, ok := dashboardRotatePrecheck(w, r, home, project, req.Alias, req.ReleaseAttemptedLease, true)
	if !ok {
		return
	}
	postCtx, cancelPost := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancelPost()
	authResp, err := callTeamAdminOp(postCtx, home, team.Request{
		Op:                    "admin-session-rotate-authorize",
		Project:               project,
		Target:                "@" + pv.FromAlias,
		Reason:                "DASHBOARD_ROTATE_CLAUDE",
		ReleaseAttemptedLease: req.ReleaseAttemptedLease,
	})
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	if authResp.SessionTakeoverPreview != nil {
		pv = authResp.SessionTakeoverPreview
	}
	exePath := teamDashboardExePath()
	projName := pv.ProjectName
	if projName == "" {
		projName = lookupProjectName(postCtx, filepath.Join(home, "team.db"), project)
	}
	wsCfg := readTeamWorkspaceConfig(home)
	extraArgs := effectiveClaudeDefaultArgs(wsCfg, project)
	reuseName := resolveRotateSessionName(postCtx, home, project, pv.FromAlias, req.SessionName)
	display := reuseName
	if display == "" {
		display = cleanWindowTitle("接班 " + pv.FromAlias)
	}
	prompt := buildDashboardClaudeRotatePrompt(exePath, project, pv.FromAlias, pv.FromGroupID)
	if launchErr := teamDashboardLaunchClaude(home, exePath, project, projName, "", dir, display, reuseName, prompt, extraArgs, false); launchErr != nil {
		// P1-3: immediately roll back the open rotate grant when launching Claude fails.
		revCtx, cancelRev := context.WithTimeout(context.Background(), teamDashboardCheckTimeout)
		_, _ = callTeamAdminOp(revCtx, home, team.Request{
			Op:      "admin-session-rotate-revoke",
			Project: project,
			Target:  "@" + pv.FromAlias,
		})
		cancelRev()
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "LAUNCH_FAILED", "error": launchErr.Error()})
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"dir":          dir,
		"window_title": formatClaudeWindowTitle(projName, display),
		"session_name": reuseName,
		"prompt":       prompt,
		"from_alias":   pv.FromAlias,
		"group_id":     pv.FromGroupID,
		"expires_at":   pv.AuthorizedUntil,
		"is_master":    pv.FromIsMaster,
	})
}

// handleDashboardSessionRotateLocalPrompt generates a rotate handoff prompt
// using THIS machine's local agentlink.exe path for an already-authorized
// pending rotation grant on the center (participant-safe, no admin op).
func handleDashboardSessionRotateLocalPrompt(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project      string `json:"project"`
		Alias        string `json:"alias"`
		FromPlatform string `json:"from_platform"`
		GroupID      string `json:"group_id"`
		SessionName  string `json:"session_name"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	project := strings.ToLower(strings.TrimSpace(req.Project))
	cleanAlias := strings.TrimPrefix(strings.TrimSpace(req.Alias), "@")
	if !uuidPattern.MatchString(project) || cleanAlias == "" || strings.ContainsAny(cleanAlias, "\r\n\x00") {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	fromPlatform := strings.ToLower(strings.TrimSpace(req.FromPlatform))
	if fromPlatform == "" {
		fromPlatform = "claude"
	}
	exePath := teamDashboardExePath()
	prompt := buildDashboardDesktopRotatePrompt(exePath, project, cleanAlias, fromPlatform, strings.TrimSpace(req.GroupID), strings.TrimSpace(req.SessionName))
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"prompt":     prompt,
		"from_alias": cleanAlias,
		"group_id":   strings.TrimSpace(req.GroupID),
	})
}

// handleDashboardSessionRotateLocalLaunchClaude launches a local Claude window
// on THIS machine using an already-authorized rotation grant on the center.
func handleDashboardSessionRotateLocalLaunchClaude(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project     string `json:"project"`
		Alias       string `json:"alias"`
		ProjectName string `json:"project_name"`
		GroupID     string `json:"group_id"`
		SessionName string `json:"session_name"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	project := strings.ToLower(strings.TrimSpace(req.Project))
	cleanAlias := strings.TrimPrefix(strings.TrimSpace(req.Alias), "@")
	if !uuidPattern.MatchString(project) || cleanAlias == "" || strings.ContainsAny(cleanAlias, "\r\n\x00") {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	wsCfg := readTeamWorkspaceConfig(home)
	dir, _ := resolveProjectDefaultDirWithConfig(home, project, nil, wsCfg)
	if dir == "" {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "NO_DEFAULT_DIR", "error": "尚未设置本项目在本机的默认目录，请先设置一次目录后再启动 Claude 接班。"})
		return
	}
	exePath := teamDashboardExePath()
	projName := strings.TrimSpace(req.ProjectName)
	if projName == "" {
		projName = lookupProjectName(r.Context(), filepath.Join(home, "team.db"), project)
	}
	extraArgs := effectiveClaudeDefaultArgs(wsCfg, project)
	display := cleanWindowTitle(req.SessionName)
	if display == "" || teamClaudeMetadataLaunchName.MatchString(display) {
		display = cleanWindowTitle("接班 " + cleanAlias)
	}
	prompt := buildDashboardClaudeRotatePrompt(exePath, project, cleanAlias, strings.TrimSpace(req.GroupID))
	if launchErr := teamDashboardLaunchClaude(home, exePath, project, projName, "", dir, display, display, prompt, extraArgs, false); launchErr != nil {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "LAUNCH_FAILED", "error": launchErr.Error()})
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"dir":          dir,
		"window_title": formatClaudeWindowTitle(projName, display),
		"prompt":       prompt,
		"from_alias":   cleanAlias,
		"group_id":     strings.TrimSpace(req.GroupID),
	})
}
