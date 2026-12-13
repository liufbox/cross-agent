//go:build !windows

package main

import "errors"

func confirmTeamMain(project, target string, version int) error {
	return errors.New("main change confirmation is available only in an interactive Windows session")
}
