package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestDarwinCodexDiscoveryPriorityCacheAndRediscovery(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENTLINK_HOME", home)
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	makeBin := func(rel, content string, perm os.FileMode) string {
		p := filepath.Join(base, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), perm); err != nil {
			t.Fatal(err)
		}
		return p
	}
	appBin := makeBin("app/codex", "app-v1", 0755)
	brewBin := makeBin("brew/codex", "brew-v1", 0755)
	nonExec := makeBin("noexec/codex", "noexec", 0644)

	oldOS, oldCandidates, oldPreflight, oldCache := runtimeOS, darwinCodexCandidates, desktopCodexPreflight, desktopCodexCache
	t.Cleanup(func() {
		runtimeOS = oldOS
		darwinCodexCandidates = oldCandidates
		desktopCodexPreflight = oldPreflight
		desktopCodexCache = oldCache
	})

	runtimeOS = func() string { return "darwin" }
	desktopCodexCache = codexDiscoveryCache{}

	// First candidate is non-executable (skipped on Unix), second fails preflight, third succeeds.
	candidates := []string{nonExec, appBin, brewBin, appBin}
	darwinCodexCandidates = func() []string { return candidates }
	var probed []string
	desktopCodexPreflight = func(_ context.Context, path string) bool {
		probed = append(probed, path)
		return path == brewBin
	}

	got, err := desktopCodex(context.Background())
	if err != nil {
		t.Fatalf("desktopCodex(darwin) failed: %v", err)
	}
	if got != brewBin {
		t.Fatalf("got %q, want %q", got, brewBin)
	}
	if runtime.GOOS != "windows" {
		for _, p := range probed {
			if p == nonExec {
				t.Fatalf("non-executable candidate should be skipped on %s", runtime.GOOS)
			}
		}
	}

	// Memory cache hit avoids another preflight.
	beforeCalls := len(probed)
	if got2, err := desktopCodex(context.Background()); err != nil || got2 != brewBin || len(probed) != beforeCalls {
		t.Fatalf("expected memory cache hit: got=%q err=%v calls=%d->%d", got2, err, beforeCalls, len(probed))
	}

	// Cold start reuses on-disk codex-path-cache.json for base "codex".
	desktopCodexCache = codexDiscoveryCache{}
	if got3, err := desktopCodex(context.Background()); err != nil || got3 != brewBin || len(probed) != beforeCalls {
		t.Fatalf("expected disk cache hit: got=%q err=%v calls=%d->%d", got3, err, beforeCalls, len(probed))
	}

	// Expired memory cache revalidates and switches to higher-priority appBin when it supports queue.
	desktopCodexCache.checked = time.Now().Add(-(desktopCodexMemoryTTL + time.Second))
	desktopCodexPreflight = func(_ context.Context, path string) bool {
		probed = append(probed, path)
		return path == appBin || path == brewBin
	}
	candidates = []string{appBin, brewBin}
	got4, err := desktopCodex(context.Background())
	if err != nil || got4 != appBin {
		t.Fatalf("expected rediscovery to prefer %q, got %q err=%v", appBin, got4, err)
	}

	// Deleting cached binary forces rediscovery to brewBin.
	if err := os.Remove(appBin); err != nil {
		t.Fatal(err)
	}
	got5, err := desktopCodex(context.Background())
	if err != nil || got5 != brewBin {
		t.Fatalf("expected fallback to %q after delete, got %q err=%v", brewBin, got5, err)
	}

	// Modifying binary and failing preflight returns error (and no stale valid since stat changed).
	if err := os.WriteFile(brewBin, []byte("brew-v2-broken"), 0755); err != nil {
		t.Fatal(err)
	}
	desktopCodexPreflight = func(context.Context, string) bool { return false }
	if got6, err := desktopCodex(context.Background()); err == nil || got6 != "" {
		t.Fatalf("expected failure when modified binary fails preflight, got %q err=%v", got6, err)
	}
}
