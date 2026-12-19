package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamChannelWaitDoesNotAutoStartMissingService(t *testing.T) {
	home := t.TempDir()
	req := team.Request{Op: "wait", Platform: "claude", Native: "123e4567-e89b-42d3-a456-426614174081", Secret: "test-secret"}
	_, err := teamCall(context.Background(), home, req)
	if err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("expected service not running error for wait, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(home, teamDiscoveryName)); !os.IsNotExist(statErr) {
		t.Fatalf("wait created or touched discovery file: err=%v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(home, "team.db")); !os.IsNotExist(statErr) {
		t.Fatalf("wait initialized team.db: err=%v", statErr)
	}
}

func TestTeamChannelWaitDoesNotAutoStartStaleDiscovery(t *testing.T) {
	home := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := ln.Addr().String()
	_ = ln.Close()
	discovery := teamDiscovery{Address: deadAddr, Secret: "stale-secret"}
	discPath := filepath.Join(home, teamDiscoveryName)
	if err := writeTeamDiscovery(discPath, discovery); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(discPath)
	if err != nil {
		t.Fatal(err)
	}
	req := team.Request{Op: "wait", Platform: "claude", Native: "123e4567-e89b-42d3-a456-426614174082", Secret: "test-secret"}
	_, callErr := teamCall(context.Background(), home, req)
	if callErr == nil || !strings.Contains(callErr.Error(), "not responding") {
		t.Fatalf("expected service not responding error for stale wait, got %v", callErr)
	}
	after, err := os.ReadFile(discPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("wait modified stale discovery file: before=%q after=%q", before, after)
	}
}

func TestTeamChannelWaitReconnectsAfterExplicitRestart(t *testing.T) {
	home := t.TempDir()
	discPath := filepath.Join(home, teamDiscoveryName)
	native := "123e4567-e89b-42d3-a456-426614174083"

	startServe := func(existing bool) (context.CancelFunc, <-chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			if existing {
				done <- serveExistingTeam(ctx, home)
			} else {
				done <- serveTeam(ctx, home)
			}
		}()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := readTeamDiscovery(discPath); err == nil {
				return cancel, done
			}
			time.Sleep(25 * time.Millisecond)
		}
		cancel()
		t.Fatalf("isolated team serve (existing=%v) did not publish discovery", existing)
		return nil, nil
	}

	stop1, done1 := startServe(false)
	cred, err := teamCredentialAt(filepath.Join(home, "team", "claude", native+".json"))
	if err != nil {
		stop1()
		t.Fatal(err)
	}
	created, err := teamCall(context.Background(), home, team.Request{
		Op: "create", Project: "ReconnectTest", Platform: "claude", Native: native, Secret: cred.Secret, Alias: "lead", Peer: "al-123e4567e89b",
	})
	if err != nil {
		stop1()
		t.Fatal(err)
	}
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 3*time.Second)
	resp, err := teamCall(waitCtx, home, team.Request{Op: "wait", Platform: "claude", Native: native, Secret: cred.Secret})
	cancelWait()
	if err != nil || resp.Challenge == "" {
		stop1()
		t.Fatalf("expected verification challenge from initial wait, got resp=%+v err=%v", resp, err)
	}
	if _, err := teamCall(context.Background(), home, team.Request{
		Op: "verify", Project: created.Project, Platform: "claude", Native: native, Secret: cred.Secret, Challenge: resp.Challenge, Peer: "al-123e4567e89b",
	}); err != nil {
		stop1()
		t.Fatal(err)
	}

	stop1()
	if err := <-done1; err != nil {
		t.Fatalf("first serve shutdown failed: %v", err)
	}

	// During the downtime window, wait must fail cleanly without creating discovery.
	if _, err := teamCall(context.Background(), home, team.Request{Op: "wait", Platform: "claude", Native: native, Secret: cred.Secret}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("expected not running error while stopped, got %v", err)
	}
	if _, err := os.Stat(discPath); !os.IsNotExist(err) {
		t.Fatalf("wait recreated discovery while service was stopped: %v", err)
	}

	// After explicit restart, the same identity reconnects through the new discovery record.
	stop2, done2 := startServe(true)
	defer func() {
		stop2()
		_ = <-done2
	}()
	raw, err := os.ReadFile(discPath)
	if err != nil {
		t.Fatal(err)
	}
	var disc teamDiscovery
	if err := json.Unmarshal(raw, &disc); err != nil || disc.Address == "" {
		t.Fatalf("invalid restarted discovery: %v", err)
	}
	reconnectCtx, cancelReconnect := context.WithTimeout(context.Background(), 2*time.Second)
	_, err = teamCall(reconnectCtx, home, team.Request{Op: "wait", Platform: "claude", Native: native, Secret: cred.Secret})
	cancelReconnect()
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait failed to reconnect after explicit restart: %v", err)
	}
}
