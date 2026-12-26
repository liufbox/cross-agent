package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLanSessionBindingSaveReadOverwriteDelete(t *testing.T) {
	home := t.TempDir()
	proj1 := "11111111-1111-4111-8111-111111111111"
	proj2 := "22222222-2222-4222-8222-222222222222"

	if err := saveLanSessionBinding(home, "codex", "session-abc_01.test", proj1); err != nil {
		t.Fatalf("saveLanSessionBinding failed: %v", err)
	}

	got, found, err := readLanSessionBinding(home, "codex", "session-abc_01.test")
	if err != nil {
		t.Fatalf("readLanSessionBinding failed: %v", err)
	}
	if !found || got != proj1 {
		t.Fatalf("got (%q, %v), want (%q, true)", got, found, proj1)
	}

	targetPath := filepath.Join(home, "lan-bindings", "codex", "session-abc_01.test.json")
	info, err := os.Stat(targetPath)
	if err != nil {
		t.Fatalf("stat binding file failed: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("binding file mode = %o, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("read binding file failed: %v", err)
	}
	var saved lanSessionBinding
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("unmarshal binding file failed: %v", err)
	}
	if saved.Project != proj1 || saved.Platform != "codex" || saved.Native != "session-abc_01.test" || saved.UpdatedAt <= 0 {
		t.Fatalf("unexpected saved binding: %+v", saved)
	}

	if err := saveLanSessionBinding(home, "codex", "session-abc_01.test", proj2); err != nil {
		t.Fatalf("overwrite saveLanSessionBinding failed: %v", err)
	}
	got, found, err = readLanSessionBinding(home, "codex", "session-abc_01.test")
	if err != nil || !found || got != proj2 {
		t.Fatalf("after overwrite got (%q, %v, %v), want (%q, true, nil)", got, found, err, proj2)
	}

	if err := deleteLanSessionBinding(home, "codex", "session-abc_01.test"); err != nil {
		t.Fatalf("deleteLanSessionBinding failed: %v", err)
	}
	got, found, err = readLanSessionBinding(home, "codex", "session-abc_01.test")
	if err != nil || found || got != "" {
		t.Fatalf("after delete got (%q, %v, %v), want (\"\", false, nil)", got, found, err)
	}

	// Deleting again is a no-op.
	if err := deleteLanSessionBinding(home, "codex", "session-abc_01.test"); err != nil {
		t.Fatalf("idempotent deleteLanSessionBinding failed: %v", err)
	}
}

func TestLanSessionBindingMissingReturnsFalse(t *testing.T) {
	home := t.TempDir()

	got, found, err := readLanSessionBinding(home, "claude", "missing-1")
	if err != nil || found || got != "" {
		t.Fatalf("missing root got (%q, %v, %v), want (\"\", false, nil)", got, found, err)
	}

	if err := saveLanSessionBinding(home, "claude", "other-1", "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatalf("save failed: %v", err)
	}
	got, found, err = readLanSessionBinding(home, "claude", "missing-1")
	if err != nil || found || got != "" {
		t.Fatalf("missing file got (%q, %v, %v), want (\"\", false, nil)", got, found, err)
	}
	got, found, err = readLanSessionBinding(home, "antigravity", "missing-1")
	if err != nil || found || got != "" {
		t.Fatalf("missing platform dir got (%q, %v, %v), want (\"\", false, nil)", got, found, err)
	}
}

func TestLanSessionBindingCaseNormalization(t *testing.T) {
	home := t.TempDir()
	projUpper := "AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE"
	projLower := strings.ToLower(projUpper)

	if err := saveLanSessionBinding(home, "  CLAUDE ", "  Session-ABC_99 ", " "+projUpper+" "); err != nil {
		t.Fatalf("save failed: %v", err)
	}
	got, found, err := readLanSessionBinding(home, "claude", "session-abc_99")
	if err != nil || !found || got != projLower {
		t.Fatalf("read normalized got (%q, %v, %v), want (%q, true, nil)", got, found, err, projLower)
	}
	list, err := listLanSessionBindingsForProject(home, projUpper)
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if len(list) != 1 || list[0].Platform != "claude" || list[0].Native != "session-abc_99" || list[0].Project != projLower {
		t.Fatalf("unexpected normalized list: %+v", list)
	}
	if err := deleteLanSessionBinding(home, "Claude", "SESSION-abc_99"); err != nil {
		t.Fatalf("delete normalized failed: %v", err)
	}
	if _, found, err := readLanSessionBinding(home, "claude", "session-abc_99"); err != nil || found {
		t.Fatalf("expected deleted, got found=%v err=%v", found, err)
	}
}

