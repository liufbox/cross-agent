//go:build !windows

package main

import (
	"os/exec"
	"testing"
)

func TestAGYGuardUnsupported(t *testing.T) {
	if guard, ok, err := tryAGYGuard(t.TempDir(), "41c71ef8-2c5b-43f4-94bc-65c5aaf28919"); err == nil || ok || guard != nil {
		t.Fatalf("unsupported platform returned (%v, %v, %v)", guard, ok, err)
	}
	if err := (*agyGuard)(nil).attach(exec.Command("unused")); err == nil {
		t.Fatal("unsupported platform allowed native process")
	}
}
