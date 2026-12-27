package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestReadTeamClaudeCustomTitles(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	projects := filepath.Join(root, "projects")
	if err := os.MkdirAll(projects, 0700); err != nil {
		t.Fatal(err)
	}
	id := "12345678-1234-4234-8234-123456789abc"
	for i := 0; i < 63; i++ {
		project := filepath.Join(projects, fmt.Sprintf("project-%02d", i))
		if err := os.Mkdir(project, 0700); err != nil {
			t.Fatal(err)
		}
	}
	metadataDir := filepath.Join(projects, "project-42", id)
	if err := os.MkdirAll(metadataDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metadataDir, "custom-title.json"), []byte(`{"customTitle":"真实标题","by":"user","at":1797206400000}`), 0600); err != nil {
		t.Fatal(err)
	}
	wanted := map[string]struct{}{id: {}}
	if got := readTeamClaudeCustomTitles(wanted); got[id] != "真实标题" || len(got) != 1 {
		t.Fatalf("titles = %#v", got)
	}
}

func TestReadTeamClaudeCustomTitlesRejectsMissingFakeAndUntrustedMetadata(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	projects := filepath.Join(root, "projects")
	if err := os.MkdirAll(projects, 0700); err != nil {
		t.Fatal(err)
	}
	ids := []string{
		"12345678-1234-4234-8234-123456789abc",
		"12345678-1234-4234-8234-123456789abd",
		"12345678-1234-4234-8234-123456789abe",
	}
	for i, data := range []string{
		`{"customTitle":"ignored","by":"user"}`,
		`{"customTitle":"agent-generated","by":"agent"}`,
		`{"customTitle":"trailing","by":"user"} {}`,
	} {
		path := filepath.Join(projects, "project", ids[i])
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if err := os.WriteFile(filepath.Join(path, "custom-title.json"), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	got := readTeamClaudeCustomTitles(map[string]struct{}{ids[0]: {}, ids[1]: {}, ids[2]: {}})
	if len(got) != 0 {
		t.Fatalf("untrusted titles = %#v", got)
	}
}

func TestReadTeamClaudeCustomTitlesRejectsConflictsAndLaunchNames(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	projects := filepath.Join(root, "projects")
	if err := os.MkdirAll(projects, 0700); err != nil {
		t.Fatal(err)
	}
	id := "12345678-1234-4234-8234-123456789abc"
	for project, title := range map[string]string{"one": "first", "two": "second"} {
		path := filepath.Join(projects, project, id)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		data := `{"customTitle":"` + title + `","by":"user"}`
		if err := os.WriteFile(filepath.Join(path, "custom-title.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got := readTeamClaudeCustomTitles(map[string]struct{}{id: {}}); len(got) != 0 {
		t.Fatalf("conflicting title was accepted: %#v", got)
	}
	path := filepath.Join(projects, "one", id, "custom-title.json")
	if err := os.WriteFile(path, []byte(`{"customTitle":"al-123456781234","by":"user"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(projects, "two", id, "custom-title.json")); err != nil {
		t.Fatal(err)
	}
	if got := readTeamClaudeCustomTitles(map[string]struct{}{id: {}}); len(got) != 0 {
		t.Fatalf("launch name was accepted as a human title: %#v", got)
	}
}

func TestReadTeamClaudeCustomTitlesBoundsProjectProbeAndRejectsRelativeConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	projects := filepath.Join(root, "projects")
	if err := os.MkdirAll(projects, 0700); err != nil {
		t.Fatal(err)
	}
	id := "12345678-1234-4234-8234-123456789abc"
	for i := 0; i <= teamClaudeMetadataMaxProjects; i++ {
		if err := os.Mkdir(filepath.Join(projects, fmt.Sprintf("project-%04d", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if got := readTeamClaudeCustomTitles(map[string]struct{}{id: {}}); len(got) != 0 {
		t.Fatalf("partial lookup returned titles after project cap: %#v", got)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "relative-config")
	if got := readTeamClaudeCustomTitles(map[string]struct{}{id: {}}); len(got) != 0 {
		t.Fatalf("relative config path returned titles: %#v", got)
	}
}

func TestReadTeamClaudeCustomTitlesRejectsSessionPathRedirect(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	projects := filepath.Join(root, "projects")
	if err := os.MkdirAll(projects, 0700); err != nil {
		t.Fatal(err)
	}
	id := "12345678-1234-4234-8234-123456789abc"
	external := filepath.Join(t.TempDir(), id)
	if err := os.MkdirAll(external, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(external, "custom-title.json"), []byte(`{"customTitle":"redirect","by":"user"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(projects, "project"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(projects, "project", id)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if got := readTeamClaudeCustomTitles(map[string]struct{}{id: {}}); len(got) != 0 {
		t.Fatalf("redirected session path returned a title: %#v", got)
	}
}

func TestTeamClaudeProjectsDirAllowsConfiguredProjectsJunction(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	target := filepath.Join(t.TempDir(), "actual-projects")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "projects")); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	got, ok := teamClaudeProjectsDir()
	want := target
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		want = resolved
	}
	if !ok || filepath.Clean(got) != filepath.Clean(want) {
		t.Fatalf("projects dir = %q ok=%v, want %q", got, ok, want)
	}
}
