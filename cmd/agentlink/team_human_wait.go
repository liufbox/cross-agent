package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	humanWaitTailMaxBytes int64 = 256 * 1024
	humanWaitMaxAge             = 24 * time.Hour
	humanWaitCacheTTL           = 5 * time.Minute
	humanWaitNegCacheTTL        = 5 * time.Minute
	logBytesHitCacheTTL         = 60 * time.Second
	logBytesMissCacheTTL        = 5 * time.Minute
)

type memberHumanWaitState struct {
	Waiting bool
	Kind    string // "ask_user_question" | "exit_plan_mode" | "request_user_input" | "ask_question"
	Since   int64  // Unix seconds (0 if unavailable)
}

var (
	teamDashboardInspectHumanWait = inspectMemberHumanWait
	teamDashboardInspectLogBytes  = inspectMemberLogBytes
	sessionLogBytesCacheMu        sync.Mutex
	sessionLogBytesCache          = make(map[string]sessionLogBytesCacheEntry)
)

type sessionLogBytesCacheEntry struct {
	path      string
	size      int64
	expiresAt time.Time
}

func resetSessionLogBytesCache() {
	sessionLogBytesCacheMu.Lock()
	sessionLogBytesCache = make(map[string]sessionLogBytesCacheEntry)
	sessionLogBytesCacheMu.Unlock()
}

// inspectMemberLogBytes returns the byte size of a member's local session log
// using os.Lstat only (rejecting symlinks, zero file content reads). To protect
// the dashboard's 3s control budget, cold misses on stopped sessions are skipped.
func inspectMemberLogBytes(platform, native string, isActive bool, now time.Time) (int64, bool) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	native = strings.ToLower(strings.TrimSpace(native))
	if native == "" || (!teamRefPattern.MatchString(native) && !teamTitleUUID.MatchString(native)) {
		return 0, false
	}
	if now.IsZero() {
		now = time.Now()
	}
	cacheKey := platform + "\x00" + native
	sessionLogBytesCacheMu.Lock()
	entry, cached := sessionLogBytesCache[cacheKey]
	sessionLogBytesCacheMu.Unlock()
	if cached && now.Before(entry.expiresAt) {
		if entry.path == "" {
			return 0, false
		}
		info, err := os.Lstat(entry.path)
		if err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return info.Size(), true
		}
	}
	if !isActive && (!cached || entry.path == "") {
		return 0, false
	}
	var path string
	switch platform {
	case "claude":
		path = resolveClaudeHumanWaitPath(native, now)
	case "codex":
		path = resolveCodexHumanWaitPath(native, now)
	case "antigravity":
		path = resolveAGYHumanWaitPath(native)
	default:
		return 0, false
	}
	if path == "" {
		sessionLogBytesCacheMu.Lock()
		sessionLogBytesCache[cacheKey] = sessionLogBytesCacheEntry{expiresAt: now.Add(logBytesMissCacheTTL)}
		sessionLogBytesCacheMu.Unlock()
		return 0, false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		sessionLogBytesCacheMu.Lock()
		sessionLogBytesCache[cacheKey] = sessionLogBytesCacheEntry{expiresAt: now.Add(logBytesMissCacheTTL)}
		sessionLogBytesCacheMu.Unlock()
		return 0, false
	}
	size := info.Size()
	sessionLogBytesCacheMu.Lock()
	sessionLogBytesCache[cacheKey] = sessionLogBytesCacheEntry{path: path, size: size, expiresAt: now.Add(logBytesHitCacheTTL)}
	sessionLogBytesCacheMu.Unlock()
	return size, true
}

type humanWaitPathCacheEntry struct {
	path      string
	expiresAt time.Time
}

type humanWaitResultCacheEntry struct {
	size        int64
	modTimeNano int64
	claudeAlive bool
	state       memberHumanWaitState
}

type codexSessionsIndexCacheEntry struct {
	sessionsDir string
	expiresAt   time.Time
	files       []string
}

var (
	humanWaitCacheMu           sync.Mutex
	humanWaitCache             = make(map[string]humanWaitPathCacheEntry)
	humanWaitResultCacheMu     sync.Mutex
	humanWaitResultCache       = make(map[string]humanWaitResultCacheEntry)
	codexSessionsIndexCacheMu  sync.Mutex
	codexSessionsIndexCache    codexSessionsIndexCacheEntry
)

