package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlink/internal/directory"
	"agentlink/internal/lan"
	"agentlink/internal/regserver"
	"agentlink/internal/team"
)

var (
	e2eChallengeRex = regexp.MustCompile(`--challenge\s+([a-zA-Z0-9_-]+)`)
	e2eMsgIDRex     = regexp.MustCompile(`--id\s+([0-9a-fA-F-]{36})`)
)

type e2eCodexRecorder struct {
	mu         sync.Mutex
	challenges map[string]string
	notices    map[string][]string
	payloads   map[string][]string
}

func newE2ECodexRecorder(t *testing.T) *e2eCodexRecorder {
	t.Helper()
	rec := &e2eCodexRecorder{
		challenges: make(map[string]string),
		notices:    make(map[string][]string),
		payloads:   make(map[string][]string),
	}
	oldCLI := teamDesktopCodexCLI
	oldRun := teamRunCodex
	teamDesktopCodexCLI = func(context.Context) (string, error) {
		return "mock-codex.exe", nil
	}
	teamRunCodex = func(_ context.Context, _ string, nativeID, prompt string) error {
		key := strings.ToLower(nativeID)
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.payloads[key] = append(rec.payloads[key], prompt)
		if m := e2eChallengeRex.FindStringSubmatch(prompt); len(m) == 2 {
			rec.challenges[key] = m[1]
		} else if m := e2eMsgIDRex.FindStringSubmatch(prompt); len(m) == 2 {
			rec.notices[key] = append(rec.notices[key], strings.ToLower(m[1]))
		}
		return nil
	}
	t.Cleanup(func() {
		teamDesktopCodexCLI = oldCLI
		teamRunCodex = oldRun
	})
	return rec
}

func (r *e2eCodexRecorder) waitChallenge(t *testing.T, nativeID string) string {
	t.Helper()
	key := strings.ToLower(nativeID)
	var out string
	waitUntil(t, 10*time.Second, "codex challenge for "+key, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		out = r.challenges[key]
		return out != ""
	})
	return out
}

func (r *e2eCodexRecorder) waitNotice(t *testing.T, nativeID, msgID string) string {
	t.Helper()
	key := strings.ToLower(nativeID)
	want := strings.ToLower(msgID)
	var matched string
	waitUntil(t, 12*time.Second, "codex pointer_v1 notice "+want+" for "+key, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		for i, id := range r.notices[key] {
			if id == want {
				for _, p := range r.payloads[key] {
					if strings.Contains(strings.ToLower(p), want) {
						matched = p
						return true
					}
				}
				_ = i
				return true
			}
		}
		return false
	})
	return matched
}

type e2eNode struct {
	name   string
	home   string
	cancel context.CancelFunc
	done   chan error
	mu     sync.Mutex
	active bool
}

func newE2ENode(t *testing.T, name string) *e2eNode {
	t.Helper()
	home := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	n := &e2eNode{name: name, home: home}
	t.Cleanup(func() {
		n.stop(t)
	})
	return n
}

func (n *e2eNode) start(t *testing.T, existing bool) {
	t.Helper()
	n.mu.Lock()
	if n.active {
		n.mu.Unlock()
		t.Fatalf("node %s is already running", n.name)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	n.cancel = cancel
	n.done = done
	n.active = true
	n.mu.Unlock()

	go func() {
		done <- serveTeamMode(ctx, n.home, existing)
	}()

	discPath := filepath.Join(n.home, teamDiscoveryName)
	client := teamHTTPClient()
	waitUntil(t, 10*time.Second, n.name+" team service ready", func() bool {
		select {
		case err := <-done:
			n.mu.Lock()
			n.active = false
			n.mu.Unlock()
			t.Fatalf("node %s serveTeamMode exited early: %v", n.name, err)
			return false
		default:
		}
		d, err := readTeamDiscovery(discPath)
		if err != nil {
			return false
		}
		vctx, vcancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer vcancel()
		return verifyTeamService(vctx, client, d) == nil
	})
}

func (n *e2eNode) stop(t *testing.T) {
	t.Helper()
	n.mu.Lock()
	if !n.active {
		n.mu.Unlock()
		return
	}
	cancel := n.cancel
	done := n.done
	n.active = false
	n.mu.Unlock()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("node %s shutdown error: %v", n.name, err)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("node %s did not shut down within 10s", n.name)
	}
}

func (n *e2eNode) call(t *testing.T, req team.Request) team.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resp, err := teamCall(ctx, n.home, req)
	if err != nil {
		t.Fatalf("node %s teamCall(%s) failed: %v", n.name, req.Op, err)
	}
	return resp
}

func (n *e2eNode) callErr(req team.Request) (team.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return teamCall(ctx, n.home, req)
}

func (n *e2eNode) lanCall(t *testing.T, req lanLocalRequest) lanLocalResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resp, err := teamLanCall(ctx, n.home, req)
	if err != nil {
		t.Fatalf("node %s teamLanCall(%s) failed: %v", n.name, req.Op, err)
	}
	return resp
}

func (n *e2eNode) lanStatus(t *testing.T) lanLocalResponse {
	t.Helper()
	resp := n.lanCall(t, lanLocalRequest{Op: "status"})
	if !resp.OK {
		t.Fatalf("node %s lan status failed: %s", n.name, resp.Error)
	}
	return resp
}

func (n *e2eNode) adminKey(t *testing.T) string {
	t.Helper()
	k, err := readToken(filepath.Join(n.home, teamMainAdminName))
	if err != nil {
		t.Fatalf("node %s read admin key: %v", n.name, err)
	}
	return k
}

