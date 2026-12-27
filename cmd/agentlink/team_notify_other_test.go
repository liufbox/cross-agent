//go:build !windows && !darwin

package main

import (
	"strings"
	"testing"
)

func TestNotifyTeamMonitorReportsUnsupportedPlatform(t *testing.T) {
	err := notifyTeamMonitor("AgentLink", "attention needed")
	if err == nil || !strings.Contains(err.Error(), "only supported on Windows") {
		t.Fatalf("non-Windows notification error = %v", err)
	}
}
