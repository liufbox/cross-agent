//go:build unix

package main

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

var unixParentWatchInterval = 2 * time.Second

// watchProcessExit polls pid using kill(pid, 0) and calls onExit once when
// the process terminates (or when our parent is reparented to PID 1).
// If pid cannot be probed initially (invalid, already gone), it returns an
// error and never calls onExit; callers must fail open.
func watchProcessExit(pid int, onExit func()) error {
	if pid <= 0 {
		return errors.New("invalid parent process id")
	}
	if onExit == nil {
		return errors.New("exit callback is required")
	}
	if err := unix.Kill(pid, 0); err != nil && !errors.Is(err, unix.EPERM) {
		return err
	}
	watchingParent := pid == os.Getppid()
	interval := unixParentWatchInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			if watchingParent && os.Getppid() == 1 {
				onExit()
				return
			}
			if err := unix.Kill(pid, 0); errors.Is(err, unix.ESRCH) {
				onExit()
				return
			}
		}
	}()
	return nil
}
