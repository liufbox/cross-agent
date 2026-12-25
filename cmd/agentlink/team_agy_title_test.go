package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentlink/internal/team"
)

const (
	titleTestProject = "123e4567-e89b-42d3-a456-426614174101"
	titleTestMember  = "123e4567-e89b-42d3-a456-426614174102"
	titleTestNative  = "123e4567-e89b-42d3-a456-426614174103"
)

func titleTuple(home, project, member, native string) [3]string {
	a, b, c := readAGYMemberTitle(home, project, member, native)
	return [3]string{a, b, c}
}

func TestAGYMemberTitleIsolationPrecedenceAndClear(t *testing.T) {
	home := t.TempDir()
	if err := writeAGYMemberTitle(home, titleTestProject, titleTestMember, titleTestNative, func(v *agyMemberTitle) { v.Manual = "手工名称" }); err != nil {
		t.Fatal(err)
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got != [3]string{"手工名称", "agy_manual", "手工名称"} {
		t.Fatalf("manual title = %#v", got)
	}
	if err := cacheAGYMemberTitle(home, team.Member{ID: titleTestMember, Project: titleTestProject}, titleTestNative, " 原生名称\u202e "); err != nil {
		t.Fatal(err)
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got != [3]string{"原生名称", "agy", ""} {
		t.Fatalf("native title = %#v", got)
	}
	if err := cacheAGYMemberTitle(home, team.Member{ID: titleTestMember, Project: titleTestProject}, titleTestNative, "原生精确名称"); err != nil {
		t.Fatal(err)
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got != [3]string{"原生精确名称", "agy", "原生精确名称"} {
		t.Fatalf("complete native title = %#v", got)
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, "123e4567-e89b-42d3-a456-426614174104"); got != [3]string{} {
		t.Fatalf("rejoined root inherited title: %#v", got)
	}
	if got := titleTuple(home, titleTestProject, "123e4567-e89b-42d3-a456-426614174105", titleTestNative); got != [3]string{} {
		t.Fatalf("other member inherited title: %#v", got)
	}
	if got := titleTuple(home, "123e4567-e89b-42d3-a456-426614174105", titleTestMember, titleTestNative); got != [3]string{} {
		t.Fatalf("other project inherited title: %#v", got)
	}
	if err := writeAGYMemberTitle(home, titleTestProject, titleTestMember, titleTestNative, func(v *agyMemberTitle) { v.Native = "" }); err != nil {
		t.Fatal(err)
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got[0] != "手工名称" || got[1] != "agy_manual" {
		t.Fatalf("native clear did not fall back: %#v", got)
	}
	if err := writeAGYMemberTitle(home, titleTestProject, titleTestMember, titleTestNative, func(v *agyMemberTitle) { v.Manual = "" }); err != nil {
		t.Fatal(err)
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got != [3]string{} {
		t.Fatalf("clear did not remove title: %#v", got)
	}
}

func TestAGYMemberTitleIgnoresCorruptAndUnsafeRecords(t *testing.T) {
	home := t.TempDir()
	path, err := agyMemberTitlePath(home, titleTestProject, titleTestMember, titleTestNative)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureAGYPrivateDir(filepath.Dir(filepath.Dir(path))); err != nil {
		t.Fatal(err)
	}
	if err := ensureAGYPrivateDir(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{`{broken`, `{"native":"` + strings.Repeat("x", 129) + `"}`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got != [3]string{} {
			t.Fatalf("invalid title was trusted: %#v", got)
		}
	}
}

func TestAGYSessionNameCLIRequiresRootAndReadyWhoami(t *testing.T) {
	oldCall, oldHome := teamCallCLI, teamHomeCLI
	home := t.TempDir()
	teamHomeCLI = func() (string, error) { return home, nil }
	t.Cleanup(func() { teamCallCLI, teamHomeCLI = oldCall, oldHome })
	credentialPath, _ := teamCredentialPath(home, "antigravity", titleTestNative)
	if err := os.MkdirAll(filepath.Dir(credentialPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialPath, []byte(`{"secret":"private"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var requests []team.Request
	teamCallCLI = func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		requests = append(requests, req)
		return team.Response{Self: team.Member{ID: titleTestMember, Project: titleTestProject, Platform: "antigravity", State: "READY"}}, nil
	}
	env := map[string]string{"ANTIGRAVITY_CONVERSATION_ID": titleTestNative, "ANTIGRAVITY_ROOT_CONVERSATION_ID": titleTestNative}
	c := &command{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, getenv: func(k string) string { return env[k] }}
	if err := c.team(context.Background(), []string{"session-name", "--name", "项目标题"}); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 || requests[0].Op != "whoami" || requests[0].Native != titleTestNative {
		t.Fatalf("whoami requests = %#v", requests)
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got[0] != "项目标题" || got[1] != "agy_manual" {
		t.Fatalf("CLI title = %#v", got)
	}
	requests = nil
	if err := c.team(context.Background(), []string{"session-name", "--clear"}); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 {
		t.Fatalf("clear did not reverify identity: %#v", requests)
	}
	if err := writeAGYMemberTitle(home, titleTestProject, titleTestMember, titleTestNative, func(v *agyMemberTitle) { v.Manual = "sentinel" }); err != nil {
		t.Fatal(err)
	}
	env["ANTIGRAVITY_ROOT_CONVERSATION_ID"] = "123e4567-e89b-42d3-a456-426614174104"
	if err := c.team(context.Background(), []string{"session-name", "--name", "bad"}); err == nil {
		t.Fatal("mismatched child/root identity accepted")
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got[0] != "sentinel" {
		t.Fatalf("rejected CLI call changed title: %#v", got)
	}
	env["ANTIGRAVITY_ROOT_CONVERSATION_ID"] = titleTestNative
	teamCallCLI = func(context.Context, string, team.Request) (team.Response, error) {
		return team.Response{Self: team.Member{ID: titleTestMember, Project: titleTestProject, Platform: "antigravity", State: "PENDING"}}, nil
	}
	if err := c.team(context.Background(), []string{"session-name", "--clear"}); err == nil {
		t.Fatal("non-READY identity accepted")
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got[0] != "sentinel" {
		t.Fatalf("unverified clear changed title: %#v", got)
	}
}

func TestAGYSessionNameRejectsUnsafeManualNamesBeforeIdentity(t *testing.T) {
	c := &command{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, getenv: func(string) string { return "" }}
	for _, name := range []string{"", "   ", "换行\n名称", "倒序\u202e名称", strings.Repeat("名", 129), titleTestNative} {
		if err := c.team(context.Background(), []string{"session-name", "--name", name}); err == nil {
			t.Errorf("unsafe manual name %q was accepted", name)
		}
	}
}

func TestTeamHelpListsAGYSessionName(t *testing.T) {
	var stdout bytes.Buffer
	c := &command{stdout: &stdout, stderr: &bytes.Buffer{}}
	if err := c.team(context.Background(), []string{"help"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "session-name") {
		t.Fatalf("team help does not list session-name: %s", stdout.String())
	}
}

func TestAGYFormalTitlesProjectConsistentlyAndGuardSummaryCollision(t *testing.T) {
	home := t.TempDir()
	store, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	verifyMember := func(project, memberID, native, secret string) {
		t.Helper()
		pointer, err := store.BeginAGYChallenge(memberID)
		if err != nil {
			t.Fatal(err)
		}
		fetched, err := store.Do(team.Request{Op: "inbox", Project: project, Platform: "antigravity", Native: native, Secret: secret, ID: pointer})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Do(team.Request{Op: "verify", Project: fetched.Project, Platform: "antigravity", Native: native, Secret: secret, Challenge: fetched.Challenge}); err != nil {
			t.Fatal(err)
		}
	}
	created, err := store.Do(team.Request{Op: "create", Project: "agy titles", Platform: "antigravity", Native: titleTestNative, Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	verifyMember(created.Project, created.Self.ID, titleTestNative, "main-secret")
	workerNative := "123e4567-e89b-42d3-a456-426614174104"
	joined, err := store.Do(team.Request{Op: "join", Project: created.Project, Platform: "antigravity", Native: workerNative, Secret: "worker-secret", Alias: "worker", Role: "客户端唯一：负责检索"})
	if err != nil {
		t.Fatal(err)
	}
	verifyMember(created.Project, joined.Self.ID, workerNative, "worker-secret")
	roster, err := store.Do(team.Request{Op: "members", Project: created.Project, Platform: "antigravity", Native: titleTestNative, Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	assertProjection := func(wantName, wantSource, wantExact string) []teamNamedMember {
		t.Helper()
		named, err := localTeamNamedMembers(context.Background(), home, roster)
		if err != nil {
			t.Fatal(err)
		}
		projects, err := teamDashboardReadWithNames(context.Background(), filepath.Join(home, "team.db"))
		if err != nil || len(projects) != 1 {
			t.Fatalf("dashboard projects = %#v, %v", projects, err)
		}
		namedByAlias := make(map[string]teamNamedMember, len(named))
		dashboardByAlias := make(map[string]team.DashboardMember, len(projects[0].Members))
		for _, member := range named {
			namedByAlias[member.Alias] = member
		}
		for _, member := range projects[0].Members {
			dashboardByAlias[member.Alias] = member
		}
		mainNamed := namedByAlias[created.Self.Alias]
		workerNamed := namedByAlias[joined.Self.Alias]
		if mainNamed.SessionName != wantName || mainNamed.NameSource != wantSource || mainNamed.ExactName != wantExact {
			t.Fatalf("main directory title = %+v, want %q/%q/%q", mainNamed, wantName, wantSource, wantExact)
		}
		if workerNamed.SessionName != "客户端唯一" || workerNamed.NameSource != "agy_role" || workerNamed.ExactName != "" {
			t.Fatalf("explicit role summary = %+v", workerNamed)
		}
		for alias, namedMember := range namedByAlias {
			dashboardMember := dashboardByAlias[alias]
			if dashboardMember.SessionName != namedMember.SessionName || dashboardMember.NameSource != namedMember.NameSource {
				t.Errorf("CLI/dashboard title mismatch for %s: %+v / %+v", alias, namedMember, dashboardMember)
			}
		}
		return named
	}

	// The main default role is not a summary; only the explicit worker role is shown.
	assertProjection("", "", "")
	if err := cacheAGYMemberTitle(home, created.Self, titleTestNative, "客户端唯一"); err != nil {
		t.Fatal(err)
	}
	named := assertProjection("客户端唯一", "agy", "客户端唯一")
	if matches := exactTeamNamedMatches(named, "客户端唯一"); len(matches) != 1 || matches[0].ID != created.Self.ID {
		t.Fatalf("complete native title match = %+v", matches)
	}
	if candidates := teamNamedNameCandidates(named, "客户端唯一"); len(candidates) != 2 {
		t.Fatalf("summary/title collision was not rejected by the send guard: %+v", candidates)
	}
	oldCall, oldHome := teamCallCLI, teamHomeCLI
	resolveCalls := 0
	teamHomeCLI = func() (string, error) { return home, nil }
	teamCallCLI = func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		if req.Op == "resolve" {
			resolveCalls++
		}
		return store.Do(req)
	}
	t.Cleanup(func() { teamCallCLI, teamHomeCLI = oldCall, oldHome })
	sender := &command{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	sendReq := team.Request{Platform: "antigravity", Native: titleTestNative, Secret: "main-secret"}
	err = sender.teamSend(context.Background(), sendReq, "", "客户端唯一", "must not resolve", "1-123e4567-e89b-42d3-a456-426614174106", "", false, "", "", "", "", false)
	if err == nil || !strings.Contains(err.Error(), "lossy display-name collision") {
		t.Fatalf("summary/title collision reached send: %v", err)
	}
	if resolveCalls != 0 {
		t.Fatalf("ambiguous title reached server resolve %d times", resolveCalls)
	}
	if err := writeAGYMemberTitle(home, created.Project, created.Self.ID, titleTestNative, func(title *agyMemberTitle) { title.Manual = "手工回退" }); err != nil {
		t.Fatal(err)
	}
	if err := cacheAGYMemberTitle(home, created.Self, titleTestNative, ""); err != nil {
		t.Fatal(err)
	}
	assertProjection("手工回退", "agy_manual", "手工回退")
}

func TestAGYEventCachesTitleOnlyAfterAcceptedRootEvent(t *testing.T) {
	oldCall := teamCallCLI
	home := t.TempDir()
	teamCallCLI = func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		if req.Op == "agy-event" {
			return team.Response{State: "RECORDED"}, nil
		}
		return team.Response{Self: team.Member{ID: titleTestMember, Project: titleTestProject, Platform: "antigravity", State: "READY"}}, nil
	}
	t.Cleanup(func() { teamCallCLI = oldCall })
	t.Setenv("AGENTLINK_HOME", home)
	path, _ := teamCredentialPath(home, "antigravity", titleTestNative)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"secret":"private"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := &command{stdout: &out, stderr: &bytes.Buffer{}}
	payload, _ := json.Marshal(map[string]string{"hookEventName": "PreInvocation", "conversationId": titleTestNative, "rootConversationId": titleTestNative, "conversationTitle": "来自原生客户端"})
	if err := c.agyEvent(context.Background(), strings.NewReader(string(payload))); err != nil {
		t.Fatal(err)
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got[0] != "来自原生客户端" || got[1] != "agy" {
		t.Fatalf("hook title = %#v", got)
	}
	// A verified event still cannot cache a title for a non-READY binding.
	teamCallCLI = func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		if req.Op == "agy-event" {
			return team.Response{State: "RECORDED"}, nil
		}
		return team.Response{Self: team.Member{ID: titleTestMember, Project: titleTestProject, Platform: "antigravity", State: "PENDING"}}, nil
	}
	payload, _ = json.Marshal(map[string]string{"hookEventName": "PreInvocation", "conversationId": titleTestNative, "rootConversationId": titleTestNative, "conversationTitle": "unverified title"})
	if err := c.agyEvent(context.Background(), strings.NewReader(string(payload))); err != nil {
		t.Fatal(err)
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got[0] != "来自原生客户端" {
		t.Fatalf("non-READY event changed title: %#v", got)
	}
	// A failed dispatch cannot update title state.
	teamCallCLI = func(context.Context, string, team.Request) (team.Response, error) {
		return team.Response{}, errors.New("dispatch failed")
	}
	payload, _ = json.Marshal(map[string]string{"hookEventName": "PreInvocation", "conversationId": titleTestNative, "rootConversationId": titleTestNative, "conversationTitle": "should not replace"})
	if err := c.agyEvent(context.Background(), strings.NewReader(string(payload))); err == nil {
		t.Fatal("dispatch failure was hidden")
	}
	if got := titleTuple(home, titleTestProject, titleTestMember, titleTestNative); got[0] != "来自原生客户端" {
		t.Fatalf("failed event changed title: %#v", got)
	}
}

func TestFetchAGYConversationTitleAndSync(t *testing.T) {
	const convWithTitle = "123e4567-e89b-42d3-a456-426614174111"
	const convSummaryOnly = "123e4567-e89b-42d3-a456-426614174112"
	var sawHeader bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/product.v1.ConversationService/GetConversation" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Connect-Protocol-Version") != "1" || r.Header.Get("x-antigravity-csrf-token") != "csrf-test" {
			http.Error(w, "bad headers", http.StatusForbidden)
			return
		}
		sawHeader = true
		var req struct {
			ConversationID string `json:"conversationId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		switch req.ConversationID {
		case convWithTitle:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          convWithTitle,
				"annotations": map[string]any{"title": "购买流程前端"},
				"state":       map[string]any{"summary": "fallback summary"},
			})
		case convSummaryOnly:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          convSummaryOnly,
				"annotations": map[string]any{"title": ""},
				"state":       map[string]any{"summary": "自动摘要标题"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	lsAddr := strings.TrimPrefix(srv.URL, "http://")
	getenv := func(k string) string {
		switch k {
		case "ANTIGRAVITY_LS_ADDRESS":
			return lsAddr
		case "ANTIGRAVITY_CSRF_TOKEN":
			return "csrf-test"
		}
		return ""
	}
	if title, ok := fetchAGYConversationTitle(context.Background(), getenv, convWithTitle); !ok || title != "购买流程前端" {
		t.Fatalf("expected annotations.title=购买流程前端, got %q ok=%v", title, ok)
	}
	if !sawHeader {
		t.Fatal("missing Connect-Protocol-Version/CSRF headers")
	}
	if title, ok := fetchAGYConversationTitle(context.Background(), getenv, convSummaryOnly); !ok || title != "自动摘要标题" {
		t.Fatalf("expected summary fallback=自动摘要标题, got %q ok=%v", title, ok)
	}
	// Non-loopback host must be rejected without sending CSRF token.
	evilEnv := func(k string) string {
		if k == "ANTIGRAVITY_LS_ADDRESS" {
			return "evil.example:8080"
		}
		if k == "ANTIGRAVITY_CSRF_TOKEN" {
			return "secret-csrf"
		}
		return ""
	}
	if title, ok := fetchAGYConversationTitle(context.Background(), evilEnv, convWithTitle); ok || title != "" {
		t.Fatalf("non-loopback address should be rejected, got %q ok=%v", title, ok)
	}
	// Caching fetched title makes readAGYMemberTitle report source="agy".
	home := t.TempDir()
	syncAGYMemberNativeTitle(context.Background(), home, team.Member{ID: titleTestMember, Project: titleTestProject, Platform: "antigravity", State: "READY"}, convWithTitle, getenv)
	if got := titleTuple(home, titleTestProject, titleTestMember, convWithTitle); got != [3]string{"购买流程前端", "agy", "购买流程前端"} {
		t.Fatalf("unexpected cached title tuple: %#v", got)
	}
}
