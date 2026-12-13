//go:build windows

package main

import (
	"errors"
	"strings"
	"testing"
)

func TestNotifyTeamMonitorTargetsCurrentSessionWithoutWaiting(t *testing.T) {
	old := sendWTSTeamMessage
	t.Cleanup(func() { sendWTSTeamMessage = old })
	var gotServer uintptr
	var gotSession uint32
	var gotTitle, gotMessage string
	var gotTimeout uint32
	var gotWait bool
	sendWTSTeamMessage = func(server uintptr, session uint32, title, message string, timeout uint32, wait bool) error {
		gotServer, gotSession = server, session
		gotTitle, gotMessage = title, message
		gotTimeout, gotWait = timeout, wait
		return nil
	}
	if err := notifyTeamMonitor("  AgentLink  ", "  a project needs attention  "); err != nil {
		t.Fatal(err)
	}
	if gotServer != wtsCurrentServerHandle || gotSession != wtsCurrentSession || gotTitle != "AgentLink" || gotMessage != "a project needs attention" || gotTimeout != 45 || gotWait {
		t.Fatalf("notification args: server=%d session=%d title=%q message=%q timeout=%d wait=%v", gotServer, gotSession, gotTitle, gotMessage, gotTimeout, gotWait)
	}
}

func TestNotifyTeamMonitorRejectsInvalidContentWithoutCallingWTS(t *testing.T) {
	old := sendWTSTeamMessage
	t.Cleanup(func() { sendWTSTeamMessage = old })
	calls := 0
	sendWTSTeamMessage = func(uintptr, uint32, string, string, uint32, bool) error {
		calls++
		return nil
	}
	if err := notifyTeamMonitor("", "message"); err == nil {
		t.Fatal("empty title was accepted")
	}
	if err := notifyTeamMonitor("title", "message\x00hidden"); err == nil {
		t.Fatal("NUL in message was accepted")
	}
	if err := notifyTeamMonitor("title", strings.Repeat("x", 4097)); err == nil {
		t.Fatal("oversized message was accepted")
	}
	if calls != 0 {
		t.Fatalf("invalid notification called WTS %d times", calls)
	}
}

func TestNotifyTeamMonitorReturnsWTSError(t *testing.T) {
	old := sendWTSTeamMessage
	t.Cleanup(func() { sendWTSTeamMessage = old })
	want := errors.New("mock WTS failure")
	sendWTSTeamMessage = func(uintptr, uint32, string, string, uint32, bool) error { return want }
	if err := notifyTeamMonitor("title", "message"); !errors.Is(err, want) {
		t.Fatalf("notifyTeamMonitor error = %v, want wrapped WTS error", err)
	}
}
