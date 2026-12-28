package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentlink/internal/team"
)

func newTestLanCLI(t *testing.T) (*command, *bytes.Buffer, *bytes.Buffer, *lanLocalRequest, func(lanLocalResponse, error)) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	var gotReq lanLocalRequest
	var mockResp = lanLocalResponse{OK: true, LanProtocolVersion: lanProtocolVersion}
	var mockErr error

	oldCall := teamLanCallCLI
	oldHome := teamHomeCLI
	oldStdin := teamLanStdin
	t.Cleanup(func() {
		teamLanCallCLI = oldCall
		teamHomeCLI = oldHome
		teamLanStdin = oldStdin
	})

	home := t.TempDir()
	teamHomeCLI = func() (string, error) { return home, nil }
	teamLanCallCLI = func(ctx context.Context, h string, req lanLocalRequest) (lanLocalResponse, error) {
		if h != home {
			t.Errorf("home mismatch: got %q want %q", h, home)
		}
		gotReq = req
		return mockResp, mockErr
	}
	cmd := &command{stdout: &stdout, stderr: &stderr}
	setResp := func(r lanLocalResponse, e error) {
		mockResp = r
		mockErr = e
	}
	return cmd, &stdout, &stderr, &gotReq, setResp
}

func TestTeamLanCLIHelp(t *testing.T) {
	expected := []string{
		"status",
		"team-init",
		"register",
		"unregister",
		"share",
		"unshare",
		"allowlist",
		"attach",
		"detach",
		"backup",
		"migrate",
		"export",
		"import",
		"revoke-machine",
	}
	for _, args := range [][]string{{}, {"help"}, {"-h"}, {"--help"}} {
		var stdout, stderr bytes.Buffer
		cmd := &command{stdout: &stdout, stderr: &stderr}
		if err := cmd.teamLan(context.Background(), args); err != nil {
			t.Fatalf("help args=%v failed: %v", args, err)
		}
		out := stdout.String()
		for _, sub := range expected {
			if !strings.Contains(out, sub) {
				t.Errorf("help args=%v missing subcommand %q", args, sub)
			}
		}
		// Never suggest --code (only --code-stdin is allowed).
		for _, tok := range strings.Fields(out) {
			if tok == "--code" || strings.HasPrefix(tok, "--code=") {
				t.Errorf("help args=%v must not suggest %q", args, tok)
			}
		}
	}
}

func TestTeamLanCLIRegister(t *testing.T) {
	t.Run("rejects --code argv", func(t *testing.T) {
		cmd, _, _, _, _ := newTestLanCLI(t)
		err := cmd.teamLan(context.Background(), []string{"register", "--code", "agt1:secret"})
		if err == nil || !strings.Contains(err.Error(), "--code") {
			t.Fatalf("expected --code rejection, got %v", err)
		}
		err = cmd.teamLan(context.Background(), []string{"register", "--code=agt1:secret"})
		if err == nil || !strings.Contains(err.Error(), "--code") {
			t.Fatalf("expected --code= rejection, got %v", err)
		}
	})

	t.Run("rejects missing source", func(t *testing.T) {
		cmd, _, _, _, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"register"}); err == nil {
			t.Fatal("expected error when no source flag is provided")
		}
	})

	t.Run("rejects multiple sources", func(t *testing.T) {
		cmd, _, _, _, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"register", "--code-stdin", "--from-package"}); err == nil {
			t.Fatal("expected error when multiple source flags are provided")
		}
	})

	t.Run("reads code from stdin", func(t *testing.T) {
		cmd, stdout, _, got, _ := newTestLanCLI(t)
		teamLanStdin = strings.NewReader("  agt1:test-code-from-stdin\r\n")
		if err := cmd.teamLan(context.Background(), []string{"register", "--code-stdin", "--name", "DeskPC"}); err != nil {
			t.Fatalf("register --code-stdin failed: %v", err)
		}
		if got.Op != "register" || got.Code != "agt1:test-code-from-stdin" || got.Name != "DeskPC" || got.FromPackage {
			t.Fatalf("unexpected request: %+v", got)
		}
		var out lanLocalResponse
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil || !out.OK {
			t.Fatalf("unexpected output: %s err=%v", stdout.String(), err)
		}
	})

	t.Run("rejects oversized stdin", func(t *testing.T) {
		cmd, _, _, _, _ := newTestLanCLI(t)
		teamLanStdin = strings.NewReader(strings.Repeat("a", teamLanMaxCodeBytes+1))
		if err := cmd.teamLan(context.Background(), []string{"register", "--code-stdin"}); err == nil {
			t.Fatal("expected oversized stdin error")
		}
	})

	t.Run("reads code from file", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		fp := filepath.Join(t.TempDir(), "team.txt")
		if err := os.WriteFile(fp, []byte("agt1:file-code\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := cmd.teamLan(context.Background(), []string{"register", "--file", fp, "--name", "Laptop"}); err != nil {
			t.Fatalf("register --file failed: %v", err)
		}
		if got.Op != "register" || got.Code != "agt1:file-code" || got.Name != "Laptop" {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("from-package sets flag", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"register", "--from-package"}); err != nil {
			t.Fatalf("register --from-package failed: %v", err)
		}
		if got.Op != "register" || !got.FromPackage || got.Code != "" {
			t.Fatalf("unexpected request: %+v", got)
		}
	})
}