func resetHumanWaitResultCache() {
	humanWaitResultCacheMu.Lock()
	humanWaitResultCache = make(map[string]humanWaitResultCacheEntry)
	humanWaitResultCacheMu.Unlock()
}

func resetHumanWaitCache() {
	humanWaitCacheMu.Lock()
	humanWaitCache = make(map[string]humanWaitPathCacheEntry)
	humanWaitCacheMu.Unlock()
	codexSessionsIndexCacheMu.Lock()
	codexSessionsIndexCache = codexSessionsIndexCacheEntry{}
	codexSessionsIndexCacheMu.Unlock()
	resetHumanWaitResultCache()
}

func listCodexSessionsBounded(sessionsDir string, now time.Time) []string {
	codexSessionsIndexCacheMu.Lock()
	if codexSessionsIndexCache.sessionsDir == sessionsDir && now.Before(codexSessionsIndexCache.expiresAt) {
		files := codexSessionsIndexCache.files
		codexSessionsIndexCacheMu.Unlock()
		return files
	}
	codexSessionsIndexCacheMu.Unlock()

	var files []string
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > 4 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			full := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				walk(full, depth+1)
				continue
			}
			if strings.HasSuffix(strings.ToLower(entry.Name()), ".jsonl") && isRegularNonSymlink(full) {
				files = append(files, full)
			}
		}
	}
	walk(sessionsDir, 0)

	codexSessionsIndexCacheMu.Lock()
	codexSessionsIndexCache = codexSessionsIndexCacheEntry{
		sessionsDir: sessionsDir,
		expiresAt:   now.Add(humanWaitCacheTTL),
		files:       files,
	}
	codexSessionsIndexCacheMu.Unlock()
	return files
}

func getHumanWaitResultCache(path string, size, modTimeNano int64, claudeAlive bool) (memberHumanWaitState, bool) {
	humanWaitResultCacheMu.Lock()
	entry, ok := humanWaitResultCache[path]
	humanWaitResultCacheMu.Unlock()
	if !ok || entry.size != size || entry.modTimeNano != modTimeNano || entry.claudeAlive != claudeAlive {
		return memberHumanWaitState{}, false
	}
	return entry.state, true
}

func setHumanWaitResultCache(path string, size, modTimeNano int64, claudeAlive bool, state memberHumanWaitState) {
	humanWaitResultCacheMu.Lock()
	humanWaitResultCache[path] = humanWaitResultCacheEntry{
		size:        size,
		modTimeNano: modTimeNano,
		claudeAlive: claudeAlive,
		state:       state,
	}
	humanWaitResultCacheMu.Unlock()
}

func getHumanWaitCache(key string, now time.Time) (path string, hit bool) {
	humanWaitCacheMu.Lock()
	entry, ok := humanWaitCache[key]
	if !ok {
		humanWaitCacheMu.Unlock()
		return "", false
	}
	if !now.Before(entry.expiresAt) {
		delete(humanWaitCache, key)
		humanWaitCacheMu.Unlock()
		return "", false
	}
	humanWaitCacheMu.Unlock()
	if entry.path == "" {
		return "", true
	}
	if !isRegularNonSymlink(entry.path) {
		humanWaitCacheMu.Lock()
		delete(humanWaitCache, key)
		humanWaitCacheMu.Unlock()
		return "", false
	}
	return entry.path, true
}

func setHumanWaitCache(key, path string, now time.Time) {
	ttl := humanWaitCacheTTL
	if path == "" {
		ttl = humanWaitNegCacheTTL
	}
	humanWaitCacheMu.Lock()
	humanWaitCache[key] = humanWaitPathCacheEntry{
		path:      path,
		expiresAt: now.Add(ttl),
	}
	humanWaitCacheMu.Unlock()
}

func isRegularNonSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0
}

