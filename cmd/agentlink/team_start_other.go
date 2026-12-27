//go:build !windows && !unix

package main

import (
	"os"
	"os/exec"
)

func startTeamCommand(exe, home string, existing bool) (*exec.Cmd, error) {
	args := []string{"team", "serve"}
	if existing {
		args = append(args, "--existing")
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), "AGENTLINK_HOME="+home)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	return cmd, nil
}
