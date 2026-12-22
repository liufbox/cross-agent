package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"agentlink/internal/team"
)

var resolveTeamNamedMembersCLI = localTeamNamedMembers

type teamNamedResponse struct {
	team.Response
	Members []teamNamedMember `json:"members"`
}

func (r teamNamedResponse) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(r.Response)
	if err != nil {
		return nil, err
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	members, err := json.Marshal(r.Members)
	if err != nil {
		return nil, err
	}
	value["members"] = members
	return json.Marshal(value)
}

func (c *command) teamNamedDirectory(ctx context.Context, home string, req team.Request, query string, allowNameFallback bool) (team.Response, []teamNamedMember, error) {
	rosterReq := req
	rosterReq.Op, rosterReq.Project, rosterReq.Query = "members", "", ""
	roster, err := teamCallCLI(ctx, home, rosterReq)
	if err != nil {
		return team.Response{}, nil, err
	}
	project := strings.TrimSpace(roster.Project)
	selfProject := strings.TrimSpace(roster.Self.Project)
	if project == "" || selfProject == "" || !strings.EqualFold(project, selfProject) {
		return team.Response{}, nil, errors.New("team member roster project does not match the authenticated session")
	}
	if req.Project != "" && !strings.EqualFold(req.Project, project) {
		return team.Response{}, nil, errors.New("team member roster does not match the authenticated project binding")
	}
	members, err := resolveTeamNamedMembersCLI(ctx, home, roster)
	if err != nil {
		if !allowNameFallback {
			return team.Response{}, nil, err
		}
		members = make([]teamNamedMember, 0, len(roster.Members))
		for _, member := range roster.Members {
			members = append(members, teamNamedMember{Member: member})
		}
		roster.Warning = "本机原生标题暂不可用；本次列表仅按已验证名册中的地址、职责和平台查找。按原生名称发送暂不可用，请使用准确的 @地址。"
	}
	roster.Project = project
	if query == "" {
		return roster, members, nil
	}
	needle := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(query), "@")))
	filtered := make([]teamNamedMember, 0, len(members))
	if needle == "" {
		return roster, filtered, nil
	}
	for _, member := range members {
		if strings.Contains(strings.ToLower(member.Alias), needle) ||
			strings.Contains(strings.ToLower(member.Role), needle) ||
			strings.Contains(strings.ToLower(member.Platform), needle) ||
			strings.Contains(strings.ToLower(member.SessionName), needle) {
			filtered = append(filtered, member)
		}
	}
	return roster, filtered, nil
}

func (c *command) teamNamedList(ctx context.Context, req team.Request, query string) error {
	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	roster, members, err := c.teamNamedDirectory(ctx, home, req, query, true)
	if err != nil {
		return err
	}
	if roster.RoleHint == "" {
		roster.RoleHint = teamRoleSyncHint(roster)
	}
	if roster.MasterHint == "" {
		roster.MasterHint = teamMasterHint(roster)
	}
	return printTeamNamedResponse(c.stdout, roster, members)
}

func printTeamNamedResponse(out io.Writer, roster team.Response, members []teamNamedMember) error {
	return printTeamValue(out, teamNamedResponse{Response: roster, Members: members})
}

func exactTeamNamedMatches(members []teamNamedMember, name string) []teamNamedMember {
	name = strings.TrimSpace(name)
	var matches []teamNamedMember
	for _, member := range members {
		if member.ExactName != "" && strings.EqualFold(strings.TrimSpace(member.ExactName), name) {
			matches = append(matches, member)
		}
	}
	return matches
}

func teamNamedNameCandidates(members []teamNamedMember, name string) []teamNamedMember {
	name = strings.TrimSpace(name)
	var candidates []teamNamedMember
	seen := make(map[string]bool)
	for _, member := range members {
		if !strings.EqualFold(strings.TrimSpace(member.ExactName), name) && !strings.EqualFold(strings.TrimSpace(member.SessionName), name) {
			continue
		}
		key := member.ID
		if key == "" {
			key = member.Alias
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		candidates = append(candidates, member)
	}
	return candidates
}

func describeTeamNameCandidates(members []teamNamedMember) string {
	items := make([]string, 0, len(members))
	for _, member := range members {
		role := strings.TrimSpace(member.Role)
		if role == "" {
			role = "未设置职责"
		}
		items = append(items, fmt.Sprintf("@%s（%s，%s）", member.Alias, member.Platform, role))
	}
	return strings.Join(items, "；")
}
