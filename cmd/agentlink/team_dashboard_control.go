package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agentlink/internal/lan"
	"agentlink/internal/team"
)

const (
	teamDashboardAPIMaxBytes   = 64 << 10
	teamDashboardLanAPITimeout = 7 * time.Second
)

var teamDashboardRemoveTimeout = teamDashboardCheckTimeout

func clearDashboardWriteDeadline(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
}

func restoreDashboardWriteDeadline(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(8 * time.Second))
}

type teamDashboardProjectControl struct {
	DefaultDir        string   `json:"default_dir,omitempty"`
	DirSource         string   `json:"dir_source,omitempty"`
	ClaudeDefaultArgs []string `json:"claude_default_args,omitempty"`
}

type teamDashboardMemberControl struct {
	HasCredential      bool   `json:"has_credential,omitempty"`
	RunningLocal       bool   `json:"running_local,omitempty"`
	LocalPID           int    `json:"local_pid,omitempty"`
	AmbiguousLocal     bool   `json:"ambiguous_local,omitempty"`
	SavedDir           string `json:"saved_dir,omitempty"`
	DirSource          string `json:"dir_source,omitempty"`
	CanResume          bool   `json:"can_resume,omitempty"`
	CanAdminRemove     bool   `json:"can_admin_remove,omitempty"`
	AwaitingHuman       bool   `json:"awaiting_human,omitempty"`
	AwaitingHumanKind   string `json:"awaiting_human_kind,omitempty"`
	AwaitingHumanSince  int64  `json:"awaiting_human_since,omitempty"`
	SessionLogBytes     int64  `json:"session_log_bytes,omitempty"`
	RotationRecommended bool   `json:"rotation_recommended,omitempty"`
}

type teamDashboardControls struct {
	CanStartService   bool                                   `json:"can_start_service"`
	ExePath           string                                 `json:"exe_path,omitempty"`
	ClaudeDefaultArgs []string                               `json:"claude_default_args,omitempty"`
	Projects          map[string]teamDashboardProjectControl `json:"projects"`
	Members           map[string]teamDashboardMemberControl  `json:"members"`
}

type dashboardNativeMember struct {
	ID       string
	Project  string
	Platform string
	Native   string
	Alias    string
	State    string
	Main     bool
	Title    string
}