func TestLanSessionBindingListForProject(t *testing.T) {
	home := t.TempDir()
	projA := "aaaaaaaa-1111-4111-8111-111111111111"
	projB := "bbbbbbbb-2222-4222-8222-222222222222"

	empty, err := listLanSessionBindingsForProject(home, projA)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty dir list got (%+v, %v), want empty nil", empty, err)
	}

	entries := []struct {
		platform string
		native   string
		project  string
	}{
		{"codex", "s2", projA},
		{"codex", "s1", projA},
		{"claude", "c1", projA},
		{"antigravity", "a1", projA},
		{"claude", "c2", projB},
		{"codex", "s3", projB},
	}
	for _, e := range entries {
		if err := saveLanSessionBinding(home, e.platform, e.native, e.project); err != nil {
			t.Fatalf("save %+v failed: %v", e, err)
		}
	}

	// Temp file should be ignored by list.
	tmpFile := filepath.Join(home, "lan-bindings", "codex", ".binding-leftover")
	if err := os.WriteFile(tmpFile, []byte("partial"), 0600); err != nil {
		t.Fatalf("write temp file failed: %v", err)
	}

	gotA, err := listLanSessionBindingsForProject(home, projA)
	if err != nil {
		t.Fatalf("list projA failed: %v", err)
	}
	wantA := []string{"antigravity:a1", "claude:c1", "codex:s1", "codex:s2"}
	if len(gotA) != len(wantA) {
		t.Fatalf("len(gotA) = %d, want %d (%+v)", len(gotA), len(wantA), gotA)
	}
	for i, w := range wantA {
		if gotA[i].Platform+":"+gotA[i].Native != w || gotA[i].Project != projA {
			t.Fatalf("gotA[%d] = %+v, want %s", i, gotA[i], w)
		}
	}

	gotB, err := listLanSessionBindingsForProject(home, projB)
	if err != nil {
		t.Fatalf("list projB failed: %v", err)
	}
	wantB := []string{"claude:c2", "codex:s3"}
	if len(gotB) != len(wantB) {
		t.Fatalf("len(gotB) = %d, want %d (%+v)", len(gotB), len(wantB), gotB)
	}
	for i, w := range wantB {
		if gotB[i].Platform+":"+gotB[i].Native != w || gotB[i].Project != projB {
			t.Fatalf("gotB[%d] = %+v, want %s", i, gotB[i], w)
		}
	}
}

func TestLanSessionBindingValidation(t *testing.T) {
	home := t.TempDir()
	validProj := "11111111-1111-4111-8111-111111111111"

	badNatives := []string{
		"",
		"   ",
		".",
		"..",
		".hidden",
		"../escape",
		"a..b",
		"a/b",
		`a\b`,
		"bad\nname",
		"bad\x00name",
		"has space",
		strings.Repeat("a", 129),
	}
	for _, native := range badNatives {
		if err := saveLanSessionBinding(home, "codex", native, validProj); err == nil {
			t.Fatalf("save accepted invalid native %q", native)
		}
		if _, _, err := readLanSessionBinding(home, "codex", native); err == nil {
			t.Fatalf("read accepted invalid native %q", native)
		}
		if err := deleteLanSessionBinding(home, "codex", native); err == nil {
			t.Fatalf("delete accepted invalid native %q", native)
		}
	}

	badPlatforms := []string{"", "openai", "cursor", "../codex"}
	for _, platform := range badPlatforms {
		if err := saveLanSessionBinding(home, platform, "s1", validProj); err == nil {
			t.Fatalf("save accepted invalid platform %q", platform)
		}
		if _, _, err := readLanSessionBinding(home, platform, "s1"); err == nil {
			t.Fatalf("read accepted invalid platform %q", platform)
		}
		if err := deleteLanSessionBinding(home, platform, "s1"); err == nil {
			t.Fatalf("delete accepted invalid platform %q", platform)
		}
	}

	badProjects := []string{"", "not-a-uuid", "11111111-1111-4111-8111-11111111111g", "../11111111-1111-4111-8111-111111111111"}
	for _, project := range badProjects {
		if err := saveLanSessionBinding(home, "codex", "s1", project); err == nil {
			t.Fatalf("save accepted invalid project %q", project)
		}
		if _, err := listLanSessionBindingsForProject(home, project); err == nil {
			t.Fatalf("list accepted invalid project %q", project)
		}
	}

	if err := saveLanSessionBinding("", "codex", "s1", validProj); err == nil {
		t.Fatal("save accepted empty home")
	}
	if _, _, err := readLanSessionBinding(" ", "codex", "s1"); err == nil {
		t.Fatal("read accepted empty home")
	}
	if err := deleteLanSessionBinding("", "codex", "s1"); err == nil {
		t.Fatal("delete accepted empty home")
	}
	if _, err := listLanSessionBindingsForProject("", validProj); err == nil {
		t.Fatal("list accepted empty home")
	}
}

