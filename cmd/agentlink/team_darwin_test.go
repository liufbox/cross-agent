//go:build darwin

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDarwinConfirmTeamDesktopAndHelpers(t *testing.T) {
	orig := runDarwinOsascript
	t.Cleanup(func() { runDarwinOsascript = orig })

	var gotScript string
	var gotArgs []string
	runDarwinOsascript = func(script string, args ...string) (string, int, error) {
		gotScript = script
		gotArgs = append([]string(nil), args...)
		return "OK\n", 0, nil
	}

	if err := confirmTeamDesktop(`Title "quote"`, `Body with 'single' & \slash`, "test action"); err != nil {
		t.Fatalf("expected approval, got %v", err)
	}
	if !strings.Contains(gotScript, "on run argv") || len(gotArgs) != 2 || gotArgs[0] != `Title "quote"` {
		t.Fatalf("expected argv passing without interpolation, script=%q args=%q", gotScript, gotArgs)
	}
	if err := confirmTeamDesktop("bad\x00title", "msg", "test"); err == nil {
		t.Fatal("expected NUL rejection")
	}
	if err := confirmTeamLanMigrate("proj", "Mac-A", "abcdef1234567890"); err != nil {
		t.Fatalf("confirmTeamLanMigrate: %v", err)
	}
	if err := confirmTeamAdminRemove("proj", "dev", "id-1", 3, 0, 0, false); err != nil {
		t.Fatalf("confirmTeamAdminRemove: %v", err)
	}

	// User cancel (-128)
	runDarwinOsascript = func(string, ...string) (string, int, error) {
		return "", 1, errors.New("exit status 1: User canceled. (-128)")
	}
	if err := confirmTeamDesktop("t", "m", "main change"); err == nil || !strings.Contains(err.Error(), "not approved") {
		t.Fatalf("expected not approved error, got %v", err)
	}
}

func TestDarwinNotifyTeamMonitor(t *testing.T) {
	orig := runDarwinOsascript
	t.Cleanup(func() { runDarwinOsascript = orig })
	runDarwinOsascript = func(string, ...string) (string, int, error) {
		return "OK", 0, nil
	}
	if err := notifyTeamMonitor("AgentLink", "all good"); err != nil {
		t.Fatalf("notifyTeamMonitor: %v", err)
	}
	if err := notifyTeamMonitor("", "msg"); err == nil {
		t.Fatal("expected empty title error")
	}
	if err := notifyTeamMonitor("title", "bad\x00msg"); err == nil {
		t.Fatal("expected NUL error")
	}
	if err := notifyTeamMonitor(strings.Repeat("a", 129), "msg"); err == nil {
		t.Fatal("expected long title error")
	}
}

func TestDarwinPickFolderDialog(t *testing.T) {
	orig := runDarwinOsascript
	t.Cleanup(func() { runDarwinOsascript = orig })

	dir := t.TempDir()
	runDarwinOsascript = func(string, ...string) (string, int, error) {
		return dir + "/\n", 0, nil
	}
	picked, err := pickWindowsFolderDialog("选择目录")
	if err != nil || picked != strings.TrimRight(dir, "/") {
		t.Fatalf("picked=%q err=%v want %q", picked, err, dir)
	}

	runDarwinOsascript = func(string, ...string) (string, int, error) {
		return "", 1, errors.New("exit status 1: User canceled. (-128)")
	}
	picked, err = pickWindowsFolderDialog("选择目录")
	if err != nil || picked != "" {
		t.Fatalf("cancel picked=%q err=%v want empty/nil", picked, err)
	}
}

func TestDarwinIsLiveClaudeProcessAndDiskSpace(t *testing.T) {
	origPS := runDarwinPSComm
	t.Cleanup(func() { runDarwinPSComm = origPS })

	runDarwinPSComm = func(int) (string, error) { return "/opt/homebrew/bin/claude", nil }
	if !isLiveClaudeProcess(1, 1000) {
		// PID 1 may return EPERM on Kill(1, 0), which we treat as alive when comm matches.
		t.Fatal("expected claude comm to be recognized as alive")
	}
	runDarwinPSComm = func(int) (string, error) { return "/bin/sh", nil }
	if isLiveClaudeProcess(1, 1000) {
		t.Fatal("expected non-claude process to return false")
	}

	free, err := diskAvailableBytes(t.TempDir())
	if err != nil || free == 0 {
		t.Fatalf("diskAvailableBytes free=%d err=%v", free, err)
	}
}

func TestDarwinLaunchClaudeViaStartScriptAndRecoveryHint(t *testing.T) {
	orig := runDarwinOsascript
	t.Cleanup(func() { runDarwinOsascript = orig })

	var gotScript string
	var gotArgs []string
	runDarwinOsascript = func(script string, args ...string) (string, int, error) {
		gotScript = script
		gotArgs = append([]string(nil), args...)
		return "OK\n", 0, nil
	}

	root := filepath.Join(t.TempDir(), "AgentLink's App")
	home := filepath.Join(t.TempDir(), "team home")
	work := filepath.Join(t.TempDir(), "repo's")
	exe := filepath.Join(root, "bin", "team", "agentlink")
	script := filepath.Join(root, "scripts", "start-team-claude.sh")
	for _, p := range []string{filepath.Dir(exe), filepath.Dir(script), work, home} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/bash\n"), 0755); err != nil {
		t.Fatal(err)
	}

	err := launchClaudeViaStartScript(
		home,
		exe,
		"11111111-1111-4111-8111-111111111111",
		"Demo",
		"22222222-2222-4222-8222-222222222222",
		work,
		"dev",
		"dev",
		"hi",
		[]string{"--model", "sonnet"},
		false,
	)
	if err != nil {
		t.Fatalf("launchClaudeViaStartScript: %v", err)
	}
	if !strings.Contains(gotScript, "on run argv") || len(gotArgs) != 1 {
		t.Fatalf("unexpected osascript invocation: script=%q args=%q", gotScript, gotArgs)
	}
	for _, want := range []string{"/bin/bash", "start-team-claude.sh", "--exe", "--directory", "AGENTLINK_HOME=", "--extra-arg", "sonnet"} {
		if !strings.Contains(gotArgs[0], want) {
			t.Fatalf("missing %q in Terminal command: %q", want, gotArgs[0])
		}
	}

	hint, note := teamClaudeRecoveryHintFrom("22222222-2222-4222-8222-222222222222", work, exe)
	if !strings.HasPrefix(hint, "cd '") || !strings.Contains(hint, " && bash '") || !strings.Contains(hint, `repo'\''s`) || !strings.Contains(hint, "--session '22222222-2222-4222-8222-222222222222'") {
		t.Fatalf("unexpected darwin recovery hint: %q", hint)
	}
	if !strings.Contains(note, "start-team-claude.sh") {
		t.Fatalf("expected start-team-claude.sh in darwin recovery note: %q", note)
	}
}
