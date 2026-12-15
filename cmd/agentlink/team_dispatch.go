package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentlink/internal/team"
)

type teamNativeID struct{ platform, native string }
type teamPresenceKey struct{ project, alias string }
type teamChallenge struct {
	value       string
	fingerprint [32]byte
}

type teamDispatch struct {
	home string
	s    *team.Store

	bindingMu  sync.Mutex
	mu         sync.Mutex
	challenges map[teamNativeID]teamChallenge
	presence   map[teamPresenceKey]team.Presence
	wake       chan struct{}
	locksMu    sync.Mutex
	locks      map[teamNativeID]*sync.Mutex
	exeMu      sync.Mutex
	codexExe   string
	heartbeat  atomic.Int64
}

func newTeamDispatch(home string, s *team.Store) *teamDispatch {
	return &teamDispatch{home: home, s: s, challenges: make(map[teamNativeID]teamChallenge), presence: make(map[teamPresenceKey]team.Presence), wake: make(chan struct{}), locks: make(map[teamNativeID]*sync.Mutex)}
}

func (d *teamDispatch) signal() {
	d.mu.Lock()
	close(d.wake)
	d.wake = make(chan struct{})
	d.mu.Unlock()
}

func (d *teamDispatch) wakeChannel() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.wake
}

func (d *teamDispatch) takeChallenge(platform, native string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := teamNativeID{platform, native}
	value := d.challenges[id].value
	delete(d.challenges, id)
	return value
}

func (d *teamDispatch) peekChallenge(platform, native string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.challenges[teamNativeID{platform, native}].value
}

func (d *teamDispatch) putChallenge(platform, native, value string) {
	d.putChallengeFor(platform, native, value, "")
}

func (d *teamDispatch) putChallengeFor(platform, native, value, secret string) {
	d.mu.Lock()
	d.challenges[teamNativeID{platform, native}] = teamChallenge{value: value, fingerprint: sha256.Sum256([]byte(secret))}
	d.mu.Unlock()
	d.signal()
}

func (d *teamDispatch) challengeFor(platform, native, secret string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	challenge := d.challenges[teamNativeID{platform, native}]
	if challenge.fingerprint != sha256.Sum256([]byte(secret)) {
		return ""
	}
	return challenge.value
}

func (d *teamDispatch) takeChallengeFor(platform, native, secret string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := teamNativeID{platform, native}
	challenge := d.challenges[id]
	if challenge.fingerprint != sha256.Sum256([]byte(secret)) {
		return ""
	}
	delete(d.challenges, id)
	return challenge.value
}

func (d *teamDispatch) clearChallengeFor(platform, native, secret, value string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := teamNativeID{platform, native}
	challenge := d.challenges[id]
	if challenge.fingerprint == sha256.Sum256([]byte(secret)) && challenge.value == value {
		delete(d.challenges, id)
	}
}

func (d *teamDispatch) codexExecutable(ctx context.Context) (string, error) {
	d.exeMu.Lock()
	defer d.exeMu.Unlock()
	if d.codexExe != "" {
		if info, err := os.Stat(d.codexExe); err == nil && !info.IsDir() {
			return d.codexExe, nil
		}
		d.codexExe = ""
	}
	exe, err := teamDesktopCodexCLI(ctx)
	if err == nil {
		d.codexExe = exe
	}
	return exe, err
}

func (d *teamDispatch) challengeTargets() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var ids []string
	for id := range d.challenges {
		if id.platform == "codex" {
			ids = append(ids, id.native)
		}
	}
	return ids
}

