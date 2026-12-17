package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"agentlink/internal/team"
)

type teamNamedMember struct {
	team.Member
	SessionName string `json:"session_name,omitempty"`
	NameSource  string `json:"name_source,omitempty"`
	ExactName   string `json:"-"`
}

type claudeResolvedSessionName struct {
	Name      string
	Source    string
	ExactName string
}

func resolveClaudeSessionName(home, native, peer, customTitle string) claudeResolvedSessionName {
	launchName := verifiedClaudeLaunchName(native, peer)
	if name := cleanTeamSessionName(customTitle); name != "" && !teamClaudeMetadataLaunchName.MatchString(name) {
		return claudeResolvedSessionName{Name: name, Source: "claude", ExactName: exactTeamSessionName(customTitle)}
	}
	title, exact := readTeamClaudeTitleWithExactness(home, native)
	if teamClaudeMetadataLaunchName.MatchString(title) {
		if launchName && strings.EqualFold(title, peer) {
			return claudeResolvedSessionName{Name: peer, Source: "claude_launch", ExactName: peer}
		}
		title, exact = "", false
	}
	if title != "" {
		resolved := claudeResolvedSessionName{Name: title, Source: "claude"}
		if exact {
			resolved.ExactName = title
		} else if launchName {
			resolved.ExactName = peer
		}
		return resolved
	}
	if launchName {
		return claudeResolvedSessionName{Name: peer, Source: "claude_launch", ExactName: peer}
	}
	return claudeResolvedSessionName{}
}

// localTeamNamedMembers resolves titles only for the authenticated service
// roster and rejects the result if the local directory changed during lookup.
func localTeamNamedMembers(ctx context.Context, home string, roster team.Response) ([]teamNamedMember, error) {
	if strings.TrimSpace(home) == "" || !filepath.IsAbs(home) {
		return nil, errors.New("team home is unavailable for local name lookup")
	}
	dbPath := filepath.Join(home, "team.db")
	identities, err := team.ReadVerifiedDirectoryNames(ctx, dbPath, roster)
	if err != nil {
		return nil, err
	}
	wantedCodex := make(map[string]struct{})
	wantedClaude := make(map[string]struct{})
	for _, item := range identities {
		if item.Member.Platform == "codex" && teamTitleUUID.MatchString(item.Native) {
			wantedCodex[strings.ToLower(item.Native)] = struct{}{}
		}
		if item.Member.Platform == "claude" && teamTitleUUID.MatchString(item.Native) {
			wantedClaude[strings.ToLower(item.Native)] = struct{}{}
		}
	}
	codexTitles := readTeamCodexTitles(wantedCodex)
	claudeCustomTitles := readTeamClaudeCustomTitles(wantedClaude)
	result := make([]teamNamedMember, 0, len(identities))
	for _, item := range identities {
		member := item.Member
		if member.Platform == "antigravity" && !teamTitleUUID.MatchString(item.Native) {
			continue
		}
		named := teamNamedMember{Member: member}
		switch member.Platform {
		case "antigravity":
			named.SessionName, named.NameSource, named.ExactName = readAGYMemberTitle(home, member.Project, member.ID, item.Native)
			if named.SessionName == "" {
				if member.RoleSource == "explicit" {
					named.SessionName = teamAGYRoleSummary(member.Role)
				}
				if named.SessionName != "" {
					named.NameSource = "agy_role"
				}
			}
		case "codex":
			raw := codexTitles[strings.ToLower(item.Native)]
			named.SessionName = cleanTeamSessionName(raw)
			if named.SessionName != "" {
				named.NameSource = "codex"
				named.ExactName = exactTeamSessionName(raw)
			}
		case "claude":
			resolved := resolveClaudeSessionName(home, item.Native, item.Peer, claudeCustomTitles[strings.ToLower(item.Native)])
			named.SessionName, named.NameSource, named.ExactName = resolved.Name, resolved.Source, resolved.ExactName
		}
		result = append(result, named)
	}
	if _, err := team.ReadVerifiedDirectoryNames(ctx, dbPath, roster); err != nil {
		return nil, err
	}
	return result, nil
}

func exactTeamSessionName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	cleaned := cleanTeamSessionName(raw)
	if trimmed == "" || cleaned == "" || cleaned != trimmed || len([]rune(trimmed)) > 128 {
		return ""
	}
	return trimmed
}

// teamAGYRoleSummary exposes only an explicit, concise role label for display.
// It is intentionally never an exact addressable title.
func teamAGYRoleSummary(raw string) string {
	if i := strings.IndexAny(raw, ":：|｜\r\n"); i >= 0 {
		raw = raw[:i]
	}
	name := cleanTeamSessionName(raw)
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "default", "待分配", "未分配", "unassigned", "unset", "未设置", "未设置职责":
		return ""
	}
	return name
}

func verifiedClaudeLaunchName(native, peer string) bool {
	if !teamTitleUUID.MatchString(native) || len(peer) != 15 || !strings.HasPrefix(peer, "al-") {
		return false
	}
	compact := strings.ReplaceAll(strings.ToLower(native), "-", "")
	return strings.EqualFold(peer, "al-"+compact[:12])
}
