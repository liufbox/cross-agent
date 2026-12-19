package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestAGYPullExcludesFlightAndSurvivingGuard(t *testing.T) {
	d, _, target, sent := agyReleaseFixture(t)
	req := team.Request{Op: "pull", Platform: target.Platform, Native: target.Native, Secret: target.Secret}
	check := func(want, id string) {
		t.Helper()
		got, err := d.handle(context.Background(), req)
		if err != nil || got.State != want || got.ID != id || len(got.Messages) > 0 || got.Challenge != "" {
			t.Fatalf("pull returned %q id=%q err=%v", got.State, got.ID, err)
		}
	}
	e := d.agy[req.Native]
	e.flight = &agyFlight{started: true, deadline: time.Now().Add(time.Minute)}
	check("BLOCKED", "")
	e.flight.deadline = time.Now().Add(-time.Second)
	guard, ok, err := tryAGYGuard(d.home, req.Native)
	if err != nil || !ok {
		t.Fatal("guard", err)
	}
	defer guard.close()
	check("BLOCKED", "")
	guard.close()
	check("ATTEMPTED", sent.ID)
	if !e.idleAt.IsZero() {
		t.Fatal("pre-pull idle retained")
	}
	check("BLOCKED", "")
	if got, err := d.agyClaim(); err != nil || got.ID != "" {
		t.Fatal("duplicate claim", err)
	}
}

func TestAGYPullRacesDispatch(t *testing.T) {
	d, _, target, sent := agyReleaseFixture(t)
	req := team.Request{Op: "pull", Platform: target.Platform, Native: target.Native, Secret: target.Secret}
	type result struct {
		out team.Response
		err error
	}
	ch := make(chan result, 1)
	go func() { out, err := d.handle(context.Background(), req); ch <- result{out, err} }()
	claim, err := d.agyClaim()
	pull := <-ch
	if err != nil || pull.err != nil {
		t.Fatal(err, pull.err)
	}
	if claim.ID == sent.ID && pull.out.State == "BLOCKED" && pull.out.ID == "" {
		return
	}
	if claim.ID == "" && pull.out.State == "ATTEMPTED" && pull.out.ID == sent.ID {
		return
	}
	t.Fatalf("expected a single winner, dispatch=%q pull=%q state=%q", claim.ID, pull.out.ID, pull.out.State)
}