func readTeamDashboardNativeMembers(ctx context.Context, dbPath string) (map[string]dashboardNativeMember, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	p := filepath.ToSlash(filepath.Clean(absPath))
	u := url.URL{Scheme: "file"}
	if runtime.GOOS == "windows" && len(p) >= 3 && p[1] == ':' && p[2] == '/' {
		u.Path = "/" + p
	} else {
		u.Path = p
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(2500)")
	u.RawQuery = q.Encode()

	// Non-cancellable driver calls to avoid modernc.org/sqlite v1.34.5 zombie readers.
	bg := context.Background()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(bg, `PRAGMA query_only=ON`); err != nil {
		return nil, err
	}
	var hasExits bool
	_ = db.QueryRowContext(bg, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='member_exits')`).Scan(&hasExits)
	exitJoin := ""
	exitFilter := ""
	if hasExits {
		exitJoin = ` LEFT JOIN member_exits x ON x.member_id=m.id`
		exitFilter = ` AND (x.state IS NULL OR x.state='HANDOFF')`
	}
	rows, err := db.QueryContext(bg, `SELECT m.id,m.project,m.platform,m.native,m.alias,m.state,(m.id=p.main_id) FROM members m JOIN projects p ON p.id=m.project`+exitJoin+` WHERE m.native NOT LIKE 'retired:%'`+exitFilter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]dashboardNativeMember)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var item dashboardNativeMember
		if err := rows.Scan(&item.ID, &item.Project, &item.Platform, &item.Native, &item.Alias, &item.State, &item.Main); err != nil {
			return nil, err
		}
		out[item.ID] = item
	}
	return out, rows.Err()
}

func canStartExistingService(home string, snap teamDashboardSnapshot) bool {
	if snap.ServiceOK {
		return false
	}
	for _, issue := range snap.Issues {
		if issue == "SERVICE_INCOMPATIBLE" {
			return false
		}
	}
	for _, name := range []string{"team.db", teamMainAdminName} {
		info, err := os.Stat(filepath.Join(home, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false
		}
	}
	return true
}

func dashboardControlMemberKey(project, alias string) string {
	return strings.ToLower(project) + ":" + alias
}

func lookupDashboardNativeMemberByAlias(nativeByID map[string]dashboardNativeMember, project, alias string) (dashboardNativeMember, bool) {
	for _, item := range nativeByID {
		if strings.EqualFold(item.Project, project) && item.Alias == alias {
			return item, true
		}
	}
	return dashboardNativeMember{}, false
}

func buildTeamDashboardControls(ctx context.Context, home string, snap teamDashboardSnapshot) *teamDashboardControls {
	wsCfg := readTeamWorkspaceConfig(home)
	controls := &teamDashboardControls{
		CanStartService:   canStartExistingService(home, snap),
		ExePath:           teamDashboardExePath(),
		ClaudeDefaultArgs: wsCfg.ClaudeDefaultArgs,
		Projects:          map[string]teamDashboardProjectControl{},
		Members:           map[string]teamDashboardMemberControl{},
	}
	dbPath := filepath.Join(home, "team.db")
	nativeByID, err := readTeamDashboardNativeMembers(ctx, dbPath)
	if err != nil {
		nativeByID = map[string]dashboardNativeMember{}
	}
	claudeByProject := map[string][]string{}
	for _, item := range nativeByID {
		if strings.EqualFold(item.Platform, "claude") {
			claudeByProject[item.Project] = append(claudeByProject[item.Project], item.Native)
		}
	}
	logDeadline := time.Now().Add(500 * time.Millisecond)
	for _, proj := range snap.Projects {
		if ctx.Err() != nil {
			break
		}
		dir, src := resolveProjectDefaultDirWithConfig(home, proj.Project, claudeByProject[proj.Project], wsCfg)
		controls.Projects[proj.Project] = teamDashboardProjectControl{
			DefaultDir:        dir,
			DirSource:         src,
			ClaudeDefaultArgs: wsCfg.ProjectClaudeArgs[strings.ToLower(proj.Project)],
		}
		for _, member := range proj.Members {
			if ctx.Err() != nil {
				break
			}
			if strings.EqualFold(member.State, "OBSERVED") || member.ID == "" {
				continue
			}
			mc := teamDashboardMemberControl{
				CanAdminRemove: !member.Main && (member.State == "READY" || member.State == "PENDING" || member.Handoff),
			}
			if member.MachineID != "" {
				// Remote member lives on another machine; skip local filesystem/process probes.
				controls.Members[dashboardControlMemberKey(proj.Project, member.Alias)] = mc
				continue
			}
			if strings.EqualFold(member.Platform, "claude") {
				if native, ok := nativeByID[member.ID]; ok {
					credPath, credErr := teamCredentialPath(home, "claude", native.Native)
					if credErr == nil {
						if info, statErr := os.Lstat(credPath); statErr == nil && info.Mode().IsRegular() {
							mc.HasCredential = true
						}
					}
					local := teamDashboardInspectClaude(native.Native)
					mc.RunningLocal = local.Running
					mc.LocalPID = local.PID
					mc.AmbiguousLocal = local.Ambiguous
					savedDir, dirSrc := resolveClaudeSessionDirWithConfig(home, proj.Project, native.Native, wsCfg)
					mc.SavedDir = savedDir
					mc.DirSource = dirSrc
					channelOnline := member.SessionStatus == "CHANNEL"
					mc.CanResume = mc.HasCredential && !mc.RunningLocal && !mc.AmbiguousLocal && !channelOnline
				}
			}
			if native, ok := nativeByID[member.ID]; ok {
				switch strings.ToLower(native.Platform) {
				case "claude", "codex", "antigravity":
					claudeAlive := mc.RunningLocal || member.SessionStatus == "CHANNEL"
					hw := teamDashboardInspectHumanWait(native.Platform, native.Native, claudeAlive, time.Now())
					if hw.Waiting {
						mc.AwaitingHuman = true
						mc.AwaitingHumanKind = hw.Kind
						mc.AwaitingHumanSince = hw.Since
					}
					if time.Now().Before(logDeadline) {
						isActive := mc.RunningLocal || member.SessionStatus == "CHANNEL" || member.SessionStatus == "IDLE" || member.SessionStatus == "BUSY" || member.SessionStatus == "DELIVERING" || member.SessionStatus == "ACTIVE"
						if sz, ok := teamDashboardInspectLogBytes(native.Platform, native.Native, isActive, time.Now()); ok && sz > 0 {
							mc.SessionLogBytes = sz
							threshold := int64(25 << 20)
							if strings.EqualFold(native.Platform, "claude") {
								threshold = int64(40 << 20)
							}
							mc.RotationRecommended = sz >= threshold
						}
					}
				}
			}
			controls.Members[dashboardControlMemberKey(proj.Project, member.Alias)] = mc
		}
	}
	return controls
}

func teamDashboardExePath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return exe
}

func writeDashboardJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func decodeDashboardJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		writeDashboardJSON(w, http.StatusUnsupportedMediaType, map[string]any{"ok": false, "error": "content_type"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, teamDashboardAPIMaxBytes)
	defer r.Body.Close()
	data, err := io.ReadAll(r.Body)
	if err != nil {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_json"})
		return false
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_json"})
		return false
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_json"})
		return false
	}
	return true
}

func handleTeamDashboardAPI(w http.ResponseWriter, r *http.Request, apiPath, home string) {
	switch apiPath {
	case "service/start":
		handleDashboardServiceStart(w, r, home)
	case "project/settings":
		handleDashboardProjectSettings(w, r, home)
	case "claude/resume":
		handleDashboardClaudeResume(w, r, home)
	case "claude/new":
		handleDashboardClaudeNew(w, r, home)
	case "member/remove-preview":
		handleDashboardMemberRemovePreview(w, r, home)
	case "member/remove":
		handleDashboardMemberRemove(w, r, home)
	case "takeover/prepare":
		handleDashboardTakeoverPrepare(w, r, home)
	case "takeover/launch-claude":
		handleDashboardTakeoverLaunchClaude(w, r, home)
	case "lan/register", "lan/unregister", "lan/team-init", "lan/rotate-team-code", "lan/allowlist":
		writeDashboardJSON(w, http.StatusGone, map[string]any{"ok": false, "error": "新版已移除团队码（agt1:）、自动发现与白名单机制。请使用中心注册服务器设置与项目托管机生成的 agl1: 项目邀请码。"})
	case "lan/rename-machine":
		handleDashboardLanRenameMachine(w, r, home)
	case "lan/set-directory":
		handleDashboardLanSetDirectory(w, r, home)
	case "lan/share":
		handleDashboardLanShare(w, r, home)
	case "lan/revoke-invite":
		handleDashboardLanRevokeInvite(w, r, home)
	case "lan/revoke-machine":
		handleDashboardLanRevokeMachine(w, r, home)
	case "lan/unshare":
		handleDashboardLanUnshare(w, r, home)
	case "lan/attach":
		handleDashboardLanAttach(w, r, home)
	case "lan/detach":
		handleDashboardLanDetach(w, r, home)
	case "lan/backup":
		handleDashboardLanBackup(w, r, home)
	case "lan/migrate":
		handleDashboardLanMigrate(w, r, home)
	case "group/create":
		handleDashboardGroupCreate(w, r, home)
	case "group/update":
		handleDashboardGroupUpdate(w, r, home)
	case "group/delete":
		handleDashboardGroupDelete(w, r, home)
	case "group/disband":
		handleDashboardGroupDisband(w, r, home)
	case "group/set-lead":
		handleDashboardGroupSetLead(w, r, home)
	case "group/assign-member":
		handleDashboardGroupAssignMember(w, r, home)
	case "group/notify-sync":
		handleDashboardGroupNotifySync(w, r, home)
	case "mail/close-historical-unknown":
		handleDashboardCloseHistoricalUnknown(w, r, home)
	case "project/tier":
		handleDashboardProjectTier(w, r, home)
	case "session-rotate/preview":
		handleDashboardSessionRotatePreview(w, r, home)
	case "session-rotate/notify-brief":
		handleDashboardSessionRotateNotifyBrief(w, r, home)
	case "session-rotate/authorize":
		handleDashboardSessionRotateAuthorize(w, r, home)
	case "session-rotate/launch-claude":
		handleDashboardSessionRotateLaunchClaude(w, r, home)
	case "session-rotate/local-prompt":
		handleDashboardSessionRotateLocalPrompt(w, r, home)
	case "session-rotate/local-launch-claude":
		handleDashboardSessionRotateLocalLaunchClaude(w, r, home)
	default:
		http.NotFound(w, r)
	}
}

func handleDashboardServiceStart(w http.ResponseWriter, r *http.Request, home string) {
	var body struct{}
	if !decodeDashboardJSON(w, r, &body) {
		return
	}
	exePath := teamDashboardExePath()
	if exePath == "" {
		writeDashboardJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "exe_unavailable"})
		return
	}
	if err := teamDashboardStartService(home, exePath); err != nil {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func handleDashboardProjectSettings(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project           string   `json:"project"`
		DefaultDir        *string  `json:"default_dir,omitempty"`
		PickFolder        bool     `json:"pick_folder,omitempty"`
		ClaudeDefaultArgs []string `json:"claude_default_args,omitempty"`
		SetGlobalArgs     bool     `json:"set_global_args,omitempty"`
		SetProjectArgs    bool     `json:"set_project_args,omitempty"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	projectDir := ""
	if req.PickFolder {
		clearDashboardWriteDeadline(w)
		picked, err := teamDashboardPickDirectory("选择项目默认本地目录（保存后不再重复询问）")
		restoreDashboardWriteDeadline(w)
		if err != nil {
			writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if picked == "" {
			writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "cancelled": true})
			return
		}
		if err := setProjectWorkspace(home, req.Project, picked); err != nil {
			writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		projectDir = picked
	} else if req.DefaultDir != nil {
		if err := setProjectWorkspace(home, req.Project, *req.DefaultDir); err != nil {
			writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		projectDir, _ = cleanOrdinaryLocalDir(*req.DefaultDir)
	}
	if req.SetGlobalArgs {
		if err := setClaudeDefaultArgs(home, "", req.ClaudeDefaultArgs); err != nil {
			writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.SetProjectArgs {
		if err := setClaudeDefaultArgs(home, req.Project, req.ClaudeDefaultArgs); err != nil {
			writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "default_dir": projectDir})
}

func resolveRegisteredClaudeSessionName(home, nativeUUID, alias string) string {
	key := strings.ToLower(strings.TrimSpace(nativeUUID))
	if key != "" && uuidPattern.MatchString(key) {
		if titles := readTeamClaudeCustomTitles(map[string]struct{}{key: {}}); titles != nil {
			if name := cleanTeamSessionName(titles[key]); name != "" && !teamClaudeMetadataLaunchName.MatchString(name) {
				return name
			}
		}
		if name := cleanTeamSessionName(readTeamClaudeTitle(home, key)); name != "" && !teamClaudeMetadataLaunchName.MatchString(name) {
			return name
		}
	}
	if cleanAlias := cleanWindowTitle(alias); cleanAlias != "" && !teamClaudeMetadataLaunchName.MatchString(cleanAlias) {
		return cleanAlias
	}
	return ""
}

func handleDashboardClaudeResume(w http.ResponseWriter, r *http.Request, home string) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	defer func() { _ = rc.SetWriteDeadline(time.Now().Add(8 * time.Second)) }()
	var req struct {
		Project string   `json:"project"`
		Aliases []string `json:"aliases"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || len(req.Aliases) == 0 || len(req.Aliases) > 20 {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	nativeByID, err := readTeamDashboardNativeMembers(ctx, filepath.Join(home, "team.db"))
	if err != nil {
		writeDashboardJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "database_unavailable"})
		return
	}
	projName := lookupProjectName(ctx, filepath.Join(home, "team.db"), req.Project)
	wsCfg := readTeamWorkspaceConfig(home)
	extraArgs := effectiveClaudeDefaultArgs(wsCfg, req.Project)
	exePath := teamDashboardExePath()

	type itemResult struct {
		Alias   string `json:"alias"`
		OK      bool   `json:"ok"`
		Code    string `json:"code,omitempty"`
		Message string `json:"message,omitempty"`
		Dir     string `json:"dir,omitempty"`
		PID     int    `json:"pid,omitempty"`
	}
	results := make([]itemResult, 0, len(req.Aliases))
	launched := 0
	for _, alias := range req.Aliases {
		native, ok := lookupDashboardNativeMemberByAlias(nativeByID, req.Project, alias)
		if !ok || !strings.EqualFold(native.Platform, "claude") {
			results = append(results, itemResult{Alias: alias, Code: "NOT_FOUND", Message: "未找到该 Claude 会话记录。"})
			continue
		}
		res := itemResult{Alias: native.Alias}
		credPath, credErr := teamCredentialPath(home, "claude", native.Native)
		if credErr != nil {
			res.Code, res.Message = "NO_CREDENTIAL", "缺少本机身份文件，无法在本机恢复。"
			results = append(results, res)
			continue
		}
		if info, statErr := os.Lstat(credPath); statErr != nil || !info.Mode().IsRegular() {
			res.Code, res.Message = "NO_CREDENTIAL", "缺少本机身份文件，无法在本机恢复。"
			results = append(results, res)
			continue
		}
		local := teamDashboardInspectClaude(native.Native)
		if local.Ambiguous {
			res.Code, res.Message = "AMBIGUOUS_PROCESS", "发现多份或异常运行登记，请先检查原终端。"
			results = append(results, res)
			continue
		}
		if local.Running {
			res.Code, res.PID = "ALREADY_RUNNING", local.PID
			res.Message = fmt.Sprintf("原终端仍在运行（PID %d），请先在原窗口输入 /exit 退出后再一键恢复。", local.PID)
			results = append(results, res)
			continue
		}
		dir, _ := resolveClaudeSessionDir(home, req.Project, native.Native)
		if dir == "" {
			res.Code, res.Message = "DIR_REQUIRED", "尚未记录项目目录，请点击「首次设置项目目录」保存一次。"
			results = append(results, res)
			continue
		}
		if !claimClaudeLaunchSlot(native.Native, teamDashboardNow()) {
			res.Code, res.Message = "COOLDOWN", "刚刚已发起启动，请等待几秒后重试。"
			results = append(results, res)
			continue
		}
		if launched > 0 {
			time.Sleep(1500 * time.Millisecond)
		}
		sessionName := resolveRegisteredClaudeSessionName(home, native.Native, native.Alias)
		display := "@" + native.Alias
		if err := teamDashboardLaunchClaude(home, exePath, req.Project, projName, native.Native, dir, display, sessionName, "", extraArgs, true); err != nil {
			res.Code, res.Message = "LAUNCH_FAILED", err.Error()
			results = append(results, res)
			continue
		}
		launched++
		res.OK, res.Dir = true, dir
		results = append(results, res)
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": launched > 0, "launched": launched, "results": results})
}

func lookupDashboardGroupName(ctx context.Context, dbPath, projectID, groupID string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return "", false, err
	}
	p := filepath.ToSlash(filepath.Clean(absPath))
	u := url.URL{Scheme: "file"}
	if runtime.GOOS == "windows" && len(p) >= 3 && p[1] == ':' && p[2] == '/' {
		u.Path = "/" + p
	} else {
		u.Path = p
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(2500)")
	u.RawQuery = q.Encode()
	bg := context.Background()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return "", false, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(bg, `PRAGMA query_only=ON`); err != nil {
		return "", false, err
	}
	var hasGroups bool
	if err := db.QueryRowContext(bg, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='groups')`).Scan(&hasGroups); err != nil {
		return "", false, err
	}
	if !hasGroups {
		return "", false, nil
	}
	var name string
	err = db.QueryRowContext(bg, `SELECT name FROM groups WHERE project=? AND group_id=?`, projectID, groupID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return name, true, nil
}

func handleDashboardClaudeNew(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project     string `json:"project"`
		SessionName string `json:"session_name"`
		Role        string `json:"role"`
		GroupID     string `json:"group_id"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	groupID := strings.ToLower(strings.TrimSpace(req.GroupID))
	groupName := ""
	if groupID != "" {
		gn, ok, err := lookupDashboardGroupName(ctx, filepath.Join(home, "team.db"), req.Project, groupID)
		if err != nil {
			writeDashboardJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "database_unavailable"})
			return
		}
		if !ok {
			remoteFound := false
			if snap, sErr := readTeamDashboardSnapshot(ctx, home, teamDashboardNow()); sErr == nil {
				for _, p := range snap.Projects {
					if !strings.EqualFold(p.Project, req.Project) {
						continue
					}
					for _, g := range p.Groups {
						if strings.EqualFold(g.GroupID, groupID) {
							groupName = g.Name
							remoteFound = true
							break
						}
					}
					break
				}
			}
			if !remoteFound {
				writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "group_not_found", "error": fmt.Sprintf("目标二级组 @group:%s 不存在或已解散。", groupID)})
				return
			}
		} else {
			groupName = gn
		}
	}
	nativeByID, _ := readTeamDashboardNativeMembers(ctx, filepath.Join(home, "team.db"))
	var claudeIDs []string
	for _, item := range nativeByID {
		if strings.EqualFold(item.Project, req.Project) && strings.EqualFold(item.Platform, "claude") {
			claudeIDs = append(claudeIDs, item.Native)
		}
	}
	dir, _ := resolveProjectDefaultDir(home, req.Project, claudeIDs)
	if dir == "" {
		writeDashboardJSON(w, http.StatusOK, map[string]any{
			"ok":    false,
			"code":  "DIR_REQUIRED",
			"error": "尚未记录该项目的本地目录，请先设置一次默认目录（之后永久免选）。",
		})
		return
	}
	projName := lookupProjectName(ctx, filepath.Join(home, "team.db"), req.Project)
	wsCfg := readTeamWorkspaceConfig(home)
	extraArgs := effectiveClaudeDefaultArgs(wsCfg, req.Project)
	exePath := teamDashboardExePath()
	reqName := cleanWindowTitle(req.SessionName)
	display := reqName
	if display == "" {
		display = cleanWindowTitle(req.Role)
	}
	if display == "" {
		if groupName != "" {
			display = cleanWindowTitle(groupName + " 新会话")
		} else {
			display = "新会话"
		}
	}
	joinPrompt := buildDashboardGroupJoinPrompt(exePath, req.Project, req.Role, groupID)
	if err := teamDashboardLaunchClaude(home, exePath, req.Project, projName, "", dir, display, reqName, joinPrompt, extraArgs, false); err != nil {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	title := formatClaudeWindowTitle(projName, display)
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"dir":          dir,
		"window_title": title,
		"join_prompt":  joinPrompt,
		"group_id":     groupID,
	})
}

func writeDashboardGroupAdminError(w http.ResponseWriter, err error) {
	msg := err.Error()
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "team request was rejected") ||
		strings.Contains(lower, "unexpected administrator credential") ||
		strings.Contains(lower, "unknown group operation") ||
		strings.Contains(lower, "platform, native, and secret are required") {
		writeDashboardJSON(w, http.StatusOK, map[string]any{
			"ok":    false,
			"code":  "UNSUPPORTED_SERVICE",
			"error": "当前后台服务版本过旧，请先重启 AgentLink 服务。",
		})
		return
	}
	code := "GROUP_OP_FAILED"
	for _, c := range []string{
		"stale_version",
		"group_not_found",
		"group_already_exists",
		"group_not_empty",
		"group_lead_conflict",
		"group_lead_unavailable",
		"group_unauthorized",
		"group_invalid_field",
		"member_not_found",
		"target_not_ready",
	} {
		if strings.Contains(lower, c) {
			code = c
			break
		}
	}
	if code == "GROUP_OP_FAILED" && strings.Contains(lower, "directory changed") {
		code = "stale_version"
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":    false,
		"code":  code,
		"error": msg,
	})
}

func handleDashboardGroupCreate(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project       string   `json:"project"`
		GroupID       string   `json:"group_id"`
		Name          string   `json:"name"`
		Kind          string   `json:"kind"`
		Scope         string   `json:"scope"`
		LeadAlias     string   `json:"lead_alias"`
		MemberAliases []string `json:"member_aliases"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || strings.TrimSpace(req.Name) == "" {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	resp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:            "admin-group-create",
		Project:       strings.ToLower(req.Project),
		GroupID:       strings.TrimSpace(req.GroupID),
		GroupName:     req.Name,
		GroupKind:     req.Kind,
		GroupScope:    req.Scope,
		Target:        strings.TrimSpace(req.LeadAlias),
		MemberAliases: strings.Join(req.MemberAliases, ","),
	})
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "version": resp.Version, "group": resp.Group})
}

func handleDashboardGroupUpdate(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
		GroupID string `json:"group_id"`
		Name    string `json:"name"`
		Kind    string `json:"kind"`
		Scope   string `json:"scope"`
		Clear   bool   `json:"clear"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || strings.TrimSpace(req.GroupID) == "" {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	resp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:         "admin-group-update",
		Project:    strings.ToLower(req.Project),
		GroupID:    strings.TrimSpace(req.GroupID),
		GroupName:  req.Name,
		GroupKind:  req.Kind,
		GroupScope: req.Scope,
		Clear:      req.Clear,
	})
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "version": resp.Version, "group": resp.Group})
}

func handleDashboardGroupDelete(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
		GroupID string `json:"group_id"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || strings.TrimSpace(req.GroupID) == "" {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	resp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:      "admin-group-delete",
		Project: strings.ToLower(req.Project),
		GroupID: strings.TrimSpace(req.GroupID),
	})
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "version": resp.Version, "group_id": resp.GroupID})
}

