package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamGroupHTTPAndAdminAuthBoundaries(t *testing.T) {
	home := t.TempDir()
	store, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	adminKey := "test-admin-key-123"
	installSecret := "test-install-secret-456"
	d := newTeamDispatch(home, store)
	handler := teamHTTPHandler(installSecret, teamAdminHandler(store, adminKey, d.handle))
	srv := httptest.NewServer(handler)
	defer srv.Close()

	disc := teamDiscovery{Address: srv.URL, Secret: installSecret}
	client := teamHTTPClient()

	// Create master + 2 members.
	mNative := "30000000-0000-4000-8000-000000000001"
	var cr team.Response
	if err := teamHTTPCall(context.Background(), client, disc, team.Request{Op: "create", Project: "HTTPProj", Platform: "codex", Native: mNative, Secret: "sm", Alias: "pm"}, &cr); err != nil {
		t.Fatalf("create failed: %v", err)
	}
	ch := d.peekChallenge("codex", mNative)
	var vr team.Response
	if err := teamHTTPCall(context.Background(), client, disc, team.Request{Op: "verify", Platform: "codex", Native: mNative, Secret: "sm", Challenge: ch}, &vr); err != nil {
		t.Fatalf("verify master failed: %v", err)
	}
	proj := cr.Project

	joinAndVerify := func(platform, native, secret, alias string) {
		var jr team.Response
		if err := teamHTTPCall(context.Background(), client, disc, team.Request{Op: "join", Project: proj, Platform: platform, Native: native, Secret: secret, Alias: alias}, &jr); err != nil {
			t.Fatalf("join %s failed: %v", alias, err)
		}
		var jv team.Response
		if err := teamHTTPCall(context.Background(), client, disc, team.Request{Op: "verify", Platform: platform, Native: native, Secret: secret, Challenge: d.peekChallenge(platform, native)}, &jv); err != nil {
			t.Fatalf("verify %s failed: %v", alias, err)
		}
	}
	joinAndVerify("claude", "30000000-0000-4000-8000-000000000002", "sl", "lead1")
	joinAndVerify("codex", "30000000-0000-4000-8000-000000000003", "sd", "dev1")

	// teamAdminHandler rejects mixed member+admin credentials.
	var dummy team.Response
	if err := teamHTTPCall(context.Background(), client, disc, team.Request{
		Op: "admin-group-create", Project: proj, GroupName: "坏", AdminSecret: adminKey, Platform: "codex", Native: mNative, Secret: "sm",
	}, &dummy); err == nil {
		t.Fatal("expected mixed admin+member credential rejection")
	}

	// Admin creates group with Chinese name and auto-generated id g1.
	var gc team.Response
	if err := teamHTTPCall(context.Background(), client, disc, team.Request{
		Op: "admin-group-create", Project: proj, GroupName: "购买模块", Target: "@lead1", MemberAliases: "dev1", AdminSecret: adminKey,
	}, &gc); err != nil {
		t.Fatalf("admin-group-create failed: %v", err)
	}
	if gc.Group == nil || gc.Group.GroupID != "g1" {
		t.Fatalf("unexpected group created: %+v", gc.Group)
	}

	// Enable two_tier via admin op.
	var tr team.Response
	if err := teamHTTPCall(context.Background(), client, disc, team.Request{
		Op: "admin-project-tier", Project: proj, TierMode: "two_tier", CrossGroupPolicy: "via_lead", AdminSecret: adminKey,
	}, &tr); err != nil {
		t.Fatalf("admin-project-tier failed: %v", err)
	}

	// Verify tier_route_blocked round-trips with Chinese group name and NO native leak.
	err = teamHTTPCall(context.Background(), client, disc, team.Request{
		Op: "resolve", Platform: "codex", Native: "30000000-0000-4000-8000-000000000003", Secret: "sd", Target: "@master",
	}, &dummy)
	if err == nil || !strings.Contains(err.Error(), "购买模块(@group:g1)") {
		t.Fatalf("expected tier_route_blocked with Chinese group name, got: %v", err)
	}
	if strings.Contains(err.Error(), mNative) {
		t.Fatalf("tier_route_blocked leaked native ID: %v", err)
	}

	// CLI rejects team create --group.
	var out, errBuf bytes.Buffer
	cmd := &command{stdout: &out, stderr: &errBuf, getenv: func(k string) string {
		if k == "CODEX_THREAD_ID" {
			return "30000000-0000-4000-8000-000000000099"
		}
		return ""
	}}
	if err := cmd.team(context.Background(), []string{"create", "--project", "Bad", "--group", "g1"}); err == nil || !strings.Contains(err.Error(), "does not accept --group") {
		t.Fatalf("expected create --group rejection, got %v", err)
	}

	// Verify existing group_lead_unavailable round-trip.
	var clr team.Response
	if err := teamHTTPCall(context.Background(), client, disc, team.Request{
		Op: "admin-group-set-lead", Project: proj, GroupID: "g1", Clear: true, AdminSecret: adminKey,
	}, &clr); err != nil {
		t.Fatal(err)
	}
	err = teamHTTPCall(context.Background(), client, disc, team.Request{
		Op: "resolve", Platform: "codex", Native: mNative, Secret: "sm", Target: "@group:g1",
	}, &dummy)
	if err == nil || !strings.Contains(err.Error(), "购买模块(@group:g1)") || !strings.Contains(err.Error(), "group_lead_unavailable") {
		t.Fatalf("expected group_lead_unavailable with Chinese name, got: %v", err)
	}
}

