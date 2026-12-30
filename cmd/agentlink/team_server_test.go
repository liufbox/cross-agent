package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamHomeUsesPrivateConfigDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AGENTLINK_HOME", filepath.Join(root, "home"))
	home, err := teamHome()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.Abs(filepath.Join(root, "home"))
	if home != want {
		t.Fatalf("home = %q, want %q", home, want)
	}
	info, err := os.Stat(home)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatalf("home permissions = %o", info.Mode().Perm())
	}
}

func TestTeamServerRejectsBadHandshakeAndNeverRedirects(t *testing.T) {
	key := "installation-secret"
	handler := teamHTTPHandler(key, func(_ context.Context, _ team.Request) (team.Response, error) {
		return team.Response{State: "OK"}, nil
	})

	bad := httptest.NewRequest(http.MethodPost, teamPath, strings.NewReader(`{"op":"handshake","challenge":"n","secret":"wrong"}`))
	bad.Host = "127.0.0.1:1234"
	bad.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, bad)
	if w.Code != http.StatusForbidden {
		t.Fatalf("bad handshake status = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), key) || strings.Contains(w.Body.String(), "wrong") {
		t.Fatalf("error leaked credential: %s", w.Body.String())
	}

	tooLarge := httptest.NewRequest(http.MethodPost, teamPath, strings.NewReader(strings.Repeat("x", teamMaxRequestBytes+1)))
	tooLarge.Host = "127.0.0.1:1234"
	tooLarge.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, tooLarge)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("large request status = %d", w.Code)
	}

	redirect := httptest.NewServer(http.RedirectHandler("http://127.0.0.1/other", http.StatusTemporaryRedirect))
	defer redirect.Close()
	client := teamHTTPClient()
	resp, err := client.Post(redirect.URL, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("redirect followed, status=%d", resp.StatusCode)
	}
}

func TestTeamHandshakeMAC(t *testing.T) {
	nonce := "random-nonce"
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write([]byte(nonce))
	want := hex.EncodeToString(mac.Sum(nil))
	if got := teamHandshakeMAC("secret", nonce); got != want {
		t.Fatalf("MAC = %s, want %s", got, want)
	}
	if teamHandshakeServerMAC("secret", nonce) == teamHandshakeMAC("secret", nonce) {
		t.Fatal("server proof reused client proof")
	}
	var req team.Request
	if err := json.Unmarshal([]byte(`{"op":"handshake","challenge":"random-nonce"}`), &req); err != nil {
		t.Fatal(err)
	}
}

func TestTeamServiceRequiresInstallCredentialForBusinessRequests(t *testing.T) {
	handler := teamHTTPHandler("install", func(_ context.Context, _ team.Request) (team.Response, error) {
		return team.Response{State: "handled"}, nil
	})
	req := httptest.NewRequest(http.MethodPost, teamPath, strings.NewReader(`{"op":"create"}`))
	req.Host = "127.0.0.1:1234"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("anonymous business request status = %d", w.Code)
	}
	req = httptest.NewRequest(http.MethodPost, teamPath, strings.NewReader(`{"op":"create"}`))
	req.Host = "127.0.0.1:1234"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer install")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("authenticated request status = %d", w.Code)
	}
}

func TestTeamCallDoesNotSendMemberCredentialToForgedService(t *testing.T) {
	memberRequestReached := false
	authOnHandshake := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got team.Request
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got.Op == "handshake" && r.Header.Get("Authorization") != "" {
			authOnHandshake = true
		}
		if got.Op != "handshake" {
			memberRequestReached = true
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":"VERIFIED"}`))
	}))
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")
	root := t.TempDir()
	if err := writeTeamDiscovery(filepath.Join(root, teamDiscoveryName), teamDiscovery{Address: address, Secret: "fake-install"}); err != nil {
		t.Fatal(err)
	}
	_, err := teamCall(context.Background(), root, team.Request{Op: "create", Secret: "member-credential"})
	if err == nil || !strings.Contains(err.Error(), "identity verification") {
		t.Fatalf("expected identity rejection, got %v", err)
	}
	if memberRequestReached {
		t.Fatal("member request reached unverified service")
	}
	if authOnHandshake {
		t.Fatal("install credential was sent before service verification")
	}
}

func TestTeamDiagnosticCallDoesNotStartServiceWhenDiscoveryIsMissing(t *testing.T) {
	home := t.TempDir()
	for _, op := range []string{"status-id", "status-unknown"} {
		_, err := teamCall(context.Background(), home, team.Request{Op: op, ID: "123e4567-e89b-42d3-a456-426614174132"})
		if err == nil || !strings.Contains(err.Error(), "team service is not running") || strings.Contains(err.Error(), home) {
			t.Fatalf("%s missing-service error not safe/actionable: %v", op, err)
		}
		if _, statErr := os.Lstat(filepath.Join(home, teamDiscoveryName)); !os.IsNotExist(statErr) {
			t.Fatalf("%s query created service discovery: %v", op, statErr)
		}
		if _, statErr := os.Lstat(filepath.Join(home, "team.db")); !os.IsNotExist(statErr) {
			t.Fatalf("%s query created database: %v", op, statErr)
		}
	}
	home = t.TempDir()
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: "127.0.0.1:1", Secret: "test-secret"}); err != nil {
		t.Fatal(err)
	}
	_, staleErr := teamCall(context.Background(), home, team.Request{Op: "status-unknown"})
	if staleErr == nil || !strings.Contains(staleErr.Error(), "team service is not responding") || strings.Contains(staleErr.Error(), home) {
		t.Fatalf("stale discovery error not safe/actionable: %v", staleErr)
	}
	if _, statErr := os.Lstat(filepath.Join(home, "team.db")); !os.IsNotExist(statErr) {
		t.Fatalf("diagnostic query with stale discovery created database: %v", statErr)
	}
}

func TestAwaitChangedTeamDiscoveryAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), teamDiscoveryName)
	if err := writeTeamDiscovery(path, teamDiscovery{Address: "127.0.0.1:10001", Secret: "old"}); err != nil {
		t.Fatal(err)
	}
	old := teamDiscovery{Address: "http://127.0.0.1:10001", Secret: "old"}
	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = writeTeamDiscovery(path, teamDiscovery{Address: "127.0.0.1:10002", Secret: "new"})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := awaitChangedTeamDiscovery(ctx, path, old)
	if err != nil {
		t.Fatal(err)
	}
	if got.Address != "http://127.0.0.1:10002" || got.Secret != "new" {
		t.Fatalf("discovery after restart = %#v", got)
	}
}

func TestTeamServeCommandRequiresNoArguments(t *testing.T) {
	c := &command{}
	err := c.teamService(context.Background(), "serve", []string{"unexpected"})
	if err == nil {
		t.Fatal("expected invalid serve arguments")
	}
}

func TestTeamServeExistingRejectsMissingStateWithoutCreatingIt(t *testing.T) {
	c := &command{}
	home := filepath.Join(t.TempDir(), "missing-home")
	t.Setenv("AGENTLINK_HOME", home)
	if err := c.teamService(context.Background(), "serve", []string{"--existing"}); err == nil {
		t.Fatal("--existing accepted a missing team home")
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("--existing created the home directory: %v", err)
	}

	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(home, "team.db")
	s, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.teamService(context.Background(), "serve", []string{"--existing"}); err == nil {
		t.Fatal("--existing accepted a missing admin credential")
	}
	if _, err := os.Lstat(filepath.Join(home, teamMainAdminName)); !os.IsNotExist(err) {
		t.Fatalf("--existing created an admin credential: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte("short"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.teamService(context.Background(), "serve", []string{"--existing"}); err == nil {
		t.Fatal("--existing accepted an invalid admin credential")
	}
	if data, err := os.ReadFile(filepath.Join(home, teamMainAdminName)); err != nil || string(data) != "short" {
		t.Fatalf("--existing modified invalid credential: data=%q err=%v", data, err)
	}
}

func TestTeamServeExistingRejectsInvalidFilesWithoutRepair(t *testing.T) {
	c := &command{}
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	key := strings.Repeat("k", 48)
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(home, "team.db")
	badDB := []byte("not a sqlite database")
	if err := os.WriteFile(dbPath, badDB, 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.teamService(context.Background(), "serve", []string{"--existing"}); err == nil {
		t.Fatal("--existing accepted a corrupt database")
	}
	after, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(badDB) {
		t.Fatalf("--existing modified the corrupt database: %q", after)
	}
	if _, err := os.Lstat(filepath.Join(home, teamDiscoveryName)); !os.IsNotExist(err) {
		t.Fatalf("--existing started service despite invalid database: %v", err)
	}

	if err := os.Remove(dbPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dbPath, 0700); err != nil {
		t.Fatal(err)
	}
	if err := c.teamService(context.Background(), "serve", []string{"--existing"}); err == nil {
		t.Fatal("--existing accepted a directory as the database")
	}
}

func TestValidateExistingTeamAcceptsExistingProject(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "team.db")
	s, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "create", Project: "Existing", Platform: "codex", Native: "native", Secret: "member-secret", Alias: "master"}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("admin-key-", 5)
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(key+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := validateExistingTeam(home)
	if err != nil {
		t.Fatal(err)
	}
	if got != key {
		t.Fatalf("validated admin key = %q, want existing credential", got)
	}
}

func TestValidateExistingTeamFollowsHomeJunctionOrSymlink(t *testing.T) {
	target := t.TempDir()
	s, err := team.Open(filepath.Join(target, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "create", Project: "Existing", Platform: "codex", Native: "native", Secret: "member-secret", Alias: "master"}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, teamMainAdminName), []byte(strings.Repeat("admin-key-", 5)), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked-home")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	if _, err := validateExistingTeam(link); err != nil {
		t.Fatalf("existing team home link was rejected: %v", err)
	}
}

func TestTeamStartupModeOnlyInitializesExplicitCreateInEmptyHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "not-created")
	if existing, err := teamStartupMode(home, false); err == nil || existing {
		t.Fatalf("non-create startup accepted missing state: existing=%v err=%v", existing, err)
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("startup mode created missing home: %v", err)
	}
	if existing, err := teamStartupMode(home, true); err != nil || existing {
		t.Fatalf("explicit create did not allow fresh startup: existing=%v err=%v", existing, err)
	}
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("startup mode created home while checking fresh setup: %v", err)
	}
}