func handleDashboardGroupDisband(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
		GroupID string `json:"group_id"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || strings.TrimSpace(req.GroupID) == "" {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	resp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:      "admin-group-disband",
		Project: strings.ToLower(req.Project),
		GroupID: strings.TrimSpace(req.GroupID),
	})
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "version": resp.Version, "group_id": resp.GroupID})
}

func handleDashboardGroupSetLead(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
		GroupID string `json:"group_id"`
		Alias   string `json:"alias"`
		Clear   bool   `json:"clear"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || strings.TrimSpace(req.GroupID) == "" || (!req.Clear && strings.TrimSpace(req.Alias) == "") {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	resp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:      "admin-group-set-lead",
		Project: strings.ToLower(req.Project),
		GroupID: strings.TrimSpace(req.GroupID),
		Target:  strings.TrimSpace(req.Alias),
		Clear:   req.Clear,
	})
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "version": resp.Version, "group": resp.Group})
}

func handleDashboardGroupAssignMember(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project             string   `json:"project"`
		Alias               string   `json:"alias"`
		Aliases             []string `json:"aliases"`
		GroupID             string   `json:"group_id"`
		ForceVacateLead     bool     `json:"force_vacate_lead"`
		ExpectedLeadGroupID string   `json:"expected_lead_group_id"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	single := strings.TrimSpace(req.Alias) != ""
	batch := len(req.Aliases) > 0
	if !uuidPattern.MatchString(req.Project) || single == batch {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	adminReq := team.Request{
		Op:                  "admin-group-assign-member",
		Project:             strings.ToLower(req.Project),
		GroupID:             strings.TrimSpace(req.GroupID),
		ForceVacateLead:     req.ForceVacateLead,
		ExpectedLeadGroupID: strings.TrimSpace(req.ExpectedLeadGroupID),
	}
	if single {
		adminReq.Target = strings.TrimSpace(req.Alias)
	} else {
		adminReq.MemberAliases = strings.Join(req.Aliases, ",")
	}
	resp, err := callTeamAdminOp(ctx, home, adminReq)
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "version": resp.Version, "group_id": resp.GroupID})
}

func handleDashboardProjectTier(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project          string `json:"project"`
		TierMode         string `json:"tier_mode"`
		CrossGroupPolicy string `json:"cross_group_policy"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.TierMode))
	if !uuidPattern.MatchString(req.Project) || (mode != "flat" && mode != "two_tier") {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	resp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:               "admin-project-tier",
		Project:          strings.ToLower(req.Project),
		TierMode:         mode,
		CrossGroupPolicy: strings.TrimSpace(req.CrossGroupPolicy),
	})
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"version":            resp.Version,
		"tier_mode":          resp.TierMode,
		"cross_group_policy": resp.CrossGroupPolicy,
	})
}

