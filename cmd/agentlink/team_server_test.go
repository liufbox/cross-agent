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
