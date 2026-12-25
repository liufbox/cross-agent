package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	teamWorkspaceFileName      = "local-workspaces.json"
	teamWorkspaceMaxBytes      = 1 << 20
	teamClaudeHistoryMaxBytes  = 16 << 10
	teamClaudeHistoryNegTTL    = 5 * time.Minute
)

type claudeHistoryCwdCacheEntry struct {
	cwd         string
	path        string
	projectsMod int64
	expiresAt   time.Time
}

var (
	claudeHistoryCwdCacheMu sync.Mutex
	claudeHistoryCwdCache   = make(map[string]claudeHistoryCwdCacheEntry)
)

var (
	teamClaudeSafeModelToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	teamClaudePermModes      = map[string]bool{
		"acceptEdits": true,
		"auto":        true,
		"manual":      true,
		"dontAsk":     true,
		"plan":        true,
	}
)

type teamWorkspaceConfig struct {
	Projects          map[string]string   `json:"projects,omitempty"`
	Sessions          map[string]string   `json:"sessions,omitempty"`
	ClaudeDefaultArgs []string            `json:"claude_default_args,omitempty"`
	ProjectClaudeArgs map[string][]string `json:"project_claude_args,omitempty"`
}

func newTeamWorkspaceConfig() teamWorkspaceConfig {
	return teamWorkspaceConfig{
		Projects:          map[string]string{},
		Sessions:          map[string]string{},
		ProjectClaudeArgs: map[string][]string{},
	}
}

func cleanOrdinaryLocalDir(path string) (string, bool) {
	if strings.ContainsAny(path, "\"\r\n") {
		return "", false
	}
	for _, r := range path {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", false
	}
	if !filepath.IsAbs(trimmed) {
		return "", false
	}
	cleaned := filepath.Clean(trimmed)
	info, err := os.Lstat(cleaned)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	return cleaned, true
}

func validateClaudeDefaultArgs(args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, nil
	}
	if len(args) > 16 {
		return nil, errors.New("too many default Claude arguments")
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		flag := strings.TrimSpace(args[i])
		if flag == "--dangerously-skip-permissions" {
			return nil, errors.New("--dangerously-skip-permissions is not allowed in default arguments")
		}
		switch flag {
		case "--model":
			if i+1 >= len(args) {
				return nil, errors.New("--model requires a value")
			}
			val := strings.TrimSpace(args[i+1])
			if !teamClaudeSafeModelToken.MatchString(val) {
				return nil, errors.New("invalid --model value")
			}
			out = append(out, "--model", val)
			i++
		case "--permission-mode":
			if i+1 >= len(args) {
				return nil, errors.New("--permission-mode requires a value")
			}
			val := strings.TrimSpace(args[i+1])
			if !teamClaudePermModes[val] {
				return nil, errors.New("invalid --permission-mode value")
			}
			out = append(out, "--permission-mode", val)
			i++
		default:
			return nil, errors.New("only --model and --permission-mode are allowed in default Claude arguments")
		}
	}
	return out, nil
}

func teamWorkspacePath(home string) (string, bool) {
	if home == "" || !filepath.IsAbs(home) {
		return "", false
	}
	return filepath.Join(filepath.Clean(home), teamWorkspaceFileName), true
}