func callTeamAdminOp(ctx context.Context, home string, req team.Request) (team.Response, error) {
	adminKey, err := readToken(filepath.Join(home, teamMainAdminName))
	if err != nil {
		return team.Response{}, errors.New("无法读取本机管理凭据")
	}
	req.AdminSecret = adminKey
	return teamCallCLI(ctx, home, req)
}

func handleDashboardMemberRemovePreview(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
		Alias   string `json:"alias"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || req.Alias == "" || strings.ContainsAny(req.Alias, "\r\n\x00") {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	nativeByID, err := readTeamDashboardNativeMembers(ctx, filepath.Join(home, "team.db"))
	if err != nil {
		writeDashboardJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "database_unavailable"})
		return
	}
	native, ok := lookupDashboardNativeMemberByAlias(nativeByID, req.Project, req.Alias)
	if !ok {
		writeDashboardJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "未找到该成员记录。"})
		return
	}
	resp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:      "admin-remove-preview",
		Project: req.Project,
		ID:      native.ID,
	})
	if err != nil {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	sessionName := resolveProjectNameLookupCLI(ctx, home, req.Project, []string{resp.Self.Alias}, []string{native.ID}).target(native.ID, resp.Self.Alias)
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"project":      resp.Project,
		"version":      resp.Version,
		"state":        resp.State,
		"alias":        resp.Self.Alias,
		"session_name": sessionName,
		"platform":     resp.Self.Platform,
		"role":         resp.Self.Role,
		"pending":      resp.Self.State == "PENDING",
		"counts":       resp.Counts,
		"hint":         resp.RoleHint,
	})
}

func handleDashboardMemberRemove(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
		Alias   string `json:"alias"`
		Version int64  `json:"version"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) || req.Alias == "" || strings.ContainsAny(req.Alias, "\r\n\x00") || req.Version < 1 {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	preCtx, cancelPre := context.WithTimeout(r.Context(), teamDashboardRemoveTimeout)
	nativeByID, err := readTeamDashboardNativeMembers(preCtx, filepath.Join(home, "team.db"))
	if err != nil {
		cancelPre()
		writeDashboardJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "database_unavailable"})
		return
	}
	native, ok := lookupDashboardNativeMemberByAlias(nativeByID, req.Project, req.Alias)
	if !ok {
		cancelPre()
		writeDashboardJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "未找到该成员记录。"})
		return
	}
	preview, err := callTeamAdminOp(preCtx, home, team.Request{
		Op:      "admin-remove-preview",
		Project: req.Project,
		ID:      native.ID,
	})
	if err != nil {
		cancelPre()
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if preview.Version != req.Version {
		cancelPre()
		writeDashboardJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "名册版本已变化，请重新预览后再确认。"})
		return
	}
	if preview.Counts["active_leases"] > 0 {
		cancelPre()
		writeDashboardJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "目标存在未到期在途租约，暂不能移出；请稍后重试。"})
		return
	}
	projName := lookupProjectName(preCtx, filepath.Join(home, "team.db"), req.Project)
	sessionName := resolveProjectNameLookupCLI(preCtx, home, req.Project, []string{preview.Self.Alias}, []string{native.ID}).target(native.ID, preview.Self.Alias)
	confirmTarget := formatConfirmMemberTargetWithName(preview.Self.Alias, sessionName)
	cancelPre()
	clearDashboardWriteDeadline(w)
	confirmErr := teamDashboardConfirmAdminRemove(
		projName,
		confirmTarget,
		preview.Target,
		preview.Version,
		preview.Counts["incoming"],
		preview.Counts["outgoing"],
		preview.Self.State == "PENDING",
	)
	restoreDashboardWriteDeadline(w)
	if confirmErr != nil {
		writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": false, "cancelled": true, "error": "已取消移出操作。"})
		return
	}
	postCtx, cancelPost := context.WithTimeout(r.Context(), teamDashboardRemoveTimeout)
	defer cancelPost()
	resp, err := callTeamAdminOp(postCtx, home, team.Request{
		Op:      "admin-remove",
		Project: req.Project,
		ID:      native.ID,
		Limit:   int(req.Version),
	})
	if err != nil {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{"ok": true, "state": resp.State, "version": resp.Version})
}

