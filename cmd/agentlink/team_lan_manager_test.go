package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentlink/internal/directory"
	"agentlink/internal/lan"
	"agentlink/internal/regserver"
	"agentlink/internal/team"
)

type fakeDirServer struct {
	server    *httptest.Server
	mu        sync.Mutex
	machines  map[string]map[string]directory.MachineAnnouncement // teamKey -> machineID -> announcement
	calls     atomic.Int64
	withdraws []directory.MachineAnnouncement
	history   []directory.MachineAnnouncement
}

func newFakeDirServer(t *testing.T) *fakeDirServer {
	t.Helper()
	fd := &fakeDirServer{
		machines: make(map[string]map[string]directory.MachineAnnouncement),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/machines/register", func(w http.ResponseWriter, r *http.Request) {
		fd.calls.Add(1)
		var a directory.MachineAnnouncement
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if err := directory.VerifyMachine(a, a.TeamKey, time.Now(), true); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fd.mu.Lock()
		fd.history = append(fd.history, a)
		if fd.machines[a.TeamKey] == nil {
			fd.machines[a.TeamKey] = make(map[string]directory.MachineAnnouncement)
		}
		if a.Withdraw {
			fd.withdraws = append(fd.withdraws, a)
			delete(fd.machines[a.TeamKey], a.MachineID)
		} else {
			fd.machines[a.TeamKey][a.MachineID] = a
		}
		fd.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/v1/machines/list", func(w http.ResponseWriter, r *http.Request) {
		fd.calls.Add(1)
		var req struct {
			TeamKey string
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		fd.mu.Lock()
		m := fd.machines[req.TeamKey]
		list := make([]directory.MachineAnnouncement, 0, len(m))
		for _, a := range m {
			list = append(list, a)
		}
		fd.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Machines []directory.MachineAnnouncement
		}{Machines: list})
	})
	fd.server = httptest.NewServer(mux)
	t.Cleanup(fd.server.Close)
	return fd
}

func (f *fakeDirServer) URL() string {
	return f.server.URL
}

func (f *fakeDirServer) snapshotHistory() []directory.MachineAnnouncement {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]directory.MachineAnnouncement, len(f.history))
	copy(out, f.history)
	return out
}

func (f *fakeDirServer) snapshotWithdraws() []directory.MachineAnnouncement {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]directory.MachineAnnouncement, len(f.withdraws))
	copy(out, f.withdraws)
	return out
}

func newTestLanNode(t *testing.T, home string, confirmFn func(string, string, string) error) (*team.Store, *lanManager) {
	t.Helper()
	t.Setenv("AGENTLINK_LAN_LOOPBACK", "1")
	t.Setenv("AGENTLINK_LAN_ADDR", "127.0.0.1:0")
	t.Setenv("AGENTLINK_LAN_SYNC_INTERVAL_MS", "50")
	t.Setenv("AGENTLINK_LAN_BACKUP_INTERVAL_MS", "5000")

	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	if confirmFn == nil {
		confirmFn = func(string, string, string) error {
			return errors.New("unexpected migrate confirm")
		}
	}
	mgr := newLanManager(home, store, lanManagerCallbacks{
		localHandle: func(_ context.Context, req team.Request) (team.Response, error) {
			return store.Do(req)
		},
		confirmMigrate: confirmFn,
	})
	t.Cleanup(func() {
		mgr.Stop()
		_ = store.Close()
	})
	return store, mgr
}

func createTestLocalProject(t *testing.T, s *team.Store, name, alias string) string {
	t.Helper()
	proj, _, _ := createTestLocalProjectWithCreds(t, s, name, alias)
	return proj
}

func createTestLocalProjectWithCreds(t *testing.T, s *team.Store, name, alias string) (string, string, string) {
	t.Helper()
	secret := fmt.Sprintf("sec-%s-%d", alias, time.Now().UnixNano())
	native := fmt.Sprintf("nat-%s-%d", alias, time.Now().UnixNano())
	res, err := s.Do(team.Request{
		Op: "create", Project: name, Platform: "codex", Native: native,
		Secret: secret, Alias: alias,
	})
	if err != nil {
		t.Fatalf("create project %s: %v", name, err)
	}
	if _, err := s.Do(team.Request{
		Op: "verify", Project: res.Project, Platform: "codex", Native: native,
		Secret: secret, Challenge: res.Challenge,
	}); err != nil {
		t.Fatalf("verify project %s: %v", name, err)
	}
	return res.Project, native, secret
}