func (d *teamDispatch) handle(ctx context.Context, r team.Request) (team.Response, error) {
	if uuidPattern.MatchString(r.Native) {
		r.Native = strings.ToLower(r.Native)
	}
	// Binding changes and their challenge cache changes must be ordered together.
	// Neither a long poll nor a native subprocess runs under this lock.
	switch r.Op {
	case "create", "join", "verify", "leave":
		d.bindingMu.Lock()
		defer d.bindingMu.Unlock()
	}
	switch r.Op {
	case "dashboard-presence":
		return d.dashboardPresence()
	case "health-probe":
		return d.healthProbe(ctx)
	case "create", "join":
		response, err := d.s.Do(r)
		if err != nil {
			return team.Response{}, err
		}
		if response.Challenge != "" {
			d.putChallengeFor(r.Platform, r.Native, response.Challenge, r.Secret)
			response.Challenge = ""
		}
		d.signal()
		d.recordPresence(response, false)
		return response, nil
	case "leave":
		response, err := d.s.Do(r)
		if err == nil && (response.State == "WITHDRAWN" || response.State == "LEFT") {
			d.takeChallengeFor(r.Platform, r.Native, r.Secret)
			d.mu.Lock()
			delete(d.presence, teamPresenceKey{project: response.Project, alias: response.Self.Alias})
			d.mu.Unlock()
			d.signal()
		}
		return response, err
	case "verify", "send", "result":
		response, err := d.s.Do(r)
		if err == nil {
			if r.Op == "verify" {
				d.clearChallengeFor(r.Platform, r.Native, r.Secret, r.Challenge)
				d.recordPresence(response, false)
			}
			d.signal()
		}
		return response, err
	case "next":
		if r.Platform != "codex" {
			return team.Response{}, errors.New("next is reserved for Codex dispatch")
		}
		return d.s.Do(r)
	case "wait":
		if r.Platform != "claude" {
			return team.Response{}, errors.New("wait is only supported for Claude channel sessions")
		}
		return d.wait(ctx, r)
	default:
		response, err := d.s.Do(r)
		if err == nil && clientPresenceOperation(r.Op) {
			d.recordPresence(response, false)
		}
		return response, err
	}
}

func clientPresenceOperation(op string) bool {
	switch op {
	case "whoami", "members", "find", "profile", "profile-bound", "inbox", "status":
		return true
	default:
		return false
	}
}

func (d *teamDispatch) recordPresence(response team.Response, channel bool) {
	self := response.Self
	project := self.Project
	if project == "" {
		project = response.Project
	}
	if self.State != "READY" || project == "" || self.Alias == "" || self.ID == "" {
		return
	}
	key := teamPresenceKey{project: project, alias: self.Alias}
	now := time.Now().UTC().Unix()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.presence == nil {
		d.presence = make(map[teamPresenceKey]team.Presence)
	}
	entry := d.presence[key]
	entry.Project = project
	entry.Alias = self.Alias
	if channel {
		entry.LastChannel = now
	} else {
		entry.LastContact = now
	}
	d.presence[key] = entry
}

func (d *teamDispatch) dashboardPresence() (team.Response, error) {
	now := time.Now().Unix()
	d.mu.Lock()
	defer d.mu.Unlock()
	response := team.Response{State: "READY"}
	for key, entry := range d.presence {
		entry.LastContact = validDashboardEvidence(entry.LastContact, now)
		entry.LastChannel = validDashboardEvidence(entry.LastChannel, now)
		if entry.LastContact == 0 && entry.LastChannel == 0 {
			delete(d.presence, key)
			continue
		}
		d.presence[key] = entry
		response.Presence = append(response.Presence, entry)
	}
	return response, nil
}

func (d *teamDispatch) healthProbe(ctx context.Context) (team.Response, error) {
	probeCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := d.s.PingHealth(probeCtx); err != nil {
		return team.Response{}, errors.New("team database is not healthy")
	}
	last := d.heartbeat.Load()
	if last == 0 {
		return team.Response{}, errors.New("team dispatcher heartbeat has not started")
	}
	age := time.Since(time.Unix(0, last))
	if age < 0 || age > 90*time.Second {
		return team.Response{}, errors.New("team dispatcher heartbeat is stale")
	}
	return team.Response{State: "READY"}, nil
}

func (d *teamDispatch) wait(ctx context.Context, r team.Request) (team.Response, error) {
	who := r
	who.Op = "whoami"
	identity, err := d.s.Do(who)
	if err != nil {
		return team.Response{}, err
	}
	if challenge := d.takeChallengeFor(r.Platform, r.Native, r.Secret); challenge != "" {
		return team.Response{Challenge: challenge}, nil
	}
	if identity.Self.State != "READY" && identity.Self.State != "HANDOFF" {
		return team.Response{}, errors.New("team member is not READY")
	}
	d.recordPresence(identity, true)
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	for {
		wake := d.wakeChannel()
		next := r
		next.Op = "next"
		response, err := d.s.Do(next)
		if err != nil {
			return team.Response{}, err
		}
		if len(response.Messages) != 0 {
			return response, nil
		}
		select {
		case <-ctx.Done():
			return team.Response{}, ctx.Err()
		case <-deadline.C:
			return response, nil
		case <-wake:
		}
	}
}

func (d *teamDispatch) targetLock(id teamNativeID) *sync.Mutex {
	d.locksMu.Lock()
	defer d.locksMu.Unlock()
	if d.locks[id] == nil {
		d.locks[id] = &sync.Mutex{}
	}
	return d.locks[id]
}