func (n *e2eNode) writeSidecarKey(t *testing.T) string {
	t.Helper()
	secret := fmt.Sprintf("sidecar-key-%s-%d", n.name, time.Now().UnixNano())
	data, err := json.Marshal(teamCredential{Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.home, agySidecarKey), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return secret
}

func (n *e2eNode) saveCredential(t *testing.T, platform, native, secret string) {
	t.Helper()
	p, err := teamCredentialPath(n.home, platform, native)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(teamCredential{Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func startLoopbackRegServer(t *testing.T) (*regserver.Store, *httptest.Server) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "reg.db")
	store, err := regserver.Open(dbPath, true)
	if err != nil {
		t.Fatalf("regserver.Open: %v", err)
	}
	srv := httptest.NewServer(regserver.NewHandler(store))
	t.Cleanup(func() {
		srv.Close()
		_ = store.Close()
	})
	return store, srv
}

func setLanE2EEnv(t *testing.T) {
	t.Helper()
	t.Setenv("AGENTLINK_LAN_LOOPBACK", "1")
	t.Setenv("AGENTLINK_LAN_ADDR", "127.0.0.1:0")
	t.Setenv("AGENTLINK_LAN_SYNC_INTERVAL_MS", "100")
	t.Setenv("AGENTLINK_LAN_BACKUP_INTERVAL_MS", "60000")
}

func e2ePortFromAddr(t *testing.T, addr string) int {
	t.Helper()
	idx := strings.LastIndex(addr, ":")
	if idx < 0 {
		t.Fatalf("invalid listen addr %q", addr)
	}
	p, err := strconv.Atoi(addr[idx+1:])
	if err != nil || p <= 0 {
		t.Fatalf("invalid listen port in %q: %v", addr, err)
	}
	return p
}

type e2eSession struct {
	node     *e2eNode
	platform string
	native   string
	secret   string
	alias    string
	memberID string
	project  string
}

func (s e2eSession) req(op string) team.Request {
	return team.Request{
		Op:       op,
		Project:  s.project,
		Platform: s.platform,
		Native:   s.native,
		Secret:   s.secret,
	}
}

func joinAndVerifyCodex(t *testing.T, n *e2eNode, rec *e2eCodexRecorder, op, project, native, alias, role string) e2eSession {
	t.Helper()
	secret := fmt.Sprintf("sec-codex-%s-%d", alias, time.Now().UnixNano())
	n.saveCredential(t, "codex", native, secret)
	req := team.Request{
		Op:       op,
		Project:  project,
		Platform: "codex",
		Native:   native,
		Secret:   secret,
		Alias:    alias,
		Role:     role,
	}
	resp := n.call(t, req)
	if resp.Challenge != "" {
		t.Fatalf("join/create response leaked challenge for codex %s", alias)
	}
	challenge := rec.waitChallenge(t, native)
	ver := n.call(t, team.Request{
		Op:        "verify",
		Project:   resp.Project,
		Platform:  "codex",
		Native:    native,
		Secret:    secret,
		Challenge: challenge,
	})
	if ver.Self.State != "READY" {
		t.Fatalf("codex %s verify state=%s, want READY", alias, ver.Self.State)
	}
	return e2eSession{
		node: n, platform: "codex", native: native, secret: secret,
		alias: ver.Self.Alias, memberID: ver.Self.ID, project: resp.Project,
	}
}

func joinAndVerifyClaude(t *testing.T, n *e2eNode, project, native, alias, role string) e2eSession {
	t.Helper()
	secret := fmt.Sprintf("sec-claude-%s-%d", alias, time.Now().UnixNano())
	n.saveCredential(t, "claude", native, secret)
	resp := n.call(t, team.Request{
		Op:       "join",
		Project:  project,
		Platform: "claude",
		Native:   native,
		Secret:   secret,
		Alias:    alias,
		Role:     role,
	})
	if resp.Challenge != "" {
		t.Fatalf("join response leaked challenge for claude %s", alias)
	}
	wresp := n.call(t, team.Request{
		Op:       "wait",
		Project:  resp.Project,
		Platform: "claude",
		Native:   native,
		Secret:   secret,
	})
	if wresp.Challenge == "" {
		t.Fatalf("claude %s wait did not return challenge", alias)
	}
	ver := n.call(t, team.Request{
		Op:        "verify",
		Project:   resp.Project,
		Platform:  "claude",
		Native:    native,
		Secret:    secret,
		Challenge: wresp.Challenge,
	})
	if ver.Self.State != "READY" {
		t.Fatalf("claude %s verify state=%s, want READY", alias, ver.Self.State)
	}
	return e2eSession{
		node: n, platform: "claude", native: native, secret: secret,
		alias: ver.Self.Alias, memberID: ver.Self.ID, project: resp.Project,
	}
}

func joinAndVerifyAGY(t *testing.T, n *e2eNode, sidecarKey, project, native, alias, role string) e2eSession {
	t.Helper()
	secret := fmt.Sprintf("sec-agy-%s-%d", alias, time.Now().UnixNano())
	n.saveCredential(t, "antigravity", native, secret)
	resp := n.call(t, team.Request{
		Op:       "agy-join-now",
		Project:  project,
		Platform: "antigravity",
		Native:   native,
		Secret:   secret,
		Alias:    alias,
		Role:     role,
	})
	if resp.Challenge != "" {
		t.Fatalf("agy-join-now response leaked challenge for agy %s", alias)
	}
	sidecarID := "sc-" + n.name
	started := time.Now().UnixNano()
	waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	claim, err := teamCall(waitCtx, n.home, team.Request{
		Op:             "agy-wait",
		Secret:         sidecarKey,
		State:          agyHintCapability,
		SidecarID:      sidecarID,
		SidecarStarted: started,
	})
	if err != nil {
		t.Fatalf("agy-wait on %s failed for %s: %v", n.name, alias, err)
	}
	if claim.State != "CLAIMED" || claim.ID == "" || !strings.EqualFold(claim.Peer, native) {
		t.Fatalf("unexpected agy-wait claim on %s for %s: %+v", n.name, alias, claim)
	}
	chk := n.call(t, team.Request{
		Op:             "agy-check",
		Secret:         sidecarKey,
		Native:         claim.Peer,
		ID:             claim.ID,
		Attempt:        claim.Attempt,
		SidecarID:      sidecarID,
		SidecarStarted: started,
	})
	if chk.State != "START" {
		t.Fatalf("unexpected agy-check state for %s: %+v", alias, chk)
	}
	callMS := int64(5)
	fin := n.call(t, team.Request{
		Op:             "agy-finish",
		Secret:         sidecarKey,
		Native:         claim.Peer,
		ID:             claim.ID,
		Attempt:        claim.Attempt,
		State:          "ATTEMPTED",
		CallMS:         &callMS,
		SidecarID:      sidecarID,
		SidecarStarted: started,
	})
	if fin.State != "RECORDED" {
		t.Fatalf("unexpected agy-finish state for %s: %+v", alias, fin)
	}
	chInbox := n.call(t, team.Request{
		Op:       "inbox",
		Project:  resp.Project,
		Platform: "antigravity",
		Native:   native,
		Secret:   secret,
		ID:       claim.ID,
	})
	if chInbox.Challenge == "" {
		t.Fatalf("agy %s inbox --id %s did not return challenge", alias, claim.ID)
	}
	ver := n.call(t, team.Request{
		Op:        "verify",
		Project:   resp.Project,
		Platform:  "antigravity",
		Native:    native,
		Secret:    secret,
		Challenge: chInbox.Challenge,
	})
	if ver.Self.State != "READY" {
		t.Fatalf("agy %s verify state=%s, want READY", alias, ver.Self.State)
	}
	return e2eSession{
		node: n, platform: "antigravity", native: native, secret: secret,
		alias: ver.Self.Alias, memberID: ver.Self.ID, project: resp.Project,
	}
}

func sendResolved(t *testing.T, from, to e2eSession, text, wantRoute string) team.Response {
	t.Helper()
	resReq := from.req("resolve")
	resReq.Target = "@" + to.alias
	res := from.node.call(t, resReq)
	if res.Route != wantRoute {
		t.Fatalf("%s(%s) -> %s(%s): resolve route=%q, want %q", from.node.name, from.alias, to.node.name, to.alias, res.Route, wantRoute)
	}
	msgID, err := newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	sendReq := from.req("send")
	sendReq.ID = msgID
	sendReq.Target = "@" + to.alias
	sendReq.Query = res.Target
	sendReq.Route = res.Route
	sendReq.MsgType = "task"
	sendReq.Text = text
	sent := from.node.call(t, sendReq)
	if sent.Route != wantRoute || sent.ID == "" {
		t.Fatalf("%s -> %s: send resp=%+v, want route=%q", from.alias, to.alias, sent, wantRoute)
	}
	return sent
}

func deliverAndConsume(t *testing.T, rec *e2eCodexRecorder, to e2eSession, msgID, wantText string) {
	t.Helper()
	switch to.platform {
	case "codex":
		payload := rec.waitNotice(t, to.native, msgID)
		if !strings.Contains(payload, msgID) {
			t.Fatalf("codex %s pointer_v1 payload missing id %s: %q", to.alias, msgID, payload)
		}
	case "claude":
		waitCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		wresp, err := teamCall(waitCtx, to.node.home, to.req("wait"))
		if err != nil {
			t.Fatalf("claude %s wait failed: %v", to.alias, err)
		}
		if len(wresp.Messages) == 0 || wresp.Messages[0].ID != msgID {
			t.Fatalf("claude %s wait got %+v, want msg %s", to.alias, wresp.Messages, msgID)
		}
		callMS := int64(3)
		resReq := to.req("result")
		resReq.ID = msgID
		resReq.State = "ATTEMPTED"
		resReq.DeliveryFormat = teamDeliveryFormatPointer
		resReq.DeliveryDigest = sha256Hex("pointer_v1:" + msgID)
		resReq.CallMS = &callMS
		to.node.call(t, resReq)
	case "antigravity":
		pullReq := to.req("pull")
		pull := to.node.call(t, pullReq)
		if pull.ID != msgID {
			t.Fatalf("agy %s pull got %+v, want id %s", to.alias, pull, msgID)
		}
	default:
		t.Fatalf("unknown platform %s", to.platform)
	}

	inReq := to.req("inbox")
	inReq.ID = msgID
	in := to.node.call(t, inReq)
	if len(in.Messages) != 1 || in.Messages[0].ID != msgID || in.Messages[0].Text != wantText {
		t.Fatalf("%s inbox(%s) got %+v, want text %q", to.alias, msgID, in.Messages, wantText)
	}
	ackReq := to.req("ack")
	ackReq.ID = msgID
	ack := to.node.call(t, ackReq)
	if ack.Disposition != "first" {
		t.Fatalf("%s ack(%s) disposition=%q, want first", to.alias, msgID, ack.Disposition)
	}
	consReq := to.req("consume")
	consReq.ID = msgID
	cons := to.node.call(t, consReq)
	if cons.State != "CONSUMED" {
		t.Fatalf("%s consume(%s) state=%q, want CONSUMED", to.alias, msgID, cons.State)
	}
}

func TestLanE2EPureLocalUnregisteredWorksOffline(t *testing.T) {
	setLanE2EEnv(t)
	rec := newE2ECodexRecorder(t)

	node := newE2ENode(t, "local-only")
	node.start(t, false)
	sidecarKey := node.writeSidecarKey(t)

	codexSess := joinAndVerifyCodex(t, node, rec, "create", "LocalOnlyProj", "11111111-1111-4111-8111-111111111001", "master", "lead")
	claudeSess := joinAndVerifyClaude(t, node, codexSess.project, "22222222-2222-4222-8222-222222222001", "cl-local", "dev")
	agySess := joinAndVerifyAGY(t, node, sidecarKey, codexSess.project, "33333333-3333-4333-8333-333333333001", "ag-local", "qa")

	// Local cross-agent send -> deliver -> ack -> consume.
	sent := sendResolved(t, codexSess, claudeSess, "offline local ping", "center")
	deliverAndConsume(t, rec, claudeSess, sent.ID, "offline local ping")
	sentAGY := sendResolved(t, claudeSess, agySess, "offline local agy", "agy_sidecar")
	deliverAndConsume(t, rec, agySess, sentAGY.ID, "offline local agy")

	// Assert pure-local LAN state and zero machine identity files.
	st := node.lanStatus(t)
	if st.Registered {
		t.Fatalf("expected Registered=false in pure-local mode")
	}
	if st.ListenAddr != "" {
		t.Fatalf("expected empty ListenAddr in pure-local mode, got %q", st.ListenAddr)
	}
	if len(st.TeamMachines) != 0 {
		t.Fatalf("expected empty TeamMachines in pure-local mode, got %+v", st.TeamMachines)
	}
	for _, fn := range []string{"machine-id.key", "machine-id.pem"} {
		if _, err := os.Stat(filepath.Join(node.home, "lan", fn)); !os.IsNotExist(err) {
			t.Fatalf("expected %s not to exist in pure-local mode (err=%v)", fn, err)
		}
	}
}

func TestLanE2EMachineRegistrationAndRebootIPChange(t *testing.T) {
	setLanE2EEnv(t)
	rec := newE2ECodexRecorder(t)
	regStore, regSrv := startLoopbackRegServer(t)

	nodeA := newE2ENode(t, "pc-a")
	nodeB := newE2ENode(t, "pc-b")
	nodeA.start(t, false)
	nodeB.start(t, false)

	if sd := nodeA.lanCall(t, lanLocalRequest{Op: "set-directory", DirectoryURL: regSrv.URL}); !sd.OK {
		t.Fatalf("set-directory A failed: %+v", sd)
	}
	if sd := nodeB.lanCall(t, lanLocalRequest{Op: "set-directory", DirectoryURL: regSrv.URL}); !sd.OK {
		t.Fatalf("set-directory B failed: %+v", sd)
	}

	// On A: create SharedProj (with pre-existing member + task T-001) and SecretLocal.
	sharedMaster := joinAndVerifyCodex(t, nodeA, rec, "create", "SharedProj", "11111111-1111-4111-8111-111111112001", "master", "lead")
	taskReq := sharedMaster.req("task-create")
	taskReq.Task = &team.TaskRequest{ID: "T-001", Title: "Pre-existing task", Summary: "created before sharing"}
	if tr := nodeA.call(t, taskReq); tr.Task == nil || tr.Task.TaskID != "T-001" {
		t.Fatalf("create T-001 failed: %+v", tr)
	}
	_ = joinAndVerifyCodex(t, nodeA, rec, "create", "SecretLocal", "11111111-1111-4111-8111-111111112002", "secret-master", "private")

	// Share only SharedProj and attach B using the invite code.
	shareResp := nodeA.lanCall(t, lanLocalRequest{Op: "share", Project: sharedMaster.project})
	if !shareResp.OK || shareResp.ListenAddr == "" || !strings.HasPrefix(shareResp.JoinCode, "agl1:") {
		t.Fatalf("share SharedProj failed: %+v", shareResp)
	}
	jc, err := lan.DecodeJoinCode(shareResp.JoinCode)
	if err != nil {
		t.Fatal(err)
	}
	machineIDA := shareResp.MachineID
	port1 := e2ePortFromAddr(t, shareResp.ListenAddr)
	if att := nodeB.lanCall(t, lanLocalRequest{Op: "attach", Code: shareResp.JoinCode}); !att.OK {
		t.Fatalf("attach B failed: %+v", att)
	}

	// Stop A completely and restart on a brand-new loopback port.
	nodeA.stop(t)
	nodeA.start(t, true)

	// Verify A preserves machine_id and re-publishes its new port via /v1/publish.
	stA2 := nodeA.lanStatus(t)
	if stA2.MachineID != machineIDA {
		t.Fatalf("machine_id changed after reboot: want %s got %s", machineIDA, stA2.MachineID)
	}
	pubKey := directory.KeyFor(jc.Locator)
	var port2 int
	waitUntil(t, 8*time.Second, "A listens and re-publishes new port", func() bool {
		st := nodeA.lanStatus(t)
		if st.ListenAddr == "" {
			return false
		}
		p := e2ePortFromAddr(t, st.ListenAddr)
		ann, err := regStore.Lookup(pubKey, machineIDA, time.Now())
		if err != nil {
			return false
		}
		if ann.Port == p {
			port2 = p
			return true
		}
		return false
	})
	_ = port1
	_ = port2

	// Join B codex to SharedProj without any manual address update; B resolves new port via /v1/lookup.
	bCodex := joinAndVerifyCodex(t, nodeB, rec, "join", sharedMaster.project, "22222222-2222-4222-8222-222222222001", "b-codex", "worker")

	memResp := nodeB.call(t, bCodex.req("members"))
	if len(memResp.Members) < 2 {
		t.Fatalf("B members after A reboot got %+v", memResp.Members)
	}
	tlBase := bCodex.req("task-list")
	tlBase.Task = &team.TaskRequest{}
	tlResp := nodeB.call(t, tlBase)
	foundT001 := false
	for _, tk := range tlResp.Tasks {
		if tk.TaskID == "T-001" {
			foundT001 = true
		}
	}
	if !foundT001 {
		t.Fatalf("B task-list after A reboot missing T-001: %+v", tlResp.Tasks)
	}
	// Verify directory helper can also read live announcement cleanly.
	dirClient, err := directory.NewClient(regSrv.URL, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer dirClient.Close()
	ann, err := dirClient.Lookup(context.Background(), pubKey, machineIDA, true)
	if err != nil || ann.Port != port2 {
		t.Fatalf("directory Lookup expected port %d, got ann=%+v err=%v", port2, ann, err)
	}
}

func TestLanE2ECrossMachineThreeAgentsAndR67Parity(t *testing.T) {
	setLanE2EEnv(t)
	rec := newE2ECodexRecorder(t)
	_, regSrv := startLoopbackRegServer(t)

	nodeA := newE2ENode(t, "center-a")
	nodeB := newE2ENode(t, "peer-b")
	nodeA.start(t, false)
	nodeB.start(t, false)
	sidecarA := nodeA.writeSidecarKey(t)
	sidecarB := nodeB.writeSidecarKey(t)

	if sd := nodeA.lanCall(t, lanLocalRequest{Op: "set-directory", DirectoryURL: regSrv.URL}); !sd.OK {
		t.Fatalf("set-directory A failed: %+v", sd)
	}

	// Create and share SharedProj on A, attach B via invite code.
	aCodex := joinAndVerifyCodex(t, nodeA, rec, "create", "SharedProj", "11111111-1111-4111-8111-111111113001", "a-master", "lead")
	shareResp := nodeA.lanCall(t, lanLocalRequest{Op: "share", Project: aCodex.project})
	if !shareResp.OK {
		t.Fatalf("share failed: %+v", shareResp)
	}
	if att := nodeB.lanCall(t, lanLocalRequest{Op: "attach", Code: shareResp.JoinCode}); !att.OK {
		t.Fatalf("attach B failed: %+v", att)
	}

	// Join & verify remaining 5 sessions (A: Claude + AGY; B: Codex + Claude + AGY).
	aCodex2 := joinAndVerifyCodex(t, nodeA, rec, "join", aCodex.project, "11111111-1111-4111-8111-111111113002", "a-codex2", "helper")
	aClaude := joinAndVerifyClaude(t, nodeA, aCodex.project, "11111111-1111-4111-8111-111111113003", "a-claude", "backend")
	aAGY := joinAndVerifyAGY(t, nodeA, sidecarA, aCodex.project, "11111111-1111-4111-8111-111111113004", "a-agy", "review")

	bCodex := joinAndVerifyCodex(t, nodeB, rec, "join", aCodex.project, "22222222-2222-4222-8222-222222223001", "b-codex", "frontend")
	bClaude := joinAndVerifyClaude(t, nodeB, aCodex.project, "22222222-2222-4222-8222-222222223002", "b-claude", "qa")
	bClaude2 := joinAndVerifyClaude(t, nodeB, aCodex.project, "22222222-2222-4222-8222-222222223003", "b-claude2", "qa2")
	bAGY := joinAndVerifyAGY(t, nodeB, sidecarB, aCodex.project, "22222222-2222-4222-8222-222222223004", "b-agy", "ops")

	// Verify lan-bindings persisted on B for all 4 remote sessions.
	for _, s := range []e2eSession{bCodex, bClaude, bClaude2, bAGY} {
		proj, found, err := readLanSessionBinding(nodeB.home, s.platform, s.native)
		if err != nil || !found || proj != aCodex.project {
			t.Fatalf("lan-binding missing for B %s/%s: proj=%q found=%v err=%v", s.platform, s.native, proj, found, err)
		}
	}

	// Cross-machine 8 key directions.
	cases := []struct {
		from, to  e2eSession
		wantRoute string
		text      string
	}{
		{aCodex, bCodex, "center", "A-codex to B-codex"},
		{bCodex, aCodex, "center", "B-codex to A-codex"},
		{aClaude, bClaude, "center", "A-claude to B-claude"},
		{bClaude, aClaude, "center", "B-claude to A-claude"},
		{aCodex, bClaude, "center", "A-codex to B-claude"},
		{bClaude, aCodex, "center", "B-claude to A-codex"},
		{aCodex, bAGY, "agy_sidecar", "A-codex to B-agy"},
		{bAGY, aAGY, "agy_sidecar", "B-agy to A-agy"},
	}
	for _, tc := range cases {
		sent := sendResolved(t, tc.from, tc.to, tc.text, tc.wantRoute)
		deliverAndConsume(t, rec, tc.to, sent.ID, tc.text)
	}

	// Same-machine same-platform MUST still be rejected with native guidance error.
	for _, sp := range []struct{ from, to e2eSession }{
		{aCodex, aCodex2},
		{bClaude, bClaude2},
	} {
		resReq := sp.from.req("resolve")
		resReq.Target = "@" + sp.to.alias
		if _, err := sp.from.node.callErr(resReq); err == nil || !strings.Contains(strings.ToLower(err.Error()), "native") {
			t.Fatalf("expected same-machine same-platform rejection for %s->%s, got %v", sp.from.alias, sp.to.alias, err)
		}
	}

	// R6.7 parity: master grants task-tracker to B codex, then B runs task-create/list/update and A runs task-accept.
	ttReq := aCodex.req("task-tracker")
	ttReq.Target = "@" + bCodex.alias
	ttReq.Task = &team.TaskRequest{Enabled: true}
	nodeA.call(t, ttReq)

	tcReq := bCodex.req("task-create")
	tcReq.Task = &team.TaskRequest{
		ID: "T-101", Title: "Cross-machine task", Owner: "@" + bCodex.alias, Reviewer: "@" + aClaude.alias,
	}
	tcResp := nodeB.call(t, tcReq)
	if tcResp.Task == nil || tcResp.Task.TaskID != "T-101" {
		t.Fatalf("B task-create failed: %+v", tcResp)
	}
	tlBase := bCodex.req("task-list")
	tlBase.Task = &team.TaskRequest{}
	tlResp := nodeB.call(t, tlBase)
	if len(tlResp.Tasks) == 0 || tlResp.Tasks[0].TaskID != "T-101" {
		t.Fatalf("B task-list failed: %+v", tlResp.Tasks)
	}
	tuReq := bCodex.req("task-update")
	tuReq.Task = &team.TaskRequest{ID: "T-101", State: "IN_REVIEW", StateSet: true, Summary: "ready for review", SummarySet: true}
	tuResp := nodeB.call(t, tuReq)
	if tuResp.Task == nil || tuResp.Task.State != "IN_REVIEW" {
		t.Fatalf("B task-update failed: %+v", tuResp)
	}
	taReq := aClaude.req("task-accept")
	taReq.Task = &team.TaskRequest{ID: "T-101", Decision: "PASS", Note: "looks good"}
	taResp := nodeA.call(t, taReq)
	if taResp.Task == nil || taResp.Task.State != "DONE" {
		t.Fatalf("A task-accept failed: %+v", taResp)
	}

	// R6.7 parity: checkpoint + cross-machine takeover (authorize on master A + execute on B).
	tkMsg := sendResolved(t, aCodex, bClaude, "takeover target work", "center")
	waitCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	wresp, err := teamCall(waitCtx, bClaude.node.home, bClaude.req("wait"))
	cancel()
	if err != nil || len(wresp.Messages) == 0 || wresp.Messages[0].ID != tkMsg.ID {
		t.Fatalf("bClaude wait takeover msg failed: resp=%+v err=%v", wresp, err)
	}
	ackReq := bClaude.req("ack")
	ackReq.ID = tkMsg.ID
	nodeB.call(t, ackReq)

	cpReq := bClaude.req("checkpoint")
	cpReq.ID = tkMsg.ID
	cpReq.WorkStage = "INTERRUPTED"
	cpReq.AnomalyKind = "RESPONSE_BLOCKED"
	cpReq.Summary = "half done on B"
	cpReq.Remaining = "finish tests"
	cpResp := nodeB.call(t, cpReq)
	if cpResp.WorkStage != "INTERRUPTED" {
		t.Fatalf("checkpoint failed: %+v", cpResp)
	}

	authReq := aCodex.req("takeover-authorize")
	authReq.ID = tkMsg.ID
	authReq.Target = "@" + bCodex.alias
	authReq.Reason = "handoff to B codex"
	nodeA.call(t, authReq)

	prevReq := bCodex.req("takeover-preview")
	prevReq.ID = tkMsg.ID
	prevResp := nodeB.call(t, prevReq)
	if prevResp.TakeoverPreview == nil || !prevResp.TakeoverPreview.CanTakeover {
		t.Fatalf("takeover-preview failed: %+v", prevResp)
	}
	toReq := bCodex.req("takeover")
	toReq.ID = tkMsg.ID
	toReq.ExpectedEpoch = prevResp.TakeoverPreview.OwnerEpoch
	toReq.Reason = "continuing on B"
	toResp := nodeB.call(t, toReq)
	if toResp.Takeover == nil || toResp.Takeover.NewOwnerAlias != bCodex.alias {
		t.Fatalf("cross-machine takeover failed: %+v", toResp)
	}
	consReq := bCodex.req("consume")
	consReq.ID = tkMsg.ID
	if cons := nodeB.call(t, consReq); cons.State != "CONSUMED" {
		t.Fatalf("bCodex consume after takeover failed: %+v", cons)
	}

	// Healthy-center main promotion on A increments main_epoch.
	whoBefore := nodeA.call(t, aCodex.req("whoami"))
	oldEpoch := whoBefore.MainEpoch
	memA := nodeA.call(t, aCodex.req("members"))
	setMainResp := nodeA.call(t, team.Request{
		Op:      "set-main",
		Project: aCodex.project,
		Target:  "@" + aClaude.alias,
		Secret:  nodeA.adminKey(t),
		Limit:   int(memA.Version),
	})
	if setMainResp.State != "MAIN_SET" || setMainResp.MainEpoch != oldEpoch+1 {
		t.Fatalf("set-main failed: oldEpoch=%d resp=%+v", oldEpoch, setMainResp)
	}
}

func TestLanE2EOfflineOutboxReconciliation(t *testing.T) {
	setLanE2EEnv(t)
	rec := newE2ECodexRecorder(t)
	_, regSrv := startLoopbackRegServer(t)

	nodeA := newE2ENode(t, "outbox-a")
	nodeB := newE2ENode(t, "outbox-b")
	nodeA.start(t, false)
	nodeB.start(t, false)

	if sd := nodeA.lanCall(t, lanLocalRequest{Op: "set-directory", DirectoryURL: regSrv.URL}); !sd.OK {
		t.Fatalf("set-directory A failed: %+v", sd)
	}

	aClaude := joinAndVerifyCodex(t, nodeA, rec, "create", "SharedProj", "11111111-1111-4111-8111-111111114001", "a-master", "lead")
	aRecv := joinAndVerifyClaude(t, nodeA, aClaude.project, "11111111-1111-4111-8111-111111114002", "a-claude", "dev")
	sh := nodeA.lanCall(t, lanLocalRequest{Op: "share", Project: aClaude.project})
	if !sh.OK {
		t.Fatalf("share failed: %+v", sh)
	}
	if att := nodeB.lanCall(t, lanLocalRequest{Op: "attach", Code: sh.JoinCode}); !att.OK {
		t.Fatalf("attach B failed: %+v", att)
	}
	bCodex := joinAndVerifyCodex(t, nodeB, rec, "join", aClaude.project, "22222222-2222-4222-8222-222222224001", "b-codex", "worker")

	// Stop Center A completely.
	nodeA.stop(t)

	// B sends while A is offline -> staged locally with STAGED_OFFLINE.
	reqID, err := newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	// Match CLI teamSend preflight resolve while Center A is offline.
	resReq := bCodex.req("resolve")
	resReq.ID = reqID
	resReq.Target = "@" + aRecv.alias
	resResp := nodeB.call(t, resReq)
	if resResp.State != "OFFLINE_STAGE" || resResp.Route != "center" {
		t.Fatalf("expected resolve OFFLINE_STAGE with route=center, got %+v", resResp)
	}
	sendReq := bCodex.req("send")
	sendReq.ID = reqID
	sendReq.Target = "@" + aRecv.alias
	sendReq.Route = "center"
	sendReq.MsgType = "task"
	sendReq.Text = "queued while center offline"
	stagedResp := nodeB.call(t, sendReq)
	if stagedResp.State != "STAGED_OFFLINE" || stagedResp.ID == "" {
		t.Fatalf("expected STAGED_OFFLINE with request_id, got %+v", stagedResp)
	}

	// Assert lan_outbox holds the STAGED item.
	stB := nodeB.lanStatus(t)
	foundStaged := false
	for _, it := range stB.StagedOutbox {
		if it.RequestID == reqID && it.State == "STAGED" {
			foundStaged = true
		}
	}
	if !foundStaged {
		t.Fatalf("expected STAGED outbox item %s, got %+v", reqID, stB.StagedOutbox)
	}

	// Restart Center A on a new loopback port -> auto re-registers -> B auto-flushes outbox.
	nodeA.start(t, true)

	waitUntil(t, 12*time.Second, "B flushes outbox to restarted Center A", func() bool {
		for _, it := range nodeB.lanStatus(t).StagedOutbox {
			if it.RequestID == reqID {
				return false
			}
		}
		return true
	})

	// Receive message on Center A ONCE with exact original request_id.
	waitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	wresp, err := teamCall(waitCtx, aRecv.node.home, aRecv.req("wait"))
	if err != nil {
		t.Fatalf("aRecv wait failed: %v", err)
	}
	if len(wresp.Messages) != 1 || wresp.Messages[0].ID == "" || wresp.Messages[0].Text != "queued while center offline" {
		t.Fatalf("reconciled message mismatch: %+v (want request_id=%s)", wresp.Messages, reqID)
	}
	msgID := wresp.Messages[0].ID
	ackReq := aRecv.req("ack")
	ackReq.ID = msgID
	if ack := nodeA.call(t, ackReq); ack.Disposition != "first" {
		t.Fatalf("ack disposition=%q, want first", ack.Disposition)
	}
	consReq := aRecv.req("consume")
	consReq.ID = msgID
	if cons := nodeA.call(t, consReq); cons.State != "CONSUMED" {
		t.Fatalf("consume state=%q, want CONSUMED", cons.State)
	}

	// Verify no duplicate message arrived on A and exact original request_id was preserved.
	statusA := nodeA.call(t, aRecv.req("status"))
	if statusA.Counts["consumed"] != 1 {
		t.Fatalf("expected exactly 1 consumed (no duplicates), got counts=%+v", statusA.Counts)
	}
	nodeA.stop(t)
	dbA, err := sql.Open("sqlite", filepath.Join(nodeA.home, "team.db"))
	if err != nil {
		t.Fatalf("open A db: %v", err)
	}
	defer dbA.Close()
	var total int
	var storedReqID string
	var consumedAt int64
	if err := dbA.QueryRow(`SELECT COUNT(*) FROM mail_messages`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("expected 1 row in mail_messages, got %d", total)
	}
	if err := dbA.QueryRow(`SELECT request_id, consumed_at FROM mail_messages WHERE id=?`, msgID).Scan(&storedReqID, &consumedAt); err != nil {
		t.Fatal(err)
	}
	if storedReqID != reqID || consumedAt <= 0 {
		t.Fatalf("mail_messages row mismatch: request_id=%q (want %q) consumed_at=%d", storedReqID, reqID, consumedAt)
	}
}

func TestLanE2EStandbyPullBackupAndOnlineMigration(t *testing.T) {
	setLanE2EEnv(t)
	rec := newE2ECodexRecorder(t)
	_, regSrv := startLoopbackRegServer(t)

	oldConfirm := teamConfirmLanMigrate
	teamConfirmLanMigrate = func(projectName, targetMachineName, targetMachineID string) error {
		return nil
	}
	t.Cleanup(func() {
		teamConfirmLanMigrate = oldConfirm
	})

	nodeA := newE2ENode(t, "mig-a")
	nodeB := newE2ENode(t, "mig-b")
	nodeA.start(t, false)
	nodeB.start(t, false)

	if sd := nodeA.lanCall(t, lanLocalRequest{Op: "set-directory", DirectoryURL: regSrv.URL}); !sd.OK {
		t.Fatalf("set-directory A failed: %+v", sd)
	}

	aMaster := joinAndVerifyCodex(t, nodeA, rec, "create", "SharedProj", "11111111-1111-4111-8111-111111115001", "a-master", "lead")
	aClaude := joinAndVerifyClaude(t, nodeA, aMaster.project, "11111111-1111-4111-8111-111111115002", "a-claude", "backend")
	sh := nodeA.lanCall(t, lanLocalRequest{Op: "share", Project: aMaster.project})
	if !sh.OK {
		t.Fatalf("share failed: %+v", sh)
	}
	if att := nodeB.lanCall(t, lanLocalRequest{Op: "attach", Code: sh.JoinCode}); !att.OK {
		t.Fatalf("attach B failed: %+v", att)
	}

	bCodex := joinAndVerifyCodex(t, nodeB, rec, "join", aMaster.project, "22222222-2222-4222-8222-222222225001", "b-codex", "worker")

	// Seed a task (created by @master A, owned by B) and a message before backup/migration.
	tkReq := aMaster.req("task-create")
	tkReq.Task = &team.TaskRequest{ID: "T-201", Title: "Survive migration", Owner: "@" + bCodex.alias}
	if tr := nodeA.call(t, tkReq); tr.Task == nil || tr.Task.TaskID != "T-201" {
		t.Fatalf("task-create failed: %+v", tr)
	}
	msg := sendResolved(t, aMaster, aClaude, "message survives migration", "center")
	deliverAndConsume(t, rec, aClaude, msg.ID, "message survives migration")

	// B enables standby Pull backup (--on then --now).
	if bOn := nodeB.lanCall(t, lanLocalRequest{Op: "backup", Project: aMaster.project, BackupOn: true}); !bOn.OK {
		t.Fatalf("backup --on failed: %+v", bOn)
	}
	bNow := nodeB.lanCall(t, lanLocalRequest{Op: "backup", Project: aMaster.project, BackupNow: true})
	if !bNow.OK {
		t.Fatalf("backup --now failed: %+v", bNow)
	}

	// Assert B opens 0 inbound ports and snapshot file exists.
	stB := nodeB.lanStatus(t)
	if stB.ListenAddr != "" {
		t.Fatalf("standby PC B must have ListenAddr == \"\", got %q", stB.ListenAddr)
	}
	snapPath := filepath.Join(nodeB.home, lanBackupsDirName, aMaster.project+".snapshot.json")
	if _, err := os.Stat(snapPath); err != nil {
		t.Fatalf("expected standby snapshot at %s: %v", snapPath, err)
	}

	// Online migration to B.
	mig := nodeB.lanCall(t, lanLocalRequest{Op: "migrate", Project: aMaster.project})
	if !mig.OK {
		t.Fatalf("migrate failed: %+v", mig)
	}
	if mig.ProjectConfig == nil || mig.ProjectConfig.Epoch != 2 {
		t.Fatalf("expected migrated center B lan_epoch == 2, got %+v", mig.ProjectConfig)
	}
	if mig.ListenAddr == "" {
		t.Fatalf("expected migrated center B to open LAN listener")
	}

	// Retired Center A must reject subsequent write RPCs (send / task-create).
	badSend := aMaster.req("send")
	badSendID, _ := newTeamMessageID()
	badSend.ID = badSendID
	badSend.Target = "@" + aClaude.alias
	badSend.Route = "center"
	badSend.MsgType = "task"
	badSend.Text = "should fail on retired center"
	if _, err := nodeA.callErr(badSend); err == nil || !strings.Contains(strings.ToLower(err.Error()), "retired") {
		t.Fatalf("expected retired center A to reject send, got %v", err)
	}
	badTask := aMaster.req("task-create")
	badTask.Task = &team.TaskRequest{ID: "T-999", Title: "Should fail"}
	if _, err := nodeA.callErr(badTask); err == nil || !strings.Contains(strings.ToLower(err.Error()), "retired") {
		t.Fatalf("expected retired center A to reject task-create, got %v", err)
	}

	// Members, tasks, and messages remain intact on new center B.
	memB := nodeB.call(t, bCodex.req("members"))
	if len(memB.Members) != 3 {
		t.Fatalf("expected 3 members on migrated center B, got %+v", memB.Members)
	}
	tlBReq := bCodex.req("task-list")
	tlBReq.Task = &team.TaskRequest{}
	tlB := nodeB.call(t, tlBReq)
	if len(tlB.Tasks) != 1 || tlB.Tasks[0].TaskID != "T-201" {
		t.Fatalf("expected T-201 intact on migrated center B, got %+v", tlB.Tasks)
	}
	statB := nodeB.call(t, aClaude.req("status"))
	if statB.Counts["consumed"] != 1 {
		t.Fatalf("expected consumed message count=1 intact on migrated center B, got %+v", statB.Counts)
	}

	// Stop A & verify lan_retired=1 persisted in A's SQLite.
	nodeA.stop(t)
	sA, err := team.Open(filepath.Join(nodeA.home, "team.db"))
	if err != nil {
		t.Fatalf("reopen A store: %v", err)
	}
	defer sA.Close()
	cfgA, err := sA.GetLanProject(aMaster.project)
	if err != nil || !cfgA.Retired {
		t.Fatalf("expected A lan_retired=1, got cfg=%+v err=%v", cfgA, err)
	}
}

func TestLanE2E_R68HostOnlyBlockingAndTwoTierBypass(t *testing.T) {
	setLanE2EEnv(t)
	rec := newE2ECodexRecorder(t)

	_, reg := startLoopbackRegServer(t)
	nodeA := newE2ENode(t, "center-a-r68")
	nodeB := newE2ENode(t, "peer-b-r68")
	nodeA.start(t, false)
	nodeB.start(t, false)
	if sd := nodeA.lanCall(t, lanLocalRequest{Op: "set-directory", DirectoryURL: reg.URL}); !sd.OK {
		t.Fatalf("set-directory A failed: %+v", sd)
	}

	aMaster := joinAndVerifyCodex(t, nodeA, rec, "create", "R68Proj", "11111111-1111-4111-8111-111111116801", "master", "master")
	share := nodeA.lanCall(t, lanLocalRequest{Op: "share", Project: aMaster.project})
	if !share.OK {
		t.Fatalf("share failed: %+v", share)
	}
	if att := nodeB.lanCall(t, lanLocalRequest{Op: "attach", Code: share.JoinCode}); !att.OK {
		t.Fatalf("attach failed: %+v", att)
	}

	bLead := joinAndVerifyClaude(t, nodeB, aMaster.project, "22222222-2222-4222-8222-222222226801", "lead-b", "lead")
	bWorker := joinAndVerifyClaude(t, nodeB, aMaster.project, "22222222-2222-4222-8222-222222226802", "worker-b", "worker")

	// Verify /v1/lan/rpc blocks all R6.8 host-only admin-* ops.
	for _, op := range []string{
		"admin-group-create",
		"admin-project-tier",
		"admin-group-notify",
		"admin-session-rotate-authorize",
		"admin-close-historical-unknown",
	} {
		req := team.Request{Op: op, Project: aMaster.project}
		if _, err := nodeB.callErr(req); err == nil {
			t.Fatalf("expected host-only op %s to be blocked over /v1/lan/rpc", op)
		}
	}

	// Host admin on Center A creates tier-2 group with remote B members & switches to two_tier.
	adminKeyA := nodeA.adminKey(t)
	nodeA.call(t, team.Request{
		Op: "admin-group-create", AdminSecret: adminKeyA, Project: aMaster.project,
		GroupID: "ops", GroupName: "运维组", Target: "@" + bLead.alias,
		MemberAliases: bLead.alias + "," + bWorker.alias,
	})
	nodeA.call(t, team.Request{
		Op: "admin-project-tier", AdminSecret: adminKeyA, Project: aMaster.project,
		TierMode: "two_tier", CrossGroupPolicy: "via_lead",
	})

	// Center A -> @group:ops delivers to remote bLead on PC-B.
	msgID, _ := newTeamMessageID()
	sendReq := aMaster.req("send")
	sendReq.ID = msgID
	sendReq.Target = "@group:ops"
	sendReq.Route = "center"
	sendReq.MsgType = "task"
	sendReq.Text = "check cluster"
	sendResp := nodeA.call(t, sendReq)
	if sendResp.ID == "" {
		t.Fatalf("expected sent message ID, got %+v", sendResp)
	}

	// Claim via remote next, then read via mail-inbox-batch (Self must be stripped on remote handle()).
	nextReq := bLead.req("next")
	nodeB.call(t, nextReq)
	ibReq := bLead.req("mail-inbox-batch")
	ibReq.BatchIDs = sendResp.ID
	ibResp := nodeB.call(t, ibReq)
	if len(ibResp.BatchInbox) != 1 || !ibResp.BatchInbox[0].OK {
		t.Fatalf("mail-inbox-batch failed: %+v", ibResp)
	}
	if ibResp.Self.ID != "" {
		t.Fatalf("expected Self stripped on remote mail-inbox-batch, got %+v", ibResp.Self)
	}

	// Remote bLead saves handoff-brief over mTLS.
	brReq := bLead.req("handoff-brief")
	brReq.Goal = "remote brief goal"
	brResp := nodeB.call(t, brReq)
	if brResp.State != "SAVED" {
		t.Fatalf("expected SAVED handoff-brief, got %+v", brResp)
	}

	// Verify OutboxItem BypassTier round-trip.
	sB, err := team.Open(filepath.Join(nodeB.home, "team.db"))
	if err != nil {
		t.Fatalf("open B store: %v", err)
	}
	defer sB.Close()
	outID, _ := newTeamMessageID()
	staged, err := sB.StageOutbox(team.OutboxItem{
		RequestID: outID, Project: aMaster.project,
		SenderPlatform: "claude", SenderNative: bWorker.native, SenderSecret: bWorker.secret,
		Target: "@master", Text: "urgent bypass", MsgType: "task", BypassTier: true,
	})
	if err != nil || !staged.BypassTier {
		t.Fatalf("StageOutbox BypassTier failed: item=%+v err=%v", staged, err)
	}
	// Trigger duplicate with BypassTier=false -> must fail idempotency mismatch.
	if _, err := sB.StageOutbox(team.OutboxItem{
		RequestID: outID, Project: aMaster.project,
		SenderPlatform: "claude", SenderNative: bWorker.native, SenderSecret: bWorker.secret,
		Target: "@master", Text: "urgent bypass", MsgType: "task", BypassTier: false,
	}); err == nil {
		t.Fatalf("expected StageOutbox mismatch error when BypassTier differs")
	}
}

func TestLanE2E_RenamePropagationAndSetDirectory(t *testing.T) {
	setLanE2EEnv(t)
	rec := newE2ECodexRecorder(t)

	_, reg := startLoopbackRegServer(t)
	nodeA := newE2ENode(t, "rename-a")
	nodeB := newE2ENode(t, "rename-b")
	nodeA.start(t, false)
	nodeB.start(t, false)

	// Start in agl1:-only mode (no directory server yet) to verify direct peer rename propagation.
	aMaster := joinAndVerifyCodex(t, nodeA, rec, "create", "RenameProj", "11111111-1111-4111-8111-111111117701", "master", "master")
	share := nodeA.lanCall(t, lanLocalRequest{Op: "share", Project: aMaster.project})
	if !share.OK || share.JoinCode == "" {
		t.Fatalf("share failed: %+v", share)
	}
	if att := nodeB.lanCall(t, lanLocalRequest{Op: "attach", Code: share.JoinCode}); !att.OK {
		t.Fatalf("attach failed: %+v", att)
	}
	_ = joinAndVerifyClaude(t, nodeB, aMaster.project, "22222222-2222-4222-8222-222222227701", "worker-b", "dev")

	// Rename Center A -> Participant B remote snapshot sees new center name and stamped center member name.
	if renA := nodeA.lanCall(t, lanLocalRequest{Op: "rename-machine", Name: "研发主机-A"}); !renA.OK || renA.MachineName != "研发主机-A" {
		t.Fatalf("rename A failed: %+v", renA)
	}
	snapB := nodeB.lanCall(t, lanLocalRequest{Op: "remote-snapshot", Project: aMaster.project})
	if !snapB.OK || snapB.RemoteProjectSnapshot == nil {
		t.Fatalf("remote-snapshot B failed: %+v", snapB)
	}
	if snapB.RemoteProjectSnapshot.CenterMachineName != "研发主机-A" {
		t.Fatalf("B CenterMachineName = %q, want 研发主机-A", snapB.RemoteProjectSnapshot.CenterMachineName)
	}
	var centerMemberSeen bool
	for _, m := range snapB.RemoteProjectSnapshot.Members {
		if m.Alias == aMaster.alias {
			centerMemberSeen = true
			if m.MachineName != "研发主机-A" {
				t.Fatalf("B sees center member MachineName=%q, want 研发主机-A", m.MachineName)
			}
		}
	}
	if !centerMemberSeen {
		t.Fatalf("center member missing from B remote snapshot: %+v", snapB.RemoteProjectSnapshot.Members)
	}

	// Rename Participant B -> Center A reflects new peer name even without a directory server.
	if renB := nodeB.lanCall(t, lanLocalRequest{Op: "rename-machine", Name: "运维机-B"}); !renB.OK || renB.MachineName != "运维机-B" {
		t.Fatalf("rename B failed: %+v", renB)
	}
	waitUntil(t, 5*time.Second, "Center A sees renamed peer 运维机-B", func() bool {
		projects, err := team.ReadDashboard(context.Background(), filepath.Join(nodeA.home, "team.db"))
		if err != nil {
			return false
		}
		for _, p := range projects {
			if p.Project != aMaster.project {
				continue
			}
			for _, m := range p.Members {
				if m.Alias == "worker-b" && m.MachineName == "运维机-B" {
					return true
				}
			}
		}
		return false
	})

	// set-directory saves and clears directory_url without any team code.
	setDir := nodeA.lanCall(t, lanLocalRequest{Op: "set-directory", DirectoryURL: reg.URL})
	if !setDir.OK || setDir.DirectoryURL != reg.URL {
		t.Fatalf("set-directory failed: %+v", setDir)
	}
	if setDir.Warning != "" {
		t.Fatalf("unexpected warning from reachable loopback registry: %q", setDir.Warning)
	}
	clearDir := nodeA.lanCall(t, lanLocalRequest{Op: "set-directory", DirectoryURL: ""})
	if !clearDir.OK || clearDir.DirectoryURL != "" {
		t.Fatalf("clear set-directory failed: %+v", clearDir)
	}
}

func TestLanE2E_QueuedRemoteMessageNoSpinLoopOrTransportLeak(t *testing.T) {
	setLanE2EEnv(t)
	rec := newE2ECodexRecorder(t)

	nodeA := newE2ENode(t, "spin-a")
	nodeB := newE2ENode(t, "spin-b")
	nodeA.start(t, false)
	nodeB.start(t, false)

	aMaster := joinAndVerifyCodex(t, nodeA, rec, "create", "SpinProj", "11111111-1111-4111-8111-111111118801", "master", "master")
	share := nodeA.lanCall(t, lanLocalRequest{Op: "share", Project: aMaster.project})
	if !share.OK || share.JoinCode == "" {
		t.Fatalf("share failed: %+v", share)
	}
	if att := nodeB.lanCall(t, lanLocalRequest{Op: "attach", Code: share.JoinCode}); !att.OK {
		t.Fatalf("attach failed: %+v", att)
	}
	bWorker := joinAndVerifyClaude(t, nodeB, aMaster.project, "22222222-2222-4222-8222-222222228801", "offline-b", "dev")

	// Send a message to the offline remote Claude member so it remains QUEUED.
	_ = sendResolved(t, aMaster, bWorker, "stays queued while offline", "center")

	// Wait for nodeB pump to observe the queued message once, then verify direct
	// poll-dispatch with KnownIDs blocks (does NOT spin-loop immediately).
	time.Sleep(400 * time.Millisecond)

	sB, err := team.Open(filepath.Join(nodeB.home, "team.db"))
	if err != nil {
		t.Fatalf("open B store: %v", err)
	}
	defer sB.Close()
	rp, err := sB.GetRemoteProject(aMaster.project)
	if err != nil {
		t.Fatalf("GetRemoteProject: %v", err)
	}
	lmB := newLanManager(nodeB.home, sB, lanManagerCallbacks{})
	defer lmB.Stop()
	idB, err := lmB.ensureIdentity()
	if err != nil {
		t.Fatalf("ensureIdentity: %v", err)
	}

	var firstReply lanPollDispatchReply
	if err := lmB.callRemoteWithRetry(context.Background(), idB, rp, "/v1/lan/poll-dispatch", lanPollDispatchRequest{
		Project:   aMaster.project,
		TimeoutMS: 1200,
	}, 4*time.Second, &firstReply); err != nil {
		t.Fatalf("first poll-dispatch: %v", err)
	}
	if len(firstReply.Pending) != 1 {
		t.Fatalf("expected 1 queued pending item, got %+v", firstReply.Pending)
	}

	start := time.Now()
	var secondReply lanPollDispatchReply
	if err := lmB.callRemoteWithRetry(context.Background(), idB, rp, "/v1/lan/poll-dispatch", lanPollDispatchRequest{
		Project:   aMaster.project,
		TimeoutMS: 1200,
		KnownIDs:  []string{firstReply.Pending[0].MessageID},
	}, 4*time.Second, &secondReply); err != nil {
		t.Fatalf("second poll-dispatch: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Fatalf("expected poll-dispatch with matching KnownIDs to wait ~1.2s (no spin-loop), returned in %v", elapsed)
	}

	// Verify transport cache reuses a single *http.Transport across repeated calls.
	lmB.transportMu.Lock()
	trCount := len(lmB.transports)
	lmB.transportMu.Unlock()
	if trCount != 1 {
		t.Fatalf("expected exactly 1 cached transport on lmB, got %d", trCount)
	}
}

func TestLanE2E_CenterMigrationNormalizesLocalMembersAndAllowlist(t *testing.T) {
	setLanE2EEnv(t)
	rec := newE2ECodexRecorder(t)

	oldConfirm := teamConfirmLanMigrate
	teamConfirmLanMigrate = func(projectName, targetMachineName, targetMachineID string) error {
		return nil
	}
	t.Cleanup(func() { teamConfirmLanMigrate = oldConfirm })

	nodeA := newE2ENode(t, "miga-a")
	nodeB := newE2ENode(t, "miga-b")
	nodeA.start(t, false)
	nodeB.start(t, false)

	aMaster := joinAndVerifyCodex(t, nodeA, rec, "create", "MigA", "11111111-1111-4111-8111-111111119901", "master", "master")
	share := nodeA.lanCall(t, lanLocalRequest{Op: "share", Project: aMaster.project})
	if !share.OK {
		t.Fatalf("share failed: %+v", share)
	}
	if att := nodeB.lanCall(t, lanLocalRequest{Op: "attach", Code: share.JoinCode}); !att.OK {
		t.Fatalf("attach failed: %+v", att)
	}
	stA := nodeA.lanStatus(t)
	stB := nodeB.lanStatus(t)
	// opStatus must return the attached peer in SharedProjects[].Peers (without exposing PublicKey).
	foundPeer := false
	for _, sp := range nodeA.lanStatus(t).SharedProjects {
		if sp.Project == aMaster.project {
			if !sp.HasJoinToken {
				t.Fatalf("expected HasJoinToken=true on shared project, got %+v", sp)
			}
			for _, peer := range sp.Peers {
				if peer.MachineID == stB.MachineID && peer.State == "ACTIVE" && len(peer.PublicKey) == 0 {
					foundPeer = true
				}
			}
		}
	}
	if !foundPeer {
		t.Fatalf("expected active peer B in SharedProjects[].Peers (with redacted PublicKey), got %+v", nodeA.lanStatus(t).SharedProjects)
	}

	bDev := joinAndVerifyClaude(t, nodeB, aMaster.project, "22222222-2222-4222-8222-222222229901", "b-dev", "dev")
	if mig := nodeB.lanCall(t, lanLocalRequest{Op: "migrate", Project: aMaster.project}); !mig.OK {
		t.Fatalf("migrate failed: %+v", mig)
	}

	// On new Center B, b-dev MUST now be normalized as a local member (machine_id="").
	projectsB, err := team.ReadDashboard(context.Background(), filepath.Join(nodeB.home, "team.db"))
	if err != nil || len(projectsB) != 1 {
		t.Fatalf("ReadDashboard B: %+v err=%v", projectsB, err)
	}
	for _, m := range projectsB[0].Members {
		if m.Alias == bDev.alias && m.MachineID != "" {
			t.Fatalf("expected migrated local member %s MachineID == \"\", got %q", bDev.alias, m.MachineID)
		}
	}
	// Retiring Center A must remain authorized on new Center B despite allowlist.
	sB, err := team.Open(filepath.Join(nodeB.home, "team.db"))
	if err != nil {
		t.Fatalf("open B store: %v", err)
	}
	defer sB.Close()
	ok, err := sB.CanMachineAccessProject(aMaster.project, stA.MachineID)
	if err != nil || !ok {
		t.Fatalf("expected old Center A allowed on new Center B after migration, got ok=%v err=%v", ok, err)
	}
}

func TestLanE2EProfileSelfAndMasterRoleUpdate(t *testing.T) {
	setLanE2EEnv(t)
	rec := newE2ECodexRecorder(t)

	nodeA := newE2ENode(t, "prof-a")
	nodeB := newE2ENode(t, "prof-b")
	nodeA.start(t, false)
	nodeB.start(t, false)

	aMaster := joinAndVerifyCodex(t, nodeA, rec, "create", "ProfProj", "11111111-1111-4111-8111-11111111aa01", "a-master", "coordinator")
	share := nodeA.lanCall(t, lanLocalRequest{Op: "share", Project: aMaster.project})
	if !share.OK {
		t.Fatalf("share failed: %+v", share)
	}
	if att := nodeB.lanCall(t, lanLocalRequest{Op: "attach", Code: share.JoinCode}); !att.OK {
		t.Fatalf("attach B failed: %+v", att)
	}
	bWorker := joinAndVerifyCodex(t, nodeB, rec, "join", aMaster.project, "22222222-2222-4222-8222-22222222aa01", "member-43", "")

	// 1. Participant executes profile-bound (--self-only) with uppercase project UUID and matching version.
	whoB := nodeB.call(t, bWorker.req("whoami"))
	selfReq := bWorker.req("profile-bound")
	selfReq.Project = strings.ToUpper(aMaster.project)
	selfReq.Alias = bWorker.alias
	selfReq.Role = "Mac 端核心开发"
	selfReq.Limit = int(whoB.Version)
	selfRes := nodeB.call(t, selfReq)
	if selfRes.Self.Role != "Mac 端核心开发" || selfRes.Version != whoB.Version+1 {
		t.Fatalf("remote profile-bound failed: %+v", selfRes)
	}
	// Verify visible from host nodeA.
	memA := nodeA.call(t, aMaster.req("members"))
	found := false
	for _, m := range memA.Members {
		if m.Alias == bWorker.alias && m.Role == "Mac 端核心开发" && m.RoleSource == "explicit" {
			found = true
		}
	}
	if !found {
		t.Fatalf("host roster did not reflect remote profile-bound update: %+v", memA.Members)
	}

	// 2. Participant forgets --self-only for own alias -> clear error (not HTTP 400).
	missSelf := bWorker.req("profile-member")
	missSelf.Alias = bWorker.alias
	missSelf.Role = "Should Fail"
	if _, err := nodeB.callErr(missSelf); err == nil || !strings.Contains(err.Error(), "requires --self-only") || strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("expected clear self-only error, got %v", err)
	}

	// 3. Participant tries to update master's role -> clear master-only error.
	notMaster := bWorker.req("profile-member")
	notMaster.Alias = aMaster.alias
	notMaster.Role = "Hijack"
	if _, err := nodeB.callErr(notMaster); err == nil || !strings.Contains(err.Error(), "only the current READY project @master") {
		t.Fatalf("expected clear master-only error, got %v", err)
	}

	// 4. Participant sends wrong project UUID -> clear scope mismatch error (not HTTP 400).
	wrongProj := bWorker.req("profile-bound")
	wrongProj.Project = "99999999-9999-4999-8999-999999999999"
	wrongProj.Alias = bWorker.alias
	wrongProj.Role = "Wrong Proj"
	if _, err := nodeB.callErr(wrongProj); err == nil || !strings.Contains(err.Error(), "does not match the authenticated member") || strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("expected clear scope mismatch error, got %v", err)
	}

	// 5. Host @master updates remote @member-43 with stale version (fails) and exact version (succeeds).
	staleMaster := aMaster.req("profile-member")
	staleMaster.Alias = bWorker.alias
	staleMaster.Role = "跨机联调负责人"
	staleMaster.Limit = int(selfRes.Version - 1)
	if _, err := nodeA.callErr(staleMaster); err == nil || !strings.Contains(err.Error(), "directory changed") {
		t.Fatalf("expected stale version error, got %v", err)
	}
	masterUpd := staleMaster
	masterUpd.Limit = int(selfRes.Version)
	masterRes := nodeA.call(t, masterUpd)
	if masterRes.Target != "@"+bWorker.alias || len(masterRes.Members) != 1 || masterRes.Members[0].Role != "跨机联调负责人" {
		t.Fatalf("master profile-member failed: %+v", masterRes)
	}
	// Verify immediately visible on participant nodeB whoami/members.
	whoB2 := nodeB.call(t, bWorker.req("whoami"))
	if whoB2.Self.Role != "跨机联调负责人" || whoB2.Version != masterRes.Version {
		t.Fatalf("participant did not see master role update: %+v", whoB2)
	}
	// Verify ROLE_UPDATED event logged on host.
	sA, err := team.Open(filepath.Join(nodeA.home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer sA.Close()
	evResp, err := sA.Do(team.Request{Op: "events", Project: aMaster.project, Platform: aMaster.platform, Native: aMaster.native, Secret: aMaster.secret})
	if err != nil {
		t.Fatal(err)
	}
	hasRoleEv := false
	for _, ev := range evResp.Events {
		if ev.Kind == "ROLE_UPDATED" && ev.Alias == bWorker.alias {
			hasRoleEv = true
		}
	}
	if !hasRoleEv {
		t.Fatalf("expected ROLE_UPDATED event in host member_events: %+v", evResp.Events)
	}

	// 6. Transfer master to remote @member-43 -> remote master can update host member's role over LAN.
	if _, err := sA.SetMain(aMaster.project, "@"+bWorker.alias, masterRes.Version); err != nil {
		t.Fatal(err)
	}
	remoteMasterUpd := bWorker.req("profile-member")
	remoteMasterUpd.Alias = aMaster.alias
	remoteMasterUpd.Role = "原主控顾问"
	rmRes := nodeB.call(t, remoteMasterUpd)
	if rmRes.Target != "@"+aMaster.alias || len(rmRes.Members) != 1 || rmRes.Members[0].Role != "原主控顾问" {
		t.Fatalf("remote master profile-member failed: %+v", rmRes)
	}
}