func TestAGYBusyNotifyConcurrentDedupAndBindingInvalidation(t *testing.T) {
	d, _, target, sent := agyReleaseFixture(t)
	ctx := context.Background()
	legacyRequest := target
	legacyRequest.Op, legacyRequest.ID, legacyRequest.Challenge = "pull-id", sent.ID, ""
	if _, err := d.s.Do(legacyRequest); err == nil {
		t.Fatal("store compatibility path accepted the new conditional wire operation")
	}
	legacyRequest.Op = "busy-notify"
	if _, err := d.s.Do(legacyRequest); err == nil {
		t.Fatal("store compatibility path accepted the new switch wire operation")
	}
	switchRequest := team.Request{Op: "busy-notify", Platform: target.Platform, Native: target.Native, Secret: target.Secret}
	e := d.agy[target.Native]
	beforeEvent, beforeIdle := e.eventAt, e.idleAt
	out, err := d.handle(ctx, switchRequest)
	if err != nil || out.State != "ON" || !strings.Contains(out.Warning, "重启") {
		t.Fatalf("default switch=%+v err=%v", out, err)
	}
	t.Setenv("AGENTLINK_AGY_BUSY_NOTIFY", "0")
	if envOut, envErr := d.handle(ctx, switchRequest); envErr != nil || envOut.State != "OFF" {
		t.Fatalf("env-disabled default switch=%+v err=%v", envOut, envErr)
	}
	t.Setenv("AGENTLINK_AGY_BUSY_NOTIFY", "")
	if e.eventAt != beforeEvent || !e.idleAt.Equal(beforeIdle) {
		t.Fatal("switch query manufactured activity or idle evidence")
	}
	switchRequest.State = "ON"
	if out, err = d.handle(ctx, switchRequest); err != nil || out.State != "ON" {
		t.Fatalf("enable switch=%+v err=%v", out, err)
	}
	oldHook := team.Request{Op: "agy-event", Platform: target.Platform, Native: target.Native, Secret: target.Secret, State: "BUSY", EventAt: time.Now().UnixNano()}
	out, err = d.handle(ctx, oldHook)
	if err != nil || out.BusyNoticeID != "" || e.busyNoticeID != "" {
		t.Fatalf("old Hook produced or consumed a hint=%+v err=%v", out, err)
	}
	baseEvent := time.Now().UnixNano()
	for baseEvent <= e.eventAt {
		time.Sleep(time.Millisecond)
		baseEvent = time.Now().UnixNano()
	}
	// Concurrent requests must all be in the service's past, including the
	// highest nanosecond offset; a future event is rejected before dedup.
	time.Sleep(10 * time.Millisecond)
	const hookCount = 12
	var wait sync.WaitGroup
	var resultMu sync.Mutex
	notices := 0
	for index := 0; index < hookCount; index++ {
		wait.Add(1)
		go func(offset int) {
			defer wait.Done()
			request := oldHook
			request.BusyNotify = true
			request.EventAt = baseEvent + int64(offset+1)
			response, callErr := d.handle(ctx, request)
			resultMu.Lock()
			defer resultMu.Unlock()
			if callErr == nil && response.BusyNoticeID == sent.ID {
				notices++
			} else if callErr == nil && response.BusyNoticeID != "" {
				t.Errorf("unexpected notice ID %q", response.BusyNoticeID)
			}
		}(index)
	}
	wait.Wait()
	if notices != 1 || e.busyNoticeID != sent.ID || e.busyPullID != sent.ID {
		t.Fatalf("concurrent notices=%d endpoint=%+v", notices, e)
	}
	switchRequest.State = "OFF"
	if _, err = d.handle(ctx, switchRequest); err != nil {
		t.Fatal(err)
	}
	conditional := team.Request{Op: "pull-id", Platform: target.Platform, Native: target.Native, Secret: target.Secret, ID: sent.ID}
	out, err = d.handle(ctx, conditional)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("disabled conditional pull=%+v err=%v", out, err)
	}
	switchRequest.State = "ON"
	if _, err = d.handle(ctx, switchRequest); err != nil {
		t.Fatal(err)
	}
	newHook := oldHook
	newHook.BusyNotify, newHook.EventAt = true, time.Now().UnixNano()
	out, err = d.handle(ctx, newHook)
	if err != nil || out.BusyNoticeID != "" {
		t.Fatalf("off/on replayed the same queue head=%+v err=%v", out, err)
	}
	restarted := newTeamDispatch(d.home, d.s)
	switchRequest.State = ""
	out, err = restarted.handle(ctx, switchRequest)
	if err != nil || out.State != "ON" {
		t.Fatalf("restart default switch=%+v err=%v", out, err)
	}
	out, err = restarted.handle(ctx, conditional)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("restart retained conditional grant=%+v err=%v", out, err)
	}
	restartedEndpoint := restarted.agy[target.Native]
	if restartedEndpoint != nil && (restartedEndpoint.busyNoticeID != "" || restartedEndpoint.busyPullID != "") {
		t.Fatal("restart retained old notice or pull state")
	}
	join := team.Request{Op: "join", Platform: target.Platform, Native: target.Native, Secret: target.Secret, Alias: "worker", Project: target.Project}
	if _, err = restarted.handle(ctx, join); err != nil {
		t.Fatal(err)
	}
	restartedEndpoint = restarted.agy[target.Native]
	if restartedEndpoint.busyNotifyExplicit || restartedEndpoint.busyNotifyOff || restartedEndpoint.busyNoticeID != "" || restartedEndpoint.busyPullID != "" {
		t.Fatal("rejoin retained the old switch or notice")
	}
}