func TestTeamLanCLISubcommands(t *testing.T) {
	t.Run("status with and without project filter", func(t *testing.T) {
		cmd, stdout, _, got, setResp := newTestLanCLI(t)
		setResp(lanLocalResponse{
			OK: true,
			SharedProjects: []team.LanProjectConfig{
				{Project: "11111111-1111-4111-8111-111111111111", Name: "P1"},
				{Project: "22222222-2222-4222-8222-222222222222", Name: "P2"},
			},
			RemoteProjects: []team.RemoteProject{
				{Project: "11111111-1111-4111-8111-111111111111", Name: "P1"},
				{Project: "33333333-3333-4333-8333-333333333333", Name: "P3"},
			},
			Backups: []team.LanBackupState{
				{Project: "11111111-1111-4111-8111-111111111111", Enabled: true},
				{Project: "22222222-2222-4222-8222-222222222222", Enabled: true},
			},
		}, nil)
		if err := cmd.teamLan(context.Background(), []string{"status", "--project", "11111111-1111-4111-8111-111111111111"}); err != nil {
			t.Fatalf("status failed: %v", err)
		}
		if got.Op != "status" || got.Project != "11111111-1111-4111-8111-111111111111" {
			t.Fatalf("unexpected request: %+v", got)
		}
		var out lanLocalResponse
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.SharedProjects) != 1 || len(out.RemoteProjects) != 1 || len(out.Backups) != 1 {
			t.Fatalf("expected filtered status, got %+v", out)
		}
	})

	t.Run("team-init", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"team-init"}); err == nil {
			t.Fatal("expected missing --name error")
		}
		if err := cmd.teamLan(context.Background(), []string{"team-init", "--name", "Core", "--directory", "https://dir.example"}); err != nil {
			t.Fatalf("team-init failed: %v", err)
		}
		if got.Op != "team-init" || got.Name != "Core" || got.DirectoryURL != "https://dir.example" {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("unregister", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"unregister", "extra"}); err == nil {
			t.Fatal("expected unexpected positional arg error")
		}
		if err := cmd.teamLan(context.Background(), []string{"unregister"}); err != nil {
			t.Fatalf("unregister failed: %v", err)
		}
		if got.Op != "unregister" {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("rotate-team-code", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"rotate-team-code"}); err != nil {
			t.Fatalf("rotate-team-code failed: %v", err)
		}
		if got.Op != "rotate-team-code" {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("share", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"share", "--project", "p1", "--rotate-token"}); err != nil {
			t.Fatalf("share failed: %v", err)
		}
		if got.Op != "share" || got.Project != "p1" || !got.RotateToken {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("unshare", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"unshare", "--project", "p1", "--force"}); err != nil {
			t.Fatalf("unshare failed: %v", err)
		}
		if got.Op != "unshare" || got.Project != "p1" || !got.Force {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("allowlist", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"allowlist", "--project", "p1"}); err == nil {
			t.Fatal("expected error when neither --machines nor --all is given")
		}
		if err := cmd.teamLan(context.Background(), []string{"allowlist", "--project", "p1", "--machines", "m1", "--all"}); err == nil {
			t.Fatal("expected mutual exclusion error")
		}
		if err := cmd.teamLan(context.Background(), []string{"allowlist", "--project", "p1", "--machines", "  "}); err == nil {
			t.Fatal("expected error for empty --machines list")
		}
		if err := cmd.teamLan(context.Background(), []string{"allowlist", "--project", "p1", "--machines", "M1, m2,m1"}); err != nil {
			t.Fatalf("allowlist --machines failed: %v", err)
		}
		if got.Op != "allowlist" || got.Project != "p1" || len(got.Machines) != 2 || got.Machines[0] != "m1" || got.Machines[1] != "m2" {
			t.Fatalf("unexpected request: %+v", got)
		}
		if err := cmd.teamLan(context.Background(), []string{"allowlist", "--project", "p1", "--all"}); err != nil {
			t.Fatalf("allowlist --all failed: %v", err)
		}
		if got.Op != "allowlist" || got.Project != "p1" || len(got.Machines) != 0 {
			t.Fatalf("unexpected --all request: %+v", got)
		}
	})

	t.Run("attach", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"attach", "--code", "agj1:secret"}); err == nil {
			t.Fatal("expected --code rejection")
		}
		if err := cmd.teamLan(context.Background(), []string{"attach"}); err == nil {
			t.Fatal("expected missing source error")
		}
		teamLanStdin = strings.NewReader("agj1:join-code\n")
		if err := cmd.teamLan(context.Background(), []string{"attach", "--code-stdin"}); err != nil {
			t.Fatalf("attach --code-stdin failed: %v", err)
		}
		if got.Op != "attach" || got.Code != "agj1:join-code" {
			t.Fatalf("unexpected request: %+v", got)
		}
		fp := filepath.Join(t.TempDir(), "join.txt")
		if err := os.WriteFile(fp, []byte("agj1:file-join\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := cmd.teamLan(context.Background(), []string{"attach", "--file", fp}); err != nil {
			t.Fatalf("attach --file failed: %v", err)
		}
		if got.Op != "attach" || got.Code != "agj1:file-join" {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("detach", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"detach", "--project", "p1"}); err != nil {
			t.Fatalf("detach failed: %v", err)
		}
		if got.Op != "detach" || got.Project != "p1" {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("backup modes", func(t *testing.T) {
		cmd, stdout, _, got, setResp := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"backup", "--project", "p1"}); err == nil {
			t.Fatal("expected error when no backup mode is specified")
		}
		if err := cmd.teamLan(context.Background(), []string{"backup", "--project", "p1", "--on", "--off"}); err == nil {
			t.Fatal("expected error when multiple backup modes are specified")
		}

		if err := cmd.teamLan(context.Background(), []string{"backup", "--project", "p1", "--on"}); err != nil {
			t.Fatal(err)
		}
		if got.Op != "backup" || !got.BackupOn || got.BackupNow {
			t.Fatalf("unexpected --on request: %+v", got)
		}

		if err := cmd.teamLan(context.Background(), []string{"backup", "--project", "p1", "--off"}); err != nil {
			t.Fatal(err)
		}
		if got.Op != "backup" || got.BackupOn || got.BackupNow {
			t.Fatalf("unexpected --off request: %+v", got)
		}

		if err := cmd.teamLan(context.Background(), []string{"backup", "--project", "p1", "--now"}); err != nil {
			t.Fatal(err)
		}
		if got.Op != "backup" || !got.BackupNow || got.BackupOn {
			t.Fatalf("unexpected --now request: %+v", got)
		}

		stdout.Reset()
		setResp(lanLocalResponse{
			OK: true,
			Backups: []team.LanBackupState{
				{Project: "p1", Enabled: true, SnapshotPath: "p1.json"},
				{Project: "p2", Enabled: true, SnapshotPath: "p2.json"},
			},
		}, nil)
		if err := cmd.teamLan(context.Background(), []string{"backup", "--project", "p1", "--status"}); err != nil {
			t.Fatal(err)
		}
		if got.Op != "status" || got.Project != "p1" {
			t.Fatalf("unexpected --status request: %+v", got)
		}
		var out lanLocalResponse
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Backups) != 1 || out.Backups[0].Project != "p1" {
			t.Fatalf("expected only p1 backup status, got %+v", out.Backups)
		}
	})

	t.Run("migrate", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"migrate", "--project", "p1"}); err != nil {
			t.Fatalf("migrate failed: %v", err)
		}
		if got.Op != "migrate" || got.Project != "p1" {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("export", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		outPath := filepath.Join(t.TempDir(), "snap.json")
		if err := cmd.teamLan(context.Background(), []string{"export", "--project", "p1", "--out", outPath, "--retire"}); err != nil {
			t.Fatalf("export failed: %v", err)
		}
		absOut, _ := filepath.Abs(outPath)
		if got.Op != "export" || got.Project != "p1" || got.FilePath != absOut || !got.Retire {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("import", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		snapPath := filepath.Join(t.TempDir(), "snap.json")
		snap := team.ProjectSnapshot{ProjectID: "11111111-1111-4111-8111-111111111111", LanEpoch: 2}
		raw, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(snapPath, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := cmd.teamLan(context.Background(), []string{"import", "--in", snapPath, "--activate"}); err != nil {
			t.Fatalf("import failed: %v", err)
		}
		if got.Op != "import" || !got.Activate || got.Snapshot == nil || got.Snapshot.ProjectID != snap.ProjectID || got.Snapshot.LanEpoch != 2 {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("revoke-machine", func(t *testing.T) {
		cmd, _, _, got, _ := newTestLanCLI(t)
		if err := cmd.teamLan(context.Background(), []string{"revoke-machine", "--machine", "abc123"}); err != nil {
			t.Fatalf("revoke-machine failed: %v", err)
		}
		if got.Op != "revoke-machine" || got.MachineID != "abc123" {
			t.Fatalf("unexpected request: %+v", got)
		}
	})

	t.Run("ok=false returns error", func(t *testing.T) {
		cmd, _, _, _, setResp := newTestLanCLI(t)
		setResp(lanLocalResponse{OK: false, Error: "boom"}, nil)
		err := cmd.teamLan(context.Background(), []string{"unregister"})
		if err == nil || err.Error() != "boom" {
			t.Fatalf("expected error boom, got %v", err)
		}
	})
}

func TestTeamLanCLICallLoopback(t *testing.T) {
	home := t.TempDir()
	secret := "test-install-secret-0123456789abcdef"
	adminKey := "test-admin-secret-0123456789abcdef012345"

	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(adminKey+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var (
		gotAuth string
		gotPath string
		gotReq  lanLocalRequest
		retResp = lanLocalResponse{OK: true, Registered: true, LanProtocolVersion: lanProtocolVersion}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == teamPath {
			var req team.Request
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			if req.Op == "handshake" {
				teamJSON(w, http.StatusOK, team.Response{
					State:     "VERIFIED",
					Version:   teamProtocolVersion,
					Challenge: teamHandshakeServerMAC(secret, req.Challenge),
				})
				return
			}
			http.Error(w, "unexpected op", http.StatusBadRequest)
			return
		}
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		teamJSON(w, http.StatusOK, retResp)
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("status without discovery fails without auto-start", func(t *testing.T) {
		emptyHome := t.TempDir()
		_, err := teamLanCall(context.Background(), emptyHome, lanLocalRequest{Op: "status"})
		if err == nil || !strings.Contains(err.Error(), "not running") {
			t.Fatalf("expected not running error, got %v", err)
		}
	})

	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{
		Address: u.Host,
		Secret:  secret,
	}); err != nil {
		t.Fatal(err)
	}

	t.Run("status omits admin secret", func(t *testing.T) {
		gotReq = lanLocalRequest{}
		resp, err := teamLanCall(context.Background(), home, lanLocalRequest{Op: "status"})
		if err != nil {
			t.Fatalf("teamLanCall status failed: %v", err)
		}
		if !resp.OK || !resp.Registered {
			t.Fatalf("unexpected response: %+v", resp)
		}
		if gotPath != teamLanLocalPath {
			t.Fatalf("got path %q want %q", gotPath, teamLanLocalPath)
		}
		if gotAuth != "Bearer "+secret {
			t.Fatalf("got auth %q want Bearer secret", gotAuth)
		}
		if gotReq.AdminSecret != "" {
			t.Fatalf("status must not send AdminSecret")
		}
	})

	t.Run("admin op injects admin secret", func(t *testing.T) {
		gotReq = lanLocalRequest{}
		_, err := teamLanCall(context.Background(), home, lanLocalRequest{Op: "share", Project: "p1"})
		if err != nil {
			t.Fatalf("teamLanCall share failed: %v", err)
		}
		if gotPath != teamLanLocalPath {
			t.Fatalf("got path %q want %q", gotPath, teamLanLocalPath)
		}
		if gotReq.AdminSecret != adminKey {
			t.Fatalf("expected AdminSecret injection for share")
		}
	})

	t.Run("CLI propagates ok=false from loopback", func(t *testing.T) {
		oldHome := teamHomeCLI
		oldCall := teamLanCallCLI
		t.Cleanup(func() {
			teamHomeCLI = oldHome
			teamLanCallCLI = oldCall
		})
		teamHomeCLI = func() (string, error) { return home, nil }
		teamLanCallCLI = teamLanCall
		retResp = lanLocalResponse{OK: false, Error: "denied"}

		var stdout, stderr bytes.Buffer
		cmd := &command{stdout: &stdout, stderr: &stderr}
		err := cmd.teamLan(context.Background(), []string{"unregister"})
		if err == nil || err.Error() != "denied" {
			t.Fatalf("expected denied error, got %v", err)
		}
	})
}
