package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

type codexFileCacheFixture struct {
	home           string
	packageRoot    string
	exe            string
	rootCalls      int
	preflightCalls int
}

// newCodexFileCacheFixture pins AGENTLINK_HOME to a private temp dir, fakes the
// package-root and preflight steps, and restores every global on cleanup so no
// test ever invokes PowerShell or codex.exe or touches the real user directory.
func newCodexFileCacheFixture(t *testing.T) *codexFileCacheFixture {
	t.Helper()
	fixture := &codexFileCacheFixture{home: t.TempDir()}
	tmpBase := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(tmpBase); err == nil {
		tmpBase = resolved
	}
	fixture.packageRoot = filepath.Join(tmpBase, "pkg")
	fixture.exe = filepath.Join(fixture.packageRoot, "app", "resources", "codex.exe")
	if err := os.MkdirAll(filepath.Dir(fixture.exe), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.exe, []byte("fake codex"), 0600); err != nil {
		t.Fatal(err)
	}
	oldRoot, oldPreflight, oldCache := desktopCodexPackageRoot, desktopCodexPreflight, desktopCodexCache
	t.Cleanup(func() {
		desktopCodexPackageRoot, desktopCodexPreflight, desktopCodexCache = oldRoot, oldPreflight, oldCache
	})
	desktopCodexCache = codexDiscoveryCache{}
	desktopCodexPackageRoot = func(context.Context) (string, error) {
		fixture.rootCalls++
		return fixture.packageRoot, nil
	}
	desktopCodexPreflight = func(_ context.Context, path string) bool {
		fixture.preflightCalls++
		return path == fixture.exe
	}
	t.Setenv("AGENTLINK_HOME", fixture.home)
	t.Setenv("PATH", "")
	return fixture
}

func (fixture *codexFileCacheFixture) cacheFile() string {
	return filepath.Join(fixture.home, codexPathCacheName)
}

func (fixture *codexFileCacheFixture) readEntry(t *testing.T) codexPathCacheEntry {
	t.Helper()
	data, err := os.ReadFile(fixture.cacheFile())
	if err != nil {
		t.Fatalf("cache file was not written: %v", err)
	}
	var entry codexPathCacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		t.Fatalf("cache file is not valid JSON: %v (%q)", err, data)
	}
	return entry
}

func (fixture *codexFileCacheFixture) writeEntry(t *testing.T, entry codexPathCacheEntry) {
	t.Helper()
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.cacheFile(), append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}

func (fixture *codexFileCacheFixture) clearMemoryCache() {
	desktopCodexCache = codexDiscoveryCache{}
	fixture.rootCalls, fixture.preflightCalls = 0, 0
}

func TestCodexFileCacheWrittenAfterFullDiscovery(t *testing.T) {
	fixture := newCodexFileCacheFixture(t)
	got, err := verifiedDesktopCodex(context.Background())
	if err != nil || got != fixture.exe {
		t.Fatalf("discovery=%q err=%v", got, err)
	}
	if fixture.rootCalls != 1 || fixture.preflightCalls != 1 {
		t.Fatalf("first call did not run the full flow: root=%d preflight=%d", fixture.rootCalls, fixture.preflightCalls)
	}
	entry := fixture.readEntry(t)
	info, err := os.Stat(fixture.exe)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Path != fixture.exe || entry.Size != info.Size() || entry.ModUnixNano != info.ModTime().UnixNano() {
		t.Fatalf("cache entry does not describe the verified executable: %#v", entry)
	}
	if age := time.Now().Unix() - entry.CheckedUnix; age < -5 || age > 5 {
		t.Fatalf("checked_unix is not near now: age=%d entry=%#v", age, entry)
	}
	// The on-disk entry must carry only path and stat facts, never secrets.
	var rawFields map[string]json.RawMessage
	data, err := os.ReadFile(fixture.cacheFile())
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &rawFields); err != nil {
		t.Fatal(err)
	}
	if len(rawFields) != 4 {
		t.Fatalf("cache file holds unexpected fields: %#v", rawFields)
	}
	for key := range rawFields {
		switch key {
		case "path", "size", "mod_unix_nano", "checked_unix":
		default:
			t.Fatalf("unexpected cache field %q: %#v", key, rawFields)
		}
	}
}

