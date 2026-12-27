//go:build !windows && !darwin

package main

import (
	"errors"
	"os/exec"
)

func windowsPowerShellPath() string { return "powershell" }

func isLiveClaudeProcess(pid int, startedAtMillis int64) bool { return false }

func startVisibleConsoleProcess(app string, args []string, env []string, dir string) error {
	return errors.New("interactive Claude console launch is only supported on Windows")
}

func findWindowsTerminalPath() string { return "" }

func startWindowsTerminalProcess(wtPath, dir, title, app string, args []string, env []string) error {
	return errors.New("Windows Terminal launch is only supported on Windows")
}

func applyDetachedHiddenSysProcAttr(cmd *exec.Cmd) {}

func confirmTeamAdminRemove(projectName, alias, memberID string, version int64, incoming, outgoing int64, isPending bool) error {
	return errors.New("admin member removal requires an interactive Windows desktop")
}

func pickWindowsFolderDialog(description string) (string, error) {
	return "", errors.New("folder picker is only supported on Windows")
}
