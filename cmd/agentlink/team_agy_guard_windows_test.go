//go:build windows

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const agyGuardTestID = "41c71ef8-2c5b-43f4-94bc-65c5aaf28919"

func TestAGYGuardBasic(t *testing.T) {
	home := t.TempDir()
	digest := sha256.Sum256([]byte(agyGuardTestID))
	path := filepath.Join(home, "agy-guards", hex.EncodeToString(digest[:])+".lock")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stale"), 0600); err != nil {
		t.Fatal(err)
	}
	first, ok, err := tryAGYGuard(home, strings.ToUpper(agyGuardTestID))
	if err != nil || !ok {
		t.Fatalf("first acquire = (%v, %v)", ok, err)
	}
	defer first.close()
	second, ok, err := tryAGYGuard(home, agyGuardTestID)
	if err != nil || ok || second != nil {
		t.Fatalf("same UUID must be busy: guard=%v ok=%v err=%v", second, ok, err)
	}
	first.close()
	first, ok, err = tryAGYGuard(home, agyGuardTestID)
	if err != nil || !ok {
		t.Fatalf("stale lock file blocked a new owner: ok=%v err=%v", ok, err)
	}
	first.close()
	other, ok, err := tryAGYGuard(home, "7f39bc5d-8619-4b6a-9b93-c6c0bf12e54a")
	if err != nil || !ok {
		t.Fatalf("different UUID acquire = (%v, %v)", ok, err)
	}
	other.close()
	if _, _, err := tryAGYGuard(home, "not-a-uuid"); err == nil {
		t.Fatal("invalid UUID unexpectedly acquired a guard")
	}
}

func TestAGYGuardChildProcess(t *testing.T) {
	mode := os.Getenv("AGY_GUARD_CHILD_MODE")
	if mode == "" {
		return
	}
	if mode == "parent" {
		home, gate := os.Getenv("AGY_GUARD_HOME"), os.Getenv("AGY_GUARD_GATE")
		guard, ok, err := tryAGYGuard(home, agyGuardTestID)
		if err != nil || !ok {
			fmt.Fprintf(os.Stdout, "acquire failed: %v\n", err)
			os.Exit(21)
		}
		child := guardTestCommand("child", home, gate)
		if err := guard.attach(child); err != nil {
			fmt.Fprintf(os.Stdout, "attach failed: %v\n", err)
			os.Exit(22)
		}
		if err := child.Start(); err != nil {
			fmt.Fprintf(os.Stdout, "start failed: %v\n", err)
			os.Exit(23)
		}
		readyPath := gate + ".ready"
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(readyPath); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := os.Stat(readyPath); err != nil {
			fmt.Fprintln(os.Stdout, "child did not reach barrier")
			os.Exit(25)
		}
		fmt.Fprintln(os.Stdout, "ready")
		time.Sleep(15 * time.Second)
		os.Exit(26)
	}
	if mode == "child" {
		gate := os.Getenv("AGY_GUARD_GATE")
		if err := os.WriteFile(gate+".ready", nil, 0600); err != nil {
			os.Exit(27)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(gate); err == nil {
				os.Exit(0)
			}
			time.Sleep(20 * time.Millisecond)
		}
		os.Exit(24)
	}
}

func guardTestCommand(mode, home, gate string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestAGYGuardChildProcess$")
	cmd.Env = append(os.Environ(), "AGY_GUARD_CHILD_MODE="+mode, "AGY_GUARD_HOME="+home, "AGY_GUARD_GATE="+gate)
	cmd.Stdout, cmd.Stderr = nil, nil
	return cmd
}

func TestAGYGuardSurvivesParentExit(t *testing.T) {
	home := t.TempDir()
	gate := filepath.Join(t.TempDir(), "release-child")
	parent := guardTestCommand("parent", home, gate)
	stdout, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	ready, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(ready) != "ready" {
		_ = parent.Process.Kill()
		t.Fatalf("helper did not reach barrier: %q, %v", ready, err)
	}
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	guard, ok, err := tryAGYGuard(home, agyGuardTestID)
	if err != nil || ok {
		if guard != nil {
			guard.close()
		}
		t.Fatalf("guard released while inherited child lives: ok=%v err=%v", ok, err)
	}
	other, ok, err := tryAGYGuard(home, "7f39bc5d-8619-4b6a-9b93-c6c0bf12e54a")
	if err != nil || !ok {
		t.Fatalf("another target was blocked: ok=%v err=%v", ok, err)
	}
	other.close()
	if err := os.WriteFile(gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		guard, ok, err = tryAGYGuard(home, agyGuardTestID)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			guard.close()
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("guard remained busy after inherited child exited")
}

func TestAGYGuardFailedStartAndWaitTimeout(t *testing.T) {
	home := t.TempDir()
	guard, ok, err := tryAGYGuard(home, agyGuardTestID)
	if err != nil || !ok {
		t.Fatalf("acquire = (%v, %v)", ok, err)
	}
	failedStart := exec.Command(filepath.Join(home, "missing-agentapi.exe"))
	if err := guard.attach(failedStart); err != nil {
		t.Fatal(err)
	}
	if err := failedStart.Start(); err == nil {
		_ = failedStart.Process.Kill()
		t.Fatal("missing executable unexpectedly started")
	}
	guard.close()

	guard, ok, err = tryAGYGuard(home, agyGuardTestID)
	if err != nil || !ok {
		t.Fatalf("guard not released after failed start: ok=%v err=%v", ok, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAGYGuardChildProcess$")
	child.Env = append(os.Environ(), "AGY_GUARD_CHILD_MODE=child", "AGY_GUARD_HOME="+home, "AGY_GUARD_GATE="+filepath.Join(home, "never-release"))
	child.Stdout, child.Stderr = nil, nil
	if err := guard.attach(child); err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("timed-out child unexpectedly exited successfully")
	}
	guard.close()
	guard, ok, err = tryAGYGuard(home, agyGuardTestID)
	if err != nil || !ok {
		t.Fatalf("guard not released after wait timeout: ok=%v err=%v", ok, err)
	}
	guard.close()
}
