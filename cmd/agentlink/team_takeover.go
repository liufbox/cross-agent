package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"agentlink/internal/team"
)

var (
	teamConfirmTakeoverCLI        = confirmTeamTakeover
	teamTakeoverInspectClaude     = inspectLocalClaudeSession
	teamTakeoverCodexActiveWindow = 90 * time.Second
	teamTakeoverClaudeChanWindow  = 60 * time.Second
	claudeProjectEncodeRex        = regexp.MustCompile(`[^a-zA-Z0-9]+`)
	claudeProjectExactEncodeRex   = regexp.MustCompile(`[^a-zA-Z0-9]`)
)

// discoverCrossAgentContext returns verified, existing read-only file paths
// for project memory docs and the predecessor session's local transcript. It
// never reads file contents or returns credentials.
func discoverCrossAgentContext(home, workingDir, worktree, fromPlatform, fromNative string) (memoryPaths []string, prevSessionLog string) {
	seen := make(map[string]bool)
	addFile := func(p string) {
		p = filepath.Clean(strings.TrimSpace(p))
		if p == "" || !filepath.IsAbs(p) {
			return
		}
		key := strings.ToLower(p)
		if seen[key] {
			return
		}
		info, err := os.Lstat(p)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return
		}
		seen[key] = true
		memoryPaths = append(memoryPaths, p)
	}

	roots := make([]string, 0, 2)
	if strings.TrimSpace(worktree) != "" {
		roots = append(roots, worktree)
	}
	if strings.TrimSpace(workingDir) != "" && !strings.EqualFold(filepath.Clean(workingDir), filepath.Clean(worktree)) {
		roots = append(roots, workingDir)
	}
	docCandidates := []string{
		"AGENTS.md",
		"CLAUDE.md",
		filepath.Join("docs", "protocol.md"),
		filepath.Join("docs", "spec.md"),
	}
	for _, root := range roots {
		for _, rel := range docCandidates {
			addFile(filepath.Join(root, rel))
		}
	}

	claudeRoot := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if claudeRoot == "" {
		if uh, err := os.UserHomeDir(); err == nil && uh != "" {
			claudeRoot = filepath.Join(uh, ".claude")
		}
	}
	if claudeRoot != "" && filepath.IsAbs(claudeRoot) {
		projectsDir := filepath.Join(claudeRoot, "projects")
		claudeMemAdded := 0
		for _, root := range roots {
			cleanRoot := filepath.Clean(root)
			exactEncoded := strings.Trim(claudeProjectExactEncodeRex.ReplaceAllString(cleanRoot, "-"), "-")
			collapsed := strings.Trim(claudeProjectEncodeRex.ReplaceAllString(cleanRoot, "-"), "-")
			candidates := make([]string, 0, 4)
			for _, enc := range []string{exactEncoded, collapsed} {
				if enc == "" {
					continue
				}
				candidates = append(candidates,
					filepath.Join(projectsDir, enc, "memory"),
					filepath.Join(projectsDir, "-"+enc, "memory"),
				)
			}
			for _, memDir := range candidates {
				if claudeMemAdded >= 20 {
					break
				}
				addFile(filepath.Join(memDir, "MEMORY.md"))
				entries, err := os.ReadDir(memDir)
				if err != nil {
					continue
				}
				names := make([]string, 0, len(entries))
				for _, entry := range entries {
					if !entry.IsDir() && strings.HasSuffix(strings.ToLower(entry.Name()), ".md") && !strings.EqualFold(entry.Name(), "MEMORY.md") {
						names = append(names, entry.Name())
					}
				}
				sort.Strings(names)
				for _, name := range names {
					if claudeMemAdded >= 20 {
						break
					}
					before := len(memoryPaths)
					addFile(filepath.Join(memDir, name))
					if len(memoryPaths) > before {
						claudeMemAdded++
					}
				}
			}
		}
	}

	native := strings.ToLower(strings.TrimSpace(fromNative))
	if !teamRefPattern.MatchString(native) {
		return memoryPaths, ""
	}
	switch strings.ToLower(strings.TrimSpace(fromPlatform)) {
	case "claude":
		if claudeRoot != "" && filepath.IsAbs(claudeRoot) {
			projectsDir := filepath.Join(claudeRoot, "projects")
			if entries, err := os.ReadDir(projectsDir); err == nil {
				for _, entry := range entries {
					if !entry.IsDir() {
						continue
					}
					candidate := filepath.Join(projectsDir, entry.Name(), native+".jsonl")
					if info, statErr := os.Lstat(candidate); statErr == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
						prevSessionLog = candidate
						break
					}
				}
			}
		}
	case "codex":
		codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
		if codexHome == "" {
			if uh, err := os.UserHomeDir(); err == nil && uh != "" {
				codexHome = filepath.Join(uh, ".codex")
			}
		}
		if codexHome != "" && filepath.IsAbs(codexHome) {
			sessionsDir := filepath.Join(codexHome, "sessions")
			prevSessionLog = findBoundedFileMatch(sessionsDir, native, ".jsonl", 4)
			memDir := filepath.Join(codexHome, "memories")
			if entries, err := os.ReadDir(memDir); err == nil {
				names := make([]string, 0, len(entries))
				for _, entry := range entries {
					if !entry.IsDir() && strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
						names = append(names, entry.Name())
					}
				}
				sort.Strings(names)
				for i, name := range names {
					if i >= 10 {
						break
					}
					addFile(filepath.Join(memDir, name))
				}
			}
		}
	case "antigravity":
		brainDir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_BRAIN_DIR"))
		if brainDir == "" {
			if uh, err := os.UserHomeDir(); err == nil && uh != "" {
				brainDir = filepath.Join(uh, ".gemini", "antigravity", "brain")
			}
		}
		if brainDir != "" && filepath.IsAbs(brainDir) {
			convDir := filepath.Join(brainDir, native)
			for _, name := range []string{"task.md", "implementation_plan.md", "walkthrough.md"} {
				addFile(filepath.Join(convDir, name))
			}
			candidate := filepath.Join(convDir, ".system_generated", "logs", "transcript.jsonl")
			if info, statErr := os.Lstat(candidate); statErr == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
				prevSessionLog = candidate
			}
		}
	}
	return memoryPaths, prevSessionLog
}

