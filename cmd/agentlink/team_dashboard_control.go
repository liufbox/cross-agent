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

	"agentlink/internal/team"
)

const teamDashboardAPIMaxBytes = 64 << 10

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
	HasCredential  bool   `json:"has_credential,omitempty"`
	RunningLocal   bool   `json:"running_local,omitempty"`
	LocalPID       int    `json:"local_pid,omitempty"`
	AmbiguousLocal bool   `json:"ambiguous_local,omitempty"`
	SavedDir       string `json:"saved_dir,omitempty"`
	DirSource      string `json:"dir_source,omitempty"`
	CanResume      bool   `json:"can_resume,omitempty"`
	CanAdminRemove bool   `json:"can_admin_remove,omitempty"`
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
	for _, proj := range snap.Projects {
		dir, src := resolveProjectDefaultDir(home, proj.Project, claudeByProject[proj.Project])
		controls.Projects[proj.Project] = teamDashboardProjectControl{
			DefaultDir:        dir,
			DirSource:         src,
			ClaudeDefaultArgs: wsCfg.ProjectClaudeArgs[strings.ToLower(proj.Project)],
		}
		for _, member := range proj.Members {
			if strings.EqualFold(member.State, "OBSERVED") || member.ID == "" {
				continue
			}
			mc := teamDashboardMemberControl{
				CanAdminRemove: !member.Main && (member.State == "READY" || member.State == "PENDING" || member.Handoff),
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
					savedDir, dirSrc := resolveClaudeSessionDir(home, proj.Project, native.Native)
					mc.SavedDir = savedDir
					mc.DirSource = dirSrc
					channelOnline := member.SessionStatus == "CHANNEL"
					mc.CanResume = mc.HasCredential && !mc.RunningLocal && !mc.AmbiguousLocal && !channelOnline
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

func handleDashboardClaudeNew(w http.ResponseWriter, r *http.Request, home string) {
	var req struct {
		Project     string `json:"project"`
		SessionName string `json:"session_name"`
		Role        string `json:"role"`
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
		display = "新会话"
	}
	joinPrompt := buildDashboardJoinPrompt(exePath, req.Project, req.Role)
	if err := teamDashboardLaunchClaude(home, exePath, req.Project, projName, "", dir, display, reqName, joinPrompt, extraArgs, false); err != nil {
		writeDashboardJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	title := strings.TrimSpace("AgentLink · " + projName + " · " + display)
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"dir":          dir,
		"window_title": title,
		"join_prompt":  joinPrompt,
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
	writeDashboardJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"project":  resp.Project,
		"version":  resp.Version,
		"state":    resp.State,
		"alias":    resp.Self.Alias,
		"platform": resp.Self.Platform,
		"role":     resp.Self.Role,
		"pending":  resp.Self.State == "PENDING",
		"counts":   resp.Counts,
		"hint":     resp.RoleHint,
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
	cancelPre()
	clearDashboardWriteDeadline(w)
	confirmErr := teamDashboardConfirmAdminRemove(
		projName,
		preview.Self.Alias,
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