func TestCodexFileCacheHitSkipsPackageRootAndPreflight(t *testing.T) {
	fixture := newCodexFileCacheFixture(t)
	if got, err := verifiedDesktopCodex(context.Background()); err != nil || got != fixture.exe {
		t.Fatalf("first discovery=%q err=%v", got, err)
	}
	fixture.clearMemoryCache()
	got, err := verifiedDesktopCodex(context.Background())
	if err != nil || got != fixture.exe {
		t.Fatalf("file-cache discovery=%q err=%v", got, err)
	}
	if fixture.rootCalls != 0 || fixture.preflightCalls != 0 {
		t.Fatalf("file cache hit re-ran the full flow: root=%d preflight=%d", fixture.rootCalls, fixture.preflightCalls)
	}
	if desktopCodexCache.path != fixture.exe {
		t.Fatalf("file cache hit did not refresh the memory cache: %#v", desktopCodexCache)
	}
}

func TestCodexFileCacheInvalidatedByExecutableChange(t *testing.T) {
	fixture := newCodexFileCacheFixture(t)
	if _, err := verifiedDesktopCodex(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.clearMemoryCache()
	if err := os.WriteFile(fixture.exe, []byte("replaced executable payload"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := verifiedDesktopCodex(context.Background())
	if err != nil || got != fixture.exe {
		t.Fatalf("rediscovery after change=%q err=%v", got, err)
	}
	if fixture.rootCalls != 1 || fixture.preflightCalls != 1 {
		t.Fatalf("modified executable bypassed revalidation: root=%d preflight=%d", fixture.rootCalls, fixture.preflightCalls)
	}
	info, err := os.Stat(fixture.exe)
	if err != nil {
		t.Fatal(err)
	}
	entry := fixture.readEntry(t)
	if entry.Size != info.Size() || entry.ModUnixNano != info.ModTime().UnixNano() {
		t.Fatalf("cache entry was not rewritten after revalidation: %#v stat size=%d mod=%d", entry, info.Size(), info.ModTime().UnixNano())
	}
}

func TestCodexFileCacheCheckedUnixExpiry(t *testing.T) {
	fixture := newCodexFileCacheFixture(t)
	if _, err := verifiedDesktopCodex(context.Background()); err != nil {
		t.Fatal(err)
	}
	entry := fixture.readEntry(t)
	entry.CheckedUnix = time.Now().Add(-9 * time.Minute).Unix()
	fixture.writeEntry(t, entry)
	fixture.clearMemoryCache()
	if got, err := verifiedDesktopCodex(context.Background()); err != nil || got != fixture.exe || fixture.rootCalls != 0 || fixture.preflightCalls != 0 {
		t.Fatalf("entry inside the 10 minute window must hit: path=%q err=%v root=%d preflight=%d", got, err, fixture.rootCalls, fixture.preflightCalls)
	}
	entry = fixture.readEntry(t)
	entry.CheckedUnix = time.Now().Add(-11 * time.Minute).Unix()
	fixture.writeEntry(t, entry)
	fixture.clearMemoryCache()
	if got, err := verifiedDesktopCodex(context.Background()); err != nil || got != fixture.exe || fixture.rootCalls != 1 || fixture.preflightCalls != 1 {
		t.Fatalf("entry past the 10 minute window must revalidate: path=%q err=%v root=%d preflight=%d", got, err, fixture.rootCalls, fixture.preflightCalls)
	}
}

func TestCodexFileCacheCorruptFallsBackWithoutError(t *testing.T) {
	fixture := newCodexFileCacheFixture(t)
	if _, err := verifiedDesktopCodex(context.Background()); err != nil {
		t.Fatal(err)
	}
	fixture.clearMemoryCache()
	if err := os.WriteFile(fixture.cacheFile(), []byte("{ not valid json"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := verifiedDesktopCodex(context.Background())
	if err != nil || got != fixture.exe {
		t.Fatalf("corrupt cache did not fall back cleanly: path=%q err=%v", got, err)
	}
	if fixture.rootCalls != 1 || fixture.preflightCalls != 1 {
		t.Fatalf("corrupt cache skipped the full flow: root=%d preflight=%d", fixture.rootCalls, fixture.preflightCalls)
	}
	// A well-formed entry whose base name is not codex.exe must also miss.
	lookalike := filepath.Join(fixture.packageRoot, "app", "resources", "helper.exe")
	if err := os.WriteFile(lookalike, []byte("not the codex executable"), 0600); err != nil {
		t.Fatal(err)
	}
	lookalikeInfo, err := os.Stat(lookalike)
	if err != nil {
		t.Fatal(err)
	}
	fixture.writeEntry(t, codexPathCacheEntry{lookalike, lookalikeInfo.Size(), lookalikeInfo.ModTime().UnixNano(), time.Now().Unix()})
	fixture.clearMemoryCache()
	if got, err := verifiedDesktopCodex(context.Background()); err != nil || got != fixture.exe || fixture.rootCalls != 1 || fixture.preflightCalls != 1 {
		t.Fatalf("non-codex.exe cache entry was accepted: path=%q err=%v root=%d preflight=%d", got, err, fixture.rootCalls, fixture.preflightCalls)
	}
}

func TestCodexFileCachePermissions(t *testing.T) {
	fixture := newCodexFileCacheFixture(t)
	if _, err := verifiedDesktopCodex(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(fixture.cacheFile())
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Log("permission bits are not enforced the same way on Windows; assertion skipped")
		return
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("cache file permissions = %o, want 0600", perm)
	}
}

func TestCodexFileCacheStaleFallbackWhenRevalidationFails(t *testing.T) {
	fixture := newCodexFileCacheFixture(t)
	if _, err := verifiedDesktopCodex(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Age entry past 10m TTL but within 24h stale fallback window.
	entry := fixture.readEntry(t)
	entry.CheckedUnix = time.Now().Add(-20 * time.Minute).Unix()
	fixture.writeEntry(t, entry)
	fixture.clearMemoryCache()

	oldRoot, oldPreflight := desktopCodexPackageRoot, desktopCodexPreflight
	t.Cleanup(func() {
		desktopCodexPackageRoot, desktopCodexPreflight = oldRoot, oldPreflight
	})
	rootCalls := 0
	desktopCodexPackageRoot = func(context.Context) (string, error) {
		rootCalls++
		return "", errors.New("transient appx failure")
	}
	got, err := verifiedDesktopCodex(context.Background())
	if err != nil || got != fixture.exe || rootCalls != 1 {
		t.Fatalf("expected stale fallback after transient root failure: path=%q err=%v rootCalls=%d", got, err, rootCalls)
	}
	if desktopCodexCache.path != fixture.exe {
		t.Fatalf("expected memory cache populated from stale fallback, got %#v", desktopCodexCache)
	}

	// Preflight failure should also fall back to intact stale entry.
	fixture.clearMemoryCache()
	desktopCodexPackageRoot = oldRoot
	desktopCodexPreflight = func(context.Context, string) bool { return false }
	got, err = verifiedDesktopCodex(context.Background())
	if err != nil || got != fixture.exe {
		t.Fatalf("expected stale fallback after transient preflight failure: path=%q err=%v", got, err)
	}

	// Entry older than 24h must NOT be used as fallback.
	entry.CheckedUnix = time.Now().Add(-25 * time.Hour).Unix()
	fixture.writeEntry(t, entry)
	fixture.clearMemoryCache()
	if got, err := verifiedDesktopCodex(context.Background()); err == nil || got != "" {
		t.Fatalf("expected >24h stale entry to be rejected, got path=%q err=%v", got, err)
	}

	// Modified executable must NOT be used as fallback even within 24h.
	entry.CheckedUnix = time.Now().Add(-20 * time.Minute).Unix()
	fixture.writeEntry(t, entry)
	if err := os.WriteFile(fixture.exe, []byte("modified binary payload"), 0600); err != nil {
		t.Fatal(err)
	}
	fixture.clearMemoryCache()
	if got, err := verifiedDesktopCodex(context.Background()); err == nil || got != "" {
		t.Fatalf("expected modified executable stale entry to be rejected, got path=%q err=%v", got, err)
	}
}