func TestDashboardGroupControlsAndHTMLContracts(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "team.db")
	store, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cr, err := store.Do(team.Request{Op: "create", Project: "DashProj", Platform: "codex", Native: "40000000-0000-4000-8000-000000000001", Secret: "sm", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "codex", Native: "40000000-0000-4000-8000-000000000001", Secret: "sm", Challenge: cr.Challenge}); err != nil {
		t.Fatal(err)
	}
	proj := cr.Project
	if _, err := store.AdminGroupCreate(team.Request{Project: proj, GroupID: "buy", GroupName: "购买模块"}); err != nil {
		t.Fatal(err)
	}

	// Verify buildDashboardGroupJoinPrompt keeps 3-arg buildDashboardJoinPrompt intact.
	base := buildDashboardJoinPrompt(`C:\AgentLink\agentlink.exe`, proj, "后端")
	grouped := buildDashboardGroupJoinPrompt(`C:\AgentLink\agentlink.exe`, proj, "后端", "buy")
	if strings.Contains(base, "--group") || !strings.Contains(grouped, "--project "+proj+" --group buy") {
		t.Fatalf("unexpected group join prompt: base=%q grouped=%q", base, grouped)
	}

	// Set project dir so claude/new passes dir check; nonexistent group must be rejected before launch.
	workDir := t.TempDir()
	if err := setProjectWorkspace(home, proj, workDir); err != nil {
		t.Fatal(err)
	}
	oldLaunch := teamDashboardLaunchClaude
	launched := 0
	var launchedPrompt string
	teamDashboardLaunchClaude = func(_, _, _, _, _, _, _, _, initialPrompt string, _ []string, _ bool) error {
		launched++
		launchedPrompt = initialPrompt
		return nil
	}
	t.Cleanup(func() { teamDashboardLaunchClaude = oldLaunch })

	var last atomic.Int64
	h := teamDashboardHandler("tok", "127.0.0.1:43127", home, &last)

	// Missing group -> rejected before launch.
	badBody, _ := json.Marshal(map[string]any{"project": proj, "role": "dev", "group_id": "nonexistent"})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:43127/tok/api/claude/new", bytes.NewReader(badBody))
	req.Host = "127.0.0.1:43127"
	req.Header.Set("Origin", "http://127.0.0.1:43127")
	req.Header.Set("X-AgentLink-Dashboard", "1")
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if launched != 0 || !strings.Contains(rr.Body.String(), "group_not_found") {
		t.Fatalf("expected group_not_found before launch (launched=%d body=%s)", launched, rr.Body.String())
	}

	// Valid group -> launches with --group buy.
	okBody, _ := json.Marshal(map[string]any{"project": proj, "role": "dev", "group_id": "buy"})
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:43127/tok/api/claude/new", bytes.NewReader(okBody))
	req2.Host = "127.0.0.1:43127"
	req2.Header.Set("Origin", "http://127.0.0.1:43127")
	req2.Header.Set("X-AgentLink-Dashboard", "1")
	req2.Header.Set("Content-Type", "application/json")
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req2)
	if launched != 1 || !strings.Contains(launchedPrompt, "--group buy") {
		t.Fatalf("expected launch with --group buy (launched=%d prompt=%q body=%s)", launched, launchedPrompt, rr2.Body.String())
	}

	// Old team serve error maps to UNSUPPORTED_SERVICE.
	rrErr := httptest.NewRecorder()
	writeDashboardGroupAdminError(rrErr, errString("team request was rejected"))
	if !strings.Contains(rrErr.Body.String(), "UNSUPPORTED_SERVICE") || !strings.Contains(rrErr.Body.String(), "请先重启") {
		t.Fatalf("expected UNSUPPORTED_SERVICE mapping, got: %s", rrErr.Body.String())
	}

	// Verify dashboard.html hard contracts.
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if strings.Contains(src, "innerHTML") {
		t.Fatal("dashboard.html must not contain innerHTML")
	}
	if got := strings.Count(src, "sessionNameDisplay(m)"); got != 3 {
		t.Fatalf("sessionNameDisplay(m) count = %d, want 3", got)
	}
	for _, want := range []string{
		"按二级组（树形）",
		"按 Agent",
		"viewModeByProject",
		"'tier:'+g.group_id",
		"'plat:'+plat",
		"desktopGroupJoinPrompt",
		"@media(min-width:1021px)",
		"（将从「",
		"expected_lead_group_id",
		"GROUP_DISBANDED",
		"GROUP_LEAD_VACATED",
		"GROUP_LEAD_CHANGED",
		"故障/崩溃接管",
		"[hidden]{display:none!important}",
		`.ctrl-field input:not([type="checkbox"])`,
		"function memberHumanName(m)",
		"function memberPickLabel(m",
		"function groupSyncPrompt(",
		"triggerGroupAutoNotify",
		"group/notify-sync",
		"group_sync_notices",
		"一键同步通知",
		`id="group-sync-bar"`,
		"复制通知总控提示",
		"通知总控同步分组",
		"groupManageTab",
		"issues-fold",
		"compact-view",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("dashboard.html missing required R6.8 contract: %q", want)
		}
	}
	if strings.Contains(src, `id="group-toggle"`) {
		t.Fatal("dashboard.html must remove the legacy duplicate #group-toggle button")
	}
	if strings.Contains(src, "复制通知组长提示") {
		t.Fatal("dashboard.html must keep a single unified group sync prompt instead of a separate lead prompt button")
	}

	// Verify POST /api/group/notify-sync pushes online Claude/Codex and skips offline Claude.
	adminKey := "dash-notify-admin-key"
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(adminKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	offClaudeNative := "40000000-0000-4000-8000-000000000002"
	offJR, err := store.Do(team.Request{Op: "join", Project: proj, Platform: "claude", Native: offClaudeNative, Secret: "s-off", Alias: "off-cl", GroupID: "buy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "claude", Native: offClaudeNative, Secret: "s-off", Challenge: offJR.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AdminGroupSetLead(team.Request{Project: proj, GroupID: "buy", Target: "@off-cl"}); err != nil {
		t.Fatal(err)
	}
	d := newTeamDispatch(home, store)
	apiSrv := httptest.NewServer(teamHTTPHandler("sec-1", teamAdminHandler(store, adminKey, d.handle)))
	defer apiSrv.Close()
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: strings.TrimPrefix(apiSrv.URL, "http://"), Secret: "sec-1"}); err != nil {
		t.Fatal(err)
	}
	notifyBody, _ := json.Marshal(map[string]any{"project": proj, "group_ids": []string{"buy"}, "summary": "新建购买模块"})
	nReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:43127/tok/api/group/notify-sync", bytes.NewReader(notifyBody))
	nReq.Host = "127.0.0.1:43127"
	nReq.Header.Set("Origin", "http://127.0.0.1:43127")
	nReq.Header.Set("X-AgentLink-Dashboard", "1")
	nReq.Header.Set("Content-Type", "application/json")
	nRR := httptest.NewRecorder()
	h.ServeHTTP(nRR, nReq)
	var nOut struct {
		OK             bool     `json:"ok"`
		Pushed         []string `json:"pushed"`
		SkippedOffline []string `json:"skipped_offline"`
	}
	if err := json.Unmarshal(nRR.Body.Bytes(), &nOut); err != nil {
		t.Fatalf("invalid notify-sync JSON: %v body=%s", err, nRR.Body.String())
	}
	if !nOut.OK || len(nOut.Pushed) != 1 || nOut.Pushed[0] != "pm" || len(nOut.SkippedOffline) != 1 || nOut.SkippedOffline[0] != "off-cl" {
		t.Fatalf("unexpected notify-sync result: %+v body=%s", nOut, nRR.Body.String())
	}

	// Verify POST /api/mail/close-historical-unknown closes only >24h UNKNOWN rows.
	if !strings.Contains(src, "mail/close-historical-unknown") || !strings.Contains(src, "一键关闭历史 UNKNOWN") {
		t.Fatal("dashboard.html missing historical UNKNOWN closeout button or endpoint")
	}
	// Seed one >25h UNKNOWN and one recent (<1h) UNKNOWN targeting off-cl.
	nowUnix := time.Now().Unix()
	sendResp, err := store.Do(team.Request{
		Op: "send", Platform: "codex", Native: "40000000-0000-4000-8000-000000000001", Secret: "sm",
		Target: "@off-cl", Route: "center", Text: "old msg", ID: fmt.Sprintf("%d-hist-old-1", nowUnix),
	})
	if err != nil {
		t.Fatalf("seed old msg failed: %v", err)
	}
	sendRecent, err := store.Do(team.Request{
		Op: "send", Platform: "codex", Native: "40000000-0000-4000-8000-000000000001", Secret: "sm",
		Target: "@off-cl", Route: "center", Text: "recent msg", ID: fmt.Sprintf("%d-hist-new-1", nowUnix),
	})
	if err != nil {
		t.Fatalf("seed recent msg failed: %v", err)
	}
	oldAt := time.Now().Unix() - 25*3600
	recentAt := time.Now().Unix() - 300
	// Update directly through a short-lived sql.Open on dbPath.
	seedDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer seedDB.Close()
	if _, err := seedDB.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_at=?,created_at=? WHERE id=?`, oldAt, oldAt, sendResp.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := seedDB.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_at=?,created_at=? WHERE id=?`, recentAt, recentAt, sendRecent.ID); err != nil {
		t.Fatal(err)
	}
	closeBody, _ := json.Marshal(map[string]any{"project": proj, "target": "off-cl"})
	cReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:43127/tok/api/mail/close-historical-unknown", bytes.NewReader(closeBody))
	cReq.Host = "127.0.0.1:43127"
	cReq.Header.Set("Origin", "http://127.0.0.1:43127")
	cReq.Header.Set("X-AgentLink-Dashboard", "1")
	cReq.Header.Set("Content-Type", "application/json")
	cRR := httptest.NewRecorder()
	h.ServeHTTP(cRR, cReq)
	var cOut struct {
		OK     bool     `json:"ok"`
		Closed int      `json:"closed"`
		IDs    []string `json:"ids"`
	}
	if err := json.Unmarshal(cRR.Body.Bytes(), &cOut); err != nil {
		t.Fatalf("invalid close-historical-unknown JSON: %v body=%s", err, cRR.Body.String())
	}
	if !cOut.OK || cOut.Closed != 1 || len(cOut.IDs) != 1 || cOut.IDs[0] != sendResp.ID {
		t.Fatalf("unexpected close-historical-unknown result: %+v body=%s", cOut, cRR.Body.String())
	}
	var oldSt, newSt string
	_ = seedDB.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, sendResp.ID).Scan(&oldSt)
	_ = seedDB.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, sendRecent.ID).Scan(&newSt)
	if oldSt != "CLOSED_UNKNOWN" || newSt != "UNKNOWN" {
		t.Fatalf("post-close states mismatch: old=%s new=%s", oldSt, newSt)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestAGYJoinNowPassesGroupIDAndOnlineCountAndCLI(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "team.db")
	store, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	d := newTeamDispatch(home, store)
	mNative := "60000000-0000-4000-8000-000000000001"
	cr, err := d.handle(context.Background(), team.Request{Op: "create", Project: "CLIProj", Platform: "codex", Native: mNative, Secret: "s-m", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "verify", Platform: "codex", Native: mNative, Secret: "s-m", Challenge: d.peekChallenge("codex", mNative)}); err != nil {
		t.Fatal(err)
	}
	proj := cr.Project

	// Wire CLI tests straight to d.handle (in-memory) with real credential files.
	oldCall, oldHome := teamCallCLI, teamHomeCLI
	t.Cleanup(func() { teamCallCLI, teamHomeCLI = oldCall, oldHome })
	teamHomeCLI = func() (string, error) { return home, nil }
	teamCallCLI = func(ctx context.Context, _ string, r team.Request) (team.Response, error) {
		return d.handle(ctx, r)
	}
	writeCred := func(platform, native, secret string) {
		p, err := teamCredentialPath(home, platform, native)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(teamCredential{Secret: secret})
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeCred("codex", mNative, "s-m")

	runCLI := func(platform, native string, args ...string) string {
		var out, errBuf bytes.Buffer
		cmd := &command{stdout: &out, stderr: &errBuf, getenv: func(k string) string {
			if platform == "codex" && k == "CODEX_THREAD_ID" {
				return native
			}
			return ""
		}}
		if err := cmd.team(context.Background(), args); err != nil {
			t.Fatalf("team %v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	// CLI group create, list, tier.
	createOut := runCLI("codex", mNative, "group", "create", "--id", "buy", "--name", "购买模块")
	if !strings.Contains(createOut, "GROUP_CREATED") {
		t.Fatalf("unexpected group create output: %s", createOut)
	}

	// agy-join-now MUST preserve r.GroupID!
	agyNative := "60000000-0000-4000-8000-000000000002"
	agyJoin, err := d.handle(context.Background(), team.Request{Op: "agy-join-now", Project: proj, Platform: "antigravity", Native: agyNative, Secret: "s-agy", Alias: "agy1", GroupID: "buy"})
	if err != nil {
		t.Fatalf("agy-join-now with GroupID failed: %v", err)
	}
	if agyJoin.Self.GroupID != "buy" {
		t.Fatalf("agy-join-now dropped GroupID: got %q want buy", agyJoin.Self.GroupID)
	}
	// Verify claude member in group buy for online count + send --bypass-tier.
	clNative := "60000000-0000-4000-8000-000000000003"
	jr, err := d.handle(context.Background(), team.Request{Op: "join", Project: proj, Platform: "claude", Native: clNative, Secret: "s-cl", Alias: "cl1", GroupID: "buy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "verify", Platform: "claude", Native: clNative, Secret: "s-cl", Challenge: d.peekChallenge("claude", clNative)}); err != nil {
		t.Fatal(err)
	}
	_ = jr

	// Check applyTeamDashboardPresence populates DashboardGroup.OnlineCount.
	now := time.Now().Unix()
	dash := []team.DashboardProject{{
		Project: proj,
		Groups:  []team.DashboardGroup{{GroupID: "buy", Name: "购买模块"}},
		Members: []team.DashboardMember{
			{Alias: "cl1", Platform: "claude", State: "READY", GroupID: "buy"},
			{Alias: "agy1", Platform: "antigravity", State: "PENDING", GroupID: "buy"},
		},
	}}
	applyTeamDashboardPresence(dash, []team.Presence{
		{Project: proj, Alias: "cl1", LastChannel: now},
		{Project: proj, Alias: "agy1", AGYState: "IDLE", LastContact: now},
	}, now)
	if dash[0].Groups[0].OnlineCount != 1 {
		t.Fatalf("expected OnlineCount=1 (cl1 CHANNEL; agy1 PENDING), got %d", dash[0].Groups[0].OnlineCount)
	}

	// CLI lead, tier, send --bypass-tier, list, disband.
	runCLI("codex", mNative, "group", "lead", "--id", "buy", "--target", "@cl1")
	cl2Native := "60000000-0000-4000-8000-000000000004"
	if _, err := d.handle(context.Background(), team.Request{Op: "join", Project: proj, Platform: "claude", Native: cl2Native, Secret: "s-cl2", Alias: "cl2", GroupID: "buy"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "verify", Platform: "claude", Native: cl2Native, Secret: "s-cl2", Challenge: d.peekChallenge("claude", cl2Native)}); err != nil {
		t.Fatal(err)
	}
	runCLI("codex", mNative, "tier", "--mode", "two_tier", "--cross-group", "via_lead")
	sendOut := runCLI("codex", mNative, "send", "--target", "@cl2", "--type", "task", "--text", "urgent bypass", "--bypass-tier")
	if !strings.Contains(sendOut, "QUEUED") {
		t.Fatalf("expected QUEUED on send --bypass-tier, got: %s", sendOut)
	}
	listOut := runCLI("codex", mNative, "group", "list")
	if !strings.Contains(listOut, "购买模块") || !strings.Contains(listOut, "two_tier") {
		t.Fatalf("unexpected group list output: %s", listOut)
	}
	disOut := runCLI("codex", mNative, "group", "disband", "--id", "buy")
	if !strings.Contains(disOut, "GROUP_DISBANDED") {
		t.Fatalf("unexpected group disband output: %s", disOut)
	}
}
