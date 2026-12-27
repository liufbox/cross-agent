//go:build !windows && !darwin

package main

import "errors"

func confirmTeamLanMigrate(projectName, targetMachineName, targetMachineID string) error {
	return errors.New("LAN center migration confirmation is available only in an interactive Windows session")
}
