package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlink/internal/team"
)

func agyScheduleIdentity(target team.Request, op string) team.Request {
	return team.Request{Op: op, Platform: target.Platform, Native: target.Native, Secret: target.Secret}
}

func agyScheduleMessage(t *testing.T, dispatch *teamDispatch, target team.Request, id string) team.Message {
	t.Helper()
	request := agyScheduleIdentity(target, "status-id")
	request.ID = id
	response, err := dispatch.s.Do(request)
	if err != nil || len(response.Messages) != 1 {
		t.Fatalf("status-id %s=%+v err=%v", id, response, err)
	}
	return response.Messages[0]
}

func TestAGYScheduleCLIWindowHookAndExactPull(t *testing.T) {
	dispatch, _, target, sent := agyReleaseFixture(t)
	fakeNow := time.Now()
	dispatch.now = func() time.Time { return fakeNow }
	t.Setenv("AGENTLINK_HOME", dispatch.home)
	credentialPath, err := teamCredentialPath(dispatch.home, target.Platform, target.Native)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(credentialPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialPath, []byte(`{"secret":"`+target.Secret+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	oldHome, oldExecutable := teamHomeCLI, agyExecutableCLI
	t.Cleanup(func() { teamHomeCLI, agyExecutableCLI = oldHome, oldExecutable })
	teamHomeCLI = func() (string, error) { return dispatch.home, nil }
	localExecutable := filepath.Join(dispatch.home, "client tools", "agentlink.exe")
	agyExecutableCLI = func() (string, error) { return localExecutable, nil }
	server := httptest.NewServer(teamHTTPHandler("schedule-install", dispatch.handle))
	t.Cleanup(server.Close)
	discovery := teamDiscovery{Address: strings.TrimPrefix(server.URL, "http://"), Secret: "schedule-install"}
	if err := writeTeamDiscovery(filepath.Join(dispatch.home, teamDiscoveryName), discovery); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{"ANTIGRAVITY_CONVERSATION_ID": target.Native, "ANTIGRAVITY_ROOT_CONVERSATION_ID": target.Native}
	cli := command{stderr: &bytes.Buffer{}, getenv: func(name string) string { return environment[name] }}
	var help bytes.Buffer
	cli.stdout = &help
	if err := cli.team(context.Background(), []string{"--help"}); err != nil || !strings.Contains(help.String(), "busy-notify [--on|--off|--schedule|--check <窗口UUID>]") {
		t.Fatalf("team help missing schedule modes: %q err=%v", help.String(), err)
	}
	runCLI := func(arguments ...string) (team.Response, string, error) {
		var output bytes.Buffer
		cli.stdout = &output
		callErr := cli.team(context.Background(), arguments)
		var response team.Response
		if callErr == nil {
			callErr = json.Unmarshal(output.Bytes(), &response)
		}
		return response, output.String(), callErr
	}
	if response, _, err := runCLI("busy-notify"); err != nil || response.State != "ON" {
		t.Fatalf("default state=%+v err=%v", response, err)
	}
	if _, _, err := runCLI("busy-notify", "--off"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI("busy-notify", "--schedule"); err == nil {
		t.Fatal("schedule was allowed while busy-notify is OFF")
	}
	if _, _, err := runCLI("busy-notify", "--on", "--schedule"); err == nil {
		t.Fatal("mutually exclusive modes were accepted")
	}
	if _, _, err := runCLI("busy-notify", "--check", "not-a-uuid"); err == nil {
		t.Fatal("invalid window UUID was accepted")
	}
	if _, _, err := runCLI("busy-notify", "--check="); err == nil {
		t.Fatal("empty --check degraded to a switch query")
	}
	if _, _, err := runCLI("busy-notify", "--on"); err != nil {
		t.Fatal(err)
	}
	plan, planJSON, err := runCLI("busy-notify", "--schedule")
	if err != nil {
		t.Fatalf("schedule output=%s err=%v", planJSON, err)
	}
	serverExecutable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if plan.State != "AUTHORIZED" || plan.ScheduleExists || !uuidPattern.MatchString(plan.Window) || plan.ExpiresAt != fakeNow.Add(12*time.Minute).Unix() || plan.ChecksRemaining != 10 ||
		!strings.Contains(plan.ScheduleCommand, `CronExpression="* * * * *"`) || !strings.Contains(plan.ScheduleCommand, "MaxIterations=10") || !strings.Contains(plan.ScheduleCommand, "IsDaemon=false") ||
		!strings.Contains(plan.ScheduleCommand, quotePowerShellLiteral(localExecutable)) || strings.Contains(plan.ScheduleCommand, quotePowerShellLiteral(serverExecutable)) ||
		!strings.Contains(plan.ScheduleCommand, "$env:AGENTLINK_HOME = "+quotePowerShellLiteral(dispatch.home)) || !strings.Contains(plan.Warning, "未创建原生任务") {
		t.Fatalf("unsafe or invalid local plan=%+v", plan)
	}
	firstWindow, firstExpiry := plan.Window, plan.ExpiresAt
	fakeNow = fakeNow.Add(5 * time.Minute)
	repeated, _, err := runCLI("busy-notify", "--schedule")
	if err != nil || !repeated.ScheduleExists || repeated.Window != firstWindow || repeated.ExpiresAt != firstExpiry {
		t.Fatalf("repeat extended or replaced window=%+v err=%v", repeated, err)
	}
	serverView, serverErr := dispatch.handle(context.Background(), agyScheduleIdentity(target, "busy-schedule"))
	if serverErr != nil || serverView.Window != firstWindow || serverView.ScheduleCommand != "" {
		t.Fatalf("server returned a command instead of window data=%+v err=%v", serverView, serverErr)
	}
	endpoint := dispatch.agy[target.Native]
	beforeEvent, beforeIdle := endpoint.eventAt, endpoint.idleAt
	checked, checkJSON, err := runCLI("busy-notify", "--check", firstWindow)
	if err != nil || checked.State != "QUEUED" || checked.ID != sent.ID || checked.Window != firstWindow || checked.ChecksRemaining != 9 || len(checked.Messages) != 0 || strings.Contains(checkJSON, "payload") {
		t.Fatalf("scheduled check output=%s response=%+v err=%v", checkJSON, checked, err)
	}
	if endpoint.eventAt != beforeEvent || !endpoint.idleAt.Equal(beforeIdle) || endpoint.busyPullID != sent.ID || endpoint.busyNoticeID != sent.ID {
		t.Fatal("check changed activity, idle, or shared pull dedup state")
	}
	hook := agyScheduleIdentity(target, "agy-event")
	hook.BusyNotify, hook.State, hook.EventAt = true, "BUSY", time.Now().UnixNano()
	if hook.EventAt <= endpoint.eventAt {
		hook.EventAt = endpoint.eventAt + 1
	}
	hookResult, err := dispatch.handle(context.Background(), hook)
	if err != nil || hookResult.BusyNoticeID != "" {
		t.Fatalf("Hook repeated scheduled notice=%+v err=%v", hookResult, err)
	}
	pulled, _, err := runCLI("pull", "--id", sent.ID)
	if err != nil || pulled.State != "ATTEMPTED" || pulled.ID != sent.ID {
		t.Fatalf("exact pull=%+v err=%v", pulled, err)
	}
	if again, _, err := runCLI("pull", "--id", sent.ID); err != nil || again.State != "BLOCKED" || again.ID != "" {
		t.Fatalf("duplicate exact pull=%+v err=%v", again, err)
	}
	inbox, _, err := runCLI("inbox", "--id", sent.ID)
	if err != nil || !inbox.RecipientChecked || len(inbox.Messages) != 1 || inbox.Messages[0].Text != "payload" {
		t.Fatalf("same-ID inbox=%+v err=%v", inbox, err)
	}
	message := agyScheduleMessage(t, dispatch, target, sent.ID)
	if message.State != "ATTEMPTED" || message.ConsumedAt != 0 {
		t.Fatalf("schedule implicitly acknowledged or consumed: %+v", message)
	}
	environment["ANTIGRAVITY_ROOT_CONVERSATION_ID"] = "123e4567-e89b-42d3-a456-426614174198"
	if _, _, err := runCLI("busy-notify", "--check", firstWindow); err == nil {
		t.Fatal("subagent identity reached scheduled check")
	}
	environment["ANTIGRAVITY_ROOT_CONVERSATION_ID"] = target.Native
	if _, _, err := runCLI("busy-notify", "--check", "123e4567-e89b-42d3-a456-426614174198"); err == nil || !strings.Contains(err.Error(), "cancel this native schedule") {
		t.Fatalf("inactive window lacked stop guidance: %v", err)
	}
	for expected := 8; expected >= 0; expected-- {
		checked, _, err = runCLI("busy-notify", "--check", firstWindow)
		if err != nil || checked.State != "BLOCKED" || checked.ID != "" || checked.ChecksRemaining != expected {
			t.Fatalf("exhaustion check remaining=%d response=%+v err=%v", expected, checked, err)
		}
	}
	exhausted, _, err := runCLI("busy-notify", "--schedule")
	if err != nil || exhausted.State != "EXHAUSTED" || exhausted.Window != firstWindow || exhausted.ExpiresAt != firstExpiry || exhausted.ChecksRemaining != 0 ||
		exhausted.ScheduleCommand != "" || exhausted.Warning != agyBusyScheduleExhausted || strings.Contains(exhausted.Warning, "schedule_command") {
		t.Fatalf("exhausted CLI offered another native task=%+v err=%v", exhausted, err)
	}
}

func TestAGYScheduleConcurrentLimitExpiryAndSwitch(t *testing.T) {
	dispatch, _, target, sent := agyReleaseFixture(t)
	fakeNow := time.Now()
	dispatch.now = func() time.Time { return fakeNow }
	ctx := context.Background()
	if _, err := dispatch.handle(ctx, agyScheduleIdentity(target, "busy-notify")); err != nil {
		t.Fatal(err)
	}
	enable := agyScheduleIdentity(target, "busy-notify")
	enable.State = "ON"
	if _, err := dispatch.handle(ctx, enable); err != nil {
		t.Fatal(err)
	}
	plan, err := dispatch.handle(ctx, agyScheduleIdentity(target, "busy-schedule"))
	if err != nil {
		t.Fatal(err)
	}
	check := agyScheduleIdentity(target, "busy-check")
	check.Window = plan.Window
	const callers = 16
	var wait sync.WaitGroup
	var resultMu sync.Mutex
	successes, failures := 0, 0
	remaining := make(map[int]bool)
	for index := 0; index < callers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			response, callErr := dispatch.handle(ctx, check)
			resultMu.Lock()
			defer resultMu.Unlock()
			if callErr != nil {
				failures++
				return
			}
			successes++
			remaining[response.ChecksRemaining] = true
			if response.State != "QUEUED" || response.ID != sent.ID {
				t.Errorf("concurrent check=%+v", response)
			}
		}()
	}
	wait.Wait()
	if successes != 10 || failures != callers-10 || len(remaining) != 10 {
		t.Fatalf("check limit successes=%d failures=%d remaining=%v", successes, failures, remaining)
	}
	repeated, err := dispatch.handle(ctx, agyScheduleIdentity(target, "busy-schedule"))
	if err != nil || repeated.State != "EXHAUSTED" || repeated.Window != plan.Window || repeated.ExpiresAt != plan.ExpiresAt || repeated.ChecksRemaining != 0 ||
		repeated.ScheduleCommand != "" || repeated.Warning != agyBusyScheduleExhausted {
		t.Fatalf("exhausted window reset or offered a task=%+v err=%v", repeated, err)
	}
	message := agyScheduleMessage(t, dispatch, target, sent.ID)
	if message.State != "QUEUED" || message.ClaimedAt != 0 || message.ConsumedAt != 0 {
		t.Fatalf("read-only checks mutated mail: %+v", message)
	}
	fakeNow = fakeNow.Add(13 * time.Minute)
	if response, err := dispatch.handle(ctx, check); err == nil || response.ID != "" {
		t.Fatalf("expired check=%+v err=%v", response, err)
	}
	newPlan, err := dispatch.handle(ctx, agyScheduleIdentity(target, "busy-schedule"))
	if err != nil || newPlan.Window == plan.Window || newPlan.ChecksRemaining != 10 {
		t.Fatalf("explicit post-expiry plan=%+v err=%v", newPlan, err)
	}
	disable := agyScheduleIdentity(target, "busy-notify")
	disable.State = "OFF"
	if _, err := dispatch.handle(ctx, disable); err != nil {
		t.Fatal(err)
	}
	check.Window = newPlan.Window
	if _, err := dispatch.handle(ctx, check); err == nil {
		t.Fatal("off retained scheduled check")
	}
	if _, err := dispatch.handle(ctx, enable); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatch.handle(ctx, check); err == nil {
		t.Fatal("on restored old window")
	}
	restarted := newTeamDispatch(dispatch.home, dispatch.s)
	restarted.now = dispatch.now
	if _, err := restarted.handle(ctx, check); err == nil {
		t.Fatal("restart restored old window")
	}
}

func TestAGYScheduleDoesNotReauthorizeRevokedHead(t *testing.T) {
	for _, revocation := range []string{"off-on", "sidecar-release"} {
		t.Run(revocation, func(t *testing.T) {
			dispatch, _, target, sent := agyReleaseFixture(t)
			ctx := context.Background()
			enable := agyScheduleIdentity(target, "busy-notify")
			enable.State = "ON"
			if _, err := dispatch.handle(ctx, enable); err != nil {
				t.Fatal(err)
			}
			plan, err := dispatch.handle(ctx, agyScheduleIdentity(target, "busy-schedule"))
			if err != nil {
				t.Fatal(err)
			}
			check := agyScheduleIdentity(target, "busy-check")
			check.Window = plan.Window
			if response, err := dispatch.handle(ctx, check); err != nil || response.State != "QUEUED" || response.ID != sent.ID {
				t.Fatalf("initial authorization=%+v err=%v", response, err)
			}
			endpoint := dispatch.agy[target.Native]
			switch revocation {
			case "off-on":
				disable := agyScheduleIdentity(target, "busy-notify")
				disable.State = "OFF"
				if _, err := dispatch.handle(ctx, disable); err != nil {
					t.Fatal(err)
				}
				if _, err := dispatch.handle(ctx, enable); err != nil {
					t.Fatal(err)
				}
				plan, err = dispatch.handle(ctx, agyScheduleIdentity(target, "busy-schedule"))
				if err != nil {
					t.Fatal(err)
				}
				check.Window = plan.Window
			case "sidecar-release":
				endpoint.idleAt = time.Now()
				claimed, err := dispatch.agyClaim()
				if err != nil || claimed.ID != sent.ID || endpoint.busyPullID != "" {
					t.Fatalf("Sidecar takeover=%+v pull=%q err=%v", claimed, endpoint.busyPullID, err)
				}
				release := team.Request{Op: "agy-release", Secret: "test-secret", Native: target.Native, ID: claimed.ID, Attempt: claimed.Attempt}
				if response, err := dispatch.handle(ctx, release); err != nil || response.State != "RELEASED" {
					t.Fatalf("Sidecar requeue=%+v err=%v", response, err)
				}
			}
			if endpoint.busyNoticeID != sent.ID || endpoint.busyPullID != "" {
				t.Fatalf("revocation precondition notice=%q pull=%q", endpoint.busyNoticeID, endpoint.busyPullID)
			}
			if response, err := dispatch.handle(ctx, check); err != nil || response.State != "BLOCKED" || response.ID != "" || endpoint.busyPullID != "" {
				t.Fatalf("revoked head was authorized again=%+v pull=%q err=%v", response, endpoint.busyPullID, err)
			}
			conditional := agyScheduleIdentity(target, "pull-id")
			conditional.ID = sent.ID
			if response, err := dispatch.handle(ctx, conditional); err != nil || response.State != "BLOCKED" || response.ID != "" {
				t.Fatalf("revoked pointer pulled=%+v err=%v", response, err)
			}
		})
	}
}

func TestAGYScheduleFlightGuardAndNonQueueHead(t *testing.T) {
	dispatch, master, target, sent := agyReleaseFixture(t)
	ctx := context.Background()
	enable := agyScheduleIdentity(target, "busy-notify")
	enable.State = "ON"
	if _, err := dispatch.handle(ctx, enable); err != nil {
		t.Fatal(err)
	}
	plan, err := dispatch.handle(ctx, agyScheduleIdentity(target, "busy-schedule"))
	if err != nil {
		t.Fatal(err)
	}
	check := agyScheduleIdentity(target, "busy-check")
	check.Window = plan.Window
	endpoint := dispatch.agy[target.Native]
	endpoint.flight = &agyFlight{started: true, deadline: time.Now().Add(time.Minute)}
	if response, err := dispatch.handle(ctx, check); err != nil || response.State != "BLOCKED" || response.ID != "" {
		t.Fatalf("active flight check=%+v err=%v", response, err)
	}
	endpoint.flight = nil
	guard, acquired, err := tryAGYGuard(dispatch.home, target.Native)
	if err != nil || !acquired {
		t.Fatal("reserve guard", err)
	}
	if response, err := dispatch.handle(ctx, check); err != nil || response.State != "BLOCKED" || response.ID != "" {
		guard.close()
		t.Fatalf("guard check=%+v err=%v", response, err)
	}
	guard.close()
	pull := agyScheduleIdentity(target, "pull")
	if response, err := dispatch.handle(ctx, pull); err != nil || response.State != "ATTEMPTED" || response.ID != sent.ID {
		t.Fatalf("prepare in-flight head=%+v err=%v", response, err)
	}
	master.ID, err = newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	master.Text = "second payload"
	second, err := dispatch.handle(ctx, master)
	if err != nil || second.ID == "" || second.ID == sent.ID {
		t.Fatalf("second message=%+v err=%v", second, err)
	}
	if response, err := dispatch.handle(ctx, check); err != nil || response.State != "BLOCKED" || response.ID != "" {
		t.Fatalf("non-QUEUED head leaked or skipped=%+v err=%v", response, err)
	}
	conditional := agyScheduleIdentity(target, "pull-id")
	conditional.ID = sent.ID
	if response, err := dispatch.handle(ctx, conditional); err != nil || response.State != "BLOCKED" || response.ID != "" {
		t.Fatalf("schedule crossed in-flight head=%+v err=%v", response, err)
	}
	if secondMessage := agyScheduleMessage(t, dispatch, target, second.ID); secondMessage.State != "QUEUED" {
		t.Fatalf("non-head was claimed: %+v", secondMessage)
	}
}

func TestAGYScheduleStrictWireIdentityAndRejoin(t *testing.T) {
	dispatch, _, target, _ := agyReleaseFixture(t)
	ctx := context.Background()
	legacy := agyScheduleIdentity(target, "busy-schedule")
	if _, err := dispatch.s.Do(legacy); err == nil {
		t.Fatal("legacy store accepted busy-schedule")
	}
	legacy.Op = "busy-check"
	legacy.Window = "123e4567-e89b-42d3-a456-426614174198"
	if _, err := dispatch.s.Do(legacy); err == nil {
		t.Fatal("legacy store accepted busy-check")
	}
	enable := agyScheduleIdentity(target, "busy-notify")
	enable.State = "ON"
	if _, err := dispatch.handle(ctx, enable); err != nil {
		t.Fatal(err)
	}
	plan, err := dispatch.handle(ctx, agyScheduleIdentity(target, "busy-schedule"))
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range []team.Request{
		{Op: "busy-schedule", Platform: target.Platform, Native: target.Native, Secret: target.Secret, Text: "forbidden"},
		{Op: "busy-check", Platform: target.Platform, Native: target.Native, Secret: target.Secret, Window: plan.Window, ID: "forbidden"},
		{Op: "busy-check", Platform: target.Platform, Native: target.Native, Secret: "wrong", Window: plan.Window},
		{Op: "busy-check", Platform: target.Platform, Native: target.Native, Secret: target.Secret, Window: legacy.Window},
	} {
		if response, err := dispatch.handle(ctx, request); err == nil || response.ID != "" {
			t.Fatalf("strict check accepted %+v response=%+v err=%v", request, response, err)
		}
	}
	join := agyScheduleIdentity(target, "join")
	join.Project, join.Alias = target.Project, target.Alias
	if _, err := dispatch.handle(ctx, join); err != nil {
		t.Fatal(err)
	}
	if endpoint := dispatch.agy[target.Native]; endpoint.busyNotifyExplicit || endpoint.busyNotifyOff || endpoint.schedule != nil {
		t.Fatal("rejoin retained switch override or window")
	}
	check := agyScheduleIdentity(target, "busy-check")
	check.Window = plan.Window
	if _, err := dispatch.handle(ctx, check); err == nil {
		t.Fatal("rejoin retained old scheduled task")
	}
}

func TestAGYScheduleCommandFailsClosedWithoutLocalBinding(t *testing.T) {
	home := t.TempDir()
	plan := team.Response{State: "AUTHORIZED", Window: "123e4567-e89b-42d3-a456-426614174198", ExpiresAt: time.Now().Add(time.Minute).Unix(), ChecksRemaining: 10, Warning: agyBusyScheduleWarning}
	executable := filepath.Join(home, "agentlink.exe")
	if command, err := agyBusyScheduleCommand(executable, "relative-team-home", plan); err == nil || command != "" {
		t.Fatalf("relative Team home produced command=%q err=%v", command, err)
	}
	plan.ChecksRemaining = 0
	if command, err := agyBusyScheduleCommand(executable, home, plan); err == nil || command != "" {
		t.Fatalf("exhausted window produced command=%q err=%v", command, err)
	}
	plan.ChecksRemaining = 10
	plan.ScheduleCommand = `& 'C:\server\agentlink.exe' team busy-notify --check ` + plan.Window
	request := team.Request{Op: "busy-schedule"}
	if err := validateAGYBusyScheduleResponse(request, plan); err == nil {
		t.Fatal("client accepted a server-provided command")
	}
}

func TestAGYScheduleRequestsDoNotStartStoppedService(t *testing.T) {
	for _, operation := range []string{"busy-schedule", "busy-check"} {
		home := t.TempDir()
		request := team.Request{Op: operation, Platform: "antigravity", Native: "123e4567-e89b-42d3-a456-426614174111", Secret: "unused", Window: "123e4567-e89b-42d3-a456-426614174198"}
		if _, err := teamCall(context.Background(), home, request); err == nil || !strings.Contains(err.Error(), "not running") {
			t.Fatalf("%s stopped-service error=%v", operation, err)
		}
		for _, name := range []string{"team.db", teamDiscoveryName, teamMainAdminName} {
			if _, err := os.Lstat(filepath.Join(home, name)); !os.IsNotExist(err) {
				t.Fatalf("%s started service or created %s: %v", operation, name, err)
			}
		}
	}
}