func TestAGYBusyNotifyGuardFlightAndExactConditionalPull(t *testing.T) {
	d, _, target, sent := agyReleaseFixture(t)
	ctx := context.Background()
	switchRequest := team.Request{Op: "busy-notify", State: "ON", Platform: target.Platform, Native: target.Native, Secret: target.Secret}
	if _, err := d.handle(ctx, switchRequest); err != nil {
		t.Fatal(err)
	}
	e := d.agy[target.Native]
	hook := team.Request{Op: "agy-event", BusyNotify: true, State: "BUSY", Platform: target.Platform, Native: target.Native, Secret: target.Secret}
	stampHook := func() {
		for {
			hook.EventAt = time.Now().UnixNano()
			if hook.EventAt > e.eventAt {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	e.flight = &agyFlight{started: true, deadline: time.Now().Add(time.Minute)}
	stampHook()
	out, err := d.handle(ctx, hook)
	if err != nil || out.BusyNoticeID != "" || e.busyNoticeID != "" || !e.busy {
		t.Fatalf("active flight hint=%+v err=%v", out, err)
	}
	e.flight = nil
	guard, acquired, err := tryAGYGuard(d.home, target.Native)
	if err != nil || !acquired {
		t.Fatal("reserve guard", err)
	}
	defer guard.close()
	stampHook()
	out, err = d.handle(ctx, hook)
	if err != nil || out.BusyNoticeID != "" || e.busyNoticeID != "" || !e.busy || !e.idleAt.IsZero() {
		t.Fatalf("guard failure changed BUSY or consumed dedup=%+v err=%v", out, err)
	}
	guard.close()
	stampHook()
	out, err = d.handle(ctx, hook)
	if err != nil || out.BusyNoticeID != sent.ID {
		t.Fatalf("guard release did not permit one hint=%+v err=%v", out, err)
	}
	conditional := team.Request{Op: "pull-id", Platform: target.Platform, Native: target.Native, Secret: target.Secret, ID: sent.ID}
	e.flight = &agyFlight{started: true, deadline: time.Now().Add(time.Minute)}
	out, err = d.handle(ctx, conditional)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("flight conditional pull=%+v err=%v", out, err)
	}
	e.flight = nil
	guard, acquired, err = tryAGYGuard(d.home, target.Native)
	if err != nil || !acquired {
		t.Fatal("reserve conditional guard", err)
	}
	defer guard.close()
	out, err = d.handle(ctx, conditional)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("guarded conditional pull=%+v err=%v", out, err)
	}
	guard.close()
	out, err = d.handle(ctx, conditional)
	if err != nil || out.State != "ATTEMPTED" || out.ID != sent.ID || e.busyPullID != "" {
		t.Fatalf("exact conditional pull=%+v err=%v", out, err)
	}
	late := team.Request{Op: "pull-id", Platform: target.Platform, Native: target.Native, Secret: target.Secret, ID: sent.ID}
	out, err = d.handle(ctx, late)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("late original ID retried or fell back=%+v err=%v", out, err)
	}
}