func buildDashboardTakeoverPrompt(exePath, project, fromAlias, fromPlatform, fromRole, masterAlias, workDir, branch string, unsettledCount int, fromIsMaster bool) string {
	plat := fromPlatform
	if plat == "" {
		plat = "未知平台"
	}
	role := strings.TrimSpace(fromRole)
	if role == "" {
		role = "待分配"
	}
	masterNote := ""
	if fromIsMaster {
		masterNote = "注意：原会话是当前项目主控，接管任务后会保留其主控登记；请直接向用户汇报已接管完成，并询问是否需要将主控切换给本会话。"
	} else if masterAlias != "" {
		masterNote = fmt.Sprintf("完成后立即向主控 @%s 汇报接管结果（同机同 Agent 优先走原生通道，跨 Agent 用 & '%s' team send --project %s --target '@%s' --type update --text \"已接管 @%s...\"）；若遇阻碍或异常也请第一时间通知 @%s。", masterAlias, exePath, project, masterAlias, fromAlias, masterAlias)
	} else {
		masterNote = "当前项目暂无其他在线主控；完成后请直接向用户汇报接管结果与剩余待办。"
	}
	ctxParts := make([]string, 0, 2)
	if workDir != "" {
		ctxParts = append(ctxParts, "工作目录："+workDir)
	}
	if branch != "" {
		ctxParts = append(ctxParts, "分支："+branch)
	}
	ctxLine := ""
	if len(ctxParts) > 0 {
		ctxLine = "（" + strings.Join(ctxParts, "，") + "）"
	}
	return fmt.Sprintf(`我授权本会话接管项目 %s 中已停止的原会话 @%s（原平台 %s，职责：%s，未结消息 %d 条）%s。请按以下顺序自动完成，无需让人工输入命令行：
1) 身份核对与加入：先执行 & '%s' team whoami。若尚未作为 READY 成员加入项目 %s，直接执行 & '%s' team join --project %s（Antigravity 加 --verify-now，Codex/Claude 按标准验证流程完成）直至 READY。
2) 执行整会话接管：执行 & '%s' team takeover --project %s --from '@%s'（看板已预授 30 分钟单次接管授权，无弹窗；若提示授权过期，请通知主控 @%s 执行授权后重试一次）。
3) 读取原会话记忆与现场：仔细阅读返回的 session_takeover.tasks（含原文、Scope、Acceptance、检查点）、全部 memory_paths 以及 previous_session_log 最近对话记录（仅读取任务进展与项目上下文，保持各会话独立配置），并检查工作目录/worktree/分支、git status 与近期 git log。把「转来的未结消息」与「原会话记忆/日志里仍在推进的事项」合并成完整待办清单，确保全部任务都被接管无遗漏。
4) 通知主控：%s
5) 续做与消费纪律：从已有检查点继续未完成工作，关键阶段用 & '%s' team checkpoint --id <UUID> --stage IN_PROGRESS|SAVED|BLOCKED 记录进度；仅在任务完成或可靠保存现场后执行 team consume --id <UUID>。若原会话因 RESPONSE_BLOCKED 或 MODEL_REFUSAL 中断，禁止自动循环或原样重试。`,
		project, fromAlias, plat, role, unsettledCount, ctxLine,
		exePath, project, exePath, project,
		exePath, project, fromAlias, firstNonEmpty(masterAlias, "master"),
		masterNote,
		exePath,
	)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func formatTakeoverLeaseRemaining(sec int64) string {
	if sec <= 0 {
		return "1 秒"
	}
	if sec < 60 {
		return fmt.Sprintf("%d 秒", sec)
	}
	if sec%60 == 0 {
		return fmt.Sprintf("%d 分钟", sec/60)
	}
	return fmt.Sprintf("%d 分 %d 秒", sec/60, sec%60)
}

func dashboardTakeoverErrorJSON(code, errMsg string, blockPV *team.SessionTakeoverPreview) map[string]any {
	resp := map[string]any{
		"ok":    false,
		"code":  code,
		"error": errMsg,
	}
	if code == "ACTIVE_DELIVERY_LEASE" {
		var activeCount, attemptedCount, claimedCount int
		var remaining int64
		var canRelease bool
		if blockPV != nil {
			activeCount = blockPV.ActiveLeaseCount
			attemptedCount = blockPV.ActiveAttemptedLeaseCount
			claimedCount = blockPV.ActiveClaimedLeaseCount
			remaining = blockPV.ActiveLeaseRemainingSeconds
			canRelease = blockPV.CanReleaseAttemptedLease
		}
		resp["active_lease_count"] = activeCount
		resp["active_attempted_lease_count"] = attemptedCount
		resp["active_claimed_lease_count"] = claimedCount
		resp["lease_remaining_seconds"] = remaining
		resp["can_release_attempted_lease"] = canRelease
	}
	return resp
}

func resolveDashboardTakeoverDir(ctx context.Context, home, project string, pv *team.SessionTakeoverPreview) string {
	dir := ""
	if pv != nil {
		dir = firstNonEmpty(pv.Worktree, pv.WorkingDir)
	}
	if dir == "" {
		nativeByID, _ := readTeamDashboardNativeMembers(ctx, filepath.Join(home, "team.db"))
		var claudeIDs []string
		for _, item := range nativeByID {
			if strings.EqualFold(item.Project, project) && strings.EqualFold(item.Platform, "claude") {
				claudeIDs = append(claudeIDs, item.Native)
			}
		}
		dir, _ = resolveProjectDefaultDir(home, project, claudeIDs)
	}
	return dir
}

func prepareDashboardSessionTakeover(ctx context.Context, home, project, alias string, releaseAttemptedLease, requireDir bool) (*team.SessionTakeoverPreview, string, string, *team.SessionTakeoverPreview, string, string) {
	previewResp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:      "admin-session-takeover-preview",
		Project: project,
		Target:  "@" + strings.TrimPrefix(strings.TrimSpace(alias), "@"),
	})
	if err != nil {
		return nil, "", "", nil, "PREVIEW_FAILED", err.Error()
	}
	pv := previewResp.SessionTakeoverPreview
	if pv == nil {
		return nil, "", "", nil, "UNSUPPORTED_SERVICE", "当前本机 Team 服务版本尚不支持整会话接管，请先升级重启服务。"
	}
	if !pv.CanTakeover {
		fromName := resolveProjectNameLookupCLI(ctx, home, project, []string{pv.FromAlias}, nil).alias(pv.FromAlias)
		fromLabel := formatConfirmMemberTargetWithName(pv.FromAlias, fromName)
		if pv.BlockReason == "ACTIVE_DELIVERY_LEASE" && releaseAttemptedLease && pv.CanReleaseAttemptedLease {
			// User explicitly confirmed the predecessor has stopped; proceed to authorize with lease release.
		} else if pv.BlockReason == "ACTIVE_DELIVERY_LEASE" {
			var msg string
			if pv.CanReleaseAttemptedLease {
				msg = fmt.Sprintf("原会话 %s 有 %d 条已投递待签收的在途租约（剩余约 %s），原会话可能仍在处理刚送达的消息。请稍候，或在确认原会话已完全停止后释放租约并接管。", fromLabel, pv.ActiveAttemptedLeaseCount, formatTakeoverLeaseRemaining(pv.ActiveLeaseRemainingSeconds))
			} else {
				count := pv.ActiveClaimedLeaseCount
				if count <= 0 {
					count = pv.ActiveLeaseCount
				}
				msg = fmt.Sprintf("原会话 %s 正在执行投递调用（%d 条领取租约，剩余约 %s），请稍后重试。", fromLabel, count, formatTakeoverLeaseRemaining(pv.ActiveLeaseRemainingSeconds))
			}
			return nil, "", "", pv, "ACTIVE_DELIVERY_LEASE", msg
		} else {
			msg := fmt.Sprintf("暂不能接管 %s（%s）。", fromLabel, pv.BlockReason)
			if strings.HasPrefix(pv.BlockReason, "OWNER_STILL_RUNNING") {
				msg = fmt.Sprintf("原会话 %s 仍在运行（%s），请先关闭/退出原会话后再点接管。", fromLabel, strings.TrimSpace(strings.TrimPrefix(pv.BlockReason, "OWNER_STILL_RUNNING:")))
			}
			return nil, "", "", nil, pv.BlockReason, msg
		}
	}
	dir := resolveDashboardTakeoverDir(ctx, home, project, pv)
	if requireDir && dir == "" {
		return nil, "", "", nil, "DIR_REQUIRED", "尚未记录该项目的本地目录，请先点击上方「首次设置项目目录」保存一次（或先用「复制接管」粘贴到任意已打开会话）。"
	}
	authResp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:                    "admin-session-takeover-authorize",
		Project:               project,
		Target:                "@" + pv.FromAlias,
		Reason:                "DASHBOARD_TAKEOVER",
		ReleaseAttemptedLease: releaseAttemptedLease,
	})
	if err != nil {
		errText := err.Error()
		if strings.Contains(errText, "ACTIVE_DELIVERY_LEASE") {
			var blockPV *team.SessionTakeoverPreview
			if pv.BlockReason == "ACTIVE_DELIVERY_LEASE" {
				cp := *pv
				if releaseAttemptedLease {
					cp.CanReleaseAttemptedLease = false
				}
				blockPV = &cp
			}
			return nil, "", "", blockPV, "ACTIVE_DELIVERY_LEASE", fmt.Sprintf("原会话 @%s 存在未到期的在途投递租约，暂时无法接管：%s", pv.FromAlias, errText)
		}
		if strings.Contains(strings.ToLower(errText), "still running") || strings.Contains(errText, "OWNER_STILL_RUNNING") {
			return nil, "", "", nil, "OWNER_STILL_RUNNING", fmt.Sprintf("原会话 @%s 仍在运行，请先关闭/退出原会话后再接管（%s）。", pv.FromAlias, errText)
		}
		return nil, "", "", nil, "AUTHORIZE_FAILED", errText
	}
	if authResp.SessionTakeoverPreview != nil {
		pv = authResp.SessionTakeoverPreview
		if fresh := firstNonEmpty(pv.Worktree, pv.WorkingDir); fresh != "" {
			dir = fresh
		}
	}
	exePath := teamDashboardExePath()
	prompt := buildDashboardTakeoverPrompt(exePath, project, pv.FromAlias, pv.FromPlatform, pv.FromRole, pv.MasterAlias, dir, pv.GitBranch, pv.UnsettledCount, pv.FromIsMaster)
	return pv, dir, prompt, nil, "", ""
}

