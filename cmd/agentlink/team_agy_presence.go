package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"agentlink/internal/team"
)

const agyHookMaxBytes = 1 << 20

var agyLabelPattern = regexp.MustCompile(`^[\p{Han}A-Za-z0-9_-]{1,32}$`)
var agyHashFilePattern = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)

type agyHookEvent struct {
	HookEventName      string  `json:"hookEventName"`
	ConversationID     string  `json:"conversationId"`
	RootConversationID string  `json:"rootConversationId"`
	LastUserInput      string  `json:"lastUserInput"`
	ConversationTitle  *string `json:"conversationTitle"`
	FullyIdle          bool    `json:"fullyIdle"`
}

type agySessionStatus struct {
	NativeSessionName string `json:"native_session_name,omitempty"`
	ManualSessionName string `json:"manual_session_name,omitempty"`
	Label             string `json:"label"`
	State             string `json:"state"`
	EventTime         int64  `json:"event_time"`
}

func (c *command) teamAGYPresence(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team agy-presence", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	project := fs.String("project", "", "team project UUID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || !uuidPattern.MatchString(*project) {
		return errors.New("team agy-presence requires --project UUID")
	}
	home, err := teamHomePath()
	if err != nil {
		return err
	}
	if err := processAGYHook(ctx, home, strings.ToLower(*project), os.Stdin, time.Now().Unix()); err != nil {
		return err
	}
	return printJSON(c.stdout, []byte(`{}`))
}

func processAGYHook(ctx context.Context, home, project string, input io.Reader, now int64) error {
	data, err := io.ReadAll(io.LimitReader(input, agyHookMaxBytes+1))
	if err != nil {
		return errors.New("could not read Antigravity hook")
	}
	if len(data) > agyHookMaxBytes {
		return errors.New("Antigravity hook is too large")
	}
	var event agyHookEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return errors.New("invalid Antigravity hook")
	}
	if event.HookEventName != "PreInvocation" && event.HookEventName != "Stop" {
		return nil
	}
	if !uuidPattern.MatchString(event.ConversationID) || event.RootConversationID != "" && !strings.EqualFold(event.ConversationID, event.RootConversationID) {
		return nil
	}
	conversation := strings.ToLower(event.ConversationID)
	path, err := agyStatusPath(home, project, conversation)
	if err != nil {
		return err
	}
	label, register := agyRegistrationLabel(event.LastUserInput)
	register = register && event.HookEventName == "PreInvocation"
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if !register {
			return nil
		}
		if err := agyProjectExists(ctx, home, project); err != nil {
			return err
		}
	}
	dir := filepath.Dir(path)
	if err := ensureAGYPrivateDir(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := ensureAGYPrivateDir(dir); err != nil {
		return err
	}
	// Stop and removal may be emitted by different hook processes.
	// Read the status again under the lock so Stop cannot undo a removal.
	unlock, err := lockAGYStatus(ctx, dir)
	if err != nil {
		return err
	}
	defer unlock()
	if event.HookEventName == "PreInvocation" && event.LastUserInput == "AgentLink 看板移除" {
		if err := removeAGYStatus(path); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	manualName, manualSet, clearName := "", false, false
	if event.HookEventName == "PreInvocation" {
		manualName, manualSet, clearName = agySessionNameInstruction(event.LastUserInput)
	}
	current, err := readAGYStatus(path)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return errors.New("could not read Antigravity status")
	}
	next := agySessionStatus{
		Label: current.Label, NativeSessionName: current.NativeSessionName,
		ManualSessionName: current.ManualSessionName,
		State:             "ACTIVE", EventTime: now,
	}
	if register {
		next.Label = label
	} else if missing {
		return nil
	} else if event.HookEventName == "Stop" && event.FullyIdle {
		next.State = "IDLE"
	}
	if manualSet {
		next.ManualSessionName = manualName
	}
	if clearName {
		next.ManualSessionName = ""
	}
	if event.ConversationTitle != nil {
		next.NativeSessionName = cleanTeamSessionName(*event.ConversationTitle)
	}
	if current.State == next.State && current.Label == next.Label && current.NativeSessionName == next.NativeSessionName && current.ManualSessionName == next.ManualSessionName && now >= current.EventTime && now-current.EventTime < 60 {
		return nil
	}
	return writeAGYStatus(path, next)
}

func agySessionNameInstruction(input string) (name string, set, clear bool) {
	if strings.ContainsAny(input, "\r\n") {
		return "", false, false
	}
	const prefix = "AgentLink 看板名称 "
	if strings.HasPrefix(input, prefix) {
		return cleanTeamSessionName(strings.TrimPrefix(input, prefix)), true, false
	}
	return "", false, input == "AgentLink 看板清除名称"
}