// inspectMemberHumanWait checks the bounded tail of a member's local session
// transcript to detect whether the agent is currently blocked waiting for human
// input. It returns only a whitelisted Kind enum and Unix timestamp; no message
// body, question text, or secret content is ever stored or returned.
func inspectMemberHumanWait(platform, native string, claudeAlive bool, now time.Time) memberHumanWaitState {
	platform = strings.ToLower(strings.TrimSpace(platform))
	native = strings.ToLower(strings.TrimSpace(native))
	if native == "" || (!teamRefPattern.MatchString(native) && !teamTitleUUID.MatchString(native)) {
		return memberHumanWaitState{}
	}
	if now.IsZero() {
		now = time.Now()
	}

	switch platform {
	case "claude":
		if !claudeAlive {
			return memberHumanWaitState{}
		}
		path := resolveClaudeHumanWaitPath(native, now)
		if path == "" {
			return memberHumanWaitState{}
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return memberHumanWaitState{}
		}
		modNano := info.ModTime().UnixNano()
		if cached, ok := getHumanWaitResultCache(path, info.Size(), modNano, claudeAlive); ok {
			return cached
		}
		lines, modTime, err := readFileTailLines(path, humanWaitTailMaxBytes)
		if err != nil {
			return memberHumanWaitState{}
		}
		state := inspectClaudeHumanWait(lines, modTime, claudeAlive)
		setHumanWaitResultCache(path, info.Size(), modNano, claudeAlive, state)
		return state

	case "codex":
		path := resolveCodexHumanWaitPath(native, now)
		if path == "" {
			return memberHumanWaitState{}
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || now.Sub(info.ModTime()) > humanWaitMaxAge {
			return memberHumanWaitState{}
		}
		modNano := info.ModTime().UnixNano()
		if cached, ok := getHumanWaitResultCache(path, info.Size(), modNano, false); ok {
			return cached
		}
		lines, modTime, err := readFileTailLines(path, humanWaitTailMaxBytes)
		if err != nil {
			return memberHumanWaitState{}
		}
		state := inspectCodexHumanWait(lines, modTime, now)
		setHumanWaitResultCache(path, info.Size(), modNano, false, state)
		return state

	case "antigravity":
		path := resolveAGYHumanWaitPath(native)
		if path == "" {
			return memberHumanWaitState{}
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || now.Sub(info.ModTime()) > humanWaitMaxAge {
			return memberHumanWaitState{}
		}
		modNano := info.ModTime().UnixNano()
		if cached, ok := getHumanWaitResultCache(path, info.Size(), modNano, false); ok {
			return cached
		}
		lines, modTime, err := readFileTailLines(path, humanWaitTailMaxBytes)
		if err != nil {
			return memberHumanWaitState{}
		}
		state := inspectAGYHumanWait(lines, modTime, now)
		setHumanWaitResultCache(path, info.Size(), modNano, false, state)
		return state

	default:
		return memberHumanWaitState{}
	}
}

func resolveClaudeHumanWaitPath(native string, now time.Time) string {
	root := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if root == "" {
		uh, err := os.UserHomeDir()
		if err != nil || uh == "" {
			return ""
		}
		root = filepath.Join(uh, ".claude")
	}
	if !filepath.IsAbs(root) {
		return ""
	}
	cacheKey := "claude\x00" + root + "\x00" + native
	if path, hit := getHumanWaitCache(cacheKey, now); hit {
		return path
	}
	projectsDir := filepath.Join(root, "projects")
	entries, err := os.ReadDir(projectsDir)
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			candidate := filepath.Join(projectsDir, entry.Name(), native+".jsonl")
			if isRegularNonSymlink(candidate) {
				setHumanWaitCache(cacheKey, candidate, now)
				return candidate
			}
		}
	}
	setHumanWaitCache(cacheKey, "", now)
	return ""
}

func resolveCodexHumanWaitPath(native string, now time.Time) string {
	root := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if root == "" {
		uh, err := os.UserHomeDir()
		if err != nil || uh == "" {
			return ""
		}
		root = filepath.Join(uh, ".codex")
	}
	if !filepath.IsAbs(root) {
		return ""
	}
	cacheKey := "codex\x00" + root + "\x00" + native
	if path, hit := getHumanWaitCache(cacheKey, now); hit {
		return path
	}
	sessionsDir := filepath.Join(root, "sessions")
	for _, day := range []time.Time{now, now.Add(-24 * time.Hour)} {
		dayDir := filepath.Join(sessionsDir, day.Format("2006"), day.Format("01"), day.Format("02"))
		entries, err := os.ReadDir(dayDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			lower := strings.ToLower(entry.Name())
			if strings.HasSuffix(lower, ".jsonl") && strings.Contains(lower, native) {
				candidate := filepath.Join(dayDir, entry.Name())
				if isRegularNonSymlink(candidate) {
					setHumanWaitCache(cacheKey, candidate, now)
					return candidate
				}
			}
		}
	}
	for _, candidate := range listCodexSessionsBounded(sessionsDir, now) {
		if strings.Contains(strings.ToLower(filepath.Base(candidate)), native) && isRegularNonSymlink(candidate) {
			setHumanWaitCache(cacheKey, candidate, now)
			return candidate
		}
	}
	setHumanWaitCache(cacheKey, "", now)
	return ""
}

