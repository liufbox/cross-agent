package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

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
	result := resolveDirectoryMemberNames(home, identities)
	if _, err := team.ReadVerifiedDirectoryNames(ctx, dbPath, roster); err != nil {
		return nil, err
	}
	return result, nil
}

func resolveDirectoryMemberNames(home string, identities []team.DirectoryNameMember) []teamNamedMember {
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
	return result
}

type teamProjectNameLookup struct {
	byAlias map[string]string
	byID    map[string]string
}

func (l teamProjectNameLookup) alias(a string) string {
	key := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(a), "@"))
	if key == "" || key == "master" || strings.HasPrefix(key, "group:") {
		return ""
	}
	return l.byAlias[key]
}

func (l teamProjectNameLookup) id(memberID string) string {
	key := strings.ToLower(strings.TrimSpace(memberID))
	if key == "" {
		return ""
	}
	return l.byID[key]
}

func (l teamProjectNameLookup) target(memberID, targetAddr string) string {
	if name := l.id(memberID); name != "" {
		return name
	}
	return l.alias(targetAddr)
}

var resolveProjectNameLookupCLI = resolveProjectNameLookup

func resolveProjectNameLookup(ctx context.Context, home, projectID string, wantedAliases, wantedIDs []string) teamProjectNameLookup {
	if strings.TrimSpace(home) == "" || !filepath.IsAbs(home) || !teamTitleUUID.MatchString(projectID) {
		return teamProjectNameLookup{}
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	identities, err := team.ReadProjectDirectoryNames(lookupCtx, filepath.Join(home, "team.db"), projectID)
	if err != nil || len(identities) == 0 {
		return teamProjectNameLookup{}
	}
	filtered := identities
	if len(wantedAliases) > 0 || len(wantedIDs) > 0 {
		aliasSet := make(map[string]struct{}, len(wantedAliases))
		for _, a := range wantedAliases {
			key := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(a), "@"))
			if key != "" && key != "master" && !strings.HasPrefix(key, "group:") {
				aliasSet[key] = struct{}{}
			}
		}
		idSet := make(map[string]struct{}, len(wantedIDs))
		for _, id := range wantedIDs {
			key := strings.ToLower(strings.TrimSpace(id))
			if key != "" {
				idSet[key] = struct{}{}
			}
		}
		if len(aliasSet) == 0 && len(idSet) == 0 {
			return teamProjectNameLookup{}
		}
		filtered = make([]team.DirectoryNameMember, 0, len(aliasSet)+len(idSet))
		for _, item := range identities {
			if _, ok := idSet[strings.ToLower(item.Member.ID)]; ok {
				filtered = append(filtered, item)
				continue
			}
			if _, ok := aliasSet[strings.ToLower(item.Member.Alias)]; ok {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) == 0 {
			return teamProjectNameLookup{}
		}
	}
	named := resolveDirectoryMemberNames(home, filtered)
	lookup := teamProjectNameLookup{
		byAlias: make(map[string]string, len(named)),
		byID:    make(map[string]string, len(named)),
	}
	for _, m := range named {
		if m.SessionName == "" {
			continue
		}
		if m.Alias != "" {
			lookup.byAlias[strings.ToLower(m.Alias)] = m.SessionName
		}
		if m.ID != "" {
			lookup.byID[strings.ToLower(m.ID)] = m.SessionName
		}
	}
	return lookup
}

func enrichTeamResponseSessionNames(ctx context.Context, home string, response *team.Response, targetID, targetAddr string) {
	if response == nil || strings.EqualFold(response.State, "PENDING") || strings.EqualFold(response.Self.State, "PENDING") {
		return
	}
	projectID := strings.TrimSpace(response.Project)
	if projectID == "" {
		projectID = strings.TrimSpace(response.Self.Project)
	}
	if !teamTitleUUID.MatchString(projectID) {
		return
	}
	var wantedAliases, wantedIDs []string
	addAlias := func(a string) {
		trimmed := strings.TrimPrefix(strings.TrimSpace(a), "@")
		if trimmed != "" && !strings.EqualFold(trimmed, "master") && !strings.HasPrefix(strings.ToLower(trimmed), "group:") {
			wantedAliases = append(wantedAliases, trimmed)
		}
	}
	addID := func(id string) {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			wantedIDs = append(wantedIDs, trimmed)
		}
	}
	addAlias(response.Self.Alias)
	addID(response.Self.ID)
	addAlias(response.MasterAlias)
	addAlias(targetAddr)
	addID(targetID)
	for i := range response.Messages {
		addAlias(response.Messages[i].From)
		addAlias(response.Messages[i].To)
	}
	for i := range response.BatchInbox {
		if response.BatchInbox[i].Message != nil {
			addAlias(response.BatchInbox[i].Message.From)
			addAlias(response.BatchInbox[i].Message.To)
		}
	}
	if len(wantedAliases) == 0 && len(wantedIDs) == 0 {
		return
	}
	lookup := resolveProjectNameLookupCLI(ctx, home, projectID, wantedAliases, wantedIDs)
	if len(lookup.byAlias) == 0 && len(lookup.byID) == 0 {
		return
	}
	if name := lookup.target(response.Self.ID, response.Self.Alias); name != "" {
		response.SelfSessionName = name
	}
	if targetID != "" || targetAddr != "" {
		if name := lookup.target(targetID, targetAddr); name != "" {
			response.TargetSessionName = name
		}
	}
	if response.MasterAlias != "" {
		if name := lookup.alias(response.MasterAlias); name != "" {
			response.MasterSessionName = name
		}
	}
	for i := range response.Messages {
		if name := lookup.alias(response.Messages[i].From); name != "" {
			response.Messages[i].FromSessionName = name
		}
		if name := lookup.alias(response.Messages[i].To); name != "" {
			response.Messages[i].ToSessionName = name
		}
	}
	for i := range response.BatchInbox {
		if msg := response.BatchInbox[i].Message; msg != nil {
			if name := lookup.alias(msg.From); name != "" {
				msg.FromSessionName = name
			}
			if name := lookup.alias(msg.To); name != "" {
				msg.ToSessionName = name
			}
		}
	}
}

func cleanNoticeSessionName(value string) string {
	clean := cleanTeamSessionName(value)
	clean = strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(clean))
	runes := []rune(clean)
	if len(runes) > 64 {
		clean = strings.TrimSpace(string(runes[:64]))
	}
	return clean
}

func formatConfirmMemberTarget(alias string) string {
	trimmed := strings.TrimSpace(alias)
	if trimmed == "" || strings.Contains(trimmed, "@") {
		return trimmed
	}
	return "@" + trimmed
}

func formatConfirmMemberTargetWithName(alias, sessionName string) string {
	trimmed := strings.TrimPrefix(strings.TrimSpace(alias), "@")
	if trimmed == "" {
		return ""
	}
	if name := cleanNoticeSessionName(sessionName); name != "" {
		return name + " (@" + trimmed + ")"
	}
	return "@" + trimmed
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
