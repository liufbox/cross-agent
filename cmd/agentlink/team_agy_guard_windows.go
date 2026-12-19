//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"

	"github.com/google/uuid"
)

type agyGuard struct {
	handle syscall.Handle
	once   sync.Once
}

func tryAGYClaimGuard(home, native string) (*agyGuard, bool, error) {
	return tryAGYGuardAt(home, native, "agy-guards")
}
func tryAGYHintGuard(home, native string) (*agyGuard, bool, error) {
	return tryAGYGuardAt(home, native, "agy-hint-guards")
}
func tryAGYGuard(home, native string) (*agyGuard, bool, error) {
	return tryAGYGuardAt(home, native, "agy-guards")
}

// tryAGYGuardAt reserves one native Antigravity session across Team processes.
// The lock file is only a stable name; Windows handle sharing enforces ownership.
func tryAGYGuardAt(home, native, guardDir string) (*agyGuard, bool, error) {
	id, err := uuid.Parse(native)
	if err != nil {
		return nil, false, fmt.Errorf("invalid Antigravity session UUID: %w", err)
	}
	home, err = filepath.Abs(home)
	if err != nil {
		return nil, false, err
	}
	dir := filepath.Join(home, guardDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, false, err
	}
	digest := sha256.Sum256([]byte(id.String()))
	path := filepath.Join(dir, hex.EncodeToString(digest[:])+".lock")
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, false, err
	}
	security := &syscall.SecurityAttributes{Length: uint32(unsafe.Sizeof(syscall.SecurityAttributes{})), InheritHandle: 1}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, security, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) && (errno == syscall.Errno(32) || errno == syscall.Errno(33)) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("open Antigravity guard: %w", err)
	}
	return &agyGuard{handle: h}, true, nil
}

func (g *agyGuard) attach(cmd *exec.Cmd) error {
	if g == nil || cmd == nil || g.handle == syscall.InvalidHandle {
		return errors.New("Antigravity guard is closed")
	}
	attr := cmd.SysProcAttr
	if attr == nil {
		attr = &syscall.SysProcAttr{}
		cmd.SysProcAttr = attr
	}
	attr.AdditionalInheritedHandles = append(attr.AdditionalInheritedHandles, g.handle)
	return nil
}

func (g *agyGuard) close() {
	if g == nil {
		return
	}
	g.once.Do(func() {
		_ = syscall.CloseHandle(g.handle)
		g.handle = syscall.InvalidHandle
	})
}