func handleDashboardTakeoverPrepare(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project               string `json:"project"`
		Alias                 string `json:"alias"`
		ReleaseAttemptedLease bool   `json:"release_attempted_lease"`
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
	pv, dir, prompt, blockPV, code, errMsg := prepareDashboardSessionTakeover(ctx, home, req.Project, req.Alias, req.ReleaseAttemptedLease, false)
	if pv == nil {
		writeDashboardJSON(w, http.StatusOK, dashboardTakeoverErrorJSON(code, errMsg, blockPV))
		return
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"prompt":          prompt,
		"from_alias":      pv.FromAlias,
		"from_platform":   pv.FromPlatform,
		"unsettled_count": pv.UnsettledCount,
		"working_dir":     dir,
		"git_branch":      pv.GitBranch,
		"expires_at":      pv.AuthorizedUntil,
	})
}

func handleDashboardTakeoverLaunchClaude(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project               string `json:"project"`
		Alias                 string `json:"alias"`
		ReleaseAttemptedLease bool   `json:"release_attempted_lease"`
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
	pv, dir, prompt, blockPV, code, errMsg := prepareDashboardSessionTakeover(ctx, home, req.Project, req.Alias, req.ReleaseAttemptedLease, true)
	if pv == nil {
		writeDashboardJSON(w, http.StatusOK, dashboardTakeoverErrorJSON(code, errMsg, blockPV))
		return
	}
	if dir == "" {
		writeDashboardJSON(w, http.StatusOK, map[string]any{
			"ok":    false,
			"code":  "DIR_REQUIRED",
			"error": "尚未记录该项目的本地目录，请先点击上方「首次设置项目目录」保存一次（或先用「复制接管」粘贴到任意已打开会话）。",
		})
		return
	}
	projName := lookupProjectName(ctx, filepath.Join(home, "team.db"), req.Project)
	wsCfg := readTeamWorkspaceConfig(home)
	extraArgs := effectiveClaudeDefaultArgs(wsCfg, req.Project)
	exePath := teamDashboardExePath()
	display := cleanWindowTitle("接管 @" + pv.FromAlias)
	if err := teamDashboardLaunchClaude(home, exePath, req.Project, projName, "", dir, display, "", prompt, extraArgs, false); err != nil {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	title := formatClaudeWindowTitle(projName, display)
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"dir":          dir,
		"window_title": title,
		"prompt":       prompt,
	})
}

