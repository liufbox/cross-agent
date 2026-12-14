package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	teamClaudeMetadataMaxProjects = 512
	teamClaudeMetadataMaxSessions = 128
	teamClaudeMetadataMaxChecks   = 8192
	teamClaudeMetadataMaxBytes    = 16 << 10
)

var teamClaudeMetadataLaunchName = regexp.MustCompile(`(?i)^al-[0-9a-f]{12}$`)

// readTeamClaudeCustomTitles reads only Claude's per-session custom-title.json
// metadata. It deliberately does not inspect session transcripts or indexes.
func readTeamClaudeCustomTitles(wanted map[string]struct{}) map[string]string {
	if len(wanted) == 0 || len(wanted) > teamClaudeMetadataMaxSessions {
		return nil
	}
	for native := range wanted {
		if !teamTitleUUID.MatchString(native) || native != strings.ToLower(native) {
			return nil
		}
	}

	projectsDir, ok := teamClaudeProjectsDir()
	if !ok {
		return nil
	}
	projects, ok := readTeamClaudeProjectDirs(projectsDir)
	if !ok || len(projects)*len(wanted) > teamClaudeMetadataMaxChecks {
		return nil
	}

	type candidate struct {
		count int
		title string
	}
	candidates := make(map[string]candidate, len(wanted))
	for _, project := range projects {
		if !project.IsDir() || project.Type()&os.ModeSymlink != 0 {
			continue
		}
		projectPath := filepath.Join(projectsDir, project.Name())
		projectInfo, err := os.Lstat(projectPath)
		if err != nil || !projectInfo.IsDir() || projectInfo.Mode()&os.ModeSymlink != 0 {
			continue
		}
		for native := range wanted {
			sessionPath := filepath.Join(projectPath, native)
			sessionInfo, err := os.Lstat(sessionPath)
			if err != nil || !sessionInfo.IsDir() || sessionInfo.Mode()&os.ModeSymlink != 0 {
				continue
			}
			metadataPath := filepath.Join(sessionPath, "custom-title.json")
			fileInfo, err := os.Lstat(metadataPath)
			if err != nil || !fileInfo.Mode().IsRegular() || fileInfo.Mode()&os.ModeSymlink != 0 {
				continue
			}
			entry := candidates[native]
			entry.count++
			if entry.count == 1 {
				entry.title = readTeamClaudeCustomTitleFile(metadataPath)
				projectAfter, projectErr := os.Lstat(projectPath)
				sessionAfter, sessionErr := os.Lstat(sessionPath)
				if projectErr != nil || sessionErr != nil || !os.SameFile(projectInfo, projectAfter) || !os.SameFile(sessionInfo, sessionAfter) {
					entry.title = ""
				}
			}
			candidates[native] = entry
		}
	}

	titles := make(map[string]string)
	for native, entry := range candidates {
		if entry.count == 1 && entry.title != "" && !teamClaudeMetadataLaunchName.MatchString(entry.title) {
			titles[native] = entry.title
		}
	}
	if len(titles) == 0 {
		return nil
	}
	return titles
}

func readTeamClaudeProjectDirs(path string) ([]os.DirEntry, bool) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer dir.Close()
	entries, err := dir.ReadDir(teamClaudeMetadataMaxProjects + 1)
	if err != nil && err != io.EOF {
		return nil, false
	}
	if len(entries) > teamClaudeMetadataMaxProjects {
		return nil, false
	}
	return entries, true
}

// The configured Claude root and its projects directory may be user-managed
// directory junctions. Resolve those two roots once, then reject reparse points
// below projects so per-session paths cannot redirect elsewhere.
func teamClaudeProjectsDir() (string, bool) {
	root := os.Getenv("CLAUDE_CONFIG_DIR")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		root = filepath.Join(home, ".claude")
	}
	if !filepath.IsAbs(root) {
		return "", false
	}
	resolvedRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return "", false
	}
	rootInfo, err := os.Stat(resolvedRoot)
	if err != nil || !rootInfo.IsDir() {
		return "", false
	}
	resolvedProjects, err := filepath.EvalSymlinks(filepath.Join(resolvedRoot, "projects"))
	if err != nil {
		return "", false
	}
	projectsInfo, err := os.Stat(resolvedProjects)
	if err != nil || !projectsInfo.IsDir() {
		return "", false
	}
	return resolvedProjects, true
}

func readTeamClaudeCustomTitleFile(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > teamClaudeMetadataMaxBytes {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	openedInfo, err := f.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) || openedInfo.Size() > teamClaudeMetadataMaxBytes {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, teamClaudeMetadataMaxBytes+1))
	if err != nil || len(data) > teamClaudeMetadataMaxBytes {
		return ""
	}
	var metadata struct {
		CustomTitle string          `json:"customTitle"`
		By          string          `json:"by"`
		At          json.RawMessage `json:"at,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if decoder.Decode(&metadata) != nil || decoder.Decode(new(any)) != io.EOF || metadata.By != "user" || metadata.CustomTitle == "" {
		return ""
	}
	finalInfo, err := os.Lstat(path)
	if err != nil || !finalInfo.Mode().IsRegular() || finalInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(openedInfo, finalInfo) {
		return ""
	}
	return metadata.CustomTitle
}
