//go:build windows

package main

import (
	"errors"
	"syscall"
)

// watchProcessExit calls onExit once when the process with pid terminates.
// It blocks on the process handle in one goroutine, so there is no polling and
// the handle lives until this Sidecar process exits.
// If the process cannot be opened (already gone, access denied) it returns an
// error and never calls onExit; callers must fail open.
func watchProcessExit(pid int, onExit func()) error {
	if pid <= 0 {
		return errors.New("invalid parent process id")
	}
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return err
	}
	go func() {
		defer syscall.CloseHandle(h)
		if event, waitErr := syscall.WaitForSingleObject(h, syscall.INFINITE); waitErr == nil && event == syscall.WAIT_OBJECT_0 {
			onExit()
		}
	}()
	return nil
}
