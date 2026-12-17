package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"agentlink/internal/team"
)

const (
	teamTitleIndexMaxBytes = 8 << 20
	teamTitleIndexMaxLine  = 64 << 10
)

var teamTitleUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var teamTitleUUIDInText = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// teamDashboardReadWithNames adds local titles to one dashboard snapshot.
func teamDashboardReadWithNames(ctx context.Context, dbPath string) ([]team.DashboardProject, error) {
	home := filepath.Dir(dbPath)
	return team.ReadDashboardWithNames(ctx, dbPath, func(targets []team.DashboardNameTarget) map[team.DashboardNameTarget]team.DashboardSessionName {
		codexWanted := make(map[string]struct{})
		claudeWanted := make(map[string]struct{})
		for _, target := range targets {
			if target.Platform == "claude" && teamTitleUUID.MatchString(target.Native) {
				claudeWanted[strings.ToLower(target.Native)] = struct{}{}
			}
			if target.Platform == "codex" && teamTitleUUID.MatchString(target.Native) {
				codexWanted[strings.ToLower(target.Native)] = struct{}{}
			}
		}
		codexTitles := readTeamCodexTitles(codexWanted)
		claudeCustomTitles := readTeamClaudeCustomTitles(claudeWanted)
		names := make(map[team.DashboardNameTarget]team.DashboardSessionName, len(targets))
		for _, target := range targets {
			var name, source string
			switch target.Platform {
			case "antigravity":
				name, source, _ = readAGYMemberTitle(home, target.Project, target.MemberID, target.Native)
				if name == "" {
					name = teamAGYRoleSummary(target.Role)
					if name != "" {
						source = "agy_role"
					}
				}
			case "codex":
				if name = cleanTeamSessionName(codexTitles[strings.ToLower(target.Native)]); name != "" {
					source = "codex"
				}
			case "claude":
				resolved := resolveClaudeSessionName(home, target.Native, target.Peer, claudeCustomTitles[strings.ToLower(target.Native)])
				name, source = resolved.Name, resolved.Source
			}
			names[target] = team.DashboardSessionName{Name: name, Source: source}
		}
		return names
	})
}

func readTeamCodexTitles(wanted map[string]struct{}) map[string]string {
	if len(wanted) == 0 {
		return nil
	}
	base := os.Getenv("CODEX_HOME")
	if base == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		base = filepath.Join(userHome, ".codex")
	}
	f, err := os.Open(filepath.Join(base, "session_index.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	offset := int64(0)
	atLineBoundary := true
	if info.Size() > teamTitleIndexMaxBytes {
		offset = info.Size() - teamTitleIndexMaxBytes
		var prev [1]byte
		if _, err := f.ReadAt(prev[:], offset-1); err != nil {
			return nil
		}
		atLineBoundary = prev[0] == '\n'
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil
		}
	}
	reader := bufio.NewReaderSize(io.LimitReader(f, teamTitleIndexMaxBytes), teamTitleIndexMaxLine)
	if offset > 0 && !atLineBoundary {
		for {
			_, err := reader.ReadSlice('\n')
			if err == nil || err == io.EOF {
				break
			}
			if err != bufio.ErrBufferFull {
				return nil
			}
		}
	}
	type titleRecord struct {
		ID         string `json:"id"`
		ThreadID   string `json:"thread_id"`
		ThreadName string `json:"thread_name"`
		UpdatedAt  string `json:"updated_at"`
	}
	type entry struct {
		name    string
		updated time.Time
		hasTime bool
	}
	latest := make(map[string]entry)
	for {
		line, valid, err := readTeamTitleLine(reader)
		if err != nil && err != io.EOF {
			return nil
		}
		if err == io.EOF && len(line) == 0 {
			break
		}
		if valid {
			var rec titleRecord
			if json.Unmarshal(line, &rec) == nil {
				id := rec.ID
				if id == "" {
					id = rec.ThreadID
				}
				key := strings.ToLower(id)
				if teamTitleUUID.MatchString(id) {
					if _, ok := wanted[key]; ok {
						stamp, hasTime := parseTeamTitleTime(rec.UpdatedAt)
						old, exists := latest[key]
						if !(exists && hasTime && old.hasTime && stamp.Before(old.updated)) && !(exists && !hasTime && old.hasTime) {
							latest[key] = entry{rec.ThreadName, stamp, hasTime}
						}
					}
				}
			}
		}
		if err == io.EOF {
			break
		}
	}
	var titles = make(map[string]string, len(latest))
	for id, e := range latest {
		titles[id] = e.name
	}
	return titles
}

func readTeamTitleLine(reader *bufio.Reader) ([]byte, bool, error) {
	var line []byte
	tooLong := false
	for {
		part, err := reader.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(part) > teamTitleIndexMaxLine {
				tooLong = true
				line = nil
			} else {
				line = append(line, part...)
			}
		}
		if err == nil {
			return line, !tooLong, nil
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF {
			return line, !tooLong, io.EOF
		}
		return nil, false, err
	}
}

func parseTeamTitleTime(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	return t, err == nil
}

func cleanTeamSessionName(value string) string {
	var b strings.Builder
	space := false
	for _, r := range value {
		if r == '\u061c' || r == '\u200e' || r == '\u200f' || (r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069') {
			continue
		}
		if unicode.IsControl(r) {
			space = b.Len() > 0
			continue
		}
		if unicode.IsSpace(r) {
			if b.Len() > 0 {
				space = true
			}
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
		if b.Len() >= 512 {
			break
		}
	}
	clean := strings.TrimSpace(b.String())
	if teamTitleUUID.MatchString(clean) {
		return ""
	}
	clean = strings.TrimSpace(teamTitleUUIDInText.ReplaceAllString(clean, ""))
	runes := []rune(clean)
	if len(runes) > 128 {
		clean = string(runes[:128])
	}
	return clean
}
