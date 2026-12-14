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
	for _, item := range identities {
		if item.Member.Platform == "codex" && teamTitleUUID.MatchString(item.Native) {
			wantedCodex[strings.ToLower(item.Native)] = struct{}{}
		}
	}
	codexTitles := readTeamCodexTitles(wantedCodex)
	result := make([]teamNamedMember, 0, len(identities))
	for _, item := range identities {
		member := item.Member
		if member.Platform == "antigravity" {
			continue
		}
		named := teamNamedMember{Member: member}
		switch member.Platform {
		case "codex":
			raw := codexTitles[strings.ToLower(item.Native)]
			named.SessionName = cleanTeamSessionName(raw)
			if named.SessionName != "" {
				named.NameSource = "codex"
				named.ExactName = exactTeamSessionName(raw)
			}
		case "claude":
			title, exact := readTeamClaudeTitleWithExactness(home, item.Native)
			launchName := verifiedClaudeLaunchName(item.Native, item.Peer)
			if title != "" {
				named.SessionName = title
				named.NameSource = "claude"
				if launchName && title == item.Peer {
					named.NameSource = "claude_launch"
					exact = true
				}
				if exact {
					named.ExactName = title
				} else if launchName {
					named.ExactName = item.Peer
				}
			} else if launchName {
				named.SessionName = item.Peer
				named.NameSource = "claude_launch"
				named.ExactName = item.Peer
			}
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

func verifiedClaudeLaunchName(native, peer string) bool {
	if !teamTitleUUID.MatchString(native) || len(peer) != 15 || !strings.HasPrefix(peer, "al-") {
		return false
	}
	compact := strings.ReplaceAll(strings.ToLower(native), "-", "")
	return strings.EqualFold(peer, "al-"+compact[:12])
}
