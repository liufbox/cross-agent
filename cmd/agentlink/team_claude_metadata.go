package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	teamClaudeMetadataMaxProjects = 512
	teamClaudeMetadataMaxSessions = 128
	teamClaudeMetadataMaxChecks   = 8192
	teamClaudeMetadataMaxBytes    = 16 << 10
	teamClaudeTitleNegCacheTTL    = 30 * time.Second
)

type claudeCustomTitleCacheEntry struct {
	sessionDir  string
	title       string
	fileSize    int64
	fileModNano int64
	hasFile     bool
	ambiguous   bool
	projectsMod int64
	expiresAt   time.Time
}

var (
	claudeCustomTitleCacheMu sync.Mutex
	claudeCustomTitleCache   = make(map[string]claudeCustomTitleCacheEntry)
)

func resetClaudeCustomTitleCache() {
	claudeCustomTitleCacheMu.Lock()
	claudeCustomTitleCache = make(map[string]claudeCustomTitleCacheEntry)
	claudeCustomTitleCacheMu.Unlock()
}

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
	var projectsModNano int64
	if pInfo, err := os.Stat(projectsDir); err == nil {
		projectsModNano = pInfo.ModTime().UnixNano()
	}
	now := time.Now()
	titles := make(map[string]string)
	var uncached []string

	claudeCustomTitleCacheMu.Lock()
	for native := range wanted {
		key := projectsDir + "\x00" + native
		entry, ok := claudeCustomTitleCache[key]
		if !ok {
			uncached = append(uncached, native)
			continue
		}
		if entry.sessionDir == "" {
			if entry.projectsMod == projectsModNano && now.Before(entry.expiresAt) {
				continue
			}
			delete(claudeCustomTitleCache, key)
			uncached = append(uncached, native)
			continue
		}
		if entry.ambiguous {
			if entry.projectsMod == projectsModNano && now.Before(entry.expiresAt) {
				continue
			}
			delete(claudeCustomTitleCache, key)
			uncached = append(uncached, native)
			continue
		}
		claudeCustomTitleCacheMu.Unlock()
		sessionInfo, sErr := os.Lstat(entry.sessionDir)
		if sErr != nil || !sessionInfo.IsDir() || sessionInfo.Mode()&os.ModeSymlink != 0 {
			claudeCustomTitleCacheMu.Lock()
			delete(claudeCustomTitleCache, key)
			uncached = append(uncached, native)
			continue
		}
		metaPath := filepath.Join(entry.sessionDir, "custom-title.json")
		metaInfo, mErr := os.Lstat(metaPath)
		if mErr != nil {
			if os.IsNotExist(mErr) && !entry.hasFile {
				claudeCustomTitleCacheMu.Lock()
				continue
			}
			claudeCustomTitleCacheMu.Lock()
			if os.IsNotExist(mErr) {
				entry.hasFile = false
				entry.title = ""
				entry.fileSize = 0
				entry.fileModNano = 0
				claudeCustomTitleCache[key] = entry
				continue
			}
			delete(claudeCustomTitleCache, key)
			uncached = append(uncached, native)
			continue
		}
		if !metaInfo.Mode().IsRegular() || metaInfo.Mode()&os.ModeSymlink != 0 {
			claudeCustomTitleCacheMu.Lock()
			delete(claudeCustomTitleCache, key)
			uncached = append(uncached, native)
			continue
		}
		if entry.hasFile && entry.fileSize == metaInfo.Size() && entry.fileModNano == metaInfo.ModTime().UnixNano() {
			if entry.title != "" && !teamClaudeMetadataLaunchName.MatchString(entry.title) {
				titles[native] = entry.title
			}
			claudeCustomTitleCacheMu.Lock()
			continue
		}
		newTitle := readTeamClaudeCustomTitleFile(metaPath)
		entry.hasFile = true
		entry.title = newTitle
		entry.fileSize = metaInfo.Size()
		entry.fileModNano = metaInfo.ModTime().UnixNano()
		if newTitle != "" && !teamClaudeMetadataLaunchName.MatchString(newTitle) {
			titles[native] = newTitle
		}
		claudeCustomTitleCacheMu.Lock()
		claudeCustomTitleCache[key] = entry
	}
	claudeCustomTitleCacheMu.Unlock()

	if len(uncached) > 0 {
		projects, ok := readTeamClaudeProjectDirs(projectsDir)
		if !ok || len(projects)*len(uncached) > teamClaudeMetadataMaxChecks {
			if len(titles) == 0 {
				return nil
			}
			return titles
		}
		uncachedSet := make(map[string]struct{}, len(uncached))
		for _, native := range uncached {
			uncachedSet[native] = struct{}{}
		}
		type candidate struct {
			count      int
			sessionDir string
			title      string
			fileSize   int64
			fileMod    int64
			hasFile    bool
		}
		candidates := make(map[string]candidate, len(uncached))
		for _, project := range projects {
			if !project.IsDir() || project.Type()&os.ModeSymlink != 0 {
				continue
			}
			projectPath := filepath.Join(projectsDir, project.Name())
			projectInfo, err := os.Lstat(projectPath)
			if err != nil || !projectInfo.IsDir() || projectInfo.Mode()&os.ModeSymlink != 0 {
				continue
			}
			for native := range uncachedSet {
				sessionPath := filepath.Join(projectPath, native)
				sessionInfo, err := os.Lstat(sessionPath)
				if err != nil || !sessionInfo.IsDir() || sessionInfo.Mode()&os.ModeSymlink != 0 {
					continue
				}
				metadataPath := filepath.Join(sessionPath, "custom-title.json")
				fileInfo, err := os.Lstat(metadataPath)
				if err != nil || !fileInfo.Mode().IsRegular() || fileInfo.Mode()&os.ModeSymlink != 0 {
					entry := candidates[native]
					if entry.count == 0 && entry.sessionDir == "" {
						entry.sessionDir = sessionPath
						candidates[native] = entry
					}
					continue
				}
				entry := candidates[native]
				entry.count++
				if entry.count == 1 {
					entry.sessionDir = sessionPath
					entry.hasFile = true
					entry.fileSize = fileInfo.Size()
					entry.fileMod = fileInfo.ModTime().UnixNano()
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

		claudeCustomTitleCacheMu.Lock()
		for native := range uncachedSet {
			key := projectsDir + "\x00" + native
			entry := candidates[native]
			if entry.count == 1 {
				if entry.title != "" && !teamClaudeMetadataLaunchName.MatchString(entry.title) {
					titles[native] = entry.title
				}
				claudeCustomTitleCache[key] = claudeCustomTitleCacheEntry{
					sessionDir:  entry.sessionDir,
					title:       entry.title,
					fileSize:    entry.fileSize,
					fileModNano: entry.fileMod,
					hasFile:     entry.hasFile,
					projectsMod: projectsModNano,
				}
			} else if entry.count > 1 {
				claudeCustomTitleCache[key] = claudeCustomTitleCacheEntry{
					sessionDir:  entry.sessionDir,
					ambiguous:   true,
					projectsMod: projectsModNano,
					expiresAt:   now.Add(teamClaudeTitleNegCacheTTL),
				}
			} else {
				claudeCustomTitleCache[key] = claudeCustomTitleCacheEntry{
					sessionDir:  entry.sessionDir,
					projectsMod: projectsModNano,
					expiresAt:   now.Add(teamClaudeTitleNegCacheTTL),
				}
			}
		}
		claudeCustomTitleCacheMu.Unlock()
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