func TestTeamStartupModeRejectsOneSidedStateForCreate(t *testing.T) {
	for _, missing := range []string{"database", "credential"} {
		t.Run(missing, func(t *testing.T) {
			home := t.TempDir()
			if missing == "database" {
				if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(strings.Repeat("k", 48)), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				s, err := team.Open(filepath.Join(home, "team.db"))
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if existing, err := teamStartupMode(home, true); err == nil || existing {
				t.Fatalf("create startup accepted one-sided state: existing=%v err=%v", existing, err)
			}
		})
	}
}

func TestManualServeRejectsOneSidedStateWithoutRecreatingFiles(t *testing.T) {
	for _, missing := range []string{"database", "credential"} {
		t.Run(missing, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("AGENTLINK_HOME", home)
			if missing == "database" {
				if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(strings.Repeat("k", 48)), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				s, err := team.Open(filepath.Join(home, "team.db"))
				if err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := (&command{}).teamService(context.Background(), "serve", nil); err == nil {
				t.Fatal("manual serve accepted one-sided state")
			}
			if missing == "database" {
				if _, err := os.Lstat(filepath.Join(home, "team.db")); !os.IsNotExist(err) {
					t.Fatalf("manual serve recreated missing database: %v", err)
				}
			} else if _, err := os.Lstat(filepath.Join(home, teamMainAdminName)); !os.IsNotExist(err) {
				t.Fatalf("manual serve recreated missing credential: %v", err)
			}
		})
	}
}

func TestTeamStartupModeExistingRequiresProjectAndUsesExistingService(t *testing.T) {
	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, teamMainAdminName), []byte(strings.Repeat("admin-key-", 5)), 0600); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if existing, err := teamStartupMode(home, true); err == nil || existing {
		t.Fatalf("empty project database passed restore validation: existing=%v err=%v", existing, err)
	}
	if _, err := s.Do(team.Request{Op: "create", Project: "Existing", Platform: "codex", Native: "native", Secret: "member-secret", Alias: "master"}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, allowInitialize := range []bool{false, true} {
		existing, err := teamStartupMode(home, allowInitialize)
		if err != nil || !existing {
			t.Fatalf("existing state startup (allowInitialize=%v) = %v, %v", allowInitialize, existing, err)
		}
	}
}

func TestTeamServeCommandIncludesExistingFlagWhenRequested(t *testing.T) {
	for _, existing := range []bool{false, true} {
		cmd, err := startTeamCommand("agentlink", t.TempDir(), existing)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"agentlink", "team", "serve"}
		if existing {
			want = append(want, "--existing")
		}
		if !reflect.DeepEqual(cmd.Args, want) {
			t.Fatalf("service args existing=%v: got %v want %v", existing, cmd.Args, want)
		}
	}
}

func TestTeamMainAdminKeyIsPrivateAndStable(t *testing.T) {
	home := t.TempDir()
	first, err := teamMainAdminKey(home)
	if err != nil {
		t.Fatal(err)
	}
	second, err := teamMainAdminKey(home)
	if err != nil {
		t.Fatal(err)
	}
	if first == "" || first != second {
		t.Fatalf("admin key not stably reused: first=%q second=%q", first, second)
	}
	if first == "install" {
		t.Fatal("admin key reused the installation credential")
	}
	info, err := os.Stat(filepath.Join(home, "main-admin.key"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatalf("admin key permissions = %o", info.Mode().Perm())
	}
}

func TestTeamMainAdminAuthorizationIsSeparateAndDoesNotDispatch(t *testing.T) {
	s, worker := serverRegistry(t)
	defer s.Close()
	dispatches := 0
	handle := teamAdminHandler(s, "admin-only", func(context.Context, team.Request) (team.Response, error) {
		dispatches++
		return team.Response{State: "DISPATCHED"}, nil
	})
	call := func(request team.Request) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, teamPath, strings.NewReader(string(data)))
		req.Host = "127.0.0.1:1234"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer install")
		w := httptest.NewRecorder()
		teamHTTPHandler("install", handle).ServeHTTP(w, req)
		return w
	}
	current, err := s.Do(team.Request{Op: "whoami", Project: worker.Project, Platform: "claude", Native: "worker-native", Secret: "member-secret"})
	if err != nil {
		t.Fatal(err)
	}
	version := current.Version
	adminRequest := team.Request{Op: "set-main", Project: worker.Project, Target: "@worker", Limit: int(version), Secret: "admin-only"}
	w := call(adminRequest)
	if w.Code != http.StatusOK || dispatches != 0 || strings.Contains(w.Body.String(), "admin-only") {
		t.Fatalf("authorized admin change status=%d dispatches=%d body=%s", w.Code, dispatches, w.Body.String())
	}
	main, err := s.Do(team.Request{Op: "members", Project: worker.Project, Platform: "claude", Native: "worker-native", Secret: "member-secret"})
	if err != nil || len(main.Members) != 2 {
		t.Fatalf("authorized admin change did not set target: %#v %v", main.Members, err)
	}
	var foundMain bool
	for _, member := range main.Members {
		if member.Main && member.ID == worker.ID {
			foundMain = true
		}
	}
	if !foundMain {
		t.Fatalf("authorized admin change left wrong master: %#v", main.Members)
	}
	for _, bad := range []team.Request{
		{Op: "set-main", Project: worker.Project, Target: "@worker", Limit: int(version), Secret: "member-secret", Platform: "claude", Native: "worker-native"},
		{Op: "set-main", Project: worker.Project, Target: "@worker", Limit: int(version + 1), Secret: "admin-only", Platform: "claude", Native: "worker-native"},
		{Op: "set-main", Project: worker.Project, Target: "@worker", Limit: int(version + 1), Secret: "wrong"},
	} {
		w = call(bad)
		if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "admin-only") || strings.Contains(w.Body.String(), "member-secret") {
			t.Fatalf("invalid admin request was accepted or leaked a credential: status=%d body=%s", w.Code, w.Body.String())
		}
	}
	if dispatches != 0 {
		t.Fatalf("unauthorized set-main fell through to ordinary dispatch %d times", dispatches)
	}
}

