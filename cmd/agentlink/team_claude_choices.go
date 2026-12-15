package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"agentlink/internal/team"
)

type teamClaudeChoiceOutput struct {
	Project    string `json:"project"`
	Name       string `json:"name"`
	Alias      string `json:"alias"`
	Title      string `json:"title"`
	State      string `json:"state"`
	Member     string `json:"member"`
	SessionKey string `json:"session_key"`
}

type teamClaudeChoicesOutput struct {
	Choices []teamClaudeChoiceOutput `json:"choices"`
}

func (c *command) teamClaudeChoices(ctx context.Context) error {
	home, err := teamHomePath()
	if err != nil {
		return errors.New("team home is unavailable")
	}
	return writeTeamClaudeChoices(ctx, home, c.stdout)
}

func writeTeamClaudeChoices(ctx context.Context, home string, stdout io.Writer) error {
	if home == "" || !filepath.IsAbs(home) {
		return errors.New("team home is unavailable")
	}
	dbPath := filepath.Join(home, "team.db")
	info, err := os.Stat(dbPath)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("team database is missing or unavailable")
	}
	rows, err := team.ReadClaudeChoices(ctx, dbPath)
	if err != nil {
		return errors.New("team database could not be read")
	}
	result := teamClaudeChoicesOutput{Choices: make([]teamClaudeChoiceOutput, 0, len(rows))}
	wanted := make(map[string]struct{})
	for _, row := range rows {
		if !teamTitleUUID.MatchString(row.Native) || row.Native != strings.ToLower(row.Native) {
			continue
		}
		credentialPath, pathErr := teamCredentialPath(home, "claude", row.Native)
		if pathErr != nil {
			continue
		}
		credentialInfo, statErr := os.Lstat(credentialPath)
		if statErr != nil || !credentialInfo.Mode().IsRegular() {
			continue
		}
		wanted[row.Native] = struct{}{}
	}
	titles := readTeamClaudeCustomTitles(wanted)
	for _, row := range rows {
		if _, ok := wanted[row.Native]; !ok {
			continue
		}
		title := ""
		resolved := resolveClaudeSessionName(home, row.Native, row.Peer, titles[row.Native])
		if resolved.Source == "claude" {
			title = resolved.Name
		}
		digest := sha256.Sum256([]byte(row.Native))
		result.Choices = append(result.Choices, teamClaudeChoiceOutput{
			Project: row.Project, Name: row.Name, Alias: row.Alias, Title: title,
			State: row.State, Member: row.Member, SessionKey: hex.EncodeToString(digest[:]),
		})
	}
	if stdout == nil {
		return errors.New("output is unavailable")
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(result); err != nil {
		return errors.New("could not write team choices")
	}
	return nil
}