func findBoundedFileMatch(root, needle, suffix string, maxDepth int) string {
	if maxDepth < 0 {
		return ""
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		name := entry.Name()
		lower := strings.ToLower(name)
		full := filepath.Join(root, name)
		if entry.IsDir() {
			if found := findBoundedFileMatch(full, needle, suffix, maxDepth-1); found != "" {
				return found
			}
			continue
		}
		if strings.HasSuffix(lower, suffix) && strings.Contains(lower, needle) {
			if info, err := os.Lstat(full); err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
				return full
			}
		}
	}
	return ""
}

// detectLocalGitContext inspects dir (or cwd when empty) without spawning git
// subprocesses. It returns cleaned working_dir, worktree root, and branch name.
func detectLocalGitContext(dir string) (workingDir, worktree, branch string) {
	if strings.TrimSpace(dir) == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", "", ""
		}
		dir = wd
	}
	abs, err := filepath.Abs(filepath.Clean(strings.TrimSpace(dir)))
	if err != nil {
		return "", "", ""
	}
	workingDir = abs
	cur := abs
	for {
		dotGit := filepath.Join(cur, ".git")
		info, statErr := os.Lstat(dotGit)
		if statErr == nil {
			worktree = cur
			gitDir := ""
			if info.IsDir() {
				gitDir = dotGit
			} else if info.Mode().IsRegular() && info.Size() <= 4096 {
				if data, readErr := os.ReadFile(dotGit); readErr == nil {
					for _, line := range strings.Split(string(data), "\n") {
						trimmed := strings.TrimSpace(line)
						if len(trimmed) > 7 && strings.EqualFold(trimmed[:7], "gitdir:") {
							target := strings.TrimSpace(trimmed[7:])
							if target != "" && !filepath.IsAbs(target) {
								target = filepath.Join(cur, target)
							}
							gitDir = filepath.Clean(target)
							break
						}
					}
				}
			}
			if gitDir != "" {
				branch = readGitHeadBranch(filepath.Join(gitDir, "HEAD"))
			}
			return workingDir, worktree, branch
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return workingDir, "", ""
}

func readGitHeadBranch(headPath string) string {
	data, err := os.ReadFile(headPath)
	if err != nil || len(data) > 1024 {
		return ""
	}
	line := strings.TrimSpace(string(data))
	if strings.HasPrefix(line, "ref: ") {
		ref := strings.TrimSpace(strings.TrimPrefix(line, "ref: "))
		if strings.HasPrefix(ref, "refs/heads/") {
			return strings.TrimPrefix(ref, "refs/heads/")
		}
		return ref
	}
	if len(line) >= 12 {
		return "HEAD@" + line[:12]
	}
	return line
}

// checkOwnerRunning detects whether the current message owner still appears
// active locally (OS process, live channel poll, recent authenticated contact,
// or active Antigravity busy/flight state).
func (d *teamDispatch) checkOwnerRunning(project, alias, platform, native string) (bool, string) {
	nowFn := d.now
	if nowFn == nil {
		nowFn = time.Now
	}
	t := nowFn()
	nowUnix := t.Unix()
	switch strings.ToLower(platform) {
	case "claude":
		info := teamTakeoverInspectClaude(native)
		if info.Running {
			return true, fmt.Sprintf("claude process pid=%d is running", info.PID)
		}
		if info.Ambiguous {
			return true, "claude local process state is ambiguous"
		}
		if info.RecordFound && !info.Running && !info.Ambiguous {
			return false, ""
		}
		key := teamPresenceKey{project: project, alias: alias}
		d.mu.Lock()
		entry := d.presence[key]
		eofAt := d.channelEOF[key]
		d.mu.Unlock()
		if eofAt > 0 && eofAt >= entry.LastChannel && nowUnix-eofAt >= 1 {
			return false, ""
		}
		window := int64(teamTakeoverClaudeChanWindow.Seconds())
		if entry.LastChannel > 0 && nowUnix >= entry.LastChannel && nowUnix-entry.LastChannel <= window {
			age := nowUnix - entry.LastChannel
			rem := window - age
			return true, fmt.Sprintf("claude channel polled %ds ago (cooldown %ds remaining)", age, rem)
		}
	case "codex":
		d.mu.Lock()
		entry := d.presence[teamPresenceKey{project: project, alias: alias}]
		d.mu.Unlock()
		window := int64(teamTakeoverCodexActiveWindow.Seconds())
		if entry.LastContact > 0 && nowUnix >= entry.LastContact && nowUnix-entry.LastContact <= window {
			age := nowUnix - entry.LastContact
			rem := window - age
			return true, fmt.Sprintf("codex session contacted service %ds ago (cooldown %ds remaining)", age, rem)
		}
	case "antigravity":
		key := strings.ToLower(native)
		if e := d.agy[key]; e != nil {
			if e.flight != nil && t.Before(e.flight.deadline) {
				return true, "antigravity delivery is in flight"
			}
			if e.activeBusy(t) {
				return true, "antigravity session is currently busy"
			}
		}
		d.mu.Lock()
		entry := d.presence[teamPresenceKey{project: project, alias: alias}]
		d.mu.Unlock()
		window := int64(teamTakeoverCodexActiveWindow.Seconds())
		if entry.LastContact > 0 && nowUnix >= entry.LastContact && nowUnix-entry.LastContact <= window {
			age := nowUnix - entry.LastContact
			rem := window - age
			return true, fmt.Sprintf("antigravity session contacted service %ds ago (cooldown %ds remaining)", age, rem)
		}
	default:
		return true, fmt.Sprintf("platform %q has no liveness probe; verify session manually or use takeover-escalate", platform)
	}
	return false, ""
}

func resolveTakeoverGitContext(workDir, worktree, branch string) (string, string, string) {
	wd := strings.TrimSpace(workDir)
	wt := strings.TrimSpace(worktree)
	br := strings.TrimSpace(branch)
	if wd == "" || wt == "" || br == "" {
		detWD, detWT, detBR := detectLocalGitContext(wd)
		if wd == "" {
			wd = detWD
		}
		if wt == "" {
			wt = detWT
		}
		if br == "" {
			br = detBR
		}
	}
	return wd, wt, br
}

func (c *command) teamTakeover(ctx context.Context, fs *flag.FlagSet, project, id, from, to, reason, anomaly string, expectedEpoch int64, preview, authorize, escalate bool, workDir, worktree, branch string) error {
	allowed := map[string]bool{
		"project": true, "id": true, "from": true, "to": true, "reason": true, "anomaly": true,
		"expected-epoch": true, "preview": true, "authorize": true, "escalate": true,
		"workdir": true, "worktree": true, "branch": true,
	}
	if err := rejectUnexpectedTeamFlags(fs, "takeover", allowed); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	from = strings.TrimSpace(from)
	if (id == "" && from == "") || (id != "" && from != "") {
		return errors.New("team takeover requires either --id <UUID> or --from @address (not both)")
	}
	modes := 0
	for _, m := range []bool{preview, authorize, escalate} {
		if m {
			modes++
		}
	}
	if modes > 1 {
		return errors.New("team takeover accepts only one of --preview, --authorize, or --escalate")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	if strings.TrimSpace(project) != "" {
		req.Project = strings.TrimSpace(project)
	}
	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	req.Reason = team.SanitizeAuditNote(reason)
	req.AnomalyKind = strings.ToUpper(strings.TrimSpace(anomaly))
	if !team.ValidAnomalyKind(req.AnomalyKind) {
		return errors.New("team takeover --anomaly is invalid")
	}

	if from != "" {
		if escalate {
			return errors.New("team takeover --escalate is only supported with --id <UUID>")
		}
		if !strings.HasPrefix(from, "@") {
			from = "@" + from
		}
		switch {
		case preview:
			req.Op = "session-takeover-preview"
			req.Target = from
			return c.teamCallPrint(ctx, req)
		case authorize:
			target := strings.TrimSpace(to)
			if !strings.HasPrefix(target, "@") || len(target) < 2 {
				return errors.New("team takeover --from @old --authorize requires --to @address")
			}
			req.Op = "session-takeover-authorize"
			req.Ref = from
			req.Target = target
			return c.teamCallPrint(ctx, req)
		default:
			// Whole-session takeover uses a Dashboard single-use grant or master
			// authorization so agent shells never block on a hidden Windows popup.
			req.Op = "session-takeover"
			req.Target = from
			wd, wt, br := resolveTakeoverGitContext(workDir, worktree, branch)
			req.WorkingDir, req.Worktree, req.GitBranch = wd, wt, br
			return c.teamCallPrint(ctx, req)
		}
	}

	if !teamRefPattern.MatchString(id) {
		return errors.New("team takeover requires a message UUID --id")
	}
	id = strings.ToLower(id)
	req.ID = id

	switch {
	case preview:
		req.Op = "takeover-preview"
		return c.teamCallPrint(ctx, req)
	case authorize:
		target := strings.TrimSpace(to)
		if !strings.HasPrefix(target, "@") || len(target) < 2 {
			return errors.New("team takeover --authorize requires --to @address")
		}
		req.Op = "takeover-authorize"
		req.Target = target
		req.ExpectedEpoch = expectedEpoch
		return c.teamCallPrint(ctx, req)
	case escalate:
		req.Op = "takeover-escalate"
		wd, wt, br := resolveTakeoverGitContext(workDir, worktree, branch)
		req.WorkingDir, req.Worktree, req.GitBranch = wd, wt, br
		return c.teamCallPrint(ctx, req)
	}

	// Execute takeover: preview first so we verify eligibility and liveness
	// before prompting or submitting an ownership transfer.
	previewReq := req
	previewReq.Op = "takeover-preview"
	previewResp, err := teamCallCLI(ctx, home, previewReq)
	if err != nil {
		return err
	}
	if previewResp.TakeoverPreview == nil {
		return errors.New("takeover preview returned no data; upgrade the Team service")
	}
	pv := previewResp.TakeoverPreview
	if !pv.CanTakeover {
		return fmt.Errorf("takeover blocked (%s)", pv.BlockReason)
	}
	epoch := expectedEpoch
	if epoch <= 0 {
		epoch = pv.OwnerEpoch
	}
	if epoch != pv.OwnerEpoch {
		return fmt.Errorf("stale owner_epoch: expected %d, current %d", epoch, pv.OwnerEpoch)
	}

	// Check if this session already holds a valid master authorization grant.
	whoReq := req
	whoReq.Op = "whoami"
	whoResp, _ := teamCallCLI(ctx, home, whoReq)
	selfAlias := whoResp.Self.Alias
	hasMasterGrant := pv.AuthorizedToAlias != "" && strings.EqualFold(pv.AuthorizedToAlias, selfAlias) && pv.AuthorizedUntil >= time.Now().Unix()

	execReq := req
	execReq.Op = "takeover"
	execReq.ExpectedEpoch = epoch
	wd, wt, br := resolveTakeoverGitContext(workDir, worktree, branch)
	execReq.WorkingDir, execReq.Worktree, execReq.GitBranch = wd, wt, br
	if !hasMasterGrant {
		projLabel := pv.ProjectName
		if projLabel == "" {
			projLabel = pv.Project
		}
		if err := teamConfirmTakeoverCLI(projLabel, id, "@"+pv.OwnerAlias, "@"+selfAlias, pv.Worktree, pv.GitBranch, pv.WorkStage, pv.OwnerEpoch); err != nil {
			return err
		}
		execReq.AdminSecret, err = readToken(filepath.Join(home, teamMainAdminName))
		if err != nil {
			return fmt.Errorf("read main administrator key: %w", err)
		}
	}
	return c.teamCallPrint(ctx, execReq)
}
