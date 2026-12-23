package main

import (
	"bytes"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestRegistryCLIRequiresDB(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := run([]string{}, strings.NewReader(""), &stdout, &stderr)
	if err == nil {
		t.Fatal("run accepted missing --db")
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatal("invalid invocation wrote output")
	}
}

func TestRegistryCLIRejectsUnsafeListenAddresses(t *testing.T) {
	for _, addr := range []string{"localhost:18670", "192.168.1.2:0", "[::1]:18670", "127.0.0.1:0 ", " 127.0.0.1:18670"} {
		if _, err := validateListen(addr, false); err == nil {
			t.Errorf("accepted %q without loopback mode", addr)
		}
	}
	if _, err := validateListen("0.0.0.0:0", true); err == nil {
		t.Fatal("loopback mode allowed wildcard ephemeral listener")
	}
	if _, err := validateListen("192.168.1.2:18670", true); err == nil {
		t.Fatal("loopback mode allowed a non-loopback listener")
	}
	if _, err := validateListen("127.0.0.2:18670", true); err == nil {
		t.Fatal("loopback mode allowed a different loopback address than its printed URL")
	}
	if _, err := validateListen("127.0.0.1:0", true); err != nil {
		t.Fatalf("loopback test listener rejected: %v", err)
	}
	if _, err := validateListen("0.0.0.0:18670", false); err != nil {
		t.Fatalf("office IPv4 listen rejected: %v", err)
	}
}

func TestRegistryCLIPrintsEphemeralLoopbackURLAndStopsAtEOF(t *testing.T) {
	var stdout, stderr bytes.Buffer
	db := filepath.Join(t.TempDir(), "registry.db")
	err := run([]string{"--db", db, "--loopback", "--listen", "127.0.0.1:0"}, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if !regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]+\n$`).Match(stdout.Bytes()) {
		t.Fatalf("unexpected URL output: %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
}

func TestRegistryCLIRejectsUnknownArguments(t *testing.T) {
	if _, err := validateListen(defaultListen, false); err != nil {
		t.Fatalf("default listen rejected: %v", err)
	}
	var out bytes.Buffer
	if err := run([]string{"--db", "ignored", "unexpected"}, io.Reader(strings.NewReader("")), &out, &out); err == nil {
		t.Fatal("accepted positional argument")
	}
}