func TestTeamServerErrorResponsesAreWhitelisted(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errors.New("project not found"), "project_not_found"},
		{errors.New("project name is ambiguous"), "project_name_ambiguous"},
		{errors.New("target not found or not READY"), "target_not_ready"},
		{errors.New("member has no verified native peer"), "native_peer_unavailable"},
		{fmt.Errorf("secret=top-secret challenge=one-time"), "request_rejected"},
	} {
		handler := teamHTTPHandler("install", func(context.Context, team.Request) (team.Response, error) { return team.Response{}, tc.err })
		req := httptest.NewRequest(http.MethodPost, teamPath, strings.NewReader(`{"op":"whoami"}`))
		req.Host = "127.0.0.1:1234"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer install")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("error %q => status=%d body=%s, want %q", tc.err, w.Code, w.Body.String(), tc.want)
		}
		if strings.Contains(w.Body.String(), "top-secret") || strings.Contains(w.Body.String(), "one-time") {
			t.Fatalf("response leaked internal error data: %s", w.Body.String())
		}
	}
}

func TestTeamHTTPCallMapsKnownErrorsWithoutEchoingUnknownBodies(t *testing.T) {
	for _, tc := range []struct {
		code string
		want string
	}{
		{"project_name_ambiguous", "project name is ambiguous"},
		{"project_not_found", "project was not found"},
		{"target_not_ready", "target is not READY"},
		{"native_peer_unavailable", "no verified native peer"},
		{"storage_space_unavailable", "storage space could not be checked"},
		{"insufficient_storage", "message was not accepted"},
		{"invalid_reference", "--ref only for a reply to the original sender"},
		{"request_id_conflict", "request ID conflicts with a previous request"},
		{"request_id_expired", "request ID has expired"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":%q}`, tc.code)
		}))
		var response team.Response
		err := teamHTTPCall(context.Background(), server.Client(), teamDiscovery{Address: server.URL, Secret: "install"}, team.Request{Op: "join"}, &response)
		server.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("error code %q mapped to %v, want message containing %q", tc.code, err, tc.want)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"secret=private challenge=one-time"}`))
	}))
	defer server.Close()
	var response team.Response
	err := teamHTTPCall(context.Background(), server.Client(), teamDiscovery{Address: server.URL, Secret: "install"}, team.Request{Op: "join"}, &response)
	if err == nil || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "one-time") {
		t.Fatalf("unknown service error leaked response body: %v", err)
	}
}

func TestTeamServerReferenceAndRequestErrorsUseSafeCodes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errors.New("reference must point to a reverse-direction message in this project"), "invalid_reference"},
		{errors.New("reference is missing or expired"), "invalid_reference"},
		{errors.New("reference is no longer an active or retained message"), "invalid_reference"},
		{errors.New("target not found or not READY: sql: no rows in result set"), "target_not_ready"},
		{errors.New("request ID was already used with different content"), "request_id_conflict"},
		{errors.New("request ID is expired or has an invalid timestamp"), "request_id_expired"},
		{errors.New("request ID must be Unix-seconds followed by a unique suffix"), "request_id_invalid"},
	} {
		if got := publicTeamErrorCode(tc.err); got != tc.want {
			t.Errorf("publicTeamErrorCode(%q) = %q, want %q", tc.err, got, tc.want)
		}
	}
	if got := teamHTTPStatusError(http.StatusBadRequest, []byte(`{"error":"invalid_reference"}`)); got == nil || got.Error() != "team --ref only for a reply to the original sender; omit --ref for a new task to another member" {
		t.Fatalf("invalid-reference client message = %v", got)
	}
}

func TestLifecycleErrorsHavePublicCodesAndUsefulClientMessages(t *testing.T) {
	for _, tc := range []struct{ message, code, client string }{
		{"current main must transfer first", "main_transfer_required", "team main"},
		{"unsettled messages block exit", "unsettled_messages", "inbox and status"},
		{"member is not READY", "member_not_ready", "not READY"},
		{"not authorized to confirm member events", "events_for_main_only", "current project main"},
		{"project and member ID must match authenticated member", "leave_identity_mismatch", "current identity"},
		{"member is not in handoff", "leave_not_started", "current handoff"},
		{"only a pending member can withdraw", "withdraw_not_pending", "unverified pending member"},
		{"event not found", "event_not_found", "not found"},
		{"event ID must be numeric", "event_id_invalid", "positive event number"},
	} {
		if got := publicTeamErrorCode(errors.New(tc.message)); got != tc.code {
			t.Errorf("public code for %q = %q, want %q", tc.message, got, tc.code)
		}
		got := teamHTTPStatusError(http.StatusBadRequest, []byte(`{"error":"`+tc.code+`"}`))
		if got == nil || !strings.Contains(got.Error(), tc.client) {
			t.Errorf("client message for %q = %v", tc.code, got)
		}
	}
	if got := publicTeamErrorCode(team.ErrRetiredCredential); got != "credential_retired" {
		t.Fatalf("retired credential public code = %q", got)
	}
	got := teamHTTPStatusError(http.StatusBadRequest, []byte(`{"error":"credential_retired"}`))
	if !errors.Is(got, team.ErrRetiredCredential) {
		t.Fatalf("retired credential client error = %v", got)
	}
}

func TestTeamSendRefHelpExplainsReplyOnlyScope(t *testing.T) {
	var stderr strings.Builder
	c := command{stdout: &strings.Builder{}, stderr: &stderr}
	_ = c.teamOperation(context.Background(), "send", []string{"--help"})
	if !strings.Contains(stderr.String(), "reply to the original sender") {
		t.Fatalf("--ref help does not explain its reply-only scope: %s", stderr.String())
	}
}

func TestTeamStorageGuardOnlyChecksWritesAndWarnsOrRejectsAtThresholds(t *testing.T) {
	const gib = uint64(1 << 30)
	path := filepath.Join(t.TempDir(), "team.db")
	var probes, dispatches int
	handle := teamStorageHandler(path, func(got string) (uint64, error) {
		probes++
		if got != path {
			t.Fatalf("space probe path = %q, want %q", got, path)
		}
		return 4 * gib, nil
	}, func(context.Context, team.Request) (team.Response, error) {
		dispatches++
		return team.Response{State: "OK"}, nil
	})
	create, err := handle(context.Background(), team.Request{Op: "create"})
	if err != nil || create.Warning == "" || probes != 1 || dispatches != 1 {
		t.Fatalf("low-space create response=%#v err=%v probes=%d dispatches=%d", create, err, probes, dispatches)
	}
	join, err := handle(context.Background(), team.Request{Op: "join"})
	if err != nil || join.Warning == "" || probes != 2 || dispatches != 2 {
		t.Fatalf("low-space join response=%#v err=%v probes=%d dispatches=%d", join, err, probes, dispatches)
	}
	if _, err := handle(context.Background(), team.Request{Op: "status"}); err != nil || probes != 2 || dispatches != 3 {
		t.Fatalf("status should bypass storage probe: probes=%d dispatches=%d err=%v", probes, dispatches, err)
	}
	if _, err := handle(context.Background(), team.Request{Op: "ack"}); err != nil || probes != 2 || dispatches != 4 {
		t.Fatalf("ack should bypass storage probe: probes=%d dispatches=%d err=%v", probes, dispatches, err)
	}
	encoded, err := json.Marshal(create)
	if err != nil || !strings.Contains(string(encoded), `"warning"`) {
		t.Fatalf("space warning missing from JSON response: %s err=%v", encoded, err)
	}
	handle = teamStorageHandler(path, func(string) (uint64, error) { return 8 * gib, nil }, func(context.Context, team.Request) (team.Response, error) {
		return team.Response{State: "OK"}, nil
	})
	adequate, err := handle(context.Background(), team.Request{Op: "create"})
	if err != nil || adequate.Warning != "" {
		t.Fatalf("8 GiB should not warn: %#v %v", adequate, err)
	}

	probes, dispatches = 0, 0
	handle = teamStorageHandler(path, func(string) (uint64, error) { probes++; return gib - 1, nil }, func(context.Context, team.Request) (team.Response, error) {
		dispatches++
		return team.Response{}, nil
	})
	if _, err := handle(context.Background(), team.Request{Op: "send"}); err == nil || dispatches != 0 || probes != 1 {
		t.Fatalf("low-space send was not refused before dispatch: err=%v probes=%d dispatches=%d", err, probes, dispatches)
	}
	if err := errorIsFixed(t, func() error { _, err := handle(context.Background(), team.Request{Op: "send"}); return err }, errTeamLowStorage); err != nil {
		t.Fatal(err)
	}

	probes = 0
	handle = teamStorageHandler(path, func(string) (uint64, error) { probes++; return 0, errors.New("volume detail contains private path") }, func(context.Context, team.Request) (team.Response, error) {
		dispatches++
		return team.Response{}, nil
	})
	if err := errorIsFixed(t, func() error { _, err := handle(context.Background(), team.Request{Op: "send"}); return err }, errTeamStorageProbe); err != nil {
		t.Fatal(err)
	}
	if dispatches != 0 || probes != 1 {
		t.Fatalf("space probe failure was hidden or dispatched: probes=%d dispatches=%d", probes, dispatches)
	}
}

func TestTeamStorageGuardIncludesImmediateAGYRegistration(t *testing.T) {
	const gib = uint64(1 << 30)
	for _, op := range []string{"agy-create-now", "agy-join-now"} {
		probes, dispatches := 0, 0
		handle := teamStorageHandler(filepath.Join(t.TempDir(), "team.db"), func(string) (uint64, error) { probes++; return 4 * gib, nil }, func(_ context.Context, r team.Request) (team.Response, error) {
			dispatches++
			if r.Op != op {
				t.Fatalf("fast registration op changed: %s", r.Op)
			}
			return team.Response{State: "PENDING"}, nil
		})
		out, err := handle(context.Background(), team.Request{Op: op})
		if err != nil || out.Warning == "" || probes != 1 || dispatches != 1 {
			t.Fatalf("%s warning path response=%+v err=%v probes=%d dispatches=%d", op, out, err, probes, dispatches)
		}
	}
}

func errorIsFixed(t *testing.T, call func() error, target error) error {
	t.Helper()
	err := call()
	if err == nil || !errors.Is(err, target) || err.Error() != target.Error() {
		return fmt.Errorf("got %v; want fixed %q error", err, target)
	}
	return nil
}

func TestWindowsDiskSpaceProbeOnTemporaryDirectory(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses Windows GetDiskFreeSpaceEx")
	}
	free, err := diskAvailableBytes(t.TempDir())
	if err != nil {
		t.Fatalf("GetDiskFreeSpaceEx: %v", err)
	}
	if free == 0 {
		t.Fatal("GetDiskFreeSpaceEx returned zero free bytes for temporary directory")
	}
}

func serverRegistry(t *testing.T) (*team.Store, team.Member) {
	t.Helper()
	s, err := team.Open(filepath.Join(t.TempDir(), "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	master, err := s.Do(team.Request{Op: "create", Project: "HTTP Admin", Platform: "codex", Native: "master-native", Secret: "master-secret", Alias: "master"})
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Project: master.Project, Platform: "codex", Native: "master-native", Secret: "master-secret", Challenge: master.Challenge}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	worker, err := s.Do(team.Request{Op: "join", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "member-secret", Alias: "worker"})
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "member-secret", Challenge: worker.Challenge}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	worker.Self.State = "READY"
	return s, worker.Self
}

func TestTeamServerSamePlatformNativeErrorRoundTrip(t *testing.T) {
	sameErr := &team.SamePlatformNativeError{
		Platform: "antigravity",
		Alias:    "member-20",
		Native:   "f3c2f83b-0000-4000-8000-000000000001",
	}
	if got := publicTeamErrorCode(sameErr); got != "same_platform_native" {
		t.Fatalf("publicTeamErrorCode(SamePlatformNativeError) = %q, want same_platform_native", got)
	}

	// Defensive handling of missing fields and control characters.
	missingErr := teamHTTPStatusError(http.StatusBadRequest, []byte(`{"error":"same_platform_native"}`))
	if missingErr == nil || !strings.Contains(missingErr.Error(), "same-machine same-agent") {
		t.Fatalf("missing fields error = %v", missingErr)
	}
	ctrlErr := teamHTTPStatusError(http.StatusBadRequest, []byte("{\"error\":\"same_platform_native\",\"platform\":\"antigravity\\n\",\"alias\":\"m1\\r\\n\",\"native\":\"conv-123\\t\\u0007\"}"))
	if ctrlErr == nil || strings.ContainsAny(ctrlErr.Error(), "\r\n\t\x07") || !strings.Contains(ctrlErr.Error(), "conversation_id=conv-123") {
		t.Fatalf("control-char sanitized error = %q", ctrlErr)
	}

	s, err := team.Open(filepath.Join(t.TempDir(), "same-platform.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Seed 2 members per platform (codex, claude, antigravity).
	master, err := s.Do(team.Request{
		Op: "create", Project: "SamePlat", Platform: "codex",
		Native: "codex-n1", Peer: "thread-c1", Secret: "s-c1", Alias: "codex-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(team.Request{Op: "verify", Project: master.Project, Platform: "codex", Native: "codex-n1", Secret: "s-c1", Challenge: master.Challenge}); err != nil {
		t.Fatal(err)
	}
	joinAndVerify := func(platform, native, peer, secret, alias string) {
		t.Helper()
		j, err := s.Do(team.Request{
			Op: "join", Project: master.Project, Platform: platform,
			Native: native, Peer: peer, Secret: secret, Alias: alias,
		})
		if err != nil {
			t.Fatal(err)
		}
		challenge := j.Challenge
		if platform == "antigravity" {
			ctrlID, err := s.BeginAGYChallenge(j.Self.ID)
			if err != nil {
				t.Fatal(err)
			}
			ctrlMsg, err := s.Do(team.Request{Op: "inbox", Platform: platform, Native: native, Secret: secret, ID: ctrlID})
			if err != nil {
				t.Fatal(err)
			}
			challenge = ctrlMsg.Challenge
		}
		if _, err := s.Do(team.Request{
			Op: "verify", Project: master.Project, Platform: platform,
			Native: native, Secret: secret, Challenge: challenge,
		}); err != nil {
			t.Fatal(err)
		}
	}
	joinAndVerify("codex", "codex-n2", "thread-c2", "s-c2", "codex-b")
	joinAndVerify("claude", "claude-n1", "peer-l1", "s-l1", "claude-a")
	joinAndVerify("claude", "claude-n2", "peer-l2", "s-l2", "claude-b")
	joinAndVerify("antigravity", "11111111-1111-4111-8111-111111111111", "", "s-a1", "agy-a")
	joinAndVerify("antigravity", "22222222-2222-4222-8222-222222222222", "", "s-a2", "agy-b")

	installSecret := "install-secret"
	srv := httptest.NewServer(teamHTTPHandler(installSecret, func(_ context.Context, r team.Request) (team.Response, error) {
		return s.Do(r)
	}))
	defer srv.Close()
	disc := teamDiscovery{Address: srv.URL, Secret: installSecret}
	client := srv.Client()

	cases := []struct {
		name     string
		platform string
		native   string
		secret   string
		target   string
		route    string
		wantSub  []string
	}{
		{
			name:     "antigravity_to_antigravity",
			platform: "antigravity",
			native:   "11111111-1111-4111-8111-111111111111",
			secret:   "s-a1",
			target:   "@agy-b",
			route:    "agy_sidecar",
			wantSub:  []string{"same-machine same-agent", "send_message", "conversation_id=22222222-2222-4222-8222-222222222222"},
		},
		{
			name:     "codex_to_codex",
			platform: "codex",
			native:   "codex-n1",
			secret:   "s-c1",
			target:   "@codex-b",
			route:    "native",
			wantSub:  []string{"same-machine same-agent", "send_message_to_thread", "threadId=codex-n2"},
		},
		{
			name:     "claude_to_claude",
			platform: "claude",
			native:   "claude-n1",
			secret:   "s-l1",
			target:   "@claude-b",
			route:    "center",
			wantSub:  []string{"same-machine same-agent", "ListAgents / SendMessage", "peer=peer-l2"},
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var resp team.Response
			err := teamHTTPCall(context.Background(), client, disc, team.Request{
				Op: "resolve", Project: master.Project,
				Platform: tc.platform, Native: tc.native, Secret: tc.secret,
				Target: tc.target,
			}, &resp)
			if err == nil {
				t.Fatalf("resolve unexpectedly succeeded: %+v", resp)
			}
			for _, sub := range tc.wantSub {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("resolve err = %q, want substring %q", err.Error(), sub)
				}
			}

			sendReq := team.Request{
				Op: "send", Project: master.Project,
				Platform: tc.platform, Native: tc.native, Secret: tc.secret,
				ID:      fmt.Sprintf("%d-same-%d", time.Now().Unix(), i),
				Target:  tc.target, Route: tc.route, MsgType: "notification", Text: "must not enqueue",
			}
			if tc.route == "native" {
				sum := sha256.Sum256([]byte(sendReq.Text))
				sendReq.Digest = hex.EncodeToString(sum[:])
			}
			err = teamHTTPCall(context.Background(), client, disc, sendReq, &resp)
			if err == nil {
				t.Fatalf("send unexpectedly succeeded: %+v", resp)
			}
			for _, sub := range tc.wantSub {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("send err = %q, want substring %q", err.Error(), sub)
				}
			}
		})
	}

	// Confirm nothing entered mail_messages.
	statusResp, err := s.Do(team.Request{Op: "status", Project: master.Project, Platform: "codex", Native: "codex-n1", Secret: "s-c1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(statusResp.Messages) != 0 {
		t.Fatalf("expected 0 mail_messages after refused sends, got %d", len(statusResp.Messages))
	}
}

func TestTeamServerExpandedErrorCodesRoundTrip(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode string
		wantSubs []string
	}{
		{
			name:     "owner_still_running",
			err:      errors.New("original agent @carol is still running (pid 123); concurrent takeover blocked"),
			wantCode: "owner_still_running",
			wantSubs: []string{"OWNER_STILL_RUNNING", "still running"},
		},
		{
			name:     "active_delivery_lease",
			err:      errors.New("session takeover blocked (ACTIVE_DELIVERY_LEASE)"),
			wantCode: "active_delivery_lease",
			wantSubs: []string{"ACTIVE_DELIVERY_LEASE"},
		},
		{
			name:     "takeover_auth_required_dashboard",
			err:      errors.New("session takeover requires dashboard pre-authorization (click 「复制接管」 in Dashboard)"),
			wantCode: "takeover_auth_required",
			wantSubs: []string{"pre-authorization"},
		},
		{
			name:     "takeover_auth_required_master",
			err:      errors.New("takeover requires master authorization or explicit user confirmation"),
			wantCode: "takeover_auth_required",
			wantSubs: []string{"master authorization"},
		},
		{
			name:     "takeover_already_owner",
			err:      errors.New("session takeover blocked (ALREADY_OWNER)"),
			wantCode: "takeover_already_owner",
			wantSubs: []string{"ALREADY_OWNER"},
		},
		{
			name:     "takeover_already_closed",
			err:      errors.New("takeover blocked (ALREADY_CLOSED)"),
			wantCode: "takeover_already_closed",
			wantSubs: []string{"ALREADY_CLOSED"},
		},
		{
			name:     "takeover_not_dispatched",
			err:      errors.New("takeover blocked (NOT_YET_DISPATCHED)"),
			wantCode: "takeover_not_dispatched",
			wantSubs: []string{"NOT_YET_DISPATCHED"},
		},
		{
			name:     "takeover_body_unavailable",
			err:      errors.New("takeover blocked (BODY_UNAVAILABLE)"),
			wantCode: "takeover_body_unavailable",
			wantSubs: []string{"BODY_UNAVAILABLE"},
		},
		{
			name:     "takeover_epoch_mismatch",
			err:      errors.New("stale owner_epoch: expected 1, current 2"),
			wantCode: "takeover_epoch_mismatch",
			wantSubs: []string{"owner_epoch"},
		},
		{
			name:     "takeover_conflict",
			err:      errors.New("session takeover lease release conflict: message x changed concurrently"),
			wantCode: "takeover_conflict",
			wantSubs: []string{"concurrent"},
		},
		{
			name:     "takeover_master_only",
			err:      errors.New("only the current project master may authorize a session takeover"),
			wantCode: "takeover_master_only",
			wantSubs: []string{"project master"},
		},
		{
			name:     "takeover_unauthorized",
			err:      errors.New("unauthorized session takeover request"),
			wantCode: "unauthorized",
			wantSubs: []string{"rejected"},
		},
		{
			name:     "consume_blocked_work_stage",
			err:      errors.New("cannot consume message while work_stage is INTERRUPTED; verify and update checkpoint to SAVED first"),
			wantCode: "consume_blocked_work_stage",
			wantSubs: []string{"checkpoint", "SAVED"},
		},
		{
			name:     "checkpoint_consumed",
			err:      errors.New("CONSUMED message cannot accept new checkpoints"),
			wantCode: "checkpoint_consumed",
			wantSubs: []string{"CONSUMED"},
		},
		{
			name:     "checkpoint_closed_unknown",
			err:      errors.New("CLOSED_UNKNOWN message cannot accept new checkpoints"),
			wantCode: "checkpoint_closed_unknown",
			wantSubs: []string{"CLOSED_UNKNOWN"},
		},
		{
			name:     "checkpoint_invalid_state",
			err:      errors.New("checkpoint requires ATTEMPTED, UNKNOWN, or ACKED state, got QUEUED"),
			wantCode: "checkpoint_invalid_state",
			wantSubs: []string{"ATTEMPTED, UNKNOWN, or ACKED"},
		},
		{
			name:     "checkpoint_unacked_stage",
			err:      errors.New("unacknowledged ATTEMPTED message may only record BLOCKED, NEEDS_VERIFICATION, INTERRUPTED, or ESCALATED"),
			wantCode: "checkpoint_unacked_stage",
			wantSubs: []string{"BLOCKED, NEEDS_VERIFICATION, INTERRUPTED, or ESCALATED"},
		},
		{
			name:     "self_send",
			err:      errors.New("self-send is not allowed"),
			wantCode: "self_send",
			wantSubs: []string{"self-send"},
		},
		{
			name:     "invalid_challenge",
			err:      errors.New("invalid or expired challenge"),
			wantCode: "invalid_challenge",
			wantSubs: []string{"challenge"},
		},
		{
			name:     "member_in_handoff",
			err:      errors.New("member is in handoff; new mail operations are blocked"),
			wantCode: "member_in_handoff",
			wantSubs: []string{"handoff"},
		},
		{
			name:     "identity_already_registered",
			err:      errors.New("native identity is already registered"),
			wantCode: "identity_already_registered",
			wantSubs: []string{"already registered"},
		},
		{
			name:     "member_not_ready_mail",
			err:      errors.New("mail requires an authenticated READY member"),
			wantCode: "member_not_ready",
			wantSubs: []string{"not READY"},
		},
		{
			name:     "compat_authentication_failed",
			err:      errors.New("authentication failed"),
			wantCode: "request_rejected",
			wantSubs: []string{"team service returned HTTP 400"},
		},
		{
			name:     "compat_no_visible_record",
			err:      errors.New("no visible record"),
			wantCode: "request_rejected",
			wantSubs: []string{"team service returned HTTP 400"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := publicTeamErrorCode(tc.err); got != tc.wantCode {
				t.Fatalf("publicTeamErrorCode(%q) = %q, want %q", tc.err, got, tc.wantCode)
			}
			srv := httptest.NewServer(teamHTTPHandler("install", func(context.Context, team.Request) (team.Response, error) {
				return team.Response{}, tc.err
			}))
			defer srv.Close()
			var resp team.Response
			err := teamHTTPCall(context.Background(), srv.Client(), teamDiscovery{Address: srv.URL, Secret: "install"}, team.Request{Op: "whoami"}, &resp)
			if err == nil {
				t.Fatalf("expected HTTP error, got nil")
			}
			for _, sub := range tc.wantSubs {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("client error = %q, want substring %q", err.Error(), sub)
				}
			}
		})
	}

	// Verify HTTP 413 too_large returns actionable payload limit message.
	t.Run("http_413_too_large", func(t *testing.T) {
		handler := teamHTTPHandler("install", func(context.Context, team.Request) (team.Response, error) {
			return team.Response{}, nil
		})
		req := httptest.NewRequest(http.MethodPost, teamPath, strings.NewReader(strings.Repeat("a", teamMaxRequestBytes+1)))
		req.Host = "127.0.0.1:1234"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer install")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", w.Code)
		}
		err := teamHTTPStatusError(w.Code, w.Body.Bytes())
		if err == nil || !strings.Contains(err.Error(), "request payload exceeds service limit") {
			t.Fatalf("413 client error = %v", err)
		}
	})
}

func TestTeamProfileAndLANErrorMappings(t *testing.T) {
	cases := []struct {
		err      error
		wantCode string
		wantSub  string
	}{
		{errors.New(`unsupported mail operation "profile-member"`), "unsupported_operation", "does not support this operation"},
		{errors.New(`unsupported task operation "future-op"`), "unsupported_operation", "does not support this operation"},
		{errors.New("unknown group operation"), "unsupported_operation", "does not support this operation"},
		{errors.New("operation is restricted to host admin"), "host_only_operation", "restricted to the project host"},
		{errors.New("machine is not authorized for this project"), "machine_unauthorized", "not authorized for the remote project"},
		{errors.New("authentication failed: machine ownership mismatch"), "machine_ownership_mismatch", "different machine"},
		{errors.New("authentication failed: remote request cannot impersonate local member"), "machine_ownership_mismatch", "different machine"},
		{errors.New("profile project and alias are required"), "profile_scope_required", "requires both --project"},
		{errors.New("profile scope does not match authenticated member"), "profile_scope_mismatch", "does not match the authenticated member"},
		{errors.New("profile target alias must be an exact personal alias"), "profile_invalid_alias", "exact personal alias without @"},
		{errors.New("profile role exceeds 256 characters"), "profile_role_too_long", "256-character limit"},
		{errors.New("profile is too long"), "profile_role_too_long", "256-character limit"},
		{errors.New("profile role cannot be empty"), "profile_role_empty", "cannot be empty"},
		{errors.New("profile is too long or empty"), "profile_role_empty", "cannot be empty"},
		{errors.New("scoped self profile update requires --self-only"), "profile_self_only_required", "requires --self-only"},
		{errors.New("only the current project master may update another member's role"), "profile_master_only", "only the current READY project @master"},
		{errors.New("target member is in handoff"), "member_in_handoff", "handoff"},
		{errors.New("authentication failed"), "request_rejected", "team service returned HTTP 400"},
	}
	for _, tc := range cases {
		got := publicTeamErrorCode(tc.err)
		if got != tc.wantCode {
			t.Errorf("publicTeamErrorCode(%q) = %q, want %q", tc.err, got, tc.wantCode)
		}
		clientErr := teamHTTPStatusError(http.StatusBadRequest, []byte(`{"error":"`+got+`"}`))
		if clientErr == nil || !strings.Contains(clientErr.Error(), tc.wantSub) {
			t.Errorf("teamHTTPStatusError(%q) = %v, want substring %q", got, clientErr, tc.wantSub)
		}
	}
}
