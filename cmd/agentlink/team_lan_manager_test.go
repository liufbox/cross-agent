package main

import (
	"bytes"
	"context"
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
	return res.Project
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
	fd := newFakeDirServer(t)
	home := t.TempDir()
	code := mustEncodeTeamCode(t, fd.URL())
	ctx := context.Background()

	// Boot 1: register as non-center -> Port == 0.
	s1, m1 := newTestLanNode(t, home, nil)
	projID := createTestLocalProject(t, s1, "RebootProj", "master")
	reg := m1.HandleLocalOp(ctx, lanLocalRequest{Op: "register", Code: code, Name: "dev-box"})
	if !reg.OK {
		t.Fatalf("register failed: %s", reg.Error)
	}
	machineID := reg.MachineID
	if machineID == "" {
		t.Fatal("expected machine ID")
	}
	hist := fd.snapshotHistory()
	if len(hist) == 0 || hist[len(hist)-1].Port != 0 {
		t.Fatalf("expected non-center initial registration with Port=0, got %+v", hist)
	}
	m1.Stop()
	_ = s1.Close()

	// Boot 2: restart on same home -> invariant machine_id, share project -> Port > 0.
	s2, m2 := newTestLanNode(t, home, nil)
	m2.Start(ctx)
	shareResp := m2.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: projID})
	if !shareResp.OK {
		t.Fatalf("share failed: %s", shareResp.Error)
	}
	port1 := m2.listenPort()
	if port1 <= 0 {
		t.Fatalf("expected listening port > 0, got %d", port1)
	}
	waitUntil(t, 3*time.Second, "directory update with port1", func() bool {
		h := fd.snapshotHistory()
		last := h[len(h)-1]
		return last.MachineID == machineID && last.Port == port1
	})
	m2.Stop()
	_ = s2.Close()

	// Boot 3: restart again -> same machine_id, gets ephemeral port > 0 and updates directory.
	_, m3 := newTestLanNode(t, home, nil)
	m3.Start(ctx)
	waitUntil(t, 3*time.Second, "reboot re-registration", func() bool {
		p := m3.listenPort()
		if p <= 0 {
			return false
		}
		h := fd.snapshotHistory()
		last := h[len(h)-1]
		return last.MachineID == machineID && last.Port == p
	})
	if got := m3.HandleLocalOp(ctx, lanLocalRequest{Op: "status"}).MachineID; got != machineID {
		t.Fatalf("machine_id changed across reboot: want %s got %s", machineID, got)
	}
}

func TestLanManagerUnregisterReturnsToPureLocal(t *testing.T) {
	fd := newFakeDirServer(t)
	home := t.TempDir()
	code := mustEncodeTeamCode(t, fd.URL())
	ctx := context.Background()

	s, mgr := newTestLanNode(t, home, nil)
	projID := createTestLocalProject(t, s, "KeepLocal", "master")
	reg := mgr.HandleLocalOp(ctx, lanLocalRequest{Op: "register", Code: code, Name: "unreg-box"})
	if !reg.OK {
		t.Fatalf("register failed: %s", reg.Error)
	}
	unreg := mgr.HandleLocalOp(ctx, lanLocalRequest{Op: "unregister"})
	if !unreg.OK || unreg.Registered {
		t.Fatalf("unexpected unregister response: %+v", unreg)
	}
	if len(fd.snapshotWithdraws()) == 0 {
		t.Fatal("expected Withdraw=true announcement on unregister")
	}
	st := mgr.HandleLocalOp(ctx, lanLocalRequest{Op: "status"})
	if st.Registered {
		t.Fatal("expected Registered=false after unregister")
	}
	if _, err := s.GetLanProject(projID); err != nil {
		t.Fatalf("expected local project to be preserved after unregister: %v", err)
	}
}

