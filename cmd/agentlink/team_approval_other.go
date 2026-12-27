//go:build !windows && !darwin

package main

import "errors"

func confirmTeamMain(project, target string, version int) error {
	return errors.New("main change confirmation is available only in an interactive Windows session")
}

func confirmTeamRemove(project, target, memberID string, version int) error {
	return errors.New("member removal confirmation is available only in an interactive Windows session")
}

func confirmTeamTakeover(project, messageID, fromOwner, toOwner, worktree, branch, stage string, epoch int64) error {
	return errors.New("session takeover confirmation is available only in an interactive Windows session")
}

func confirmTeamMainRotate(projectName, fromAlias string, mainEpoch int64, ttlMinutes int, unsettledCount int) error {
	return errors.New("main session rotate confirmation is available only in an interactive Windows session")
}
