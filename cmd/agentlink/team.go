package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"agentlink/internal/team"
)

const teamUsage = "usage: agentlink team <create|join|verify|whoami|members|find|profile|inbox|status|recover|ack|consume|close-unknown|send|result|main|leave|events|health|watch|dashboard|serve|channel|agy-presence>"

const teamHelpExamples = `Examples:
  agentlink team create --project "Orders"
  agentlink team join --project "Orders"
  agentlink team inbox --id <UUID>
  agentlink team ack --id <UUID>
  agentlink team consume --id <UUID>
    Verify project authorization and sender, then acknowledge. Save the message and follow-up before consuming it.
  agentlink team status --id <UUID>
  agentlink team status --state UNKNOWN [--cursor <cursor>] [--limit N]
  agentlink team recover [--cursor <sequence>] [--limit 1..16]
  agentlink team send --target '@address' --text "..." --ref <UUID>
    Use --ref only when replying to the original sender.
  agentlink team send --target "PM" --text "..."
    Match one exact native session name; use --target-name to match a name beginning with @. Resolve duplicates with the user.
  agentlink team send --target '@address' --text "..."
    The native_tool request is output by default. Call it exactly once, then report with team result. UNKNOWN means do not retry.
  agentlink team leave
  agentlink team leave --state begin|cancel|finish|withdraw --project <UUID> --id <memberUUID> --version N
  agentlink team events [--project <UUID>] [--cursor <event-number>] [--limit N]
  agentlink team events --confirm --id <event-number>`

var teamCallCLI = teamCall
var teamHomeCLI = teamHome
var teamDesktopCodexCLI = desktopCodex
var teamRunCodex = runTeamCodex
var teamConfirmMainCLI = confirmTeamMain