func lookupProjectName(ctx context.Context, dbPath, projectID string) string {
	if err := ctx.Err(); err != nil {
		return projectID
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return projectID
	}
	p := filepath.ToSlash(filepath.Clean(absPath))
	u := url.URL{Scheme: "file"}
	if runtime.GOOS == "windows" && len(p) >= 3 && p[1] == ':' && p[2] == '/' {
		u.Path = "/" + p
	} else {
		u.Path = p
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(2500)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return projectID
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, _ = db.ExecContext(context.Background(), `PRAGMA query_only=ON`)
	var name string
	if err := db.QueryRowContext(context.Background(), `SELECT name FROM projects WHERE id=?`, projectID).Scan(&name); err != nil || name == "" {
		return projectID
	}
	return name
}

func buildDashboardGroupSyncNoticeText(proj team.DashboardProject, summary string) string {
	modeLabel := "扁平自由（flat）"
	if proj.TierMode == "two_tier" {
		modeLabel = "二级控制 / 按组汇报（two_tier）"
	}
	var b strings.Builder
	b.WriteString("[AgentLink 本机看板系统通知] ")
	b.WriteString("项目「")
	b.WriteString(proj.Name)
	b.WriteString("」分组已更新")
	if s := strings.TrimSpace(summary); s != "" {
		b.WriteString("：")
		b.WriteString(s)
	}
	b.WriteString("\n当前协作模式：")
	b.WriteString(modeLabel)
	if len(proj.Groups) > 0 {
		b.WriteString("\n当前二级组：")
		for i, g := range proj.Groups {
			if i > 0 {
				b.WriteString("；")
			}
			lead := "组长空缺"
			if g.LeadAlias != "" {
				lead = "组长 @" + g.LeadAlias
			}
			fmt.Fprintf(&b, "%s(@group:%s) %s %d人", g.Name, g.GroupID, lead, g.MemberCount)
		}
	} else {
		b.WriteString("\n当前无二级组（全员直属总控）")
	}
	b.WriteString("\n请按需运行 team whoami 与 team group list 核对最新结构（总控同步通知新任组长，组长承接本组任务），完成后直接 ack 并 consume 本通知，无需回复确认或重发旧任务。")
	return b.String()
}

func handleDashboardGroupNotifySync(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project  string   `json:"project"`
		Aliases  []string `json:"aliases"`
		GroupIDs []string `json:"group_ids"`
		Summary  string   `json:"summary"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	snap, err := readTeamDashboardSnapshot(ctx, home, teamDashboardNow())
	if err != nil {
		writeDashboardJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "无法读取当前团队快照"})
		return
	}
	var proj *team.DashboardProject
	for i := range snap.Projects {
		if strings.EqualFold(snap.Projects[i].Project, req.Project) {
			proj = &snap.Projects[i]
			break
		}
	}
	if proj == nil {
		writeDashboardJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "未找到项目"})
		return
	}
	memberByAlias := make(map[string]team.DashboardMember, len(proj.Members))
	var masterAlias string
	for _, m := range proj.Members {
		if strings.EqualFold(m.State, "OBSERVED") {
			continue
		}
		key := strings.ToLower(m.Alias)
		memberByAlias[key] = m
		if m.Main && m.State == "READY" && !m.Handoff {
			masterAlias = m.Alias
		}
	}
	want := make(map[string]bool)
	var ordered []string
	addTarget := func(alias string) {
		clean := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(alias), "@"))
		if clean == "" || want[clean] {
			return
		}
		m, ok := memberByAlias[clean]
		if !ok || m.State != "READY" || m.Handoff {
			return
		}
		want[clean] = true
		ordered = append(ordered, m.Alias)
	}
	if masterAlias != "" {
		addTarget(masterAlias)
	}
	for _, a := range req.Aliases {
		addTarget(a)
	}
	if len(req.GroupIDs) > 0 {
		gidSet := make(map[string]bool, len(req.GroupIDs))
		for _, gid := range req.GroupIDs {
			if c := strings.ToLower(strings.TrimSpace(gid)); c != "" {
				gidSet[c] = true
			}
		}
		for _, g := range proj.Groups {
			if gidSet[strings.ToLower(g.GroupID)] && g.LeadAlias != "" {
				addTarget(g.LeadAlias)
			}
		}
	} else if len(req.Aliases) == 0 {
		for _, g := range proj.Groups {
			if g.LeadAlias != "" {
				addTarget(g.LeadAlias)
			}
		}
	}
	onlineAliases := make([]string, 0, len(ordered))
	skippedOffline := make([]string, 0)
	for _, alias := range ordered {
		m := memberByAlias[strings.ToLower(alias)]
		online := false
		if m.MachineID != "" {
			online = m.State == "READY" && !m.Handoff
		} else {
			switch strings.ToLower(m.Platform) {
			case "claude":
				online = snap.PresenceOK && m.SessionStatus == "CHANNEL"
			case "antigravity":
				online = snap.PresenceOK && (m.SessionStatus == "IDLE" || m.SessionStatus == "BUSY" || m.SessionStatus == "DELIVERING")
			case "codex":
				online = m.State == "READY" && !m.Handoff
			}
		}
		if online {
			onlineAliases = append(onlineAliases, alias)
		} else {
			skippedOffline = append(skippedOffline, alias)
		}
	}
	pushed := make([]string, 0, len(onlineAliases))
	if len(onlineAliases) > 0 {
		text := buildDashboardGroupSyncNoticeText(*proj, req.Summary)
		resp, callErr := callTeamAdminOp(ctx, home, team.Request{
			Op:            "admin-group-notify",
			Project:       req.Project,
			MemberAliases: strings.Join(onlineAliases, ","),
			Text:          text,
		})
		if callErr != nil {
			writeDashboardGroupAdminError(w, callErr)
			return
		}
		for _, msg := range resp.Messages {
			pushed = append(pushed, msg.To)
		}
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"pushed":          pushed,
		"skipped_offline": skippedOffline,
	})
}

func handleDashboardCloseHistoricalUnknown(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
		Target  string `json:"target"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !uuidPattern.MatchString(req.Project) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	target := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(req.Target), "@"))
	if target != "" {
		for _, ch := range target {
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
				writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_target"})
				return
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), teamDashboardCheckTimeout)
	defer cancel()
	resp, err := callTeamAdminOp(ctx, home, team.Request{
		Op:      "admin-close-historical-unknown",
		Project: req.Project,
		Target:  target,
	})
	if err != nil {
		writeDashboardGroupAdminError(w, err)
		return
	}
	ids := make([]string, 0, len(resp.Messages))
	for _, m := range resp.Messages {
		ids = append(ids, m.ID)
	}
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"closed": len(ids),
		"ids":    ids,
	})
}