func TestLanManagerAutoDiscoveryAndAllowlist(t *testing.T) {
	fd := newFakeDirServer(t)
	code := mustEncodeTeamCode(t, fd.URL())
	ctx := context.Background()

	sA, mA := newTestLanNode(t, t.TempDir(), nil)
	_, mB := newTestLanNode(t, t.TempDir(), nil)
	_, mC := newTestLanNode(t, t.TempDir(), nil)

	pureLocalID := createTestLocalProject(t, sA, "PureLocalHidden", "master-a")
	openID := createTestLocalProject(t, sA, "SharedOpen", "master-b")
	restrictedID := createTestLocalProject(t, sA, "SharedRestricted", "master-c")

	regA := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "register", Code: code, Name: "A"})
	regB := mB.HandleLocalOp(ctx, lanLocalRequest{Op: "register", Code: code, Name: "B"})
	regC := mC.HandleLocalOp(ctx, lanLocalRequest{Op: "register", Code: code, Name: "C"})
	if !regA.OK || !regB.OK || !regC.OK {
		t.Fatalf("register failed: A=%v B=%v C=%v", regA.Error, regB.Error, regC.Error)
	}

	if resp := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: openID}); !resp.OK {
		t.Fatalf("share open: %s", resp.Error)
	}
	if resp := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "share", Project: restrictedID}); !resp.OK {
		t.Fatalf("share restricted: %s", resp.Error)
	}
	if resp := mA.HandleLocalOp(ctx, lanLocalRequest{Op: "allowlist", Project: restrictedID, Machines: []string{regB.MachineID}}); !resp.OK {
		t.Fatalf("allowlist: %s", resp.Error)
	}

	mA.Start(ctx)
	mB.Start(ctx)
	mC.Start(ctx)

	hasRemote := func(m *lanManager, projID string) bool {
		st := m.HandleLocalOp(ctx, lanLocalRequest{Op: "status"})
		for _, rp := range st.RemoteProjects {
			if rp.Project == projID {
				return true
			}
		}
		return false
	}

	waitUntil(t, 4*time.Second, "B discovers open and restricted", func() bool {
		return hasRemote(mB, openID) && hasRemote(mB, restrictedID)
	})
	if hasRemote(mB, pureLocalID) {
		t.Fatal("B must not discover pure local project")
	}

	waitUntil(t, 4*time.Second, "C discovers open", func() bool {
		return hasRemote(mC, openID)
	})
	if hasRemote(mC, restrictedID) || hasRemote(mC, pureLocalID) {
		t.Fatalf("C must not discover restricted or pure local project (remote=%+v)", mC.HandleLocalOp(ctx, lanLocalRequest{Op: "status"}).RemoteProjects)
	}

	// Verify C calling /v1/lan/rpc on restrictedID is rejected with HTTP 403.
	idC, err := mC.ensureIdentity()
	if err != nil {
		t.Fatal(err)
	}
	status, err := mC.doLANJSONStatus(ctx, idC, regA.MachineID, mA.listenAddr(), "/v1/lan/rpc", team.Request{
		Op: "members", Project: restrictedID,
	}, 5*time.Second, nil)
	if status != http.StatusForbidden || err == nil {
		t.Fatalf("expected 403 for C on restricted project, got status=%d err=%v", status, err)
	}
}

func TestLanManagerStandbyPullBackup200Then204(t *testing.T) {
	ctx := context.Background()
	sA, mA := newTestLanNode(t, t.TempDir(), nil)
	homeB := t.TempDir()
	_, mB := newTestLanNode(t, homeB, nil)

	projID := createTestLocalProject(t, sA, "BackupProj", "master")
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
	st1, err := mB.doLANJSONStatus(ctx, idB, shareResp.MachineID, mA.listenAddr(), "/v1/lan/backup-pull", lanBackupPullRequest{
		Project: projID, SinceVersion: 0, SinceLanEpoch: 0,
	}, 5*time.Second, &snap)
	if err != nil || st1 != http.StatusOK {
		t.Fatalf("expected 200 on first backup-pull, got %d err=%v", st1, err)
	}
	if snap.ProjectID != projID {
		t.Fatalf("snapshot project mismatch: %s", snap.ProjectID)
	}

	st2, err := mB.doLANJSONStatus(ctx, idB, shareResp.MachineID, mA.listenAddr(), "/v1/lan/backup-pull", lanBackupPullRequest{
		Project: projID, SinceVersion: snap.Project.Version, SinceLanEpoch: snap.LanEpoch,
	}, 5*time.Second, nil)
	if err != nil || st2 != http.StatusNoContent {
		t.Fatalf("expected 204 on unchanged backup-pull, got %d err=%v", st2, err)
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
