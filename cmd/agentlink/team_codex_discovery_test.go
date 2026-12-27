package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCodexPackagePathValidationAndQueueOptions(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "app", "codex.exe")
	if err := os.MkdirAll(filepath.Dir(inside), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inside, []byte("fake"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "codex.exe")
	if err := os.WriteFile(outside, []byte("fake"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := resolvePackagedCodex(root, inside); !ok {
		t.Fatal("in-package executable was rejected")
	}
	if _, ok := resolvePackagedCodex(root, outside); ok {
		t.Fatal("package containment check failed")
	}
	for _, bad := range []string{`codex.exe`, `\\server\share\codex.exe`} {
		if _, err := canonicalLocalPath(bad); err == nil {
			t.Fatalf("accepted unsafe path %q", bad)
		}
	}
	if !hasQueueOption("Options:\n  --thread <UUID>\n  --message <TEXT>", "--thread") || !hasQueueOption("--message=TEXT", "--message") || hasQueueOption("--threading value", "--thread") {
		t.Fatal("queue help option parsing accepted incomplete options")
	}
	for _, tc := range []struct {
		help, option string
		want         bool
	}{
		{"-t, --thread <UUID>", "--thread", true}, {"-m,\t--message TEXT, quoted", "--message", true},
		{"--thread <ID>  Thread ID, required", "--thread", true},
		{"-t, -T, --thread <UUID>", "--thread", false}, {"-t,--thread <UUID>", "--thread", false}, {"Example: codex queue --thread <UUID>", "--thread", false},
		{"--threading <UUID>", "--thread", false}, {"--thread", "--message", false},
	} {
		if got := hasQueueOption(tc.help, tc.option); got != tc.want {
			t.Errorf("hasQueueOption(%q,%q)=%v want %v", tc.help, tc.option, got, tc.want)
		}
	}
}

func TestDesktopCodexUsesPackagePathAndBoundsCacheRefresh(t *testing.T) {
	t.Setenv("AGENTLINK_HOME", t.TempDir())
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	preferred := filepath.Join(root, "bin", "codex.exe")
	legacy := filepath.Join(root, "app", "resources", "codex.exe")
	for _, p := range []string{preferred, legacy} {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	oldRoot, oldPreflight, oldCache, oldPath := desktopCodexPackageRoot, desktopCodexPreflight, desktopCodexCache, os.Getenv("PATH")
	t.Cleanup(func() {
		desktopCodexPackageRoot, desktopCodexPreflight, desktopCodexCache = oldRoot, oldPreflight, oldCache
		_ = os.Setenv("PATH", oldPath)
	})
	desktopCodexCache = codexDiscoveryCache{}
	desktopCodexPackageRoot = func(context.Context) (string, error) { return root, nil }
	calls := 0
	desktopCodexPreflight = func(_ context.Context, p string) bool { calls++; return p == preferred || p == legacy }
	_ = os.Setenv("PATH", filepath.Dir(preferred))
	got, err := verifiedDesktopCodex(context.Background())
	if err != nil || got != preferred || calls != 1 {
		t.Fatalf("discovery=%q calls=%d err=%v", got, calls, err)
	}
	if _, err := verifiedDesktopCodex(context.Background()); err != nil || calls != 1 {
		t.Fatalf("short cache failed: calls=%d err=%v", calls, err)
	}
	desktopCodexCache.checked = time.Now().Add(-(desktopCodexMemoryTTL + time.Second))
	if _, err := verifiedDesktopCodex(context.Background()); err != nil || calls != 2 {
		t.Fatalf("expired cache was not revalidated: calls=%d err=%v", calls, err)
	}
	if err := os.Remove(preferred); err != nil {
		t.Fatal(err)
	}
	if got, err = verifiedDesktopCodex(context.Background()); err != nil || got != legacy || calls != 3 {
		t.Fatalf("deleted cached path was not rediscovered: path=%q calls=%d err=%v", got, calls, err)
	}
	if err := os.WriteFile(legacy, []byte("changed and unsupported"), 0600); err != nil {
		t.Fatal(err)
	}
	desktopCodexPreflight = func(context.Context, string) bool { return false }
	if _, err := verifiedDesktopCodex(context.Background()); err == nil {
		t.Fatal("modified cached executable was returned without capability recheck")
	}
}