func (d *teamDispatch) run(ctx context.Context) {
	type finished struct {
		native string
		worked bool
	}
	sem := make(chan struct{}, 4)
	done := make(chan finished, 4)
	active := make(map[string]bool)
	retryAfter := make(map[string]time.Time)
	cleanupTicker := time.NewTicker(time.Minute)
	defer cleanupTicker.Stop()
	for ctx.Err() == nil {
		wake := d.wakeChannel()
		ids, err := d.s.QueuedCodex()
		if err == nil {
			d.heartbeat.Store(time.Now().UnixNano())
			seen := make(map[string]bool)
			for _, id := range ids {
				seen[id] = true
			}
			for _, id := range d.challengeTargets() {
				if !seen[id] {
					ids = append(ids, id)
				}
			}
			for _, nativeID := range ids {
				if active[nativeID] {
					continue
				}
				if time.Now().Before(retryAfter[nativeID]) {
					continue
				}
				select {
				case sem <- struct{}{}:
				default:
					continue
				}
				active[nativeID] = true
				go func(nativeID string) {
					lock := d.targetLock(teamNativeID{"codex", nativeID})
					lock.Lock()
					worked := d.dispatchCodex(ctx, nativeID)
					lock.Unlock()
					<-sem
					done <- finished{nativeID, worked}
				}(nativeID)
			}
		}
		timer := time.NewTimer(20 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case result := <-done:
			delete(active, result.native)
			timer.Stop()
			if !result.worked {
				retryAfter[result.native] = time.Now().Add(2 * time.Second)
			}
			if result.worked {
				d.signal()
			}
		case <-wake:
			timer.Stop()
		case <-cleanupTicker.C:
			timer.Stop()
			if err := d.s.Cleanup(); err != nil {
				fmt.Fprintln(os.Stderr, "agentlink team cleanup failed")
			}
		case <-timer.C:
		}
	}
}

func (d *teamDispatch) dispatchCodex(ctx context.Context, nativeID string) bool {
	req, err := teamIdentity(d.home, "codex", nativeID)
	if err != nil {
		return false
	}
	challenge := d.challengeFor("codex", nativeID, req.Secret)
	if challenge != "" {
		exe, err := d.codexExecutable(ctx)
		if err != nil || ctx.Err() != nil {
			return false
		}
		if !d.claimCodexChallenge(req, challenge) {
			return false
		}
		if teamRunCodex(ctx, exe, nativeID, teamChallengePrompt("codex", challenge)) != nil {
			// A failed invocation has an ambiguous outcome; never replay the one-time challenge.
		}
		return true
	}
	exe, err := d.codexExecutable(ctx)
	if err != nil || ctx.Err() != nil {
		return false
	}
	next := req
	next.Op = "next"
	response, err := d.s.Do(next)
	if err != nil || len(response.Messages) == 0 {
		return false
	}
	msg := response.Messages[0]
	state := "UNKNOWN"
	reason := "CODEX_QUEUE_FAILED"
	callStarted := time.Now()
	err = teamRunCodex(ctx, exe, nativeID, nativeTeamContent(msg.ID, msg.From, msg.Text))
	callMS := time.Since(callStarted).Milliseconds()
	callDone := time.Now()
	if err == nil {
		state = "ATTEMPTED"
		reason = ""
	} else if errors.Is(err, errTeamCodexQueueTimeout) {
		reason = "CODEX_QUEUE_TIMEOUT"
	}
	result := req
	result.Op, result.Project, result.ID, result.State, result.Reason = "result", response.Project, msg.ID, state, reason
	result.CallMS, result.ResultAt = &callMS, 0
	recordTeamCenterResult(ctx, result, callDone.Unix(), "codex_queue", d.s.Do)
	return true
}

type teamRequestCaller func(team.Request) (team.Response, error)

func recordTeamCenterResult(ctx context.Context, result team.Request, resultAt int64, path string, call teamRequestCaller) {
	_, firstErr := call(result)
	if firstErr == nil {
		return
	}
	category, action := "RESULT_REGISTER_FAILED", "retry-not-attempted"
	defer func() { logTeamDeliveryResult(result.ID, path, category, action) }()
	if ctx.Err() != nil {
		action = "context-canceled"
		return
	}
	status := result
	status.Op, status.ID = "status-id", result.ID
	status.State, status.Reason, status.CallMS, status.ResultAt = "", "", nil, 0
	response, err := call(status)
	if err != nil {
		action = "status-check-failed"
		return
	}
	if ctx.Err() != nil {
		action = "context-canceled"
		return
	}
	if response.Project != result.Project || len(response.Messages) != 1 {
		action = "status-mismatch"
		return
	}
	message := response.Messages[0]
	if message.ID != result.ID || message.Route != "center" || message.State != "CLAIMED" || message.ClaimUntil <= time.Now().Unix() {
		action = "status-not-retryable"
		return
	}
	retry := result
	retry.Op, retry.ResultAt = "result-retry", resultAt
	if _, err := call(retry); err != nil {
		action = "result-retry-failed"
		return
	}
	action = "result-retry-registered"
}

