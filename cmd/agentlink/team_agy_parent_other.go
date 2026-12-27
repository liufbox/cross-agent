//go:build !windows && !unix

package main

import "errors"

// Parent watching is implemented on Windows and Unix/macOS.
func watchProcessExit(pid int, onExit func()) error {
	return errors.New("parent process watching is not supported on this platform")
}