func validDashboardLanProjectID(project string) bool {
	p := strings.TrimSpace(project)
	if p == "" || len(p) > 128 {
		return false
	}
	if strings.ContainsAny(p, "/\\\r\n\x00") || strings.Contains(p, "..") {
		return false
	}
	return true
}

func callDashboardLanOpWithTimeout(w http.ResponseWriter, r *http.Request, home string, req lanLocalRequest, timeout time.Duration) (lanLocalResponse, bool) {
	if timeout <= 0 {
		timeout = teamDashboardLanAPITimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	resp, err := teamDashboardLanCall(ctx, home, req)
	if err != nil {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": teamLanFriendlyError(err)})
		return lanLocalResponse{}, false
	}
	if !resp.OK {
		rawErr := strings.TrimSpace(resp.Error)
		if rawErr == "" {
			resp.Error = "局域网操作失败，请稍后重试。"
		} else {
			resp.Error = teamLanFriendlyError(errors.New(rawErr))
		}
		writeDashboardJSON(w, http.StatusOK, resp)
		return resp, false
	}
	return resp, true
}

func callDashboardLanOp(w http.ResponseWriter, r *http.Request, home string, req lanLocalRequest) (lanLocalResponse, bool) {
	return callDashboardLanOpWithTimeout(w, r, home, req, teamDashboardLanAPITimeout)
}

func handleDashboardLanRegister(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Code        string `json:"code,omitempty"`
		FilePath    string `json:"file_path,omitempty"`
		FromPackage bool   `json:"from_package,omitempty"`
		Name        string `json:"name,omitempty"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	code := strings.TrimSpace(req.Code)
	filePath := strings.TrimSpace(req.FilePath)
	if code == "" && filePath == "" && !req.FromPackage {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:          "register",
		Code:        code,
		FilePath:    filePath,
		FromPackage: req.FromPackage,
		Name:        strings.TrimSpace(req.Name),
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanUnregister(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Force bool `json:"force"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{Op: "unregister", Force: req.Force})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanTeamInit(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Name         string `json:"name,omitempty"`
		DirectoryURL string `json:"directory_url,omitempty"`
		MachineName  string `json:"machine_name,omitempty"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:           "team-init",
		Name:         strings.TrimSpace(req.Name),
		DirectoryURL: strings.TrimSpace(req.DirectoryURL),
		MachineName:  strings.TrimSpace(req.MachineName),
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanRenameMachine(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Name string `json:"name,omitempty"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "机器名称不能为空。"})
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:          "rename-machine",
		Name:        name,
		MachineName: name,
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanSetDirectory(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		DirectoryURL string `json:"directory_url,omitempty"`
		FromPackage  bool   `json:"from_package,omitempty"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:           "set-directory",
		DirectoryURL: strings.TrimSpace(req.DirectoryURL),
		FromPackage:  req.FromPackage,
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanRevokeInvite(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !validDashboardLanProjectID(req.Project) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:      "revoke-invite",
		Project: strings.TrimSpace(req.Project),
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanRevokeMachine(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project   string `json:"project,omitempty"`
		MachineID string `json:"machine_id"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	mid := strings.ToLower(strings.TrimSpace(req.MachineID))
	if mid == "" {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_machine_id"})
		return
	}
	proj := strings.TrimSpace(req.Project)
	if proj != "" && !validDashboardLanProjectID(proj) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:        "revoke-machine",
		Project:   proj,
		MachineID: mid,
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanRotateTeamCode(w http.ResponseWriter, r *http.Request, home string) {
	var req struct{}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{Op: "rotate-team-code"})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanShare(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project     string `json:"project"`
		RotateToken bool   `json:"rotate_token,omitempty"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !validDashboardLanProjectID(req.Project) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:          "share",
		Project:     strings.TrimSpace(req.Project),
		RotateToken: req.RotateToken,
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanUnshare(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
		Force   bool   `json:"force,omitempty"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !validDashboardLanProjectID(req.Project) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:      "unshare",
		Project: strings.TrimSpace(req.Project),
		Force:   req.Force,
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanAllowlist(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project  string   `json:"project"`
		Machines []string `json:"machines"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !validDashboardLanProjectID(req.Project) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	machines := req.Machines
	if machines == nil {
		machines = []string{}
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:       "allowlist",
		Project:  strings.TrimSpace(req.Project),
		Machines: machines,
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanAttach(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Code     string `json:"code,omitempty"`
		FilePath string `json:"file_path,omitempty"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	code := strings.TrimSpace(req.Code)
	filePath := strings.TrimSpace(req.FilePath)
	if code == "" && filePath == "" {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_request"})
		return
	}
	if code == "" && filePath != "" {
		loaded, err := readTeamLanCodeFile(filePath)
		if err != nil {
			writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": teamLanFriendlyError(err)})
			return
		}
		code = loaded
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:       "attach",
		Code:     code,
		FilePath: filePath,
	})
	if !ok {
		return
	}
	type dashboardLanAttachResponse struct {
		lanLocalResponse
		Project    string `json:"project,omitempty"`
		JoinPrompt string `json:"join_prompt,omitempty"`
	}
	out := dashboardLanAttachResponse{lanLocalResponse: resp}
	projectID := ""
	if jc, err := lan.DecodeJoinCode(code); err == nil {
		projectID = strings.TrimSpace(jc.ProjectID)
	}
	if projectID == "" && len(resp.RemoteProjects) > 0 {
		projectID = strings.TrimSpace(resp.RemoteProjects[len(resp.RemoteProjects)-1].Project)
	}
	if projectID != "" {
		out.Project = projectID
		out.JoinPrompt = buildDashboardJoinPrompt(teamDashboardExePath(), projectID, "")
	}
	writeDashboardJSON(w, http.StatusOK, out)
}

func handleDashboardLanDetach(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !validDashboardLanProjectID(req.Project) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:      "detach",
		Project: strings.TrimSpace(req.Project),
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanBackup(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project   string `json:"project"`
		BackupOn  bool   `json:"backup_on,omitempty"`
		BackupNow bool   `json:"backup_now,omitempty"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !validDashboardLanProjectID(req.Project) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	resp, ok := callDashboardLanOp(w, r, home, lanLocalRequest{
		Op:        "backup",
		Project:   strings.TrimSpace(req.Project),
		BackupOn:  req.BackupOn,
		BackupNow: req.BackupNow,
	})
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}

func handleDashboardLanMigrate(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project string `json:"project"`
	}
	if !decodeDashboardJSON(w, r, &req) {
		return
	}
	if !validDashboardLanProjectID(req.Project) {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_project"})
		return
	}
	clearDashboardWriteDeadline(w)
	resp, ok := callDashboardLanOpWithTimeout(w, r, home, lanLocalRequest{
		Op:      "migrate",
		Project: strings.TrimSpace(req.Project),
	}, lanMigrateTimeout)
	restoreDashboardWriteDeadline(w)
	if !ok {
		return
	}
	writeDashboardJSON(w, http.StatusOK, resp)
}
