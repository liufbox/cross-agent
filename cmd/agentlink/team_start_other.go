//go:build !windows

package main

import (
	"os"
	"os/exec"
)

func startTeamCommand(exe, home string) (*exec.Cmd, error) {
	cmd := exec.Command(exe, "team", "serve")
	cmd.Env = append(os.Environ(), "AGENTLINK_HOME="+home)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	return cmd, nil
}
