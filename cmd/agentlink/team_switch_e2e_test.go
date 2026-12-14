package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"agentlink/internal/team"
)

func TestTeamMainSwitchCommandEndToEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	dbPath := filepath.Join(home, "team.db")
	store, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	storeOpen := true
	t.Cleanup(func() {
		if storeOpen {
			_ = store.Close()
		}
	})

	type syntheticIdentity struct {
		native string
		secret string
		alias  string
	}
	identities := make([]syntheticIdentity, 7)
	for i := range identities {
		identities[i] = syntheticIdentity{
			native: fmt.Sprintf("00000000-0000-4000-8000-%012x", i+1),
			secret: fmt.Sprintf("synthetic-member-secret-%d", i+1),
			alias:  fmt.Sprintf("member-%d", i+1),
		}
	}
	register := func(identity syntheticIdentity, create bool, project string) team.Response {
		t.Helper()
		op := "join"
		if create {
			op = "create"
		}
		response, err := store.Do(team.Request{Op: op, Project: project, Platform: "codex", Native: identity.native, Secret: identity.secret, Alias: identity.alias})
		if err != nil {
			t.Fatalf("seed %s: %v", op, err)
		}
		response, err = store.Do(team.Request{Op: "verify", Project: response.Project, Platform: "codex", Native: identity.native, Secret: identity.secret, Challenge: response.Challenge})
		if err != nil {
			t.Fatalf("verify synthetic identity %s: %v", identity.alias, err)
		}
		return response
	}
	mainMember := register(identities[0], true, "synthetic-main-switch")
	project := mainMember.Project
	for _, identity := range identities[1:] {
		register(identity, false, project)
	}

	adminKey, err := teamMainAdminKey(home)
	if err != nil {
		t.Fatal(err)
	}
	dispatch := newTeamDispatch(home, store)
	serviceSecret := "synthetic-loopback-service-secret"
	service := httptest.NewServer(teamHTTPHandler(serviceSecret, teamAdminHandler(store, adminKey, dispatch.handle)))
	t.Cleanup(service.Close)
	if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{
		Address: strings.TrimPrefix(service.URL, "http://"), Secret: serviceSecret,
	}); err != nil {
		t.Fatal(err)
	}

	oldCall, oldConfirm := teamCallCLI, teamConfirmMainCLI
	teamCallCLI = teamCall // Exercise the real discovery, handshake, loopback HTTP and response path.
	confirmationErr := error(nil)
	var confirmedProject, confirmedTarget string
	var confirmedVersion int
	teamConfirmMainCLI = func(p, target string, version int) error {
		confirmedProject, confirmedTarget, confirmedVersion = p, target, version
		return confirmationErr
	}
	t.Cleanup(func() { teamCallCLI, teamConfirmMainCLI = oldCall, oldConfirm })

	runCLI := func(native string, args ...string) (string, error) {
		t.Helper()
		getenv := func(key string) string {
			if key == "CODEX_THREAD_ID" {
				return native
			}
			return ""
		}
		var stdout, stderr strings.Builder
		c := command{stdout: &stdout, stderr: &stderr, getenv: getenv}
		err := c.run(context.Background(), args)
		if err != nil {
			err = fmt.Errorf("%w (stderr %q)", err, stderr.String())
		}
		return stdout.String(), err
	}
	writeCredential := func(identity syntheticIdentity) {
		t.Helper()
		path, err := teamCredentialPath(home, "codex", identity.native)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(teamCredential{Secret: identity.secret})
		if err != nil {
			t.Fatal(err)
		}
		if err := writePrivateFile(path, data); err != nil {
			t.Fatal(err)
		}
	}
	writeCredential(identities[0])
	writeCredential(identities[1])

	mainSnapshot, err := store.Do(team.Request{Op: "members", Project: project, Platform: "codex", Native: identities[0].native, Secret: identities[0].secret})
	if err != nil {
		t.Fatal(err)
	}
	var target team.Member
	for _, member := range mainSnapshot.Members {
		if member.Alias == identities[1].alias {
			target = member
		}
	}
	if target.ID == "" || !mainSnapshot.Self.Main {
		t.Fatalf("initial main or transfer target missing: self=%#v members=%#v", mainSnapshot.Self, mainSnapshot.Members)
	}
	version := mainSnapshot.Version

	confirmationErr = errors.New("synthetic human choice: decline")
	if _, err := runCLI(identities[0].native, "team", "main", "--project", project, "--target", "@"+target.Alias, "--version", fmt.Sprint(version)); err == nil {
		t.Fatal("declined local confirmation unexpectedly succeeded")
	}
	assertMain := func(want string) team.Response {
		t.Helper()
		response, err := store.Do(team.Request{Op: "members", Project: project, Platform: "codex", Native: identities[0].native, Secret: identities[0].secret})
		if err != nil {
			t.Fatal(err)
		}
		for _, member := range response.Members {
			if member.Main != (member.ID == want) {
				t.Fatalf("wrong main flags after switch attempt: %#v", response.Members)
			}
		}
		return response
	}
	if got := assertMain(mainSnapshot.Self.ID); !got.Self.Main {
		t.Fatal("denied transfer changed current main")
	}
	if confirmedProject != project || confirmedTarget != "@"+target.Alias || confirmedVersion != int(version) {
		t.Fatalf("confirmation did not receive selected project/target/version: %q %q %d", confirmedProject, confirmedTarget, confirmedVersion)
	}

	confirmationErr = nil
	_, err = runCLI(identities[0].native, "team", "main", "--project", project, "--target", "@"+target.Alias, "--version", fmt.Sprint(version-1))
	if err == nil {
		t.Fatalf("stale version command error = %v", err)
	}
	if got := assertMain(mainSnapshot.Self.ID); !got.Self.Main {
		t.Fatal("stale version changed current main")
	}

	if _, err := runCLI(identities[0].native, "team", "main", "--project", project, "--target", "@"+target.Alias, "--version", fmt.Sprint(version)); err != nil {
		t.Fatalf("approved transfer through CLI failed: %v", err)
	}
	assertMain(target.ID)

	listOutput, err := runCLI(identities[1].native, "team", "events", "--project", project)
	if err != nil {
		t.Fatalf("new main could not list member events: %v", err)
	}
	var pending team.Response
	if err := json.Unmarshal([]byte(listOutput), &pending); err != nil {
		t.Fatalf("parse pending event response: %v: %s", err, listOutput)
	}
	var mainChangedEvent int64
	for _, event := range pending.Events {
		if event.Kind == "MAIN_CHANGED" && event.Alias == target.Alias {
			mainChangedEvent = event.ID
		}
	}
	if mainChangedEvent == 0 {
		t.Fatalf("successful transfer did not create a pending MAIN_CHANGED member event: %#v", pending.Events)
	}
	if _, err := runCLI(identities[0].native, "team", "events", "--project", project, "--confirm", "--id", fmt.Sprint(mainChangedEvent)); err == nil {
		t.Fatal("former main was allowed to confirm a member event")
	}
	checkEvent := func(wantConfirmedBy string) {
		t.Helper()
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var confirmedAt int64
		var confirmedBy string
		err = db.QueryRow(`SELECT confirmed_at,confirmed_by FROM member_events WHERE project=? AND id=?`, project, mainChangedEvent).Scan(&confirmedAt, &confirmedBy)
		if err != nil {
			t.Fatal(err)
		}
		if wantConfirmedBy == "" {
			if confirmedAt != 0 || confirmedBy != "" {
				t.Fatalf("event changed despite denied confirmation: at=%d by=%q", confirmedAt, confirmedBy)
			}
		} else if confirmedAt == 0 || confirmedBy != wantConfirmedBy {
			t.Fatalf("event confirmation = at %d by %q; want confirmed by %q", confirmedAt, confirmedBy, wantConfirmedBy)
		}
	}
	checkEvent("")
	if _, err := runCLI(identities[1].native, "team", "events", "--project", project, "--confirm", "--id", fmt.Sprint(mainChangedEvent)); err != nil {
		t.Fatalf("new main could not confirm member event: %v", err)
	}
	checkEvent(target.ID)

	service.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	storeOpen = false
	reopened, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	newMain, err := reopened.Do(team.Request{Op: "members", Project: project, Platform: "codex", Native: identities[1].native, Secret: identities[1].secret})
	if err != nil || !newMain.Self.Main {
		t.Fatalf("reopened store did not persist main transfer: %#v %v", newMain.Self, err)
	}
	checkEvent(target.ID)
}
