//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockStateFile holds an exclusive, process-lifetime Windows handle. The lock
// file may remain on disk, but Windows releases the lock automatically if the
// process exits or crashes.
func lockStateFile(statePath string) (func(), error) {
	path, err := filepath.Abs(statePath + ".lock")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, fmt.Errorf("state file is already in use or cannot be locked: %w", err)
	}
	return func() { _ = syscall.CloseHandle(h) }, nil
}