func TestLanSessionBindingSymlinkRejected(t *testing.T) {
	validProj := "11111111-1111-4111-8111-111111111111"

	t.Run("root dir symlink", func(t *testing.T) {
		home := t.TempDir()
		realDir := t.TempDir()
		linkPath := filepath.Join(home, "lan-bindings")
		if err := os.Symlink(realDir, linkPath); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if err := saveLanSessionBinding(home, "codex", "s1", validProj); err == nil {
			t.Fatal("save accepted symlinked lan-bindings dir")
		}
		if _, _, err := readLanSessionBinding(home, "codex", "s1"); err == nil {
			t.Fatal("read accepted symlinked lan-bindings dir")
		}
		if err := deleteLanSessionBinding(home, "codex", "s1"); err == nil {
			t.Fatal("delete accepted symlinked lan-bindings dir")
		}
		if _, err := listLanSessionBindingsForProject(home, validProj); err == nil {
			t.Fatal("list accepted symlinked lan-bindings dir")
		}
	})

	t.Run("platform dir symlink", func(t *testing.T) {
		home := t.TempDir()
		realDir := t.TempDir()
		rootDir := filepath.Join(home, "lan-bindings")
		if err := os.MkdirAll(rootDir, 0700); err != nil {
			t.Fatalf("mkdir root failed: %v", err)
		}
		if err := os.Symlink(realDir, filepath.Join(rootDir, "codex")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if err := saveLanSessionBinding(home, "codex", "s1", validProj); err == nil {
			t.Fatal("save accepted symlinked platform dir")
		}
		if _, _, err := readLanSessionBinding(home, "codex", "s1"); err == nil {
			t.Fatal("read accepted symlinked platform dir")
		}
		if err := deleteLanSessionBinding(home, "codex", "s1"); err == nil {
			t.Fatal("delete accepted symlinked platform dir")
		}
		if _, err := listLanSessionBindingsForProject(home, validProj); err == nil {
			t.Fatal("list accepted symlinked platform dir")
		}
	})

	t.Run("target file symlink", func(t *testing.T) {
		home := t.TempDir()
		otherFile := filepath.Join(t.TempDir(), "real.json")
		if err := os.WriteFile(otherFile, []byte(`{"project":"`+validProj+`","platform":"codex","native":"s1","updated_at":1}`), 0600); err != nil {
			t.Fatalf("write target failed: %v", err)
		}
		platformDir := filepath.Join(home, "lan-bindings", "codex")
		if err := os.MkdirAll(platformDir, 0700); err != nil {
			t.Fatalf("mkdir platform failed: %v", err)
		}
		if err := os.Symlink(otherFile, filepath.Join(platformDir, "s1.json")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if err := saveLanSessionBinding(home, "codex", "s1", validProj); err == nil {
			t.Fatal("save accepted symlinked binding file")
		}
		if _, _, err := readLanSessionBinding(home, "codex", "s1"); err == nil {
			t.Fatal("read accepted symlinked binding file")
		}
		if err := deleteLanSessionBinding(home, "codex", "s1"); err == nil {
			t.Fatal("delete accepted symlinked binding file")
		}
		if _, err := listLanSessionBindingsForProject(home, validProj); err == nil {
			t.Fatal("list accepted symlinked binding file")
		}
	})
}