func logTeamDeliveryResult(id, path, category, action string) {
	if !teamRefPattern.MatchString(id) {
		id = "invalid-id"
	}
	if path != "codex_queue" && path != "claude_channel" {
		path = "unknown"
	}
	fmt.Fprintf(os.Stderr, "agentlink team delivery: message_id=%s path=%s error=%s action=%s\n", id, path, category, action)
}

func (d *teamDispatch) claimCodexChallenge(req team.Request, expected string) bool {
	d.bindingMu.Lock()
	defer d.bindingMu.Unlock()
	if expected == "" || d.challengeFor("codex", req.Native, req.Secret) != expected {
		return false
	}
	req.Op = "whoami"
	identity, err := d.s.Do(req)
	if err != nil || identity.Self.State != "PENDING" {
		return false
	}
	return d.takeChallengeFor("codex", req.Native, req.Secret) == expected
}

func desktopCodex(ctx context.Context) (string, error) {
	if runtimeOS() != "windows" {
		return "", errors.New("desktop Codex discovery is supported on Windows only")
	}
	command := `$p = Get-AppxPackage -Name OpenAI.Codex; if ($null -eq $p -or $p.Count -gt 1) { exit 1 }; $p.InstallLocation`
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	output, err := exec.CommandContext(callCtx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command).Output()
	if err != nil {
		return "", fmt.Errorf("find desktop Codex package: %w", err)
	}
	root := strings.TrimSpace(string(output))
	if root == "" {
		return "", errors.New("desktop Codex package was not found")
	}
	exe := filepath.Join(root, "app", "resources", "codex.exe")
	info, err := os.Stat(exe)
	if err != nil || info.IsDir() {
		return "", errors.New("desktop Codex executable was not found in its package")
	}
	return filepath.Abs(exe)
}

// runtimeOS is a variable so path discovery can be tested without invoking PowerShell.
var runtimeOS = func() string { return runtime.GOOS }

func teamChallengePrompt(platform, challenge string) string {
	exe, err := os.Executable()
	if err != nil {
		return "agentlink team verify --challenge " + challenge
	}
	if platform == "codex" && runtime.GOOS == "windows" {
		return "& '" + strings.ReplaceAll(exe, "'", "''") + "' team verify --challenge " + challenge
	}
	return shellQuote(filepath.ToSlash(exe)) + " team verify --challenge " + challenge
}

func teamChannelMessagePrompt(messageID string) (string, error) {
	if !teamRefPattern.MatchString(messageID) {
		return "", errors.New("invalid team channel message ID")
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate AgentLink executable: %w", err)
	}
	if !filepath.IsAbs(exe) {
		exe, err = filepath.Abs(exe)
		if err != nil {
			return "", err
		}
	}
	command := shellQuote(filepath.ToSlash(exe)) + " team inbox --id " + shellQuote(messageID)
	return fmt.Sprintf("AgentLink message ID: %s. Immediately run %s using this session's native identity. Continue only if the returned message ID exactly matches %s; if it is missing or mismatched, stop. Verify sender and project authorization and this exact ID. Run `agentlink team status --id %s`; if status cannot be checked, stop and verify. If consumed or closed, stop. If ACKED, continue only from its saved work record; if that record is missing, stop and verify with the sender, without repeating completed side effects. For an unprocessed message, acknowledge with `agentlink team ack --id %s` only after actually receiving this exact original body and verifying authorization. Then save the work record and save the required follow-up, handle unfinished work, and consume with `team consume --id %s` after it is reliably saved. If the original body is missing or status shows prior processing without a work record, stop and verify with the sender. Do not consume it just because it arrived.", messageID, command, messageID, messageID, messageID, messageID), nil
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

type teamChannelRPC struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
}