func resolveAGYHumanWaitPath(native string) string {
	brainDir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_BRAIN_DIR"))
	if brainDir == "" {
		uh, err := os.UserHomeDir()
		if err != nil || uh == "" {
			return ""
		}
		brainDir = filepath.Join(uh, ".gemini", "antigravity", "brain")
	}
	if !filepath.IsAbs(brainDir) {
		return ""
	}
	candidate := filepath.Join(brainDir, native, ".system_generated", "logs", "transcript.jsonl")
	if !isRegularNonSymlink(candidate) {
		return ""
	}
	return candidate
}

// readFileTailLines reads up to the trailing maxBytes of a regular non-symlink
// file without failing on oversized single lines. When the file exceeds
// maxBytes, the first partial line up to the first '\n' is discarded.
func readFileTailLines(path string, maxBytes int64) ([][]byte, time.Time, error) {
	if path == "" || maxBytes <= 0 {
		return nil, time.Time{}, errors.New("invalid tail read parameters")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, time.Time{}, errors.New("path is not a regular non-symlink file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	openedInfo, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return nil, time.Time{}, errors.New("file changed during open")
	}
	size := openedInfo.Size()
	discardFirst := false
	if size > maxBytes {
		if _, err := f.Seek(size-maxBytes, io.SeekStart); err != nil {
			return nil, time.Time{}, err
		}
		discardFirst = true
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, time.Time{}, err
	}
	if discardFirst {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			return nil, openedInfo.ModTime(), nil
		}
		data = data[idx+1:]
	}
	rawLines := bytes.Split(data, []byte{'\n'})
	lines := make([][]byte, 0, len(rawLines))
	for _, line := range rawLines {
		line = bytes.TrimRight(line, "\r")
		if len(line) == 0 {
			continue
		}
		lines = append(lines, line)
	}
	return lines, openedInfo.ModTime(), nil
}

type pendingHumanWaitItem struct {
	id    string
	kind  string
	since int64
}

type pendingHumanWaitList struct {
	items []pendingHumanWaitItem
}

func (p *pendingHumanWaitList) set(id, kind string, since int64) {
	if id == "" {
		id = "__anon__"
	}
	for i := range p.items {
		if p.items[i].id == id {
			item := pendingHumanWaitItem{id: id, kind: kind, since: since}
			copy(p.items[i:], p.items[i+1:])
			p.items[len(p.items)-1] = item
			return
		}
	}
	p.items = append(p.items, pendingHumanWaitItem{id: id, kind: kind, since: since})
}

func (p *pendingHumanWaitList) remove(id string) {
	if id == "" {
		return
	}
	for i := range p.items {
		if p.items[i].id == id {
			p.items = append(p.items[:i], p.items[i+1:]...)
			return
		}
	}
}

func (p *pendingHumanWaitList) clear() {
	p.items = p.items[:0]
}

func (p *pendingHumanWaitList) latest() memberHumanWaitState {
	if len(p.items) == 0 {
		return memberHumanWaitState{}
	}
	last := p.items[len(p.items)-1]
	return memberHumanWaitState{
		Waiting: true,
		Kind:    last.kind,
		Since:   last.since,
	}
}

func parseHumanWaitTime(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		if u := t.Unix(); u > 0 {
			return u
		}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		if u := t.Unix(); u > 0 {
			return u
		}
	}
	return 0
}

func humanWaitFallbackSince(modTime time.Time) int64 {
	if modTime.IsZero() {
		return 0
	}
	if u := modTime.Unix(); u > 0 {
		return u
	}
	return 0
}

