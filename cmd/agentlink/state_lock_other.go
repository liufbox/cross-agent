//go:build !windows && !darwin && !dragonfly && !freebsd && !illumos && !linux && !netbsd && !openbsd

package main

import "errors"

func lockStateFile(string) (func(), error) {
	return nil, errors.New("persistent state locking is unsupported on this platform")
}