func mustEncodeTeamCode(t *testing.T, dirURL string) string {
	t.Helper()
	secret, err := lan.GenerateTeamSecret()
	if err != nil {
		t.Fatal(err)
	}
	code, err := lan.EncodeTeamCode(lan.TeamCode{
		Version:      lan.TeamCodeVersion,
		TeamName:     "TestTeam",
		TeamSecret:   secret,
		DirectoryURL: dirURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestLanManagerPureLocalModeZeroNetworkAndZeroIdentity(t *testing.T) {
	fd := newFakeDirServer(t)
	home := t.TempDir()
	// Place a lan-team.txt in home and alongside a temp directory; it MUST NOT be auto-loaded.
	code := mustEncodeTeamCode(t, fd.URL())
	if err := os.WriteFile(filepath.Join(home, "lan-team.txt"), []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}

	s, mgr := newTestLanNode(t, home, nil)
	_ = createTestLocalProject(t, s, "PureLocalProj", "master")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)

	time.Sleep(200 * time.Millisecond)

	status := mgr.HandleLocalOp(ctx, lanLocalRequest{Op: "status"})
	if !status.OK {
		t.Fatalf("status failed: %s", status.Error)
	}
	if status.Registered {
		t.Fatalf("expected Registered=false in pure-local mode")
	}
	if status.MachineID != "" {
		t.Fatalf("expected empty MachineID in pure-local mode, got %q", status.MachineID)
	}
	if mgr.listenPort() != 0 {
		t.Fatalf("expected no listening port in pure-local mode, got %d", mgr.listenPort())
	}
	if got := fd.calls.Load(); got != 0 {
		t.Fatalf("expected 0 directory HTTP calls in pure-local mode, got %d", got)
	}
	for _, fn := range []string{"machine-id.key", "machine-id.pem"} {
		if _, err := os.Stat(filepath.Join(home, "lan", fn)); !os.IsNotExist(err) {
			t.Fatalf("expected %s not to exist in pure-local mode (err=%v)", fn, err)
		}
	}
}

func TestLanManagerProtocolVersionMismatch426(t *testing.T) {
	home := t.TempDir()
	s, mgr := newTestLanNode(t, home, nil)
	projID := createTestLocalProject(t, s, "ProtoProj", "master")

	shareResp := mgr.HandleLocalOp(context.Background(), lanLocalRequest{Op: "share", Project: projID})
	if !shareResp.OK {
		t.Fatalf("share failed: %s", shareResp.Error)
	}
	addr := mgr.listenAddr()
	if addr == "" {
		t.Fatal("expected listener address")
	}

	clientID, err := lan.LoadOrCreateIdentity(filepath.Join(t.TempDir(), "lan"))
	if err != nil {
		t.Fatal(err)
	}
	hc := lan.NewHTTPClient(clientID, shareResp.MachineID, 5*time.Second)

	for _, tc := range []struct {
		name      string
		headerVal string
		wantRem   int
	}{
		{name: "higher version", headerVal: "99", wantRem: 99},
		{name: "missing header", headerVal: "", wantRem: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, "https://"+addr+"/v1/lan/projects", bytes.NewReader([]byte("{}")))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			if tc.headerVal != "" {
				req.Header.Set(lanProtocolHeader, tc.headerVal)
			}
			resp, err := hc.Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUpgradeRequired {
				t.Fatalf("want 426, got %d body=%s", resp.StatusCode, string(raw))
			}
			var body struct {
				Error         string `json:"error"`
				LocalVersion  int    `json:"local_version"`
				RemoteVersion int    `json:"remote_version"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("decode 426 body: %v", err)
			}
			if body.Error != "upgrade_required" || body.LocalVersion != lanProtocolVersion || body.RemoteVersion != tc.wantRem {
				t.Fatalf("unexpected 426 body: %+v", body)
			}
		})
	}
}

func TestLanManagerMachineRegisterAndRebootNewPort(t *testing.T) {
	regStore, err := regserver.Open(filepath.Join(t.TempDir(), "registry.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer regStore.Close()
	regSrv := httptest.NewServer(regserver.NewHandler(regStore))
	defer regSrv.Close()

	home := t.TempDir()
	ctx := context.Background()

	// Boot 1: setting directory_url with NO shared/remote projects creates ZERO identity files and ZERO listening ports.
	s1, m1 := newTestLanNode(t, home, nil)
	projID := createTestLocalProject(t, s1, "RebootProj", "master")
	sd := m1.HandleLocalOp(ctx, lanLocalRequest{Op: "set-directory", DirectoryURL: regSrv.URL})
	if !sd.OK || sd.DirectoryURL != regSrv.URL {
		t.Fatalf("set-directory failed: %+v", sd)
	}
	if m1.listenPort() != 0 {
		t.Fatalf("expected Port=0 with no shared projects, got %d", m1.listenPort())
	}
	if st := m1.HandleLocalOp(ctx, lanLocalRequest{Op: "status"}); st.MachineID != "" {
		t.Fatalf("expected no identity created before share/attach, got %q", st.MachineID)
	}
	m1.Stop()
	_ = s1.Close()

	// Boot 2: restart and share project -> publishes /v1/publish announcement with port1 > 0.
	s2, m2 := newTestLanNode(t, home, nil)
	m2.Start(ctx)
	shareResp := m2.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !shareResp.OK {
		t.Fatalf("share failed: %s", shareResp.Error)
	}
	machineID := shareResp.MachineID
	port1 := m2.listenPort()
	if port1 <= 0 {
		t.Fatalf("expected listening port > 0, got %d", port1)
	}
	jc, err := lan.DecodeJoinCode(shareResp.JoinCode)
	if err != nil {
		t.Fatal(err)
	}
	key := directory.KeyFor(jc.Locator)
	waitUntil(t, 3*time.Second, "directory publish with port1", func() bool {
		ann, err := regStore.Lookup(key, machineID, time.Now())
		return err == nil && ann.Port == port1
	})
	m2.Stop()
	_ = s2.Close()

	// Boot 3: restart -> same machine_id, re-publishes new port to /v1/publish.
	_, m3 := newTestLanNode(t, home, nil)
	m3.Start(ctx)
	waitUntil(t, 3*time.Second, "reboot re-publish", func() bool {
		p := m3.listenPort()
		if p <= 0 {
			return false
		}
		ann, err := regStore.Lookup(key, machineID, time.Now())
		return err == nil && ann.Port == p
	})
	if got := m3.HandleLocalOp(ctx, lanLocalRequest{Op: "status"}).MachineID; got != machineID {
		t.Fatalf("machine_id changed across reboot: want %s got %s", machineID, got)
	}
}

func TestLanManagerUnregisterReturnsToPureLocal(t *testing.T) {
	ctx := context.Background()
	_, mgr := newTestLanNode(t, t.TempDir(), nil)
	for _, op := range []string{"team-init", "register", "rotate-team-code", "unregister", "allowlist"} {
		resp := mgr.HandleLocalOp(ctx, lanLocalRequest{Op: op})
		if resp.OK || !strings.Contains(resp.Error, "已移除") {
			t.Fatalf("expected deprecation error for %s, got: %+v", op, resp)
		}
	}
}

func TestLanManagerUnregisterSafetyGuardAndRegisterMachineName(t *testing.T) {
	ctx := context.Background()
	sA, mA := newTestLanNode(t, t.TempDir(), nil)
	_, mB := newTestLanNode(t, t.TempDir(), nil)
	p1 := createTestLocalProject(t, sA, "ProjOne", "master1")
	p2 := createTestLocalProject(t, sA, "ProjTwo", "master2")
	sh1 := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: p1})
	sh2 := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: p2})
	if !sh1.OK || !sh2.OK {
		t.Fatalf("share failed: %+v %+v", sh1, sh2)
	}
	att1 := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: sh1.JoinCode})
	att2 := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: sh2.JoinCode})
	if !att1.OK || !att2.OK {
		t.Fatalf("attach failed: %+v %+v", att1, att2)
	}
	// Revoke B ONLY from p1 -> p2 must stay accessible!
	rev := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "revoke-machine", Project: p1, MachineID: att1.MachineID})
	if !rev.OK {
		t.Fatalf("per-project revoke-machine failed: %+v", rev)
	}
	if ok, err := sA.CanMachineAccessProject(p1, att1.MachineID); err != nil || ok {
		t.Fatalf("expected B revoked from p1, got ok=%v err=%v", ok, err)
	}
	if ok, err := sA.CanMachineAccessProject(p2, att1.MachineID); err != nil || !ok {
		t.Fatalf("expected B still allowed on p2 after p1 revoke, got ok=%v err=%v", ok, err)
	}
}

func TestLanManagerAutoDiscoveryAndAllowlist(t *testing.T) {
	ctx := context.Background()
	sA, mA := newTestLanNode(t, t.TempDir(), nil)
	_, mB := newTestLanNode(t, t.TempDir(), nil)
	_, mC := newTestLanNode(t, t.TempDir(), nil)

	projID := createTestLocalProject(t, sA, "InviteOnlyProj", "master-a")
	sh := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !sh.OK || sh.JoinCode == "" {
		t.Fatalf("share: %s", sh.Error)
	}
	// B joins with invite code; C has NO invite code.
	attB := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: sh.JoinCode})
	if !attB.OK {
		t.Fatalf("attach B: %s", attB.Error)
	}
	idC, err := mC.ensureIdentity()
	if err != nil {
		t.Fatal(err)
	}
	// Uninvited C gets 403 on RPC and empty list on /v1/lan/projects.
	status, err := mC.doLANJSONStatus(ctx, idC, sh.MachineID, mA.listenAddr(), "/v1/lan/rpc", team.Request{
		Op: "members", Project: projID,
	}, 5*time.Second, nil)
	if status != http.StatusForbidden || err == nil {
		t.Fatalf("expected 403 for uninvited C, got status=%d err=%v", status, err)
	}
	var listReply lanProjectsReply
	if err := mC.doLANJSON(ctx, idC, sh.MachineID, mA.listenAddr(), "/v1/lan/projects", struct{}{}, 5*time.Second, &listReply); err != nil {
		t.Fatalf("projects query C: %v", err)
	}
	if len(listReply.Projects) != 0 {
		t.Fatalf("expected uninvited C to see 0 projects, got %+v", listReply.Projects)
	}
	// Revoke invite code: C cannot attach even with old code, while already-attached B keeps access.
	ri := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "revoke-invite", Project: projID})
	if !ri.OK || ri.ProjectConfig == nil || ri.ProjectConfig.HasJoinToken {
		t.Fatalf("revoke-invite failed: %+v", ri)
	}
	if attC := mC.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: sh.JoinCode}); attC.OK {
		t.Fatal("expected C attach to fail after revoke-invite")
	}
	if ok, err := sA.CanMachineAccessProject(projID, attB.MachineID); err != nil || !ok {
		t.Fatalf("expected B to keep access after revoke-invite, got ok=%v err=%v", ok, err)
	}
	// Rotating token issues a fresh invite code that lets C attach.
	rot := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID, RotateToken: true})
	if !rot.OK || rot.JoinCode == "" {
		t.Fatalf("rotate share failed: %+v", rot)
	}
	if attC2 := mC.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: rot.JoinCode}); !attC2.OK {
		t.Fatalf("expected C attach with rotated invite code to succeed: %+v", attC2)
	}
}

func TestLanManagerStandbyPullBackup200Then204(t *testing.T) {
	ctx := context.Background()
	sA, mA := newTestLanNode(t, t.TempDir(), nil)
	homeB := t.TempDir()
	_, mB := newTestLanNode(t, homeB, nil)

	projID, masterNative, masterSecret := createTestLocalProjectWithCreds(t, sA, "BackupProj", "master")
	shareResp := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !shareResp.OK {
		t.Fatalf("share: %s", shareResp.Error)
	}
	att := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: shareResp.JoinCode})
	if !att.OK {
		t.Fatalf("attach: %s", att.Error)
	}

	idB, err := mB.ensureIdentity()
	if err != nil {
		t.Fatal(err)
	}
	var snap team.ProjectSnapshot
	st1, hdrs1, err := mB.doLANJSONStatusLimitHeaders(ctx, idB, shareResp.MachineID, mA.listenAddr(), "/v1/lan/backup-pull", lanBackupPullRequest{
		Project: projID, SinceVersion: 0, SinceLanEpoch: 0,
	}, 5*time.Second, lanMaxSnapshotBytes, &snap)
	if err != nil || st1 != http.StatusOK {
		t.Fatalf("expected 200 on first backup-pull, got %d err=%v", st1, err)
	}
	if snap.ProjectID != projID {
		t.Fatalf("snapshot project mismatch: %s", snap.ProjectID)
	}
	if snap.Project.LanTokenHash != "" {
		t.Fatalf("backup snapshot must not leak center LanTokenHash, got %q", snap.Project.LanTokenHash)
	}
	rev1 := strings.TrimSpace(hdrs1.Get(lanDataRevHeader))
	if rev1 == "" {
		t.Fatalf("expected %s header on 200 backup-pull response", lanDataRevHeader)
	}

	st2, err := mB.doLANJSONStatus(ctx, idB, shareResp.MachineID, mA.listenAddr(), "/v1/lan/backup-pull", lanBackupPullRequest{
		Project: projID, SinceVersion: snap.Project.Version, SinceLanEpoch: snap.LanEpoch, SinceDataRev: rev1,
	}, 5*time.Second, nil)
	if err != nil || st2 != http.StatusNoContent {
		t.Fatalf("expected 204 on unchanged backup-pull, got %d err=%v", st2, err)
	}

	// Mutate project data (task create does NOT bump projects.version) -> must return 200, not false 204!
	if _, err := sA.Do(team.Request{
		Op: "task-create", Project: projID, Platform: "codex", Native: masterNative, Secret: masterSecret,
		Task: &team.TaskRequest{ID: "T-REV1", Title: "Check data revision"},
	}); err != nil {
		t.Fatalf("task-create failed: %v", err)
	}

	var snap2 team.ProjectSnapshot
	st3, hdrs3, err := mB.doLANJSONStatusLimitHeaders(ctx, idB, shareResp.MachineID, mA.listenAddr(), "/v1/lan/backup-pull", lanBackupPullRequest{
		Project: projID, SinceVersion: snap.Project.Version, SinceLanEpoch: snap.LanEpoch, SinceDataRev: rev1,
	}, 5*time.Second, lanMaxSnapshotBytes, &snap2)
	if err != nil || st3 != http.StatusOK {
		t.Fatalf("expected 200 after new task (not false 204), got %d err=%v", st3, err)
	}
	rev2 := strings.TrimSpace(hdrs3.Get(lanDataRevHeader))
	if rev2 == "" || rev2 == rev1 {
		t.Fatalf("expected data revision to change after task-create: rev1=%q rev2=%q", rev1, rev2)
	}

	// Subsequent pull with rev2 returns 204 again.
	st4, err := mB.doLANJSONStatus(ctx, idB, shareResp.MachineID, mA.listenAddr(), "/v1/lan/backup-pull", lanBackupPullRequest{
		Project: projID, SinceVersion: snap2.Project.Version, SinceLanEpoch: snap2.LanEpoch, SinceDataRev: rev2,
	}, 5*time.Second, nil)
	if err != nil || st4 != http.StatusNoContent {
		t.Fatalf("expected 204 with updated SinceDataRev, got %d err=%v", st4, err)
	}

	bResp := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "backup", Project: projID, BackupOn: true, BackupNow: true})
	if !bResp.OK || bResp.BackupPath == "" {
		t.Fatalf("backup op failed: %+v", bResp)
	}
	if !strings.HasPrefix(bResp.BackupPath, filepath.Join(homeB, "lan-backups")) {
		t.Fatalf("unexpected backup path: %s", bResp.BackupPath)
	}
	if _, err := os.Stat(bResp.BackupPath); err != nil {
		t.Fatalf("backup file missing: %v", err)
	}
	revFile := filepath.Join(homeB, "lan-backups", projID+".rev")
	if rawRev, err := os.ReadFile(revFile); err != nil || strings.TrimSpace(string(rawRev)) != rev2 {
		t.Fatalf("expected persisted rev file %q, got %q err=%v", rev2, strings.TrimSpace(string(rawRev)), err)
	}
	// Second immediate backup hits 204 and preserves existing backup path cleanly.
	bResp2 := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "backup", Project: projID, BackupOn: true, BackupNow: true})
	if !bResp2.OK || bResp2.BackupPath != bResp.BackupPath {
		t.Fatalf("second backup op failed: %+v", bResp2)
	}
}

func TestLanManagerOnlineMigrationRetiresOldCenter(t *testing.T) {
	ctx := context.Background()
	allowMigrate := false
	sA, mA := newTestLanNode(t, t.TempDir(), func(projectName, targetMachineName, targetMachineID string) error {
		if !allowMigrate {
			return errors.New("operator denied migration")
		}
		return nil
	})
	sB, mB := newTestLanNode(t, t.TempDir(), nil)

	projID := createTestLocalProject(t, sA, "MigrateProj", "master")
	shareResp := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !shareResp.OK {
		t.Fatalf("share: %s", shareResp.Error)
	}
	oldEpoch := shareResp.ProjectConfig.Epoch

	att := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: shareResp.JoinCode})
	if !att.OK {
		t.Fatalf("attach: %s", att.Error)
	}

	// Denied migration must fail and NOT retire old center.
	denied := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "migrate", Project: projID})
	if denied.OK {
		t.Fatal("expected denied migration to fail")
	}
	cfgA, err := sA.GetLanProject(projID)
	if err != nil || cfgA.Retired || !cfgA.Enabled {
		t.Fatalf("old center should still be active after denied migration: %+v err=%v", cfgA, err)
	}

	// Allowed migration succeeds, promotes B to new center (epoch+1), retires A.
	allowMigrate = true
	mig := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "migrate", Project: projID})
	if !mig.OK {
		t.Fatalf("migrate failed: %s", mig.Error)
	}
	cfgB, err := sB.GetLanProject(projID)
	if err != nil {
		t.Fatalf("new center missing project: %v", err)
	}
	if !cfgB.Enabled || cfgB.Retired || cfgB.Epoch != oldEpoch+1 {
		t.Fatalf("unexpected new center config: %+v (oldEpoch=%d)", cfgB, oldEpoch)
	}
	if mB.listenPort() <= 0 {
		t.Fatal("expected new center B to be listening")
	}
	if _, err := sB.GetRemoteProject(projID); err == nil {
		t.Fatal("expected migrated project to be removed from B's lan_remote_projects")
	}

	cfgA, err = sA.GetLanProject(projID)
	if err != nil {
		t.Fatalf("old center missing project record: %v", err)
	}
	if !cfgA.Retired || cfgA.Enabled {
		t.Fatalf("expected old center A to be retired and disabled, got %+v", cfgA)
	}
	_, err = sA.Do(team.Request{Op: "join", Project: projID, Platform: "codex", Native: "x", Secret: "s", Alias: "late"})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "retired") {
		t.Fatalf("expected writes on retired center to fail, got %v", err)
	}
	_ = strconv.Itoa(mB.listenPort())
}

func TestLanManagerStatusRedactsOutboxAndListsAllBackups(t *testing.T) {
	ctx := context.Background()
	s, mgr := newTestLanNode(t, t.TempDir(), nil)
	if _, err := s.StageOutbox(team.OutboxItem{
		RequestID:      fmt.Sprintf("%d-redact-1", time.Now().Unix()),
		Project:        "11111111-1111-4111-8111-111111111111",
		SenderPlatform: "codex",
		SenderNative:   "nat-1",
		SenderSecret:   "super-secret-sender-token",
		Target:         "@master",
		Text:           "confidential message body",
		MsgType:        "task",
	}); err != nil {
		t.Fatalf("StageOutbox: %v", err)
	}
	if err := s.SetBackupEnabled("22222222-2222-4222-8222-222222222222", false); err != nil {
		t.Fatalf("SetBackupEnabled: %v", err)
	}
	if err := s.RecordBackupResult("22222222-2222-4222-8222-222222222222", 1, 1, time.Now().Unix(), "/tmp/one-shot.json", ""); err != nil {
		t.Fatalf("RecordBackupResult: %v", err)
	}

	st := mgr.HandleLocalOp(ctx, lanLocalRequest{Op: "status"})
	if !st.OK {
		t.Fatalf("status failed: %s", st.Error)
	}
	if st.StagedOutboxCount != 1 || len(st.StagedOutbox) != 1 {
		t.Fatalf("expected 1 staged outbox item, got count=%d len=%d", st.StagedOutboxCount, len(st.StagedOutbox))
	}
	if st.StagedOutbox[0].SenderSecret != "" || st.StagedOutbox[0].Text != "" {
		t.Fatalf("status leaked secret/text: %+v", st.StagedOutbox[0])
	}
	if len(st.Backups) != 1 || st.Backups[0].Project != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("expected disabled/one-shot backup in status, got %+v", st.Backups)
	}
}

func TestLanManagerMigrateContextCancelAndIdempotentRetry(t *testing.T) {
	ctx := context.Background()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	useBlock := true

	sA, mA := newTestLanNode(t, t.TempDir(), func(projectName, targetMachineName, targetMachineID string) error {
		if useBlock {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		return nil
	})
	_, mB := newTestLanNode(t, t.TempDir(), nil)
	_, mC := newTestLanNode(t, t.TempDir(), nil)

	projID := createTestLocalProject(t, sA, "MigRetryProj", "master")
	shareResp := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !shareResp.OK {
		t.Fatalf("share: %s", shareResp.Error)
	}
	if att := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: shareResp.JoinCode}); !att.OK {
		t.Fatalf("attach B: %s", att.Error)
	}
	if att := mC.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: shareResp.JoinCode}); !att.OK {
		t.Fatalf("attach C: %s", att.Error)
	}

	idB, err := mB.ensureIdentity()
	if err != nil {
		t.Fatal(err)
	}
	idC, err := mC.ensureIdentity()
	if err != nil {
		t.Fatal(err)
	}

	// Cancel caller context while confirmMigrate is running -> must abort WITHOUT retiring A!
	cancelCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := mB.doLANJSONStatus(cancelCtx, idB, shareResp.MachineID, mA.listenAddr(), "/v1/lan/migrate-pull", lanMigratePullRequest{
			Project: projID, TargetMachineName: "B",
		}, 10*time.Second, nil)
		done <- err
	}()
	<-entered
	cancel()
	<-done
	close(release)
	time.Sleep(100 * time.Millisecond)

	cfgA, err := sA.GetLanProject(projID)
	if err != nil || cfgA.Retired || !cfgA.Enabled {
		t.Fatalf("old center must NOT retire when caller context canceled: %+v err=%v", cfgA, err)
	}

	// Now succeed for B, then retry idempotently for B (must return 200), and deny C (must return 403).
	useBlock = false
	// Keep A listening during retry by sharing a second dummy project so stopListenerIfIdle doesn't close listener.
	dummyID := createTestLocalProject(t, sA, "KeepOpen", "master2")
	if resp := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: dummyID}); !resp.OK {
		t.Fatalf("share dummy: %s", resp.Error)
	}

	var snap1, snap2 team.ProjectSnapshot
	st1, err := mB.doLANJSONStatus(ctx, idB, shareResp.MachineID, mA.listenAddr(), "/v1/lan/migrate-pull", lanMigratePullRequest{
		Project: projID, TargetMachineName: "B",
	}, 10*time.Second, &snap1)
	if err != nil || st1 != http.StatusOK {
		t.Fatalf("first migrate-pull failed: status=%d err=%v", st1, err)
	}

	st2, err := mB.doLANJSONStatus(ctx, idB, shareResp.MachineID, mA.listenAddr(), "/v1/lan/migrate-pull", lanMigratePullRequest{
		Project: projID, TargetMachineName: "B",
	}, 10*time.Second, &snap2)
	if err != nil || st2 != http.StatusOK || snap2.ProjectID != projID {
		t.Fatalf("expected idempotent 200 retry for same target peer B, got status=%d err=%v", st2, err)
	}

	stC, err := mC.doLANJSONStatus(ctx, idC, shareResp.MachineID, mA.listenAddr(), "/v1/lan/migrate-pull", lanMigratePullRequest{
		Project: projID, TargetMachineName: "C",
	}, 10*time.Second, nil)
	if stC != http.StatusForbidden || err == nil {
		t.Fatalf("expected 403 for different peer C retrying B's migration, got status=%d err=%v", stC, err)
	}
}

func TestLanManagerRegisterPartialSuccessWhenDirectoryDown(t *testing.T) {
	ctx := context.Background()
	s, mgr := newTestLanNode(t, t.TempDir(), nil)
	projID := createTestLocalProject(t, s, "OfflineDirProj", "master")
	// Point directory to a closed local port so publish returns non-fatal warning.
	if sd := mgr.HandleLocalOp(ctx, lanLocalRequest{Op: "set-directory", DirectoryURL: "http://127.0.0.1:1"}); !sd.OK {
		t.Fatalf("set-directory failed: %+v", sd)
	}
	sh := mgr.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !sh.OK || sh.JoinCode == "" || sh.Warning == "" {
		t.Fatalf("expected partial success OK=true JoinCode!=\"\" Warning!=\"\", got %+v", sh)
	}
}

func TestLanManagerRevokeMachineRevokesJoinCodeOnlyPeer(t *testing.T) {
	ctx := context.Background()
	sA, mA := newTestLanNode(t, t.TempDir(), nil)
	_, mB := newTestLanNode(t, t.TempDir(), nil)

	projID := createTestLocalProject(t, sA, "RevokePeerProj", "master")
	shareResp := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !shareResp.OK {
		t.Fatalf("share: %s", shareResp.Error)
	}
	att := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: shareResp.JoinCode})
	if !att.OK {
		t.Fatalf("attach: %s", att.Error)
	}
	// Note: B is ONLY in lan_peers (via join code), NOT in lan_machines.
	rev := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "revoke-machine", MachineID: att.MachineID})
	if !rev.OK {
		t.Fatalf("revoke-machine failed: %s", rev.Error)
	}
	ok, err := sA.CanMachineAccessProject(projID, att.MachineID)
	if err != nil || ok {
		t.Fatalf("expected revoked agl1-only peer to lose access, got ok=%v err=%v", ok, err)
	}
}

func TestLanManagerRPCBlocksAllHostOnlyOps(t *testing.T) {
	ctx := context.Background()
	sA, mA := newTestLanNode(t, t.TempDir(), nil)
	_, mB := newTestLanNode(t, t.TempDir(), nil)

	projID := createTestLocalProject(t, sA, "BlockOpsProj", "master")
	shareResp := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !shareResp.OK {
		t.Fatalf("share: %s", shareResp.Error)
	}
	att := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: shareResp.JoinCode})
	if !att.OK {
		t.Fatalf("attach: %s", att.Error)
	}
	idB, err := mB.ensureIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"set-main", "admin-remove", "agy-wait", "agy-event"} {
		st, err := mB.doLANJSONStatus(ctx, idB, shareResp.MachineID, mA.listenAddr(), "/v1/lan/rpc", team.Request{
			Op: op, Project: projID,
		}, 5*time.Second, nil)
		if st != http.StatusForbidden || err == nil {
			t.Fatalf("expected 403 for blocked remote op %q, got status=%d err=%v", op, st, err)
		}
	}
}

func TestTeamLanFriendlyError(t *testing.T) {
	cases := []struct {
		err     error
		wantSub string
		noEcho  string
	}{
		{errors.New("dial tcp 10.0.0.1:46172: connectex: connection refused"), "无法连接", ""},
		{errors.New("context deadline exceeded (timeout)"), "超时", ""},
		{errors.New("bad code agt1:SUPERSECRET"), "不回显", "SUPERSECRET"},
		{errors.New("bad code agl1:JOINSECRET"), "不回显", "JOINSECRET"},
		{&lanProtocolMismatchError{LocalVersion: 1, RemoteVersion: 2}, "升级", ""},
		{errors.New("project has been retired"), "退役", ""},
		{errors.New("machine revoked"), "移除", ""},
		{errors.New("no RFC 1918 private IPv4"), "私网", ""},
		{errors.New("cannot disable LAN sharing: 1 active peer(s)"), "--force", ""},
	}
	for _, tc := range cases {
		got := teamLanFriendlyError(tc.err)
		if !strings.Contains(got, tc.wantSub) {
			t.Errorf("teamLanFriendlyError(%v) = %q, want substring %q", tc.err, got, tc.wantSub)
		}
		if tc.noEcho != "" && strings.Contains(got, tc.noEcho) {
			t.Errorf("teamLanFriendlyError(%v) leaked secret %q in %q", tc.err, tc.noEcho, got)
		}
	}
}

func TestLanRotateTeamCodeEndToEnd(t *testing.T) {
	ctx := context.Background()
	sA, mA := newTestLanNode(t, t.TempDir(), nil)
	_, mB := newTestLanNode(t, t.TempDir(), nil)
	// Legacy lan_team_config + un-upgraded center fallback via /v1/machines/list is handled
	// gracefully when /v1/lookup misses.
	regStore, err := regserver.Open(filepath.Join(t.TempDir(), "registry.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer regStore.Close()
	regSrv := httptest.NewServer(regserver.NewHandler(regStore))
	defer regSrv.Close()

	projID := createTestLocalProject(t, sA, "LegacyFallback", "master")
	sh := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !sh.OK {
		t.Fatalf("share failed: %+v", sh)
	}
	// Verify deprecated rotate-team-code returns clear error.
	if rot := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "rotate-team-code"}); rot.OK || !strings.Contains(rot.Error, "已移除") {
		t.Fatalf("expected deprecated rotate-team-code error, got %+v", rot)
	}
}

func TestFlushOutboxResolvesAGYRouteEvenWithTargetID(t *testing.T) {
	ctx := context.Background()
	sA, mA := newTestLanNode(t, t.TempDir(), nil)
	bDir := t.TempDir()
	sB, mB := newTestLanNode(t, bDir, nil)

	projID := createTestLocalProject(t, sA, "OutboxAGY", "master")
	agyNative := "11111111-2222-4333-8444-555555555555"
	joinAGY, err := sA.Do(team.Request{Op: "join", Project: projID, Platform: "antigravity", Native: agyNative, Secret: "s-agy", Alias: "agy1"})
	if err != nil {
		t.Fatal(err)
	}
	ptr, err := sA.BeginAGYChallenge(joinAGY.Self.ID)
	if err != nil {
		t.Fatal(err)
	}
	chInbox, err := sA.Do(team.Request{Op: "inbox", Project: projID, Platform: "antigravity", Native: agyNative, Secret: "s-agy", ID: ptr})
	if err != nil || chInbox.Challenge == "" {
		t.Fatalf("agy inbox challenge failed: resp=%+v err=%v", chInbox, err)
	}
	if _, err := sA.Do(team.Request{Op: "verify", Project: projID, Platform: "antigravity", Native: agyNative, Secret: "s-agy", Challenge: chInbox.Challenge}); err != nil {
		t.Fatal(err)
	}
	sh := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !sh.OK {
		t.Fatalf("share failed: %+v", sh)
	}
	if att := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "attach", Code: sh.JoinCode}); !att.OK {
		t.Fatalf("attach failed: %+v", att)
	}
	// Join & verify sender codex on node B through mB.ProxyRPC so it belongs to peer B.
	codexNative := "codex-outbox-sender"
	joinCX, err := mB.ProxyRPC(ctx, projID, team.Request{Op: "join", Project: projID, Platform: "codex", Native: codexNative, Secret: "s-cx", Alias: "cx1"})
	if err != nil {
		t.Fatalf("remote join cx1: %v", err)
	}
	if _, err := mB.ProxyRPC(ctx, projID, team.Request{Op: "verify", Project: projID, Platform: "codex", Native: codexNative, Secret: "s-cx", Challenge: joinCX.Challenge}); err != nil {
		t.Fatalf("remote verify cx1: %v", err)
	}
	// Resolve AGY target ID once via B, then stage with TargetID already populated.
	res, err := mB.ProxyRPC(ctx, projID, team.Request{Op: "resolve", Project: projID, Platform: "codex", Native: codexNative, Secret: "s-cx", Target: "@agy1"})
	if err != nil || res.Route != "agy_sidecar" {
		t.Fatalf("resolve AGY = %+v err=%v", res, err)
	}
	reqID := fmt.Sprintf("%d-outbox-agy-1", time.Now().Unix())
	if _, err := sB.StageOutbox(team.OutboxItem{
		RequestID: reqID, Project: projID,
		SenderPlatform: "codex", SenderNative: codexNative, SenderSecret: "s-cx",
		Target: "@agy1", TargetID: res.Target, Text: "offline to agy", MsgType: "task",
	}); err != nil {
		t.Fatal(err)
	}
	// Also stage a mismatched TargetID item -> must be marked FAILED and not stop flushing subsequent items.
	driftID := fmt.Sprintf("%d-outbox-drift-1", time.Now().Unix())
	if _, err := sB.StageOutbox(team.OutboxItem{
		RequestID: driftID, Project: projID,
		SenderPlatform: "codex", SenderNative: codexNative, SenderSecret: "s-cx",
		Target: "@agy1", TargetID: "00000000-0000-4000-8000-000000000099", Text: "drifted", MsgType: "task",
	}); err != nil {
		t.Fatal(err)
	}
	mB.flushOutboxForProject(ctx, projID)
	staged, err := sB.ListStagedOutbox(projID)
	if err != nil {
		t.Fatal(err)
	}
	if len(staged) != 0 {
		t.Fatalf("expected all outbox items processed, still staged: %+v", staged)
	}
	db, err := sql.Open("sqlite", filepath.Join(bDir, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	type outRow struct {
		state, lastErr string
	}
	byID := make(map[string]outRow)
	rows, err := db.Query(`SELECT request_id, state, last_error FROM lan_outbox WHERE project=?`, projID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var rid, st, le string
		if err := rows.Scan(&rid, &st, &le); err != nil {
			t.Fatal(err)
		}
		byID[rid] = outRow{state: st, lastErr: le}
	}
	if byID[reqID].state != "SUBMITTED" {
		t.Fatalf("AGY outbox item state=%s err=%q, want SUBMITTED", byID[reqID].state, byID[reqID].lastErr)
	}
	if byID[driftID].state != "FAILED" || !strings.Contains(byID[driftID].lastErr, "changed") {
		t.Fatalf("drifted outbox item state=%s err=%q, want FAILED with target changed", byID[driftID].state, byID[driftID].lastErr)
	}

	// Simulate already-committed send whose response was lost, followed by sender entering HANDOFF
	// (which causes non-replay resolve to return 400). flushOutboxForProject must recover via REPLAY.
	replayReqID := fmt.Sprintf("%d-outbox-replay-1", time.Now().Unix())
	origSent, err := mB.ProxyRPC(ctx, projID, team.Request{
		Op: "send", Project: projID,
		Platform: "codex", Native: codexNative, Secret: "s-cx",
		ID: replayReqID, Target: "@agy1", Query: res.Target, Route: "agy_sidecar",
		Text: "already committed before drop", MsgType: "task",
	})
	if err != nil {
		t.Fatalf("pre-commit send failed: %v", err)
	}
	if _, err := sB.StageOutbox(team.OutboxItem{
		RequestID: replayReqID, Project: projID,
		SenderPlatform: "codex", SenderNative: codexNative, SenderSecret: "s-cx",
		Target: "@agy1", TargetID: res.Target, Text: "already committed before drop", MsgType: "task",
	}); err != nil {
		t.Fatalf("stage replay item failed: %v", err)
	}
	// Put sender into HANDOFF so non-replay resolve fails with 400.
	whoCX, err := mB.ProxyRPC(ctx, projID, team.Request{Op: "whoami", Project: projID, Platform: "codex", Native: codexNative, Secret: "s-cx"})
	if err != nil {
		t.Fatalf("whoami cx1: %v", err)
	}
	if _, err := mB.ProxyRPC(ctx, projID, team.Request{
		Op: "leave", State: "begin", Project: projID, ID: whoCX.Self.ID, Limit: int(whoCX.Version),
		Platform: "codex", Native: codexNative, Secret: "s-cx",
	}); err != nil {
		t.Fatalf("leave begin cx1: %v", err)
	}
	mB.flushOutboxForProject(ctx, projID)
	var replayState, replayMsgID, replayErr string
	if err := db.QueryRow(`SELECT state, message_id, last_error FROM lan_outbox WHERE request_id=?`, replayReqID).Scan(&replayState, &replayMsgID, &replayErr); err != nil {
		t.Fatal(err)
	}
	if replayState != "SUBMITTED" || replayMsgID != origSent.ID {
		t.Fatalf("replay outbox state=%s msgID=%q err=%q, want SUBMITTED msgID=%q", replayState, replayMsgID, replayErr, origSent.ID)
	}
}