func lockAGYStatus(ctx context.Context, dir string) (func(), error) {
	for i := 0; i < 40; i++ {
		unlock, err := lockStateFile(filepath.Join(dir, ".update"))
		if err == nil {
			return unlock, nil
		}
		if err := pauseTeam(ctx, 25*time.Millisecond); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("Antigravity observation update lock unavailable")
}

func agyRegistrationLabel(input string) (string, bool) {
	const prefix = "AgentLink 看板登记 "
	if !strings.HasPrefix(input, prefix) {
		return "", false
	}
	label := strings.TrimPrefix(input, prefix)
	if !agyLabelPattern.MatchString(label) {
		return "", false
	}
	return label, true
}

func agyProjectExists(ctx context.Context, home, project string) error {
	projects, err := team.ReadDashboard(ctx, filepath.Join(home, "team.db"))
	if err != nil {
		return errors.New("team project could not be verified")
	}
	for _, p := range projects {
		if strings.EqualFold(p.Project, project) {
			return nil
		}
	}
	return errors.New("team project was not found")
}

func agyStatusPath(home, project, conversation string) (string, error) {
	if !filepath.IsAbs(home) || !uuidPattern.MatchString(project) || !uuidPattern.MatchString(conversation) {
		return "", errors.New("invalid Antigravity status path")
	}
	return filepath.Join(home, "agy-presence", strings.ToLower(project), team.AGYObservationFile(project, conversation)), nil
}

func readAGYStatus(path string) (agySessionStatus, error) {
	var status agySessionStatus
	if err := checkAGYStatusPath(path); err != nil {
		return status, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return status, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return status, errors.New("invalid Antigravity status file")
	}
	if info.Size() > 4096 {
		return status, errors.New("invalid Antigravity status file")
	}
	if err := readLimitedJSONFile(path, &status, true); err != nil {
		return status, err
	}
	status.NativeSessionName = cleanTeamSessionName(status.NativeSessionName)
	status.ManualSessionName = cleanTeamSessionName(status.ManualSessionName)
	if !agyLabelPattern.MatchString(status.Label) || status.State != "ACTIVE" && status.State != "IDLE" || status.EventTime <= 0 {
		return agySessionStatus{}, errors.New("invalid Antigravity status file")
	}
	return status, nil
}

func writeAGYStatus(path string, status agySessionStatus) error {
	dir := filepath.Dir(path)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("invalid Antigravity status file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(status)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".status-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := writeReservedFile(tmp, append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func removeAGYStatus(path string) error {
	if err := checkAGYStatusPath(path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid Antigravity status file")
	}
	return os.Remove(path)
}

func checkAGYStatusPath(path string) error {
	dir := filepath.Dir(path)
	root := filepath.Dir(dir)
	for _, candidate := range []string{root, dir} {
		info, err := os.Lstat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("invalid Antigravity status directory")
		}
	}
	return nil
}

func ensureAGYPrivateDir(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err = createAGYPrivateDir(path); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid Antigravity status directory")
	}
	return checkAGYPrivateDir(path, info)
}

func appendAGYPresence(home string, projects []team.DashboardProject, now int64) error {
	base := filepath.Join(home, "agy-presence")
	baseInfo, err := os.Lstat(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !baseInfo.IsDir() || baseInfo.Mode()&os.ModeSymlink != 0 || checkAGYPrivateDir(base, baseInfo) != nil {
		return errors.New("invalid Antigravity status directory")
	}
	readFailed := false
	for i := range projects {
		if !uuidPattern.MatchString(projects[i].Project) {
			continue
		}
		dir := filepath.Join(base, strings.ToLower(projects[i].Project))
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || checkAGYPrivateDir(dir, info) != nil {
			readFailed = true
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			readFailed = true
			continue
		}
		formal := make(map[string]bool)
		for _, member := range projects[i].Members {
			if member.AGYObservationFile != "" {
				formal[member.AGYObservationFile] = true
			}
		}
		for _, item := range entries {
			name := item.Name()
			if formal[name] {
				continue
			}
			if !agyHashFilePattern.MatchString(name) || item.IsDir() || item.Type()&os.ModeSymlink != 0 {
				continue
			}
			path := filepath.Join(dir, name)
			status, err := readAGYStatus(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				readFailed = true
				continue
			}
			state := status.State
			if status.EventTime > now {
				status.EventTime = 0
			}
			if status.EventTime == 0 || now-status.EventTime > int64(15*time.Minute/time.Second) {
				state = "UNKNOWN"
			}
			sessionName, nameSource := agyProjectedSessionName(status)
			projects[i].Members = append(projects[i].Members, team.DashboardMember{
				Platform: "antigravity", Alias: "agy-" + name[:8], Role: status.Label,
				SessionName: sessionName, NameSource: nameSource,
				State: "OBSERVED", LastContact: status.EventTime, SessionStatus: state,
			})
		}
	}
	if readFailed {
		return errors.New("some Antigravity status files could not be read")
	}
	return nil
}

func agyProjectedSessionName(status agySessionStatus) (string, string) {
	if status.NativeSessionName != "" {
		return status.NativeSessionName, "agy"
	}
	if status.ManualSessionName != "" {
		return status.ManualSessionName, "agy_manual"
	}
	return "", ""
}
