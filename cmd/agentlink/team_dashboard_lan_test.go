package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"agentlink/internal/lan"
	"agentlink/internal/team"
)

func TestTeamDashboardPureLocalSnapshotAndRemoteAppend(t *testing.T) {
	oldProbe := teamMonitorProbeService
	oldLanCall := teamDashboardLanCall
	oldNow := teamDashboardNow
	t.Cleanup(func() {
		teamMonitorProbeService = oldProbe
		teamDashboardLanCall = oldLanCall
		teamDashboardNow = oldNow
	})
	now := time.Unix(1_900_000_000, 0)
	teamDashboardNow = func() time.Time { return now }

	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	createResp, err := s.Do(team.Request{
		Op:       "create",
		Project:  "LocalProj",
		Platform: "codex",
		Native:   "11111111-1111-4111-8111-111111111111",
		Secret:   "local-secret-value",
		Alias:    "lead",
		Role:     "lead",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Do(team.Request{
		Op:        "verify",
		Platform:  "codex",
		Native:    "11111111-1111-4111-8111-111111111111",
		Secret:    "local-secret-value",
		Challenge: createResp.Challenge,
	})
	_ = s.Close()

	// 1. Pure-local snapshot: ServiceOK=true, LAN.Registered=false, zero identity files created.
	var lanCalls int
	teamMonitorProbeService = func(context.Context, string) error { return nil }
	teamDashboardLanCall = func(ctx context.Context, gotHome string, req lanLocalRequest) (lanLocalResponse, error) {
		lanCalls++
		if req.Op != "status" {
			t.Fatalf("expected status op during snapshot, got %q", req.Op)
		}
		return lanLocalResponse{
			OK:                 true,
			Registered:         false,
			LanProtocolVersion: lanProtocolVersion,
		}, nil
	}

	snap, err := readTeamDashboardSnapshot(context.Background(), home, now)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.ServiceOK {
		t.Fatal("expected ServiceOK=true")
	}
	if lanCalls != 1 {
		t.Fatalf("expected 1 lan status call, got %d", lanCalls)
	}
	if snap.LAN == nil || snap.LAN.Registered {
		t.Fatalf("expected pure-local LAN snapshot (registered=false), got %+v", snap.LAN)
	}
	if len(snap.Projects) != 1 {
		t.Fatalf("expected 1 local project, got %d", len(snap.Projects))
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		lower := strings.ToLower(e.Name())
		if strings.Contains(lower, "identity") || strings.Contains(lower, "lan-key") {
			t.Fatalf("pure-local snapshot created unexpected identity file: %s", e.Name())
		}
	}

	// 2. RemoteProjects appends new remote project without modifying local project or duplicating it.
	localBefore := snap.Projects[0]
	remoteProjID := "99999999-9999-4999-8999-999999999999"
	offlineProjID := "88888888-8888-4888-8888-888888888888"
	teamDashboardLanCall = func(ctx context.Context, gotHome string, req lanLocalRequest) (lanLocalResponse, error) {
		return lanLocalResponse{
			OK:                 true,
			Registered:         true,
			MachineID:          "abcdef0123456789abcdef01",
			MachineName:        "DevBox",
			LanProtocolVersion: lanProtocolVersion,
			RemoteProjects: []team.RemoteProject{
				{Project: createResp.Project, Name: "ShouldNotOverride", LanEpoch: 99},
				{Project: remoteProjID, Name: "RemoteAlpha", LanEpoch: 3, State: "ATTACHED", LastConnectedAt: now.Unix()},
				{Project: offlineProjID, Name: "RemoteBeta", LanEpoch: 2, State: "ATTACHED", LastConnectedAt: now.Unix() - 120, LastError: "dial tcp 10.0.0.9:46172: connectex: connection refused"},
			},
			StagedOutbox: []team.OutboxItem{
				{Project: offlineProjID, State: "STAGED"},
				{Project: offlineProjID, State: "STAGED"},
				{Project: offlineProjID, State: "DELIVERED"},
				{Project: remoteProjID, State: "STAGED"},
			},
		}, nil
	}
	snap, err = readTeamDashboardSnapshot(context.Background(), home, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Projects) != 3 {
		t.Fatalf("expected 3 projects (1 local + 2 remote), got %d", len(snap.Projects))
	}
	gotLocal := snap.Projects[0]
	if gotLocal.Project != localBefore.Project || gotLocal.Name != localBefore.Name || gotLocal.Version != localBefore.Version || gotLocal.LanRole != localBefore.LanRole || gotLocal.LanEpoch != localBefore.LanEpoch {
		t.Fatalf("local project mutated: before=%+v after=%+v", localBefore, gotLocal)
	}
	gotRemote := snap.Projects[1]
	if gotRemote.Project != remoteProjID || gotRemote.Name != "RemoteAlpha" || !gotRemote.LanEnabled || gotRemote.LanEpoch != 3 || gotRemote.LanRole != "participant" {
		t.Fatalf("unexpected appended remote project: %+v", gotRemote)
	}
	rsOnline, ok := snap.RemoteStatus[remoteProjID]
	if !ok || !rsOnline.Online || rsOnline.StagedOutboxCount != 1 || rsOnline.LanEpoch != 3 || rsOnline.LastError != "" {
		t.Fatalf("unexpected online RemoteStatus: ok=%v got=%+v", ok, rsOnline)
	}
	rsOffline, ok := snap.RemoteStatus[offlineProjID]
	if !ok || rsOffline.Online || rsOffline.StagedOutboxCount != 2 || rsOffline.LanEpoch != 2 || rsOffline.LastError == "" || strings.Contains(strings.ToLower(rsOffline.LastError), "dial tcp") {
		t.Fatalf("unexpected offline RemoteStatus (expected translated error and count 2): ok=%v got=%+v", ok, rsOffline)
	}

	// 3. Service unavailable: do not invoke teamDashboardLanCall.
	lanCalls = 0
	teamMonitorProbeService = func(context.Context, string) error { return errors.New("offline") }
	teamDashboardLanCall = func(ctx context.Context, gotHome string, req lanLocalRequest) (lanLocalResponse, error) {
		lanCalls++
		return lanLocalResponse{}, nil
	}
	snap, err = readTeamDashboardSnapshot(context.Background(), home, now)
	if err != nil {
		t.Fatal(err)
	}
	if lanCalls != 0 {
		t.Fatalf("expected 0 lan calls when service offline, got %d", lanCalls)
	}
	if snap.LAN != nil {
		t.Fatalf("expected nil LAN when service offline, got %+v", snap.LAN)
	}
}

func TestTeamDashboardLanAPIEndpoints(t *testing.T) {
	oldLanCall := teamDashboardLanCall
	t.Cleanup(func() { teamDashboardLanCall = oldLanCall })

	var lastReq lanLocalRequest
	var lastTimeout time.Duration
	var mockResp lanLocalResponse
	teamDashboardLanCall = func(ctx context.Context, home string, req lanLocalRequest) (lanLocalResponse, error) {
		lastReq = req
		if dl, ok := ctx.Deadline(); ok {
			lastTimeout = time.Until(dl)
		} else {
			lastTimeout = 0
		}
		if mockResp.OK || mockResp.Error != "" {
			return mockResp, nil
		}
		return lanLocalResponse{OK: true, LanProtocolVersion: lanProtocolVersion}, nil
	}

	home := t.TempDir()
	var last atomic.Int64
	h := teamDashboardHandler("tok", "127.0.0.1:43127", home, &last)

	// Origin check enforced for LAN API.
	badReq := postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/register", "127.0.0.1:43127", "http://evil.example", true, map[string]any{"code": "agt1:fake"})
	badRR := httptest.NewRecorder()
	h.ServeHTTP(badRR, badReq)
	if badRR.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad origin, got %d", badRR.Code)
	}

	// register (empty payload -> 400)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/register", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{}))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty register, got %d: %s", rr.Code, rr.Body.String())
	}

	// register with code (never echo code back) and pass through warning on partial success
	secretTeamCode := "agt1:secret-team-code-payload"
	mockResp = lanLocalResponse{OK: true, Registered: true, MachineID: "1234567890abcdef12345678", MachineName: "WorkPC", Warning: "目录服务暂不可达，已保存本机注册配置"}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/register", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"code": secretTeamCode,
		"name": "WorkPC",
	}))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"registered":true`) {
		t.Fatalf("register failed: code=%d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"warning":"目录服务暂不可达，已保存本机注册配置"`) {
		t.Fatalf("register did not pass through warning: %s", rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), secretTeamCode) {
		t.Fatal("register response leaked team code")
	}
	if lastReq.Op != "register" || lastReq.Code != secretTeamCode || lastReq.Name != "WorkPC" {
		t.Fatalf("unexpected forwarded register req: %+v", lastReq)
	}

	// unregister (with force forwarding)
	mockResp = lanLocalResponse{OK: true, Registered: false}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/unregister", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{"force": true}))
	if rr.Code != http.StatusOK || lastReq.Op != "unregister" || !lastReq.Force {
		t.Fatalf("unregister failed: code=%d op=%s force=%v body=%s", rr.Code, lastReq.Op, lastReq.Force, rr.Body.String())
	}

	// team-init
	mockResp = lanLocalResponse{OK: true, Registered: true, TeamCode: "agt1:new-team"}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/team-init", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"name":          "CoreTeam",
		"directory_url": "https://dir.example",
		"machine_name":  "主机A",
	}))
	if rr.Code != http.StatusOK || lastReq.Op != "team-init" || lastReq.Name != "CoreTeam" || lastReq.DirectoryURL != "https://dir.example" || lastReq.MachineName != "主机A" {
		t.Fatalf("team-init failed: code=%d req=%+v body=%s", rr.Code, lastReq, rr.Body.String())
	}

	// rename-machine rejects bad origin and empty name, forwards valid name.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/rename-machine", "127.0.0.1:43127", "http://evil.example", true, map[string]any{"name": "新名字"}))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("rename-machine bad origin code=%d, want 403", rr.Code)
	}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/rename-machine", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{"name": "   "}))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("rename-machine empty name code=%d, want 400", rr.Code)
	}
	mockResp = lanLocalResponse{OK: true, Registered: true, MachineName: "研发主机-A"}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/rename-machine", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{"name": "研发主机-A"}))
	if rr.Code != http.StatusOK || lastReq.Op != "rename-machine" || lastReq.MachineName != "研发主机-A" {
		t.Fatalf("rename-machine failed: code=%d req=%+v body=%s", rr.Code, lastReq, rr.Body.String())
	}

	// set-directory forwards URL (including empty clear).
	mockResp = lanLocalResponse{OK: true, Registered: true, TeamCode: "agt1:updated"}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/set-directory", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{"directory_url": "http://192.168.1.10:18670"}))
	if rr.Code != http.StatusOK || lastReq.Op != "set-directory" || lastReq.DirectoryURL != "http://192.168.1.10:18670" {
		t.Fatalf("set-directory failed: code=%d req=%+v body=%s", rr.Code, lastReq, rr.Body.String())
	}

	// rotate-team-code forwards op.
	mockResp = lanLocalResponse{OK: true, Registered: true, TeamCode: "agt1:rotated"}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/rotate-team-code", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{}))
	if rr.Code != http.StatusOK || lastReq.Op != "rotate-team-code" {
		t.Fatalf("rotate-team-code failed: code=%d req=%+v body=%s", rr.Code, lastReq, rr.Body.String())
	}

	// Participant-safe local rotation prompt route requires valid project UUID & alias.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/session-rotate/local-prompt", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project":       "22222222-2222-4222-8222-222222222222",
		"alias":         "dev-a",
		"from_platform": "claude",
		"group_id":      "ops",
	}))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "team session-rotate --from @dev-a") {
		t.Fatalf("session-rotate/local-prompt failed: code=%d body=%s", rr.Code, rr.Body.String())
	}

	projID := "22222222-2222-4222-8222-222222222222"

	// share
	mockResp = lanLocalResponse{OK: true, JoinCode: "agl1:dummy"}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/share", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project":      projID,
		"rotate_token": true,
	}))
	if rr.Code != http.StatusOK || lastReq.Op != "share" || lastReq.Project != projID || !lastReq.RotateToken {
		t.Fatalf("share failed: code=%d req=%+v body=%s", rr.Code, lastReq, rr.Body.String())
	}

	// unshare
	mockResp = lanLocalResponse{OK: true}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/unshare", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": projID,
		"force":   true,
	}))
	if rr.Code != http.StatusOK || lastReq.Op != "unshare" || lastReq.Project != projID || !lastReq.Force {
		t.Fatalf("unshare failed: code=%d req=%+v body=%s", rr.Code, lastReq, rr.Body.String())
	}

	// allowlist
	mockResp = lanLocalResponse{OK: true}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/allowlist", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project":  projID,
		"machines": []string{"m1", "m2"},
	}))
	if rr.Code != http.StatusOK || lastReq.Op != "allowlist" || len(lastReq.Machines) != 2 {
		t.Fatalf("allowlist failed: code=%d req=%+v body=%s", rr.Code, lastReq, rr.Body.String())
	}

	// attach returns credential-free join_prompt
	joinToken := "SUPERSECRETJOINTOKEN9999"
	encodedJoin, err := lan.EncodeJoinCode(lan.JoinCode{
		Version:     lan.JoinCodeVersion,
		ProjectID:   projID,
		ProjectName: "SharedProj",
		Locator:     "loc12345",
		CenterPin:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		CenterAddrs: []string{"127.0.0.1:46172"},
		JoinToken:   joinToken,
		LanEpoch:    2,
	})
	if err != nil {
		t.Fatal(err)
	}
	mockResp = lanLocalResponse{
		OK: true,
		RemoteProjects: []team.RemoteProject{
			{Project: projID, Name: "SharedProj", LanEpoch: 2},
		},
	}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/attach", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"code": encodedJoin,
	}))
	if rr.Code != http.StatusOK {
		t.Fatalf("attach failed: code=%d body=%s", rr.Code, rr.Body.String())
	}
	var attachOut struct {
		OK         bool   `json:"ok"`
		Project    string `json:"project"`
		JoinPrompt string `json:"join_prompt"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &attachOut); err != nil {
		t.Fatal(err)
	}
	if !attachOut.OK || attachOut.Project != projID {
		t.Fatalf("unexpected attach output: %+v", attachOut)
	}
	if !strings.Contains(attachOut.JoinPrompt, "team join --project "+projID) {
		t.Fatalf("attach join_prompt missing project join command: %q", attachOut.JoinPrompt)
	}
	if strings.Contains(rr.Body.String(), joinToken) || strings.Contains(rr.Body.String(), encodedJoin) {
		t.Fatal("attach response leaked join token or encoded join code")
	}

	// attach via file_path
	codeFile := filepath.Join(home, "join.txt")
	if err := os.WriteFile(codeFile, []byte(encodedJoin+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/attach", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"file_path": codeFile,
	}))
	if rr.Code != http.StatusOK || lastReq.Code != encodedJoin {
		t.Fatalf("attach via file_path failed: code=%d body=%s", rr.Code, rr.Body.String())
	}

	// backup
	mockResp = lanLocalResponse{OK: true, BackupPath: filepath.Join(home, "snap.json")}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/backup", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project":    projID,
		"backup_on":  true,
		"backup_now": true,
	}))
	if rr.Code != http.StatusOK || lastReq.Op != "backup" || !lastReq.BackupOn || !lastReq.BackupNow {
		t.Fatalf("backup failed: code=%d req=%+v body=%s", rr.Code, lastReq, rr.Body.String())
	}

	// migrate uses lanMigrateTimeout (120s), not 7s
	mockResp = lanLocalResponse{OK: true}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/migrate", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": projID,
	}))
	if rr.Code != http.StatusOK || lastReq.Op != "migrate" || lastReq.Project != projID {
		t.Fatalf("migrate failed: code=%d req=%+v body=%s", rr.Code, lastReq, rr.Body.String())
	}
	if lastTimeout < 60*time.Second {
		t.Fatalf("migrate timeout too short: got %v, want ~%v", lastTimeout, lanMigrateTimeout)
	}

	// detach
	mockResp = lanLocalResponse{OK: true}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, postDashboardAPI("http://127.0.0.1:43127/tok/api/lan/detach", "127.0.0.1:43127", "http://127.0.0.1:43127", true, map[string]any{
		"project": projID,
	}))
	if rr.Code != http.StatusOK || lastReq.Op != "detach" || lastReq.Project != projID {
		t.Fatalf("detach failed: code=%d req=%+v body=%s", rr.Code, lastReq, rr.Body.String())
	}
}

func TestDashboardHTMLStaticGuards(t *testing.T) {
	raw, err := teamDashboardFS.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.Valid(raw) {
		t.Fatal("dashboard.html is not valid UTF-8")
	}
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("dashboard.html must not contain UTF-8 BOM")
	}
	html := string(raw)
	if strings.Contains(html, "innerHTML") {
		t.Fatalf("dashboard.html must have zero innerHTML occurrences, found %d", strings.Count(html, "innerHTML"))
	}
	if got := strings.Count(html, "sessionNameDisplay(m)"); got != 3 {
		t.Fatalf("dashboard.html sessionNameDisplay(m) count=%d, want 3", got)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\n' && (i == 0 || raw[i-1] != '\r') {
			t.Fatalf("dashboard.html contains non-CRLF newline at byte %d", i)
		}
	}

	for _, want := range []string{"本地项目", "轮换并复制加入码", "中心电脑暂时离线，正在自动重连", "staged_outbox_count", "view-machine-btn", "lan/rename-machine", "lan/set-directory", "lan/rotate-team-code", "更换团队码", "按机器", "project-filter-joined", "lan/allowlist", "session-rotate/local-prompt", "hasCrossMachineProjects", "isClusterMode", "isProjectMultiMachine", "启用跨机协作"} {
		if !strings.Contains(html, want) {
			t.Fatalf("dashboard.html missing required UX copy %q", want)
		}
	}

	// JS syntax check via node.
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available in PATH")
	}
	start := strings.Index(html, "<script>")
	end := strings.LastIndex(html, "</script>")
	if start < 0 || end <= start {
		t.Fatal("dashboard.html missing <script> block")
	}
	script := html[start+len("<script>") : end]
	cmd := exec.Command(nodePath, "-e", "let s='';process.stdin.setEncoding('utf8');process.stdin.on('data',c=>s+=c);process.stdin.on('end',()=>{new Function(s);console.log('JS_OK');});")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dashboard.html JS syntax error: %v\n%s", err, string(out))
	}
}
