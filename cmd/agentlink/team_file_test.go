//go:build go1.24

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentlink/internal/team"
)

func TestTeamFileBodyIncludesVersionedReference(t *testing.T) {
	work := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	if err := os.Mkdir("nested", 0700); err != nil {
		t.Fatal(err)
	}
	content := []byte("file contents\n")
	if err := os.WriteFile(filepath.Join("nested", "report.md"), content, 0600); err != nil {
		t.Fatal(err)
	}
	body, err := teamFileBody("Please review\nthis file.", `nested\report.md`)
	if err != nil {
		t.Fatal(err)
	}
	want := "Please review\nthis file.\n\n[AgentLink file reference v1]\n"
	digest := sha256.Sum256(content)
	if !strings.HasPrefix(body, want) || !strings.Contains(body, `"version":1`) || !strings.Contains(body, `"path":"nested/report.md"`) || !strings.Contains(body, `"bytes":14`) || !strings.Contains(body, hex.EncodeToString(digest[:])) {
		t.Fatalf("unexpected file reference body: %s", body)
	}
	if len([]byte(body)) > teamFileBodyLimit {
		t.Fatalf("body is %d bytes, above limit", len([]byte(body)))
	}
	if _, err := teamFileBody("summary", `./nested/report.md`); err != nil {
		t.Fatalf("did not accept PowerShell relative path prefix: %v", err)
	}
}

func TestTeamSendFileFlagPassesVersionedReferenceBody(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174061"
	work := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	if err := os.Mkdir("shared", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("shared", "notes.md"), []byte("same project file"), 0600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "codex", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"local-secret"}`)); err != nil {
		t.Fatal(err)
	}
	var sent team.Request
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		switch req.Op {
		case "resolve":
			return team.Response{Project: "123e4567-e89b-42d3-a456-426614174062", Target: "member-id", Route: "center"}, nil
		case "send":
			sent = req
			return team.Response{ID: "123e4567-e89b-42d3-a456-426614174063", State: "QUEUED"}, nil
		default:
			t.Fatalf("unexpected operation %q", req.Op)
			return team.Response{}, nil
		}
	})
	c := command{stdout: &strings.Builder{}, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CODEX_THREAD_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "send", "--target", "@peer", "--text", "Review the file", "--file", `shared\notes.md`}); err != nil {
		t.Fatal(err)
	}
	if sent.Op != "send" || !strings.Contains(sent.Text, "[AgentLink file reference v1]") || !strings.Contains(sent.Text, `"path":"shared/notes.md"`) || !strings.Contains(sent.Text, "Review the file") {
		t.Fatalf("CLI did not send a versioned file reference: %#v", sent)
	}
	if err := c.run(context.Background(), []string{"team", "ack", "--id", "123e4567-e89b-42d3-a456-426614174064", "--file", `shared\notes.md`}); err == nil || !strings.Contains(err.Error(), "does not accept --file") {
		t.Fatalf("non-send accepted --file: %v", err)
	}
}

func TestTeamFileBodyRejectsUnsafePathsAndFiles(t *testing.T) {
	work := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	if err := os.Mkdir("folder", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("secret.txt", []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "../secret.txt", `..\secret.txt`, `C:\secret.txt`, `\\server\share`, "/absolute", "folder/../secret.txt", "NUL", "report.txt:stream", "bad\nname"} {
		if _, err := teamFileBody("summary", name); err == nil {
			t.Errorf("accepted unsafe path %q", name)
		} else if name != "" && (strings.Contains(err.Error(), name) || strings.Contains(err.Error(), work)) {
			t.Errorf("error disclosed path for %q: %v", name, err)
		}
	}
	if _, err := teamFileBody("summary", "folder"); err == nil {
		t.Fatal("accepted a directory")
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(work, "outside-link.txt")); err == nil {
		if _, err := teamFileBody("summary", "outside-link.txt"); err == nil {
			t.Fatal("accepted a symlink escaping the project directory")
		}
	} else {
		t.Logf("skipping symlink escape check because symlink creation is unavailable: %v", err)
	}
	if _, err := teamFileBody("", "secret.txt"); err == nil {
		t.Fatal("accepted an empty summary")
	}
	if _, err := teamFileBody(" \t\n", "secret.txt"); err == nil {
		t.Fatal("accepted a blank summary")
	}
	small, err := teamFileBody("x", "secret.txt")
	if err != nil {
		t.Fatal(err)
	}
	exact := strings.Repeat("x", teamFileBodyLimit-(len(small)-1))
	if body, err := teamFileBody(exact, "secret.txt"); err != nil || len([]byte(body)) != teamFileBodyLimit {
		t.Fatalf("8192-byte body boundary failed: bytes=%d err=%v", len([]byte(body)), err)
	}
	if _, err := teamFileBody(exact+"x", "secret.txt"); err == nil {
		t.Fatal("accepted a message over the size limit")
	}
}
