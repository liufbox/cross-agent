//go:build windows

package main

import (
	"os/exec"
	"testing"
	"time"
)

func TestWatchProcessExitFiresWhenProcessEnds(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "ping -n 30 127.0.0.1 >nul")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	fired := make(chan struct{}, 2)
	if err := watchProcessExit(cmd.Process.Pid, func() { fired <- struct{}{} }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-fired:
		t.Fatal("callback fired while the process was still running")
	case <-time.After(300 * time.Millisecond):
	}
	_ = cmd.Process.Kill()
	select {
	case <-fired:
	case <-time.After(3 * time.Second):
		t.Fatal("callback did not fire after the process ended")
	}
	select {
	case <-fired:
		t.Fatal("callback fired more than once")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestWatchProcessExitFailsOpen(t *testing.T) {
	fired := false
	for _, pid := range []int{0, -1, 0x7ffffff0} {
		if err := watchProcessExit(pid, func() { fired = true }); err == nil {
			t.Fatalf("pid %d: expected an error for an unopenable process", pid)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if fired {
		t.Fatal("callback must not fire when the process cannot be watched")
	}
}