var teamMessageIDPattern = regexp.MustCompile(`^[0-9]+-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var teamRefPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
var teamEventIDPattern = regexp.MustCompile(`^[1-9][0-9]*$`)
var teamClaudePeerPattern = regexp.MustCompile(`^al-[0-9a-fA-F]{12}$`)

type teamCredential struct {
	Secret string `json:"secret"`
}

func (c *command) team(ctx context.Context, args []string) error {
	if len(args) == 0 || len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		_, err := io.WriteString(c.stdout, teamUsage+"\n\n"+teamHelpExamples+"\n")
		return err
	}
	op := args[0]
	if op == "health" {
		if len(args) != 1 {
			return errors.New("usage: agentlink team health")
		}
		return c.teamHealth(ctx)
	}
	if op == "watch" {
		return c.teamWatch(ctx, args[1:])
	}
	if op == "dashboard" {
		return c.teamDashboard(ctx, args[1:])
	}
	if op == "agy-presence" {
		return c.teamAGYPresence(ctx, args[1:])
	}
	if op == "claude-title" {
		return c.teamClaudeTitle(args[1:])
	}
	if op == "serve" || op == "channel" {
		return c.teamService(ctx, op, args[1:])
	}
	return c.teamOperation(ctx, op, args[1:])
}

// teamIdentity looks up the private credential for the current native session.
func teamIdentity(home, platform, native string) (team.Request, error) {
	native = strings.ToLower(native)
	path, err := teamCredentialPath(home, platform, native)
	if err != nil {
		return team.Request{}, err
	}
	var credential teamCredential
	if err := readLimitedJSONFile(path, &credential, true); err != nil {
		return team.Request{}, fmt.Errorf("read team credential: %w", err)
	}
	if credential.Secret == "" {
		return team.Request{}, errors.New("invalid team credential")
	}
	return team.Request{Platform: platform, Native: native, Secret: credential.Secret}, nil
}

func teamCredentialPath(home, platform, native string) (string, error) {
	if platform != "codex" && platform != "claude" {
		return "", errors.New("team supports Codex and Claude identities")
	}
	if !uuidPattern.MatchString(native) {
		return "", errors.New("runtime identity must be a UUID")
	}
	if home == "" {
		return "", errors.New("team home is empty")
	}
	return filepath.Join(home, "team", platform, strings.ToLower(native)+".json"), nil
}

func (c *command) teamOperation(ctx context.Context, op string, args []string) error {
	if c.getenv == nil {
		c.getenv = os.Getenv
	}
	fs := flag.NewFlagSet("team "+op, flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	platformFlag := fs.String("platform", "", "native platform when multiple identities are available")
	project := fs.String("project", "", "project display name for create or join; use UUID when names collide")
	alias := fs.String("alias", "", "member address without @")
	role := fs.String("role", "", "short role description")
	selfOnly := fs.Bool("self-only", false, "update only this verified session's role")
	peer := fs.String("peer", "", "native session name")
	query := fs.String("query", "", "member search query")
	target := fs.String("target", "", "member address")
	targetName := fs.String("target-name", "", "exact native session name, including names beginning with @")
	textValue := fs.String("text", "", "message text")
	id := fs.String("id", "", "message ID")
	ref := fs.String("ref", "", "reply to the original sender; omit for a new task to another member")
	state := fs.String("state", "", "delivery state")
	challenge := fs.String("challenge", "", "verification challenge")
	cursor := fs.String("cursor", "", "page cursor")
	limit := fs.Int("limit", 0, "page size")
	nativeTool := fs.Bool("native-tool", true, "request native tool delivery; use --native-tool=false to use Codex queue")
	version := fs.Int("version", 0, "expected main role version")
	confirm := fs.Bool("confirm", false, "explicitly acknowledge one team event (events only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(teamUsage)
	}
	if op == "create" || op == "join" {
		return c.teamJoin(ctx, op, *platformFlag, *project, *alias, *role, *peer)
	}
	if op == "main" {
		return c.teamSetMain(ctx, *project, *target, *version)
	}
	if op == "status" {
		return c.teamStatus(ctx, fs, id, state, cursor, limit)
	}
	if op == "recover" {
		return c.teamRecover(ctx, fs, cursor, limit)
	}
	if op == "result" {
		if !teamRefPattern.MatchString(*id) || (*state != "ATTEMPTED" && *state != "UNKNOWN") {
			return errors.New("team result requires --id and --state ATTEMPTED|UNKNOWN")
		}
		req, err := c.teamCurrentIdentity()
		if err != nil {
			return err
		}
		req.Op, req.ID, req.State = op, *id, *state
		return c.teamCallPrint(ctx, req)
	}
	if op == "leave" {
		return c.teamLeave(ctx, *state, *project, *id, *version)
	}
	if op == "events" {
		allowed := map[string]bool{"project": true, "cursor": true, "limit": true, "id": true, "confirm": true}
		var unrelated string
		var cursorUsed, limitUsed bool
		fs.Visit(func(f *flag.Flag) {
			if !allowed[f.Name] && unrelated == "" {
				unrelated = f.Name
			}
			if f.Name == "cursor" {
				cursorUsed = true
			}
			if f.Name == "limit" {
				limitUsed = true
			}
		})
		if unrelated != "" {
			return fmt.Errorf("team events does not accept --%s", unrelated)
		}
		if *confirm && *id == "" {
			return errors.New("team events --confirm requires --id and cannot be combined with paging options")
		}
		if !*confirm && *id != "" {
			return errors.New("team events --id is a write; use team events for the read-only list, or team events --confirm --id N to acknowledge explicitly")
		}
		if *confirm && (cursorUsed || limitUsed) {
			return errors.New("team events --confirm --id cannot be combined with --cursor or --limit")
		}
		return c.teamEvents(ctx, *project, *cursor, *limit, *id)
	}
	if op == "profile" {
		var selfOnlyUsed, projectUsed, aliasUsed bool
		var unrelated string
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "self-only":
				selfOnlyUsed = true
			case "project":
				projectUsed = true
			case "alias":
				aliasUsed = true
			case "role":
			default:
				if unrelated == "" {
					unrelated = f.Name
				}
			}
		})
		if unrelated != "" {
			return fmt.Errorf("team profile does not accept --%s", unrelated)
		}
		if selfOnlyUsed || projectUsed || aliasUsed {
			if !selfOnlyUsed || !*selfOnly || !projectUsed || !aliasUsed || !uuidPattern.MatchString(*project) || strings.TrimSpace(*project) != *project || !teamProfileAliasPattern.MatchString(*alias) || *alias == "master" {
				return errors.New("scoped team profile requires --self-only --project <UUID> --alias <exact personal alias>; dynamic master aliases are not allowed")
			}
			if strings.TrimSpace(*role) == "" {
				return errors.New("team profile requires a nonblank --role")
			}
			req, err := c.teamCurrentIdentity()
			if err != nil {
				return err
			}
			req.Op, req.Project, req.Alias, req.Role = "profile-bound", strings.ToLower(*project), *alias, *role
			return c.teamCallPrint(ctx, req)
		}
	}
	confirmUsed := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "confirm" {
			confirmUsed = true
		}
	})
	if confirmUsed {
		return fmt.Errorf("team %s does not accept --confirm", op)
	}

	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op = op
	switch op {
	case "verify":
		if *challenge == "" {
			return errors.New("team verify requires --challenge")
		}
		req.Challenge = *challenge
		if req.Platform == "claude" {
			peer := strings.TrimSpace(c.getenv("AGENTLINK_CLAUDE_PEER"))
			if peer != "" && !teamClaudePeerPattern.MatchString(peer) {
				return errors.New("AGENTLINK_CLAUDE_PEER must be an al- plus 12-hex Claude peer name")
			}
			req.Peer = peer
		}
	case "whoami":
	case "members":
		return c.teamNamedList(ctx, req, "")
	case "find":
		if strings.TrimSpace(*query) == "" {
			return errors.New("team find requires --query")
		}
		return c.teamNamedList(ctx, req, *query)
	case "profile":
		if strings.TrimSpace(*role) == "" {
			return errors.New("team profile requires a nonblank --role")
		}
		req.Role = *role
	case "inbox":
		req.Cursor, req.Limit = *cursor, *limit
		if *id != "" {
			if op != "inbox" || !teamRefPattern.MatchString(*id) {
				return errors.New("team inbox --id requires a message UUID")
			}
			req.ID = *id
		}
	case "ack", "consume":
		if !teamRefPattern.MatchString(*id) {
			return fmt.Errorf("team %s requires a message UUID --id", op)
		}
		req.ID = *id
	case "close-unknown":
		if !teamRefPattern.MatchString(*id) {
			return errors.New("team close-unknown requires a message UUID --id")
		}
		req.ID = *id
	case "send":
		var targetUsed, targetNameUsed bool
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "target" {
				targetUsed = true
			}
			if f.Name == "target-name" {
				targetNameUsed = true
			}
		})
		if targetUsed && targetNameUsed {
			return errors.New("team send accepts only one of --target and --target-name")
		}
		if targetNameUsed && strings.TrimSpace(*targetName) == "" {
			return errors.New("team send --target-name requires a nonblank native session name")
		}
		return c.teamSend(ctx, req, *target, *targetName, *textValue, *id, *ref, *nativeTool)
	default:
		return fmt.Errorf("unknown team operation %q", op)
	}
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamLeave(ctx context.Context, state, project, id string, version int) error {
	if state == "" {
		if project != "" || id != "" || version != 0 {
			return errors.New("team leave preview accepts no --project, --id, or --version")
		}
	} else {
		switch state {
		case "begin", "cancel", "finish", "withdraw":
		default:
			return errors.New("team leave --state must be begin|cancel|finish|withdraw")
		}
		if !teamRefPattern.MatchString(project) || !teamRefPattern.MatchString(id) || version < 1 {
			return errors.New("team leave --state requires --project UUID --id memberUUID --version N")
		}
	}
	platform, nativeID, err := c.teamRuntimeIdentity("")
	if err != nil {
		return err
	}
	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	path, err := teamCredentialPath(home, platform, nativeID)
	if err != nil {
		return err
	}
	unlock, err := lockTeamIdentity(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	req, err := teamIdentity(home, platform, nativeID)
	if err != nil {
		return err
	}
	req.Op, req.State = "leave", state
	if state != "" {
		req.Project, req.ID, req.Limit = project, id, version
	}
	response, err := teamCallCLI(ctx, home, req)
	if err != nil {
		return err
	}
	if err := printTeamResponse(c.stdout, response); err != nil {
		return err
	}
	if strings.EqualFold(response.State, "BLOCKED") && (response.Counts["incoming"] != 0 || response.Counts["outgoing"] != 0) {
		return errors.New("unsettled messages block exit; inspect team inbox and status, resolve or hand off outstanding work, then preview again")
	}
	return nil
}

func (c *command) teamEvents(ctx context.Context, project, cursor string, limit int, id string) error {
	if project != "" && !teamRefPattern.MatchString(project) {
		return errors.New("team events --project requires a project UUID")
	}
	if limit < 0 || limit > 100 {
		return errors.New("team events --limit must be between 0 and 100")
	}
	if cursor != "" {
		if !teamEventIDPattern.MatchString(cursor) {
			return errors.New("team events --cursor requires a positive decimal event ID")
		}
		if _, err := strconv.ParseInt(cursor, 10, 64); err != nil {
			return errors.New("team events --cursor must fit a positive 64-bit event ID")
		}
	}
	if id != "" {
		if cursor != "" || limit != 0 {
			return errors.New("team events --id cannot be combined with --cursor or --limit")
		}
		if !teamEventIDPattern.MatchString(id) {
			return errors.New("team events --id requires a positive event number")
		}
		if _, err := strconv.ParseInt(id, 10, 64); err != nil {
			return errors.New("team events --id must fit a positive 64-bit event number")
		}
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op, req.Project, req.Cursor, req.Limit, req.ID = "events", project, cursor, limit, id
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamJoin(ctx context.Context, op, platformFlag, project, alias, role, peer string) error {
	platform, nativeID, err := c.teamRuntimeIdentity(platformFlag)
	if err != nil {
		return err
	}
	if project == "" {
		return fmt.Errorf("team %s requires --project", op)
	}
	if peer == "" {
		peer = strings.TrimSpace(c.getenv("AGENTLINK_CLAUDE_PEER"))
	}
	needsClaudeRecovery := platform == "claude" && peer == ""
	if peer != "" && (platform != "claude" || !teamClaudePeerPattern.MatchString(peer)) {
		return errors.New("AGENTLINK_CLAUDE_PEER must be an al- plus 12-hex Claude peer name")
	}
	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	path, err := teamCredentialPath(home, platform, nativeID)
	if err != nil {
		return err
	}
	unlock, err := lockTeamIdentity(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	credential, err := teamCredentialAt(path)
	if err != nil {
		return err
	}
	var response team.Response
	for attempt := 0; ; attempt++ {
		req := team.Request{Op: op, Project: project, Platform: platform, Native: nativeID, Secret: credential.Secret, Alias: alias, Role: role, Peer: peer}
		response, err = teamCallCLI(ctx, home, req)
		if !errors.Is(err, team.ErrRetiredCredential) || attempt != 0 {
			if err != nil {
				return err
			}
			break
		}
		credential, err = rotateTeamCredential(path, credential.Secret)
		if err != nil {
			return err
		}
	}
	// Challenges are sent to the session by the receiver; never expose them in CLI output.
	response.Challenge = ""
	resumeCommand, resumeNote := "", ""
	if needsClaudeRecovery && (strings.EqualFold(response.State, "PENDING") || strings.EqualFold(response.Self.State, "PENDING")) {
		resumeCommand, resumeNote = teamClaudeRecoveryHint(nativeID)
	}
	return printTeamJoinResponse(c.stdout, response, project, resumeCommand, resumeNote)
}

// rotateTeamCredential is called only after the service rejects the submitted
// credential as retired, while the caller holds the native identity lock.
func rotateTeamCredential(path, rejected string) (teamCredential, error) {
	var current teamCredential
	if err := readLimitedJSONFile(path, &current, true); err != nil {
		return teamCredential{}, fmt.Errorf("reread team credential: %w", err)
	}
	if current.Secret == "" {
		return teamCredential{}, errors.New("invalid team credential")
	}
	if current.Secret != rejected {
		return current, nil
	}
	secret, err := randomToken()
	if err != nil {
		return teamCredential{}, err
	}
	data, err := json.Marshal(teamCredential{Secret: secret})
	if err != nil {
		return teamCredential{}, err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".rotate-*")
	if err != nil {
		return teamCredential{}, err
	}
	defer os.Remove(temp.Name())
	writeErr := writeReservedFile(temp, append(data, '\n'))
	closeErr := temp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return teamCredential{}, fmt.Errorf("save rotated team credential: %w", err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return teamCredential{}, fmt.Errorf("replace retired team credential: %w", err)
	}
	return teamCredential{Secret: secret}, nil
}

func lockTeamIdentity(ctx context.Context, path string) (func(), error) {
	const attempts = 100
	const delay = 100 * time.Millisecond
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		unlock, err := lockStateFile(path)
		if err == nil {
			return unlock, nil
		}
		lastErr = err
		if attempt+1 == attempts {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, fmt.Errorf("team identity is busy; retry the command: %w", lastErr)
}

func (c *command) teamSetMain(ctx context.Context, project, target string, version int) error {
	if !teamRefPattern.MatchString(project) {
		return errors.New("team main requires a project UUID")
	}
	if !strings.HasPrefix(target, "@") || len(strings.TrimPrefix(target, "@")) == 0 || strings.ContainsAny(target, " \t\r\n") {
		return errors.New("team main requires --target @address")
	}
	if version < 1 {
		return errors.New("team main requires a positive --version")
	}
	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	if err := teamConfirmMainCLI(project, target, version); err != nil {
		return err
	}
	secret, err := readToken(filepath.Join(home, "main-admin.key"))
	if err != nil {
		return fmt.Errorf("read main administrator key: %w", err)
	}
	response, err := teamCallCLI(ctx, home, team.Request{
		Op: "set-main", Project: project, Target: target, Limit: version, Secret: secret,
	})
	if err != nil {
		return err
	}
	return printTeamResponse(c.stdout, response)
}

func printTeamJoinResponse(out io.Writer, response team.Response, requestedProject, resumeCommand, resumeNote string) error {
	return printTeamResponseWithRecovery(out, response, requestedProject, resumeCommand, resumeNote, true)
}

func printTeamResponseWithRecovery(out io.Writer, response team.Response, requestedProject, resumeCommand, resumeNote string, includeJoinHint bool) error {
	name := strings.TrimSpace(response.Name)
	if name == "" {
		name = strings.TrimSpace(requestedProject)
	}
	projectID := response.Project
	if projectID == "" && teamRefPattern.MatchString(requestedProject) {
		projectID = requestedProject
	}
	response.Challenge = ""
	pending := strings.EqualFold(response.State, "PENDING") || strings.EqualFold(response.Self.State, "PENDING")
	if pending {
		response.RoleHint = pendingRoleHint(resumeCommand != "" || resumeNote != "")
	} else if response.RoleHint == "" {
		response.RoleHint = teamRoleSyncHint(response)
	}
	data, err := json.Marshal(response)
	if err != nil {
		return err
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if includeJoinHint && name != "" && projectID != "" {
		value["join_hint"] = fmt.Sprintf("agentlink team join --project %q (同名项目无法唯一定位时，使用 UUID %q)", name, projectID)
	}
	if resumeCommand != "" {
		value["resume_command"] = resumeCommand
	}
	if resumeNote != "" {
		value["resume_note"] = resumeNote
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return printJSON(out, encoded)
}

func teamClaudeRecoveryHint(nativeID string) (string, string) {
	workingDir, err := os.Getwd()
	if err != nil {
		return "", "无法定位当前工作目录。请到安全点后正常退出本会话，手工确认 scripts\\Start-TeamClaude.ps1 的位置后再使用；不会自动终止客户端。"
	}
	exe, err := os.Executable()
	if err != nil {
		return "", "无法定位 AgentLink 可执行文件。请到安全点后正常退出本会话，手工确认 scripts\\Start-TeamClaude.ps1 的位置后再使用；不会自动终止客户端。"
	}
	return teamClaudeRecoveryHintFrom(nativeID, workingDir, exe)
}

func teamClaudeRecoveryHintFrom(nativeID, workingDir, exe string) (string, string) {
	if exe != "" {
		if absoluteExe, absErr := filepath.Abs(exe); absErr == nil {
			exe = absoluteExe
		}
	}
	workingDir, err := filepath.Abs(workingDir)
	if err != nil {
		return "", "无法定位当前工作目录。请到安全点后正常退出本会话，手工确认 scripts\\Start-TeamClaude.ps1 的位置后再使用；不会自动终止客户端。"
	}
	if script := findTeamClaudeScript(workingDir, exe); script != "" {
		command := "Set-Location -LiteralPath " + quotePowerShellLiteral(workingDir) + "; & " + quotePowerShellLiteral(script) + " -Session " + quotePowerShellLiteral(nativeID)
		if exe != "" {
			command += " -Exe " + quotePowerShellLiteral(exe)
		}
		return command, "先保存工作；到安全点后在原工作目录安全退出当前 Claude 终端，然后原样运行此 PowerShell 命令。不要新开其他会话、不要复制挑战值。命令完成后确认 AgentLink 本地开发 Channel 已加载并获准；不会自动终止客户端。若执行策略阻止脚本，可回到 AgentLink 启动菜单使用第 7 项，在原工作目录启动 Claude 通道，并填写当前原会话 UUID，不要留空。"
	}
	return "", "找不到启动脚本。请到安全点后正常退出本会话，手工确认 AgentLink 仓库中 scripts\\Start-TeamClaude.ps1 的位置，再使用当前会话 UUID 和 AgentLink 可执行文件路径启动；不会自动终止客户端。"
}

func findTeamClaudeScript(workingDir, exe string) string {
	for _, start := range []string{exe, workingDir} {
		if start == "" {
			continue
		}
		start, err := filepath.Abs(start)
		if err != nil {
			continue
		}
		if info, statErr := os.Stat(start); statErr == nil && !info.IsDir() {
			start = filepath.Dir(start)
		}
		for dir := start; ; dir = filepath.Dir(dir) {
			candidate := filepath.Join(dir, "scripts", "Start-TeamClaude.ps1")
			if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
				if abs, absErr := filepath.Abs(candidate); absErr == nil {
					return abs
				}
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
		}
	}
	return ""
}

func quotePowerShellLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func teamCredentialAt(path string) (teamCredential, error) {
	var credential teamCredential
	if err := readLimitedJSONFile(path, &credential, true); err == nil {
		if credential.Secret == "" {
			return teamCredential{}, errors.New("invalid team credential")
		}
		return credential, nil
	} else if !os.IsNotExist(err) {
		return teamCredential{}, fmt.Errorf("read team credential: %w", err)
	}
	secret, err := randomToken()
	if err != nil {
		return teamCredential{}, err
	}
	data, err := json.Marshal(teamCredential{Secret: secret})
	if err != nil {
		return teamCredential{}, err
	}
	if err := writePrivateFile(path, append(data, '\n')); err != nil {
		if !os.IsExist(err) {
			return teamCredential{}, fmt.Errorf("save team credential: %w", err)
		}
		if err := readLimitedJSONFile(path, &credential, true); err != nil {
			return teamCredential{}, fmt.Errorf("read existing team credential: %w", err)
		}
		if credential.Secret == "" {
			return teamCredential{}, errors.New("invalid team credential")
		}
		return credential, nil
	}
	return teamCredential{Secret: secret}, nil
}

func (c *command) teamCurrentIdentity() (team.Request, error) {
	platform, nativeID, err := c.teamRuntimeIdentity("")
	if err != nil {
		return team.Request{}, err
	}
	home, err := teamHomeCLI()
	if err != nil {
		return team.Request{}, err
	}
	return teamIdentity(home, platform, nativeID)
}

func (c *command) teamRuntimeIdentity(platformFlag string) (string, string, error) {
	claudeID := strings.TrimSpace(c.getenv("CLAUDE_CODE_SESSION_ID"))
	codexID := strings.TrimSpace(c.getenv("CODEX_THREAD_ID"))
	platform := platformFlag
	if platform == "codex" && claudeID != "" {
		return "", "", errors.New("Claude runtime identity is present; refusing an explicit Codex identity")
	}
	if platform == "" {
		if claudeID != "" {
			platform = "claude"
		} else if codexID != "" {
			platform = "codex"
		}
	}
	switch platform {
	case "claude":
		if claudeID == "" {
			return "", "", errors.New("runtime identity CLAUDE_CODE_SESSION_ID is unavailable")
		}
		return platform, strings.ToLower(claudeID), nil
	case "codex":
		if codexID == "" {
			return "", "", errors.New("runtime identity CODEX_THREAD_ID is unavailable")
		}
		return platform, strings.ToLower(codexID), nil
	default:
		return "", "", errors.New("no supported native runtime identity is available")
	}
}

func (c *command) teamSend(ctx context.Context, req team.Request, target, targetName, body, requestID, ref string, nativeTool bool) error {
	target = strings.TrimSpace(target)
	targetName = strings.TrimSpace(targetName)
	if (target != "" && targetName != "") || body == "" {
		return errors.New("team send requires exactly one recipient option and --text")
	}
	namedTarget := targetName != "" || target != "" && !strings.HasPrefix(target, "@")
	if !namedTarget && (target == "" || !strings.HasPrefix(target, "@")) {
		return errors.New("team send requires --target @alias, --target <native name>, or --target-name <native name>")
	}
	if len([]byte(body)) > 8<<10 {
		return errors.New("team message exceeds the 8 KiB limit")
	}
	if requestID == "" {
		var err error
		requestID, err = newTeamMessageID()
		if err != nil {
			return err
		}
	}
	if !teamMessageIDPattern.MatchString(requestID) {
		return errors.New("team send --id must be UnixSeconds-UUID")
	}
	if ref != "" && !teamRefPattern.MatchString(ref) {
		return errors.New("team send --ref must be a UUID")
	}
	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	originalTargetID := ""
	if namedTarget {
		name := targetName
		if name == "" {
			name = target
		}
		roster, members, err := c.teamNamedDirectory(ctx, home, req, "", false)
		if err != nil {
			return fmt.Errorf("resolve native session name locally: %w", err)
		}
		matches := exactTeamNamedMatches(members, name)
		candidates := teamNamedNameCandidates(members, name)
		switch len(matches) {
		case 0:
			return fmt.Errorf("no exact native session name match for %q; inspect team find --query or use an exact @address", strings.TrimSpace(name))
		case 1:
		default:
			return fmt.Errorf("native session name %q is ambiguous; ask the user to choose a member: %s", strings.TrimSpace(name), describeTeamNameCandidates(candidates))
		}
		if len(candidates) > len(matches) {
			return fmt.Errorf("native session name %q has a lossy display-name collision; ask the user to choose a member: %s", strings.TrimSpace(name), describeTeamNameCandidates(candidates))
		}
		selected := matches[0]
		if selected.ID == "" || selected.Alias == "" {
			return errors.New("native session name resolved without a valid member ID or address")
		}
		originalTargetID = selected.ID
		target = "@" + selected.Alias
		req.Project = roster.Project
	}
	resolve := req
	resolve.Op, resolve.Target, resolve.ID = "resolve", target, requestID
	if namedTarget {
		resolve.Query = originalTargetID
	}
	digest := sha256.Sum256([]byte(body))
	resolve.Ref, resolve.Text, resolve.Route = ref, "", ""
	resolve.Digest = hex.EncodeToString(digest[:])
	route, err := teamCallCLI(ctx, home, resolve)
	if err != nil {
		return fmt.Errorf("request_id %s: %w", requestID, err)
	}
	if namedTarget && (!strings.EqualFold(route.Project, req.Project) || route.Target != originalTargetID) {
		return errors.New("team resolve did not preserve the selected project and native-name target")
	}
	if strings.EqualFold(route.State, "REPLAY") {
		return printTeamResponse(c.stdout, route)
	}
	if route.Target == "" || (route.Route != "center" && route.Route != "native") {
		return errors.New("team resolve returned an invalid target or route")
	}
	send := req
	send.Op, send.Target, send.Query, send.Route, send.ID, send.Ref = "send", target, route.Target, route.Route, requestID, ref
	if route.Route == "native" && req.Platform == "codex" {
		if nativeTool {
			send.DeliveryMethod = "codex_thread"
		} else {
			send.DeliveryMethod = "codex_queue"
		}
	}
	if namedTarget {
		send.Query = originalTargetID
	}
	if route.Route == "center" {
		send.Text = body
		response, err := teamCallCLI(ctx, home, send)
		if err != nil {
			return fmt.Errorf("request_id %s: %w", requestID, err)
		}
		return printTeamResponse(c.stdout, response)
	}
	if route.Peer == "" {
		return errors.New("team native resolve did not return a peer")
	}
	send.Digest, send.Text = hex.EncodeToString(digest[:]), ""
	response, err := teamCallCLI(ctx, home, send)
	if err != nil {
		return fmt.Errorf("request_id %s: %w", requestID, err)
	}
	if response.State == "REPLAY" {
		return printTeamResponse(c.stdout, response)
	}
	if response.State != "CLAIMED" || response.Peer == "" || response.Peer != route.Peer {
		return errors.New("team native send was not claimed by the service")
	}
	if req.Platform == "claude" {
		payload := map[string]string{
			"native_tool": "SendMessage", "peer": response.Peer, "id": response.ID, "request_id": requestID,
			"instructions": "Use ListAgents to locate the exact peer, then call SendMessage exactly once. After that call, report only its invocation result with team result --id " + response.ID + " --state ATTEMPTED, or UNKNOWN if uncertain. Do not infer recipient receipt, retry, or report recipient ACK/consumption.",
			"content":      nativeTeamContent(response.ID, route.Self.Alias, body),
		}
		return printTeamValue(c.stdout, payload)
	}
	if req.Platform != "codex" {
		return errors.New("native direct send is unavailable for this platform")
	}
	if nativeTool {
		prompt := nativeTeamContent(response.ID, route.Self.Alias, body)
		payload := map[string]string{
			"native_tool":  "mcp__codex_app__send_message_to_thread",
			"threadId":     response.Peer,
			"prompt":       prompt,
			"hostId":       "local",
			"id":           response.ID,
			"request_id":   requestID,
			"instructions": "Send this prompt exactly once to threadId. Record only the sender's invocation result with team result --id " + response.ID + " --state ATTEMPTED, or UNKNOWN if uncertain. Do not claim recipient receipt or retry.",
		}
		return printTeamValue(c.stdout, payload)
	}
	exe, err := teamDesktopCodexCLI(ctx)
	if err != nil {
		return err
	}
	message := nativeTeamContent(response.ID, route.Self.Alias, body)
	callStarted := time.Now()
	runErr := teamRunCodex(ctx, exe, route.Peer, message)
	callMS := time.Since(callStarted).Milliseconds()
	if runErr != nil {
		reason := "CODEX_QUEUE_FAILED"
		if errors.Is(runErr, errTeamCodexQueueTimeout) {
			reason = "CODEX_QUEUE_TIMEOUT"
		}
		_, reportErr := teamCallCLI(ctx, home, team.Request{Op: "result", Platform: req.Platform, Native: req.Native, Secret: req.Secret, ID: response.ID, State: "UNKNOWN", Reason: reason, CallMS: &callMS})
		if reportErr != nil {
			return fmt.Errorf("request_id %s; message_id %s; native delivery outcome unknown; result could not be recorded", requestID, response.ID)
		}
		return fmt.Errorf("request_id %s; message_id %s; native delivery outcome unknown", requestID, response.ID)
	}
	result, err := teamCallCLI(ctx, home, team.Request{Op: "result", Platform: req.Platform, Native: req.Native, Secret: req.Secret, ID: response.ID, State: "ATTEMPTED", CallMS: &callMS})
	if err != nil {
		return fmt.Errorf("request_id %s: %w", requestID, err)
	}
	return printTeamResponse(c.stdout, result)
}

// Native SendMessage content marks the sender and durable message ID for dedupe.
func nativeTeamContent(messageID, from, body string) string {
	return fmt.Sprintf("[AgentLink peer message %s from %s]\nBefore acting, verify the project and sender authorization and this exact message ID. First run `agentlink team status --id %s`; if status cannot be checked, stop and verify. If the message is consumed or closed, stop. If it is ACKED, continue only from its saved work record; if that record is missing, stop and verify with the sender, and do not repeat completed side effects. For an unprocessed message, acknowledge with `agentlink team ack --id %s` only after actually receiving this exact original body and verifying authorization. Then save the work record and required follow-up, handle unfinished work, and consume with `agentlink team consume --id %s` after it is reliably saved. Do not consume it just because it arrived. If the original body is missing or status shows prior processing without a work record, stop and ask the sender to verify.\n\n%s", messageID, from, messageID, messageID, messageID, body)
}

func newTeamMessageID() (string, error) {
	secret, err := randomToken()
	if err != nil {
		return "", err
	}
	// randomToken is URL-safe base64; derive a UUID-shaped suffix without a counter.
	var suffix [16]byte
	for i := range suffix {
		if i < len(secret) {
			suffix[i] = secret[i]
		}
	}
	suffix[6] = suffix[6]&0x0f | 0x40
	suffix[8] = suffix[8]&0x3f | 0x80
	return fmt.Sprintf("%d-%08x-%04x-%04x-%04x-%012x", time.Now().Unix(), suffix[0:4], suffix[4:6], suffix[6:8], suffix[8:10], suffix[10:16]), nil
}

func runTeamCodex(ctx context.Context, exe, peer, body string) error {
	callCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	err := exec.CommandContext(callCtx, exe, "queue", "--thread", peer, "--message", body).Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
		return errTeamCodexQueueTimeout
	}
	return err
}

var errTeamCodexQueueTimeout = errors.New("Codex queue call timed out")

func (c *command) teamStatus(ctx context.Context, fs *flag.FlagSet, id, state, cursor *string, limit *int) error {
	var idUsed, stateUsed, cursorUsed, limitUsed bool
	var confirmUsed bool
	var unrelated string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "id":
			idUsed = true
		case "state":
			stateUsed = true
		case "cursor":
			cursorUsed = true
		case "limit":
			limitUsed = true
		case "confirm":
			confirmUsed = true
		default:
			if unrelated == "" {
				unrelated = f.Name
			}
		}
	})
	if confirmUsed {
		return errors.New("team status does not accept --confirm")
	}
	if idUsed {
		if unrelated != "" {
			return fmt.Errorf("team status --id does not accept --%s", unrelated)
		}
		if !teamRefPattern.MatchString(*id) {
			return errors.New("team status --id requires a message UUID")
		}
		if stateUsed || cursorUsed || limitUsed {
			return errors.New("team status --id cannot be combined with --state, --cursor, or --limit")
		}
		req, err := c.teamDiagnosticIdentity()
		if err != nil {
			return err
		}
		req.Op, req.ID = "status-id", strings.ToLower(*id)
		return c.teamDiagnosticCallPrint(ctx, req)
	}
	if stateUsed {
		if unrelated != "" {
			return fmt.Errorf("team status --state does not accept --%s", unrelated)
		}
		if *state != "UNKNOWN" {
			return errors.New("team status --state supports only UNKNOWN")
		}
		req, err := c.teamDiagnosticIdentity()
		if err != nil {
			return err
		}
		req.Op, req.Cursor, req.Limit = "status-unknown", *cursor, *limit
		return c.teamDiagnosticCallPrint(ctx, req)
	}
	// Preserve the existing status pagination and count behavior.
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	req.Op, req.Cursor, req.Limit = "status", *cursor, *limit
	return c.teamCallPrint(ctx, req)
}

func (c *command) teamRecover(ctx context.Context, fs *flag.FlagSet, cursor *string, limit *int) error {
	var cursorUsed, limitUsed bool
	var unrelated string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "cursor":
			cursorUsed = true
		case "limit":
			limitUsed = true
		default:
			if unrelated == "" {
				unrelated = f.Name
			}
		}
	})
	if unrelated != "" {
		return fmt.Errorf("team recover does not accept --%s", unrelated)
	}
	if !limitUsed {
		*limit = 8
	}
	if *limit < 1 || *limit > 16 {
		return errors.New("team recover --limit must be between 1 and 16")
	}
	if cursorUsed {
		if !regexp.MustCompile(`^(0|[1-9][0-9]*)$`).MatchString(*cursor) {
			return errors.New("team recover --cursor requires a nonnegative sequence number")
		}
		if _, err := strconv.ParseInt(*cursor, 10, 64); err != nil {
			return errors.New("team recover --cursor must fit a nonnegative 64-bit sequence number")
		}
	}
	if !cursorUsed {
		*cursor = "0"
	}
	req, err := c.teamDiagnosticIdentity()
	if err != nil {
		return err
	}
	home, err := teamHomePath()
	if err != nil {
		return errors.New("could not locate the current Team service")
	}
	req.Op, req.Cursor, req.Limit = "recover", *cursor, *limit
	response, err := teamCallCLI(ctx, home, req)
	if err != nil {
		if errors.Is(err, errTeamIncompatible) {
			return errTeamIncompatible
		}
		return errors.New("team recover failed; check the current identity and running R6.4 service")
	}
	if !uuidPattern.MatchString(response.Project) {
		return errors.New("team recover returned an invalid project")
	}
	return printTeamRecovery(c.stdout, response)
}

func printTeamRecovery(w io.Writer, response team.Response) error {
	type recoveryMessage struct {
		ID            string `json:"id"`
		From          string `json:"from"`
		To            string `json:"to"`
		Route         string `json:"route"`
		State         string `json:"state"`
		CreatedAt     int64  `json:"created_at,omitempty"`
		UpdatedAt     int64  `json:"updated_at,omitempty"`
		ClaimUntil    int64  `json:"claim_until,omitempty"`
		AckedAt       int64  `json:"acked_at,omitempty"`
		UnknownAt     int64  `json:"unknown_at,omitempty"`
		UnknownReason string `json:"unknown_reason,omitempty"`
		Guidance      string `json:"guidance"`
	}
	out := struct {
		Project  string            `json:"project"`
		Messages []recoveryMessage `json:"messages"`
		Cursor   string            `json:"cursor"`
	}{Project: response.Project, Messages: make([]recoveryMessage, 0, len(response.Messages)), Cursor: response.Cursor}
	for _, message := range response.Messages {
		if !teamRefPattern.MatchString(message.ID) || (message.Route != "center" && message.Route != "native") {
			return errors.New("team recover returned an invalid message")
		}
		entry := recoveryMessage{ID: message.ID, From: message.From, To: message.To, Route: message.Route, State: message.State, CreatedAt: message.CreatedAt, UpdatedAt: message.UpdatedAt, ClaimUntil: message.ClaimUntil, AckedAt: message.AckedAt, UnknownAt: message.UnknownAt}
		if message.UnknownReason != "" {
			entry.UnknownReason = safeTeamReason(message.UnknownReason)
		}
		switch message.State {
		case "QUEUED", "CLAIMED", "ATTEMPTED":
			entry.Guidance = "In flight: wait and check this same ID with `agentlink team status --id " + message.ID + "`; do not resend."
		case "UNKNOWN":
			if message.Route == "center" {
				entry.Guidance = "Check the original text with `agentlink team inbox --id " + message.ID + "` and status. Verify this ID and sender authorization. If this exact body was received and status shows no prior processing, acknowledge; then save the work record before continuing or consuming. If status shows prior processing without a record, stop and verify."
			} else {
				entry.Guidance = "Check the native incoming message and status for this exact ID; do not acknowledge from this envelope alone. If the exact body was received and status shows no prior processing, acknowledge and then save the work record. If status shows prior processing without a record, or the body is missing, stop and verify with the sender."
			}
		case "ACKED":
			entry.Guidance = "Check the saved work record; if missing, stop and verify with the sender. Otherwise continue unfinished work and do not repeat completed side effects."
		default:
			return errors.New("team recover returned an unsupported message state")
		}
		out.Messages = append(out.Messages, entry)
	}
	return printTeamValue(w, out)
}

func safeTeamReason(reason string) string {
	switch reason {
	case "SERVICE_RESTART", "CODEX_QUEUE_TIMEOUT", "CODEX_QUEUE_FAILED", "CLAUDE_CHANNEL_FAILED", "ACK_TIMEOUT", "CLAIM_TIMEOUT", "SENDER_REPORTED_UNKNOWN", "CENTER_REPORTED_UNKNOWN":
		return reason
	default:
		return "UNKNOWN"
	}
}

func (c *command) teamDiagnosticCallPrint(ctx context.Context, req team.Request) error {
	home, err := teamHomePath()
	if err != nil {
		return errors.New("could not locate the current Team service")
	}
	response, err := teamCallCLI(ctx, home, req)
	if err != nil {
		if errors.Is(err, errTeamIncompatible) {
			return errTeamIncompatible
		}
		if strings.Contains(err.Error(), "team service is not running") || strings.Contains(err.Error(), "team service is not responding") {
			return err
		}
		if strings.Contains(err.Error(), "team service returned HTTP 400") {
			return errors.New("message status is unavailable or not visible; check project, permissions, retention, and R6.3 service version")
		}
		return errors.New("team message status query failed; check the current identity and running service")
	}
	if req.Op == "status-id" && (len(response.Messages) != 1 || response.Messages[0].ID != req.ID) {
		return errors.New("team message status query returned an invalid result")
	}
	clean := struct {
		Project  string         `json:"project,omitempty"`
		Cursor   string         `json:"cursor,omitempty"`
		Messages []team.Message `json:"messages"`
	}{Project: response.Project, Cursor: response.Cursor, Messages: make([]team.Message, 0, len(response.Messages))}
	for _, message := range response.Messages {
		clean.Messages = append(clean.Messages, team.Message{
			ID: message.ID, From: message.From, To: message.To, Route: message.Route, State: message.State,
			CreatedAt: message.CreatedAt, UpdatedAt: message.UpdatedAt, ClaimUntil: message.ClaimUntil,
			AckedAt: message.AckedAt, ConsumedAt: message.ConsumedAt, UnknownReason: message.UnknownReason,
			UnknownAt: message.UnknownAt, UnknownFrom: message.UnknownFrom, UnknownWaitSeconds: message.UnknownWaitSeconds,
			LateAckAt: message.LateAckAt,
		})
	}
	return printTeamValue(c.stdout, clean)
}

func (c *command) teamDiagnosticIdentity() (team.Request, error) {
	platform, nativeID, err := c.teamRuntimeIdentity("")
	if err != nil {
		return team.Request{}, errors.New("could not read the current Team identity")
	}
	home, err := teamHomePath()
	if err != nil {
		return team.Request{}, errors.New("could not read the current Team identity")
	}
	req, err := teamIdentity(home, platform, nativeID)
	if err != nil {
		return team.Request{}, errors.New("could not read the current Team identity")
	}
	return req, nil
}

func (c *command) teamCallPrint(ctx context.Context, req team.Request) error {
	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	response, err := teamCallCLI(ctx, home, req)
	if err != nil {
		return err
	}
	pending := strings.EqualFold(response.State, "PENDING") || strings.EqualFold(response.Self.State, "PENDING")
	if pending && req.Op == "whoami" && req.Platform == "claude" && strings.TrimSpace(c.getenv("AGENTLINK_CLAUDE_PEER")) == "" {
		resumeCommand, resumeNote := teamClaudeRecoveryHint(req.Native)
		return printTeamResponseWithRecovery(c.stdout, response, "", resumeCommand, resumeNote, false)
	}
	if pending {
		response.RoleHint = pendingRoleHint(false)
	} else if response.RoleHint == "" && roleHintOperation(req.Op) {
		response.RoleHint = teamRoleSyncHint(response)
	}
	return printTeamResponse(c.stdout, response)
}

func roleHintOperation(op string) bool {
	switch op {
	case "whoami", "members", "verify", "inbox", "status":
		return true
	default:
		return false
	}
}

func teamRoleSyncHint(response team.Response) string {
	project := response.Self.Project
	if project == "" {
		project = response.Project
	}
	alias := strings.TrimPrefix(response.Self.Alias, "@")
	hint := "职责同步：接受新任务，或职责、工作范围发生变化时，请本会话在下一次协作操作前更新自己职责并再次 team whoami 核对；任务暂未变化时保留现值。旧职责空白但能从用户明确分工和当前上下文确定时，请补登记，否则保留空白。重连不会覆盖分工。若状态为 PENDING，先完成验证，不要提交职责。"
	if project == "" || alias == "" || !teamProfileAliasPattern.MatchString(alias) || !uuidPattern.MatchString(project) {
		return hint + " 请先用新版 team whoami 核实项目 UUID、个人地址与 role_source；信息缺失或不符时停止。"
	}
	return hint + fmt.Sprintf(" 已核实后使用原安装 AgentLink 可执行文件执行 team profile --self-only --project %s --alias %s --role \"<职责>\"，随后再次 team whoami 读回确认。", strings.ToLower(project), alias)
}

func pendingRoleHint(hasRecovery bool) string {
	if hasRecovery {
		return "PENDING：优先按 resume_command 和 resume_note 在原会话恢复，并原样向用户交付恢复命令；只有没有恢复要求时才等待原生挑战。不要执行职责登记或复制挑战值。"
	}
	return "PENDING：当前没有通道恢复要求，仅等待原生挑战并完成验证。不要执行职责登记或复制挑战值。"
}

func printTeamResponse(out io.Writer, response team.Response) error {
	response.Challenge = ""
	return printTeamValue(out, response)
}

var teamProfileAliasPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func printTeamValue(out io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return printJSON(out, data)
}
