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
	"testing"
	"time"

	"agentlink/internal/team"
	_ "modernc.org/sqlite"
)

func TestFormatStructuredTeamMessageIncludesTaskHeaderOnlyWhenSet(t *testing.T) {
	withTask := formatStructuredTeamMessage("proj", "pid", team.Message{
		ID:      "123e4567-e89b-42d3-a456-426614174500",
		TaskID:  "T-007",
		From:    "lead",
		To:      "@dev",
		MsgType: "task",
		State:   "CLAIMED",
		Text:    "do work",
	})
	if !strings.Contains(withTask, "Project: proj (pid)\nTask: T-007\nFrom: @lead\n") {
		t.Fatalf("missing Task header:\n%s", withTask)
	}
	withoutTask := formatStructuredTeamMessage("proj", "pid", team.Message{
		ID:      "123e4567-e89b-42d3-a456-426614174500",
		From:    "lead",
		To:      "@dev",
		MsgType: "task",
		State:   "CLAIMED",
		Text:    "do work",
	})
	if strings.Contains(withoutTask, "Task:") {
		t.Fatalf("unexpected Task header when TaskID empty:\n%s", withoutTask)
	}
}

func TestTaskErrorCodesRoundTripThroughHTTP(t *testing.T) {
	home := t.TempDir()
	store, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	p, err := store.Do(team.Request{Op: "create", Project: "HTTPTask", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "sec-1", Alias: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "sec-1", Challenge: p.Challenge}); err != nil {
		t.Fatal(err)
	}

	const installSecret = "test-install-secret"
	handler := teamHTTPHandler(installSecret, func(_ context.Context, r team.Request) (team.Response, error) {
		return store.Do(r)
	})
	post := func(req team.Request) (int, []byte) {
		body, _ := json.Marshal(req)
		httpReq := httptest.NewRequest(http.MethodPost, teamPath, bytes.NewReader(body))
		httpReq.Host = "127.0.0.1:1234"
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Authorization", "Bearer "+installSecret)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httpReq)
		return w.Code, w.Body.Bytes()
	}

	status, body := post(team.Request{
		Op: "task-show", Platform: "codex", Native: "11111111-1111-4111-8111-111111111111", Secret: "sec-1",
		Task: &team.TaskRequest{ID: "T-404"},
	})
	if status != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", status, body)
	}
	if !strings.Contains(string(body), `"task_not_found"`) {
		t.Fatalf("expected task_not_found code, got: %s", body)
	}
	friendly := teamHTTPStatusError(status, body)
	if !strings.Contains(friendly.Error(), "task was not found") {
		t.Fatalf("unexpected CLI error message: %v", friendly)
	}
}

func TestTeamTaskCLICommandsEndToEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	store, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	origCall := teamCallCLI
	origHome := teamHomeCLI
	defer func() {
		teamCallCLI = origCall
		teamHomeCLI = origHome
	}()
	teamHomeCLI = func() (string, error) { return home, nil }
	teamCallCLI = func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		return store.Do(req)
	}

	const masterNative = "11111111-1111-4111-8111-111111111111"
	const devNative = "22222222-2222-4222-8222-222222222222"
	saveCred := func(platform, native, secret string) {
		t.Helper()
		credPath, err := teamCredentialPath(home, platform, native)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(teamCredential{Secret: secret})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(credPath), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(credPath, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	saveCred("codex", masterNative, "sec-m")
	saveCred("claude", devNative, "sec-d")

	p, err := store.Do(team.Request{Op: "create", Project: "CLITask", Platform: "codex", Native: masterNative, Secret: "sec-m", Alias: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "codex", Native: masterNative, Secret: "sec-m", Challenge: p.Challenge}); err != nil {
		t.Fatal(err)
	}
	j, err := store.Do(team.Request{Op: "join", Project: p.Project, Platform: "claude", Native: devNative, Secret: "sec-d", Alias: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "claude", Native: devNative, Secret: "sec-d", Challenge: j.Challenge}); err != nil {
		t.Fatal(err)
	}

	run := func(nativeEnvKey, nativeVal string, args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		cmd := &command{
			stdout: &out,
			stderr: &errBuf,
			getenv: func(k string) string {
				if k == nativeEnvKey {
					return nativeVal
				}
				return ""
			},
		}
		err := cmd.team(context.Background(), args)
		return out.String(), err
	}

	// Create task as master.
	out, err := run("CODEX_THREAD_ID", masterNative, "task", "create", "--title", "Build feature", "--owner", "@dev")
	if err != nil {
		t.Fatalf("task create failed: %v", err)
	}
	if !strings.Contains(out, `"task_id": "T-001"`) && !strings.Contains(out, `"task_id":"T-001"`) {
		t.Fatalf("unexpected create output: %s", out)
	}

	// Update to IN_REVIEW as owner.
	if _, err := run("CLAUDE_CODE_SESSION_ID", devNative, "task", "update", "--id", "T-001", "--state", "IN_REVIEW", "--summary", "done coding"); err != nil {
		t.Fatalf("task update failed: %v", err)
	}

	// Accept --pass as master (no explicit reviewer, owner != master).
	out, err = run("CODEX_THREAD_ID", masterNative, "task", "accept", "--id", "T-001", "--pass", "--note", "looks good")
	if err != nil {
		t.Fatalf("task accept failed: %v", err)
	}
	if !strings.Contains(out, `"DONE"`) {
		t.Fatalf("expected DONE in accept output: %s", out)
	}

	// Grant tracker.
	if _, err := run("CODEX_THREAD_ID", masterNative, "task", "tracker", "--target", "@dev", "--on"); err != nil {
		t.Fatalf("task tracker failed: %v", err)
	}

	// List & show.
	if out, err = run("CODEX_THREAD_ID", masterNative, "task", "list", "--state", "DONE"); err != nil || !strings.Contains(out, "T-001") {
		t.Fatalf("task list failed: out=%s err=%v", out, err)
	}
	if out, err = run("CLAUDE_CODE_SESSION_ID", devNative, "task", "show", "--id", "T-001"); err != nil || !strings.Contains(out, "ACCEPT_PASS") {
		t.Fatalf("task show failed: out=%s err=%v", out, err)
	}

	// team send --task-id alias works.
	if _, err := run("CODEX_THREAD_ID", masterNative, "send", "--target", "@dev", "--type", "task", "--task-id", "T-001", "--text", "follow-up"); err != nil {
		t.Fatalf("team send --task-id failed: %v", err)
	}

	// Stage 3: team task --group flags on create, update, list.
	if _, err := store.Do(team.Request{Op: "group-create", Platform: "codex", Native: masterNative, Secret: "sec-m", GroupID: "core", GroupName: "核心组", MemberAliases: "@dev"}); err != nil {
		t.Fatal(err)
	}
	out, err = run("CODEX_THREAD_ID", masterNative, "task", "create", "--title", "Grouped task", "--group", "core", "--owner", "@dev")
	if err != nil || !strings.Contains(out, `"group_id": "core"`) && !strings.Contains(out, `"group_id":"core"`) {
		t.Fatalf("team task create --group failed: out=%s err=%v", out, err)
	}
	out, err = run("CODEX_THREAD_ID", masterNative, "task", "list", "--group", "core")
	if err != nil || !strings.Contains(out, "T-002") || strings.Contains(out, "T-001") {
		t.Fatalf("team task list --group core unexpected: out=%s err=%v", out, err)
	}
	out, err = run("CODEX_THREAD_ID", masterNative, "task", "update", "--id", "T-002", "--group", "none")
	if err != nil || strings.Contains(out, `"group_id":"core"`) || strings.Contains(out, `"group_id": "core"`) {
		t.Fatalf("team task update --group none unexpected: out=%s err=%v", out, err)
	}
}

func TestClaudeUnknownReminderBoundedAndPrompt(t *testing.T) {
	home := t.TempDir()
	store, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const native = "11111111-1111-4111-8111-111111111111"
	const senderNative = "22222222-2222-4222-8222-222222222222"
	cRes, err := store.Do(team.Request{Op: "create", Project: "RemProj", Platform: "claude", Native: native, Secret: "sec-c", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "claude", Native: native, Secret: "sec-c", Challenge: cRes.Challenge}); err != nil {
		t.Fatal(err)
	}
	sRes, err := store.Do(team.Request{Op: "join", Project: cRes.Project, Platform: "codex", Native: senderNative, Secret: "sec-s", Alias: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "codex", Native: senderNative, Secret: "sec-s", Challenge: sRes.Challenge}); err != nil {
		t.Fatal(err)
	}
	sent, err := store.Do(team.Request{
		Op: "send", Platform: "codex", Native: senderNative, Secret: "sec-s",
		Target: "@pm", ID: fmt.Sprintf("%d-aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", time.Now().Unix()), Route: "center", MsgType: "task", Text: "check me",
	})
	if err != nil {
		t.Fatal(err)
	}
	fakeNow := time.Now()
	rawDB, err := sql.Open("sqlite", filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	// Mark message as ACK_TIMEOUT 120s ago (past 60s grace).
	if _, err := rawDB.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',unknown_at=?,created_at=? WHERE id=?`, fakeNow.Unix()-120, fakeNow.Unix()-720, sent.ID); err != nil {
		t.Fatal(err)
	}

	d := newTeamDispatch(home, store)
	d.now = func() time.Time { return fakeNow }
	self := cRes.Self
	self.State = "READY"
	self.Platform = "claude"

	// First reminder fires.
	oid, _, cnt, ok := d.nextClaudeUnknownReminder(cRes.Project, self, native)
	if !ok || oid != sent.ID || cnt != 1 {
		t.Fatalf("expected 1st reminder ok=true id=%s cnt=1, got ok=%v id=%s cnt=%d", sent.ID, ok, oid, cnt)
	}
	// Immediate second check blocked by 30m cooldown.
	if _, _, _, ok := d.nextClaudeUnknownReminder(cRes.Project, self, native); ok {
		t.Fatal("expected cooldown suppression")
	}
	// After 31m, second reminder fires.
	fakeNow = fakeNow.Add(31 * time.Minute)
	if _, _, _, ok := d.nextClaudeUnknownReminder(cRes.Project, self, native); !ok {
		t.Fatal("expected 2nd reminder after cooldown")
	}
	// After another 31m, suppressed by max-2-per-head cap.
	fakeNow = fakeNow.Add(31 * time.Minute)
	if _, _, _, ok := d.nextClaudeUnknownReminder(cRes.Project, self, native); ok {
		t.Fatal("expected max-2-per-head cap suppression")
	}
	// HANDOFF member never gets reminders.
	handoff := self
	handoff.State = "HANDOFF"
	if _, _, _, ok := d.nextClaudeUnknownReminder(cRes.Project, handoff, native); ok {
		t.Fatal("expected HANDOFF suppression")
	}

	prompt, err := teamChannelUnknownReminderPrompt("11111111-1111-4111-8111-111111111001", "11111111-1111-4111-8111-111111111002", 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[AgentLink 未签收状态提醒]",
		"Pending-Count: 3",
		"Oldest-ID: 11111111-1111-4111-8111-111111111001",
		"Latest-ID: 11111111-1111-4111-8111-111111111002",
		`recover_list(state="UNKNOWN")`,
		`inbox(id="11111111-1111-4111-8111-111111111001")`,
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("reminder prompt missing %q: %s", want, prompt)
		}
	}
	for _, forbidden := range []string{"team recover", "agentlink.exe", "本机已授权"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("reminder prompt should not contain %q: %s", forbidden, prompt)
		}
	}
	if _, err := teamChannelUnknownReminderPrompt("not-a-uuid", "", 1); err == nil {
		t.Fatal("expected invalid UUID rejection")
	}
}
