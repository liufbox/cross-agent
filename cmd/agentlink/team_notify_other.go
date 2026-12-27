//go:build !windows && !darwin

package main

import "errors"

func notifyTeamMonitor(string, string) error {
	return errors.New("team monitor notifications are only supported on Windows")
}