func inspectClaudeHumanWait(lines [][]byte, modTime time.Time, claudeAlive bool) memberHumanWaitState {
	if !claudeAlive {
		return memberHumanWaitState{}
	}
	var pending pendingHumanWaitList
	fallbackSince := humanWaitFallbackSince(modTime)
	for _, line := range lines {
		var rec struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				StopReason string          `json:"stop_reason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		switch rec.Type {
		case "assistant":
			addedHumanWait := false
			content := bytes.TrimSpace(rec.Message.Content)
			if len(content) > 0 && content[0] == '[' {
				var blocks []struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Name string `json:"name"`
				}
				if json.Unmarshal(content, &blocks) == nil {
					since := parseHumanWaitTime(rec.Timestamp)
					if since == 0 {
						since = fallbackSince
					}
					for _, block := range blocks {
						if block.Type != "tool_use" {
							continue
						}
						switch block.Name {
						case "AskUserQuestion":
							pending.set(block.ID, "ask_user_question", since)
							addedHumanWait = true
						case "ExitPlanMode":
							pending.set(block.ID, "exit_plan_mode", since)
							addedHumanWait = true
						}
					}
				}
			}
			if !addedHumanWait && rec.Message.StopReason == "end_turn" {
				pending.clear()
			}
		case "user":
			content := bytes.TrimSpace(rec.Message.Content)
			if len(content) == 0 {
				continue
			}
			if content[0] == '"' {
				pending.clear()
				continue
			}
			if content[0] == '[' {
				var blocks []struct {
					Type      string `json:"type"`
					ToolUseID string `json:"tool_use_id"`
				}
				if json.Unmarshal(content, &blocks) != nil {
					continue
				}
				hasNonToolResult := false
				for _, block := range blocks {
					if block.Type != "tool_result" {
						hasNonToolResult = true
						break
					}
				}
				if hasNonToolResult {
					pending.clear()
					continue
				}
				for _, block := range blocks {
					if block.Type == "tool_result" {
						pending.remove(block.ToolUseID)
					}
				}
			}
		}
	}
	return pending.latest()
}

func inspectCodexHumanWait(lines [][]byte, modTime, now time.Time) memberHumanWaitState {
	if now.Sub(modTime) > humanWaitMaxAge {
		return memberHumanWaitState{}
	}
	var pending pendingHumanWaitList
	fallbackSince := humanWaitFallbackSince(modTime)
	for _, line := range lines {
		var rec struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Payload   struct {
				Type   string `json:"type"`
				Name   string `json:"name"`
				CallID string `json:"call_id"`
				Role   string `json:"role"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		switch rec.Type {
		case "response_item":
			switch rec.Payload.Type {
			case "function_call":
				if rec.Payload.Name == "request_user_input" {
					since := parseHumanWaitTime(rec.Timestamp)
					if since == 0 {
						since = fallbackSince
					}
					pending.set(rec.Payload.CallID, "request_user_input", since)
				}
			case "function_call_output":
				pending.remove(rec.Payload.CallID)
			case "message":
				if rec.Payload.Role == "user" {
					pending.clear()
				}
			}
		case "event_msg":
			switch rec.Payload.Type {
			case "task_complete", "turn_aborted", "user_message":
				pending.clear()
			}
		}
	}
	return pending.latest()
}

func inspectAGYHumanWait(lines [][]byte, modTime, now time.Time) memberHumanWaitState {
	if now.Sub(modTime) > humanWaitMaxAge {
		return memberHumanWaitState{}
	}
	pending := false
	expectedGenerics := 0
	doneGenerics := 0
	since := int64(0)
	fallbackSince := humanWaitFallbackSince(modTime)
	for _, line := range lines {
		var rec struct {
			Type      string `json:"type"`
			CreatedAt string `json:"created_at"`
			Status    string `json:"status"`
			ToolCalls []struct {
				Name string `json:"name"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		switch rec.Type {
		case "PLANNER_RESPONSE":
			hasAskQuestion := false
			for _, tc := range rec.ToolCalls {
				if tc.Name == "ask_question" {
					hasAskQuestion = true
					break
				}
			}
			if hasAskQuestion {
				pending = true
				expectedGenerics = len(rec.ToolCalls)
				doneGenerics = 0
				since = parseHumanWaitTime(rec.CreatedAt)
				if since == 0 {
					since = fallbackSince
				}
			} else {
				pending = false
				expectedGenerics = 0
				doneGenerics = 0
				since = 0
			}
		case "USER_INPUT":
			pending = false
			expectedGenerics = 0
			doneGenerics = 0
			since = 0
		case "GENERIC":
			if !pending {
				continue
			}
			switch strings.ToUpper(strings.TrimSpace(rec.Status)) {
			case "DONE", "CANCELED", "ERROR":
				doneGenerics++
				if doneGenerics >= expectedGenerics {
					pending = false
					expectedGenerics = 0
					doneGenerics = 0
					since = 0
				}
			}
		}
	}
	if !pending {
		return memberHumanWaitState{}
	}
	return memberHumanWaitState{
		Waiting: true,
		Kind:    "ask_question",
		Since:   since,
	}
}
