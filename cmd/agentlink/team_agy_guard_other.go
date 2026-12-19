//go:build !windows

package main

import (
	"errors"
	"os/exec"
)

type agyGuard struct{}

// Queue simulation remains available off Windows; actual delivery still fails closed.
func tryAGYClaimGuard(home, native string) (*agyGuard, bool, error) { return nil, true, nil }
func tryAGYHintGuard(home, native string) (*agyGuard, bool, error)  { return nil, true, nil }

func tryAGYGuard(home, native string) (*agyGuard, bool, error) {
	return nil, false, errors.New("Antigravity App delivery is supported only on Windows")
}

func (*agyGuard) attach(*exec.Cmd) error {
	return errors.New("Antigravity App delivery is supported only on Windows")
}

func (*agyGuard) close() {}