func TestAGYBusyNotifyCLIHookConditionalLifecycle(t *testing.T) {
	d, _, target, sent := agyReleaseFixture(t)
	t.Setenv("AGENTLINK_HOME", d.home)
	credentialPath, err := teamCredentialPath(d.home, target.Platform, target.Native)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(credentialPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialPath, []byte(`{"secret":"`+target.Secret+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	oldHome, oldCall := teamHomeCLI, teamCallCLI
	t.Cleanup(func() { teamHomeCLI, teamCallCLI = oldHome, oldCall })
	teamHomeCLI = func() (string, error) { return d.home, nil }
	teamCallCLI = func(ctx context.Context, _ string, request team.Request) (team.Response, error) {
		return d.handle(ctx, request)
	}
	environment := map[string]string{"ANTIGRAVITY_CONVERSATION_ID": target.Native, "ANTIGRAVITY_ROOT_CONVERSATION_ID": target.Native}
	cli := command{stderr: &bytes.Buffer{}, getenv: func(name string) string { return environment[name] }}
	runCLI := func(arguments ...string) (string, error) {
		var output bytes.Buffer
		cli.stdout = &output
		err := cli.team(context.Background(), arguments)
		return output.String(), err
	}
	output, err := runCLI("busy-notify")
	var switchState team.Response
	if err != nil || json.Unmarshal([]byte(output), &switchState) != nil || switchState.State != "ON" || !strings.Contains(switchState.Warning, "重启") {
		t.Fatalf("query switch output=%s err=%v", output, err)
	}
	output, err = runCLI("busy-notify", "--off")
	switchState = team.Response{}
	if err != nil || json.Unmarshal([]byte(output), &switchState) != nil || switchState.State != "OFF" {
		t.Fatalf("disable output=%s err=%v", output, err)
	}
	output, err = runCLI("busy-notify", "--on")
	switchState = team.Response{}
	if err != nil || json.Unmarshal([]byte(output), &switchState) != nil || switchState.State != "ON" {
		t.Fatalf("enable output=%s err=%v", output, err)
	}
	const missingNative = "123e4567-e89b-42d3-a456-426614174198"
	ignoredInputs := []string{
		`{"hookEventName":"PreInvocation","conversationId":"` + target.Native + `","rootConversationId":"` + missingNative + `"}`,
		`{"hookEventName":"PreInvocation","conversationId":"` + missingNative + `","rootConversationId":"` + missingNative + `"}`,
	}
	for _, ignoredInput := range ignoredInputs {
		var ignoredOutput bytes.Buffer
		cli.stdout = &ignoredOutput
		if err := cli.agyEvent(context.Background(), strings.NewReader(ignoredInput)); err != nil {
			t.Fatal(err)
		}
		if ignoredOutput.String() != "{}\n" || d.agy[target.Native].busyNoticeID != "" {
			t.Fatalf("invalid identity consumed or emitted a hint: %q", ignoredOutput.String())
		}
	}
	stopInput := `{"hookEventName":"Stop","conversationId":"` + target.Native + `","rootConversationId":"` + target.Native + `","fullyIdle":false,"terminationReason":"NO_TOOL_CALL"}`
	var stopOutput bytes.Buffer
	cli.stdout = &stopOutput
	if err := cli.agyEvent(context.Background(), strings.NewReader(stopInput)); err != nil {
		t.Fatal(err)
	}
	if stopOutput.String() != "{\"decision\":\"stop\"}\n" || d.agy[target.Native].busyNoticeID != "" {
		t.Fatalf("Stop consumed or emitted a hint: %q", stopOutput.String())
	}
	time.Sleep(10 * time.Millisecond)
	preInput := `{"hookEventName":"PreInvocation","conversationId":"` + target.Native + `","rootConversationId":"` + target.Native + `"}`
	var hookOutput bytes.Buffer
	cli.stdout = &hookOutput
	if err := cli.agyEvent(context.Background(), strings.NewReader(preInput)); err != nil {
		t.Fatal(err)
	}
	var injection struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(hookOutput.Bytes(), &injection); err != nil {
		t.Fatalf("invalid hook JSON %q: %v", hookOutput.String(), err)
	}
	if len(injection.InjectSteps) != 1 {
		t.Fatalf("hook steps=%d output=%s", len(injection.InjectSteps), hookOutput.String())
	}
	message := injection.InjectSteps[0].SystemMessage.SystemMessage
	if !strings.Contains(message, "team pull --id "+sent.ID+" 一次") || !strings.Contains(message, "提示不构成新授权") ||
		strings.Contains(message, "payload") || strings.Contains(message, target.Native) || strings.Contains(message, "challenge") {
		t.Fatalf("unsafe or mismatched fixed hint %q", message)
	}
	time.Sleep(10 * time.Millisecond)
	hookOutput.Reset()
	cli.stdout = &hookOutput
	if err := cli.agyEvent(context.Background(), strings.NewReader(preInput)); err != nil {
		t.Fatal(err)
	}
	if hookOutput.String() != "{}\n" {
		t.Fatalf("duplicate PreInvocation emitted %q", hookOutput.String())
	}
	const otherID = "123e4567-e89b-42d3-a456-426614174199"
	output, err = runCLI("pull", "--id", otherID)
	var blocked team.Response
	if err != nil || json.Unmarshal([]byte(output), &blocked) != nil || blocked.State != "BLOCKED" || blocked.ID != "" || strings.Contains(output, sent.ID) {
		t.Fatalf("unhinted ID output=%s err=%v", output, err)
	}
	output, err = runCLI("pull", "--id", strings.ToUpper(sent.ID))
	if err != nil {
		t.Fatal(err)
	}
	var pulled team.Response
	if err := json.Unmarshal([]byte(output), &pulled); err != nil {
		t.Fatal(err)
	}
	if pulled.State != "ATTEMPTED" || pulled.ID != sent.ID || pulled.Self.State != "READY" || pulled.Self.Platform != "antigravity" {
		t.Fatalf("conditional CLI pull=%+v", pulled)
	}
	output, err = runCLI("inbox", "--id", sent.ID)
	var inbox team.Response
	if err != nil || json.Unmarshal([]byte(output), &inbox) != nil || !inbox.RecipientChecked || len(inbox.Messages) != 1 || inbox.Messages[0].ID != sent.ID || inbox.Messages[0].Text != "payload" {
		t.Fatalf("inbox output=%s err=%v", output, err)
	}
	output, err = runCLI("ack", "--id", sent.ID)
	var acknowledged team.Response
	if err != nil || json.Unmarshal([]byte(output), &acknowledged) != nil || acknowledged.Disposition != "first" {
		t.Fatalf("first ACK output=%s err=%v", output, err)
	}
	output, err = runCLI("consume", "--id", sent.ID)
	if err != nil {
		t.Fatalf("consume output=%s err=%v", output, err)
	}
	output, err = runCLI("pull", "--id", sent.ID)
	blocked = team.Response{}
	if err != nil || json.Unmarshal([]byte(output), &blocked) != nil || blocked.State != "BLOCKED" || blocked.ID != "" {
		t.Fatalf("late conditional output=%s err=%v", output, err)
	}
	oldServiceCalls := 0
	teamCallCLI = func(_ context.Context, _ string, request team.Request) (team.Response, error) {
		oldServiceCalls++
		if request.Op != "agy-event" || !request.BusyNotify || request.State != "BUSY" {
			t.Fatalf("new Hook request=%+v", request)
		}
		return team.Response{State: "RECORDED"}, nil
	}
	hookOutput.Reset()
	cli.stdout = &hookOutput
	if err := cli.agyEvent(context.Background(), strings.NewReader(preInput)); err != nil {
		t.Fatal(err)
	}
	if hookOutput.String() != "{}\n" || oldServiceCalls != 1 {
		t.Fatalf("old service response injected %q calls=%d", hookOutput.String(), oldServiceCalls)
	}
	teamCallCLI = func(_ context.Context, _ string, request team.Request) (team.Response, error) {
		return team.Response{State: "ATTEMPTED", ID: otherID, Project: target.Project, Self: team.Member{ID: d.agy[target.Native].member.ID, Project: target.Project, Platform: "antigravity", State: "READY"}}, nil
	}
	if output, err = runCLI("pull", "--id", sent.ID); err == nil || !strings.Contains(err.Error(), "mismatched") {
		t.Fatalf("mismatched conditional response output=%s err=%v", output, err)
	}
	environment["ANTIGRAVITY_ROOT_CONVERSATION_ID"] = otherID
	beforeRejected := oldServiceCalls
	if _, err = runCLI("busy-notify"); err == nil || oldServiceCalls != beforeRejected {
		t.Fatalf("subagent identity reached service: calls=%d err=%v", oldServiceCalls, err)
	}
	if _, err = runCLI("pull", "--id", sent.ID, "--project", target.Project); err == nil {
		t.Fatal("conditional pull accepted an unrelated parameter")
	}
	if _, err = runCLI("busy-notify", "--on", "--off"); err == nil {
		t.Fatal("conflicting switch flags were accepted")
	}
}

func TestAGYBusyNotifyTwoBindingsCannotCrossPull(t *testing.T) {
	d, master, firstTarget, firstSent := agyReleaseFixture(t)
	ctx := context.Background()
	const secondNative = "123e4567-e89b-42d3-a456-426614174112"
	secondTarget := team.Request{Op: "join", Platform: "antigravity", Native: secondNative, Secret: "second-secret", Alias: "worker-two", Project: master.Project}
	if _, err := d.handle(ctx, secondTarget); err != nil {
		t.Fatal(err)
	}
	for native, endpoint := range d.agy {
		endpoint.idleAt = time.Time{}
		endpoint.busy = true
		if native == secondNative {
			endpoint.idleAt = time.Now()
		}
	}
	control, err := d.agyClaim()
	if err != nil || control.ID == "" || control.Peer != secondNative {
		t.Fatalf("second control claim=%+v err=%v", control, err)
	}
	check := team.Request{Op: "agy-check", Secret: "test-secret", Native: secondNative, ID: control.ID, Attempt: control.Attempt}
	if out, err := d.handle(ctx, check); err != nil || out.State != "START" {
		t.Fatalf("second control start=%+v err=%v", out, err)
	}
	readChallenge := secondTarget
	readChallenge.Op, readChallenge.ID = "inbox", control.ID
	challenge, err := d.handle(ctx, readChallenge)
	if err != nil || challenge.Challenge == "" {
		t.Fatalf("second challenge=%+v err=%v", challenge, err)
	}
	verify := secondTarget
	verify.Op, verify.ID, verify.Challenge = "verify", "", challenge.Challenge
	if out, err := d.handle(ctx, verify); err != nil || out.Self.State != "READY" {
		t.Fatalf("second verify=%+v err=%v", out, err)
	}
	callMS := int64(1)
	check.Op, check.CallMS, check.State = "agy-finish", &callMS, "ATTEMPTED"
	if _, err := d.handle(ctx, check); err != nil {
		t.Fatal(err)
	}
	resolve := team.Request{Op: "resolve", Platform: master.Platform, Native: master.Native, Secret: master.Secret, Project: master.Project, Target: "@worker-two"}
	route, err := d.handle(ctx, resolve)
	if err != nil {
		t.Fatal(err)
	}
	messageID, err := newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	send := team.Request{Op: "send", Platform: master.Platform, Native: master.Native, Secret: master.Secret, Project: master.Project, Target: "@worker-two", Text: "second payload", Route: route.Route, Query: route.Target, ID: messageID}
	secondSent, err := d.handle(ctx, send)
	if err != nil || secondSent.ID == "" || secondSent.ID == firstSent.ID {
		t.Fatalf("second send=%+v err=%v", secondSent, err)
	}
	for _, target := range []team.Request{firstTarget, secondTarget} {
		switchRequest := team.Request{Op: "busy-notify", State: "ON", Platform: target.Platform, Native: target.Native, Secret: target.Secret}
		if _, err := d.handle(ctx, switchRequest); err != nil {
			t.Fatal(err)
		}
		hook := team.Request{Op: "agy-event", BusyNotify: true, State: "BUSY", EventAt: time.Now().UnixNano(), Platform: target.Platform, Native: target.Native, Secret: target.Secret}
		out, err := d.handle(ctx, hook)
		wantID := firstSent.ID
		if target.Native == secondNative {
			wantID = secondSent.ID
		}
		if err != nil || out.BusyNoticeID != wantID {
			t.Fatalf("binding %s hint=%+v want=%s err=%v", target.Native, out, wantID, err)
		}
	}
	cross := team.Request{Op: "pull-id", Platform: firstTarget.Platform, Native: firstTarget.Native, Secret: firstTarget.Secret, ID: secondSent.ID}
	out, err := d.handle(ctx, cross)
	if err != nil || out.State != "BLOCKED" || out.ID != "" {
		t.Fatalf("first binding used second binding hint=%+v err=%v", out, err)
	}
	for _, item := range []struct {
		target team.Request
		id     string
	}{{firstTarget, firstSent.ID}, {secondTarget, secondSent.ID}} {
		request := team.Request{Op: "pull-id", Platform: item.target.Platform, Native: item.target.Native, Secret: item.target.Secret, ID: item.id}
		out, err := d.handle(ctx, request)
		if err != nil || out.State != "ATTEMPTED" || out.ID != item.id {
			t.Fatalf("own binding pull=%+v want=%s err=%v", out, item.id, err)
		}
	}
}
