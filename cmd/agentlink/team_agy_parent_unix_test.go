//go:build unix

package main

import (
	"os/exec"
	"testing"
	"time"
)

func TestWatchProcessExitUnix(t *testing.T) {
	if err := watchProcessExit(0, func() {}); err == nil {
		t.Fatal("expected error for pid 0")
	}
	if err := watchProcessExit(-1, func() {}); err == nil {
		t.Fatal("expected error for negative pid")
	}
	if err := watchProcessExit(99999999, func() {}); err == nil {
		t.Fatal("expected error for nonexistent pid")
	}

	oldInterval := unixParentWatchInterval
	unixParentWatchInterval = 20 * time.Millisecond
	t.Cleanup(func() { unixParentWatchInterval = oldInterval })

	cmd := exec.Command("/bin/sleep", "0.15")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	done := make(chan struct{}, 1)
	if err := watchProcessExit(cmd.Process.Pid, func() {
		select {
		case done <- struct{}{}:
		default:
		}
	}); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("watchProcessExit failed: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child wait: %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchProcessExit did not fire onExit after child exited")
	}
}
