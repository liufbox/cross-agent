//go:build !windows

package main

import "errors"

func confirmTeamMain(project, target string, version int) error {
	return errors.New("main change confirmation is available only in an interactive Windows session")
}

func confirmTeamRemove(project, target, memberID string, version int) error {
	return errors.New("member removal confirmation is available only in an interactive Windows session")
}