func readTeamWorkspaceConfig(home string) teamWorkspaceConfig {
	cfg := newTeamWorkspaceConfig()
	path, ok := teamWorkspacePath(home)
	if !ok {
		return cfg
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > teamWorkspaceMaxBytes {
		return cfg
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > teamWorkspaceMaxBytes {
		return cfg
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var parsed teamWorkspaceConfig
	if json.Unmarshal(data, &parsed) != nil {
		return cfg
	}
	if parsed.Projects != nil {
		cfg.Projects = parsed.Projects
	}
	if parsed.Sessions != nil {
		cfg.Sessions = parsed.Sessions
	}
	if parsed.ProjectClaudeArgs != nil {
		cfg.ProjectClaudeArgs = parsed.ProjectClaudeArgs
	}
	if valid, err := validateClaudeDefaultArgs(parsed.ClaudeDefaultArgs); err == nil {
		cfg.ClaudeDefaultArgs = valid
	}
	return cfg
}

func updateTeamWorkspaceConfig(home string, fn func(*teamWorkspaceConfig) error) error {
	path, ok := teamWorkspacePath(home)
	if !ok {
		return errors.New("invalid team home directory")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	unlock, err := lockStateFile(path)
	if err != nil {
		return err
	}
	defer unlock()
	cfg := readTeamWorkspaceConfig(home)
	if err := fn(&cfg); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".local-workspaces-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func canonicalProjectRoot(dir string) string {
	cleaned, ok := cleanOrdinaryLocalDir(dir)
	if !ok {
		return ""
	}
	candidate := cleaned
	// Strip internal subtrees (.worktrees, .claude, .local) back to project root.
	vol := filepath.VolumeName(cleaned)
	rest := strings.TrimPrefix(cleaned, vol)
	rest = strings.TrimLeft(rest, `\/`)
	if rest != "" {
		segs := strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' })
		for i, seg := range segs {
			low := strings.ToLower(seg)
			if low == ".worktrees" || low == ".claude" || low == ".local" {
				if i > 0 {
					prefix := vol + string(filepath.Separator) + filepath.Join(segs[:i]...)
					if root, ok := cleanOrdinaryLocalDir(prefix); ok {
						candidate = root
					}
				}
				break
			}
		}
	}
	// Resolve linked git worktrees (.git file pointing to .../.git/worktrees/<name>).
	cur := candidate
	for {
		dotGit := filepath.Join(cur, ".git")
		if info, err := os.Lstat(dotGit); err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 && info.Size() <= 4096 {
			if data, err := os.ReadFile(dotGit); err == nil {
				for _, line := range strings.Split(string(data), "\n") {
					trimmed := strings.TrimSpace(line)
					if len(trimmed) > 7 && strings.EqualFold(trimmed[:7], "gitdir:") {
						gitdir := strings.TrimSpace(trimmed[7:])
						if gitdir != "" && !filepath.IsAbs(gitdir) {
							gitdir = filepath.Join(cur, gitdir)
						}
						gitdir = filepath.Clean(gitdir)
						norm := filepath.ToSlash(gitdir)
						if idx := strings.Index(strings.ToLower(norm), "/.git/worktrees/"); idx > 0 {
							mainRoot := filepath.FromSlash(norm[:idx])
							if root, ok := cleanOrdinaryLocalDir(mainRoot); ok {
								return root
							}
						}
						break
					}
				}
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return candidate
}

func pathHasSegment(dir, segment string) bool {
	vol := filepath.VolumeName(dir)
	rest := strings.TrimLeft(strings.TrimPrefix(dir, vol), `\/`)
	if rest == "" {
		return false
	}
	for _, seg := range strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' }) {
		if strings.EqualFold(seg, segment) {
			return true
		}
	}
	return false
}

func isSubdirOf(parent, child string) bool {
	p, pOK := cleanOrdinaryLocalDir(parent)
	c, cOK := cleanOrdinaryLocalDir(child)
	if !pOK || !cOK {
		return false
	}
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
		c = strings.ToLower(c)
	}
	rel, err := filepath.Rel(p, c)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func isLinkedGitWorktreeRoot(dir string) bool {
	dotGit := filepath.Join(dir, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 4096 {
		return false
	}
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) > 7 && strings.EqualFold(trimmed[:7], "gitdir:") {
			gitdir := strings.TrimSpace(trimmed[7:])
			if gitdir != "" && !filepath.IsAbs(gitdir) {
				gitdir = filepath.Join(dir, gitdir)
			}
			norm := strings.ToLower(filepath.ToSlash(filepath.Clean(gitdir)))
			if strings.Contains(norm, "/.git/worktrees/") {
				return true
			}
			break
		}
	}
	return false
}

func isPollutedSubdir(projDir, dir string) bool {
	if pathHasSegment(dir, ".worktrees") || isLinkedGitWorktreeRoot(dir) {
		return false
	}
	if projDir != "" && isSubdirOf(projDir, dir) {
		return true
	}
	return pathHasSegment(dir, ".claude") || pathHasSegment(dir, ".local")
}

func setClaudeSessionWorkspace(home, projectID, nativeID, dir string) {
	cleaned, ok := cleanOrdinaryLocalDir(dir)
	if !ok {
		return
	}
	projectID = strings.ToLower(strings.TrimSpace(projectID))
	nativeID = strings.ToLower(strings.TrimSpace(nativeID))
	hasProject := uuidPattern.MatchString(projectID)
	hasSession := uuidPattern.MatchString(nativeID)
	if !hasProject && !hasSession {
		return
	}
	_ = updateTeamWorkspaceConfig(home, func(cfg *teamWorkspaceConfig) error {
		if hasProject {
			if cfg.Projects == nil {
				cfg.Projects = map[string]string{}
			}
			if _, existingOK := cleanOrdinaryLocalDir(cfg.Projects[projectID]); !existingOK {
				if root := canonicalProjectRoot(cleaned); root != "" {
					cfg.Projects[projectID] = root
				}
			}
		}
		if hasSession {
			if cfg.Sessions == nil {
				cfg.Sessions = map[string]string{}
			}
			cfg.Sessions[nativeID] = cleaned
		}
		return nil
	})
}

func recordTeamWorkspace(home, projectID, platform, nativeID, dir string) {
	cleaned, ok := cleanOrdinaryLocalDir(dir)
	if !ok {
		return
	}
	projectID = strings.ToLower(strings.TrimSpace(projectID))
	nativeID = strings.ToLower(strings.TrimSpace(nativeID))
	hasProject := uuidPattern.MatchString(projectID)
	hasSession := strings.EqualFold(platform, "claude") && uuidPattern.MatchString(nativeID)
	if !hasProject && !hasSession {
		return
	}
	histCwd := ""
	if hasSession {
		histCwd = readClaudeHistorySessionCwd(nativeID)
	}
	_ = updateTeamWorkspaceConfig(home, func(cfg *teamWorkspaceConfig) error {
		if hasProject {
			if cfg.Projects == nil {
				cfg.Projects = map[string]string{}
			}
			// Never overwrite an already-valid project root from a sub-session or worktree.
			if _, existingOK := cleanOrdinaryLocalDir(cfg.Projects[projectID]); !existingOK {
				if root := canonicalProjectRoot(cleaned); root != "" {
					cfg.Projects[projectID] = root
				}
			}
		}
		if hasSession {
			if cfg.Sessions == nil {
				cfg.Sessions = map[string]string{}
			}
			// Never overwrite an already-valid session root on passive CLI/hook calls;
			// mid-session `cd` into subdirectories must not pollute resume targets.
			if _, existingOK := cleanOrdinaryLocalDir(cfg.Sessions[nativeID]); existingOK {
				return nil
			}
			target := cleaned
			if histCwd != "" {
				target = histCwd
			} else {
				projDir := ""
				if hasProject {
					if pd, pdOK := cleanOrdinaryLocalDir(cfg.Projects[projectID]); pdOK {
						projDir = pd
					}
				}
				if isPollutedSubdir(projDir, target) {
					if projDir != "" && isSubdirOf(projDir, target) {
						target = projDir
					} else if root := canonicalProjectRoot(target); root != "" {
						target = root
					}
				}
			}
			cfg.Sessions[nativeID] = target
		}
		return nil
	})
}

func setProjectWorkspace(home, projectID, dir string) error {
	projectID = strings.ToLower(strings.TrimSpace(projectID))
	if !uuidPattern.MatchString(projectID) {
		return errors.New("invalid project UUID")
	}
	cleaned, ok := cleanOrdinaryLocalDir(dir)
	if !ok {
		return errors.New("directory does not exist or is invalid")
	}
	return updateTeamWorkspaceConfig(home, func(cfg *teamWorkspaceConfig) error {
		if cfg.Projects == nil {
			cfg.Projects = map[string]string{}
		}
		cfg.Projects[projectID] = cleaned
		return nil
	})
}

func setClaudeDefaultArgs(home, projectID string, args []string) error {
	valid, err := validateClaudeDefaultArgs(args)
	if err != nil {
		return err
	}
	projectID = strings.ToLower(strings.TrimSpace(projectID))
	if projectID != "" && !uuidPattern.MatchString(projectID) {
		return errors.New("invalid project UUID")
	}
	return updateTeamWorkspaceConfig(home, func(cfg *teamWorkspaceConfig) error {
		if projectID == "" {
			cfg.ClaudeDefaultArgs = valid
			return nil
		}
		if cfg.ProjectClaudeArgs == nil {
			cfg.ProjectClaudeArgs = map[string][]string{}
		}
		if len(valid) == 0 {
			delete(cfg.ProjectClaudeArgs, projectID)
		} else {
			cfg.ProjectClaudeArgs[projectID] = valid
		}
		return nil
	})
}

func effectiveClaudeDefaultArgs(cfg teamWorkspaceConfig, projectID string) []string {
	projectID = strings.ToLower(strings.TrimSpace(projectID))
	if projectID != "" {
		if args, ok := cfg.ProjectClaudeArgs[projectID]; ok && len(args) > 0 {
			if valid, err := validateClaudeDefaultArgs(args); err == nil {
				return valid
			}
		}
	}
	if valid, err := validateClaudeDefaultArgs(cfg.ClaudeDefaultArgs); err == nil {
		return valid
	}
	return nil
}

// readClaudeHistorySessionCwd reads only the leading metadata bytes of a legacy
// Claude project transcript to recover its recorded cwd. It never returns or
// stores message text.
func readClaudeHistorySessionCwd(nativeUUID string) string {
	nativeUUID = strings.ToLower(strings.TrimSpace(nativeUUID))
	if !uuidPattern.MatchString(nativeUUID) {
		return ""
	}
	projectsDir, ok := teamClaudeProjectsDir()
	if !ok {
		return ""
	}
	var projectsModNano int64
	if pInfo, err := os.Stat(projectsDir); err == nil {
		projectsModNano = pInfo.ModTime().UnixNano()
	}
	now := time.Now()
	cacheKey := projectsDir + "\x00" + nativeUUID
	claudeHistoryCwdCacheMu.Lock()
	if entry, hit := claudeHistoryCwdCache[cacheKey]; hit {
		claudeHistoryCwdCacheMu.Unlock()
		if entry.cwd != "" && entry.path != "" {
			if info, err := os.Lstat(entry.path); err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
				return entry.cwd
			}
			claudeHistoryCwdCacheMu.Lock()
			delete(claudeHistoryCwdCache, cacheKey)
			claudeHistoryCwdCacheMu.Unlock()
		} else if entry.projectsMod == projectsModNano && now.Before(entry.expiresAt) {
			return ""
		}
	} else {
		claudeHistoryCwdCacheMu.Unlock()
	}
	projects, ok := readTeamClaudeProjectDirs(projectsDir)
	if !ok {
		return ""
	}
	target := nativeUUID + ".jsonl"
	found := ""
	foundPath := ""
	for _, project := range projects {
		if !project.IsDir() || project.Type()&os.ModeSymlink != 0 {
			continue
		}
		candidate := filepath.Join(projectsDir, project.Name(), target)
		info, err := os.Lstat(candidate)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		cwd := readCwdFromJSONLHeader(candidate)
		if cwd == "" {
			continue
		}
		if found != "" && !strings.EqualFold(found, cwd) {
			claudeHistoryCwdCacheMu.Lock()
			claudeHistoryCwdCache[cacheKey] = claudeHistoryCwdCacheEntry{
				projectsMod: projectsModNano,
				expiresAt:   now.Add(teamClaudeHistoryNegTTL),
			}
			claudeHistoryCwdCacheMu.Unlock()
			return ""
		}
		found = cwd
		foundPath = candidate
	}
	claudeHistoryCwdCacheMu.Lock()
	claudeHistoryCwdCache[cacheKey] = claudeHistoryCwdCacheEntry{
		cwd:         found,
		path:        foundPath,
		projectsMod: projectsModNano,
		expiresAt:   now.Add(teamClaudeHistoryNegTTL),
	}
	claudeHistoryCwdCacheMu.Unlock()
	return found
}

func readCwdFromJSONLHeader(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, teamClaudeHistoryMaxBytes))
	if err != nil || len(data) == 0 {
		return ""
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 4096), teamClaudeHistoryMaxBytes)
	for lines := 0; lines < 12 && scanner.Scan(); lines++ {
		var header struct {
			Cwd string `json:"cwd"`
		}
		if json.Unmarshal(scanner.Bytes(), &header) != nil {
			continue
		}
		if cleaned, ok := cleanOrdinaryLocalDir(header.Cwd); ok {
			return cleaned
		}
	}
	return ""
}

func resolveClaudeSessionDir(home, projectID, nativeUUID string) (string, string) {
	return resolveClaudeSessionDirWithConfig(home, projectID, nativeUUID, readTeamWorkspaceConfig(home))
}

func resolveClaudeSessionDirWithConfig(home, projectID, nativeUUID string, cfg teamWorkspaceConfig) (string, string) {
	projectID = strings.ToLower(strings.TrimSpace(projectID))
	nativeUUID = strings.ToLower(strings.TrimSpace(nativeUUID))
	projDir := ""
	projOK := false
	if projectID != "" {
		projDir, projOK = cleanOrdinaryLocalDir(cfg.Projects[projectID])
	}
	if nativeUUID != "" {
		if sessDir, ok := cleanOrdinaryLocalDir(cfg.Sessions[nativeUUID]); ok && projOK && strings.EqualFold(sessDir, projDir) {
			return sessDir, "session"
		}
		if histCwd := readClaudeHistorySessionCwd(nativeUUID); histCwd != "" {
			if sessDir, ok := cleanOrdinaryLocalDir(cfg.Sessions[nativeUUID]); ok && strings.EqualFold(sessDir, histCwd) {
				return sessDir, "session"
			}
			setClaudeSessionWorkspace(home, "", nativeUUID, histCwd)
			return histCwd, "claude_history"
		}
		if sessDir, ok := cleanOrdinaryLocalDir(cfg.Sessions[nativeUUID]); ok {
			if projOK && isPollutedSubdir(projDir, sessDir) && isSubdirOf(projDir, sessDir) {
				return projDir, "project"
			}
			return sessDir, "session"
		}
	}
	if projOK {
		return projDir, "project"
	}
	if nativeUUID != "" {
		local := teamDashboardInspectClaude(nativeUUID)
		if cleaned, ok := cleanOrdinaryLocalDir(local.Cwd); ok {
			target := cleaned
			if projOK && isPollutedSubdir(projDir, target) && isSubdirOf(projDir, target) {
				target = projDir
			} else if !projOK && isPollutedSubdir("", target) {
				if root := canonicalProjectRoot(target); root != "" {
					target = root
				}
			}
			recordTeamWorkspace(home, projectID, "claude", nativeUUID, target)
			return target, "claude_running"
		}
	}
	return "", ""
}

func resolveProjectDefaultDir(home, projectID string, claudeNativeIDs []string) (string, string) {
	return resolveProjectDefaultDirWithConfig(home, projectID, claudeNativeIDs, readTeamWorkspaceConfig(home))
}

func resolveProjectDefaultDirWithConfig(home, projectID string, claudeNativeIDs []string, cfg teamWorkspaceConfig) (string, string) {
	projectID = strings.ToLower(strings.TrimSpace(projectID))
	if projectID != "" {
		if cleaned, ok := cleanOrdinaryLocalDir(cfg.Projects[projectID]); ok {
			return cleaned, "project"
		}
	}
	counts := map[string]int{}
	canonical := map[string]string{}
	for _, rawID := range claudeNativeIDs {
		nativeID := strings.ToLower(strings.TrimSpace(rawID))
		if !uuidPattern.MatchString(nativeID) {
			continue
		}
		dir := ""
		if cleaned, ok := cleanOrdinaryLocalDir(cfg.Sessions[nativeID]); ok {
			dir = cleaned
		} else if local := teamDashboardInspectClaude(nativeID); local.Cwd != "" {
			if cleaned, ok := cleanOrdinaryLocalDir(local.Cwd); ok {
				dir = cleaned
			}
		} else if cwd := readClaudeHistorySessionCwd(nativeID); cwd != "" {
			dir = cwd
		}
		if dir != "" {
			if root := canonicalProjectRoot(dir); root != "" {
				dir = root
			}
			key := strings.ToLower(dir)
			counts[key]++
			canonical[key] = dir
		}
	}
	if len(counts) == 0 {
		return "", ""
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	best := canonical[keys[0]]
	if projectID != "" {
		recordTeamWorkspace(home, projectID, "", "", best)
	}
	return best, "backfilled"
}
