package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type claudeTitleHook struct {
	HookEventName string  `json:"hook_event_name"`
	SessionID     string  `json:"session_id"`
	SessionTitle  *string `json:"session_title"`
	Cwd           string  `json:"cwd"`
}

func (c *command) teamClaudeTitle(args []string) error {
	fs := flag.NewFlagSet("team claude-title", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	session := fs.String("session", "", "Claude native session UUID")
	if fs.Parse(args) != nil || fs.NArg() != 0 || !uuidPattern.MatchString(*session) {
		return nil
	}
	home, err := teamHomePath()
	if err != nil {
		return nil
	}
	return processTeamClaudeTitle(os.Stdin, home, *session)
}

func processTeamClaudeTitle(input io.Reader, home, session string) error {
	var event claudeTitleHook
	decoder := json.NewDecoder(io.LimitReader(input, 64<<10))
	if decoder.Decode(&event) != nil || (event.HookEventName != "SessionStart" && event.HookEventName != "UserPromptSubmit") || !strings.EqualFold(event.SessionID, session) {
		return nil
	}
	if event.HookEventName == "SessionStart" && event.Cwd != "" {
		recordTeamWorkspace(home, "", "claude", strings.ToLower(session), event.Cwd)
	}
	if event.SessionTitle == nil && event.HookEventName == "UserPromptSubmit" {
		return nil
	}
	title := ""
	if event.SessionTitle != nil {
		title = *event.SessionTitle
	}
	lowerSession := strings.ToLower(session)
	if event.HookEventName == "SessionStart" && teamClaudeMetadataLaunchName.MatchString(strings.TrimSpace(title)) {
		if existing := cleanTeamSessionName(readTeamClaudeTitle(home, lowerSession)); existing != "" && !teamClaudeMetadataLaunchName.MatchString(existing) {
			return nil
		}
	}
	return saveTeamClaudeTitle(home, lowerSession, title)
}

func claudeTitlePath(home, nativeID string) (string, bool) {
	if !uuidPattern.MatchString(nativeID) || home == "" {
		return "", false
	}
	root, err := filepath.Abs(filepath.Clean(home))
	if err != nil || !filepath.IsAbs(root) {
		return "", false
	}
	dir := filepath.Join(root, "claude-sessions", strings.ToLower(nativeID))
	for _, path := range []string{filepath.Join(root, "claude-sessions"), dir} {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", false
		}
	}
	return filepath.Join(dir, "title.json"), true
}

func readTeamClaudeTitle(home, nativeID string) string {
	title, _ := readTeamClaudeTitleWithExactness(home, nativeID)
	return title
}

func readTeamClaudeTitleWithExactness(home, nativeID string) (string, bool) {
	path, ok := claudeTitlePath(home, nativeID)
	if !ok {
		return "", false
	}
	var data struct {
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
		ExactName bool   `json:"exact_name,omitempty"`
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	if readLimitedJSONFile(path, &data, true) != nil || !strings.EqualFold(data.SessionID, nativeID) {
		return "", false
	}
	title := cleanTeamSessionName(data.Title)
	return title, data.ExactName && title != "" && title == data.Title && exactTeamSessionName(data.Title) == data.Title
}

func saveTeamClaudeTitle(home, nativeID, title string) error {
	path, ok := claudeTitlePath(home, nativeID)
	if !ok {
		return nil
	}
	clean := cleanTeamSessionName(title)
	exactName := clean != "" && strings.TrimSpace(title) == clean
	data, err := json.Marshal(struct {
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
		ExactName bool   `json:"exact_name,omitempty"`
	}{strings.ToLower(nativeID), clean, exactName})
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("unsafe Claude title file")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if oldFile, err := os.Open(path); err == nil {
		old, readErr := io.ReadAll(io.LimitReader(oldFile, (1<<20)+1))
		closeErr := oldFile.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		if len(old) <= 1<<20 && bytes.Equal(old, data) {
			return nil
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".title-*.tmp")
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
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return nil
}
