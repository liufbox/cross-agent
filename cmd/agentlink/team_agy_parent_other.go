//go:build !windows

package main

import "errors"

// Parent watching is only implemented for the Windows Antigravity App.
func watchProcessExit(pid int, onExit func()) error {
	return errors.New("parent process watching is supported only on Windows")
}
