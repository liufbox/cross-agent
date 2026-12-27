//go:build darwin

package main

import (
	"errors"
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