func (c *command) teamChannel(ctx context.Context, home string, args []string) error {
	fs := flag.NewFlagSet("team channel", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	session := fs.String("session", "", "native Claude session UUID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || !uuidPattern.MatchString(*session) {
		return errors.New("team channel requires --session UUID")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	input := make(chan []byte)
	var writeMu sync.Mutex
	go func() {
		defer close(input)
		scanner := bufio.NewScanner(os.Stdin)
		scanner.Buffer(make([]byte, 4096), 4*1024*1024)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			select {
			case input <- line:
			case <-ctx.Done():
				return
			}
		}
	}()
	pollStarted := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-input:
			if !ok {
				return nil
			}
			var req teamChannelRPC
			if json.Unmarshal(line, &req) != nil || req.JSONRPC != "2.0" {
				continue
			}
			switch req.Method {
			case "initialize":
				writeMu.Lock()
				err := writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"experimental": map[string]any{"claude/channel": map[string]any{}}}, "serverInfo": map[string]string{"name": "agentlink-team-channel", "version": "0.1.0"}}})
				writeMu.Unlock()
				if err != nil {
					return err
				}
			case "notifications/initialized":
				if !pollStarted {
					pollStarted = true
					go c.pollTeamChannel(ctx, home, "claude", *session, &writeMu)
				}
			case "ping", "tools/list":
				if len(req.ID) != 0 {
					result := any(map[string]any{})
					if req.Method == "tools/list" {
						result = map[string]any{"tools": []any{}}
					}
					writeMu.Lock()
					err := writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
					writeMu.Unlock()
					if err != nil {
						return err
					}
				}
			}
		}
	}
}

func (c *command) pollTeamChannel(ctx context.Context, home, platform, native string, writeMu *sync.Mutex) {
	if ctx.Err() != nil {
		return
	}
	resumeAttempted := false
	if identity, err := teamIdentity(home, "claude", native); err == nil {
		if err := resumePendingClaude(ctx, home, identity); err != nil {
			c.reportClaudeResumeFailure()
		}
		resumeAttempted = true
	}
	for ctx.Err() == nil {
		identity, err := teamIdentity(home, platform, native)
		if err != nil {
			if pauseTeam(ctx, 2*time.Second) != nil {
				return
			}
			continue
		}
		if !resumeAttempted {
			if err := resumePendingClaude(ctx, home, identity); err != nil {
				c.reportClaudeResumeFailure()
			}
			resumeAttempted = true
		}
		req := identity
		req.Op = "wait"
		response, err := teamCallCLI(ctx, home, req)
		if err != nil {
			if pauseTeam(ctx, time.Second) != nil {
				return
			}
			continue
		}
		if response.Challenge != "" {
			writeMu.Lock()
			_ = writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "method": "notifications/claude/channel", "params": map[string]string{"content": teamChallengePrompt("claude", response.Challenge)}})
			writeMu.Unlock()
			continue
		}
		if len(response.Messages) == 0 {
			continue
		}
		msg := response.Messages[0]
		state := "UNKNOWN"
		prompt, promptErr := teamChannelMessagePrompt(msg.ID)
		err = promptErr
		var callMS *int64
		var callDone time.Time
		if err == nil {
			writeMu.Lock()
			callStarted := time.Now()
			err = writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "method": "notifications/claude/channel", "params": map[string]string{"content": prompt}})
			measured := time.Since(callStarted).Milliseconds()
			callDone = time.Now()
			writeMu.Unlock()
			callMS = &measured
			if err == nil {
				state = "ATTEMPTED"
			}
		}
		result := identity
		result.Op, result.Project, result.ID, result.State = "result", response.Project, msg.ID, state
		if state == "UNKNOWN" {
			result.Reason = "CLAUDE_CHANNEL_FAILED"
		}
		if callDone.IsZero() {
			callDone = time.Now()
		}
		result.CallMS, result.ResultAt = callMS, 0
		recordTeamCenterResult(ctx, result, callDone.Unix(), "claude_channel", func(r team.Request) (team.Response, error) { return teamCallCLI(ctx, home, r) })
		if err != nil {
			return
		}
	}
}

func resumePendingClaude(ctx context.Context, home string, identity team.Request) error {
	whoami := identity
	whoami.Op = "whoami"
	response, err := teamCallCLI(ctx, home, whoami)
	if err != nil {
		// A missing member is normal before a Claude session has joined a project.
		if err.Error() == "team service returned HTTP 400" {
			return nil
		}
		return err
	}
	if response.Self.Platform != "claude" || response.Self.State != "PENDING" ||
		response.Self.Project != response.Project || !uuidPattern.MatchString(response.Project) {
		return nil
	}
	join := identity
	join.Op = "join"
	join.Project = response.Project
	_, err = teamCallCLI(ctx, home, join)
	return err
}

func (c *command) reportClaudeResumeFailure() {
	if c.stderr != nil {
		_, _ = fmt.Fprintln(c.stderr, "AgentLink could not resume this Claude Team registration. Check the session with `agentlink team whoami`.")
	}
}

func writeTeamRPC(w io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}
func pauseTeam(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
