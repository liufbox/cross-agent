package main

import (
	"bufio"
	"context"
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

type teamDispatch struct {
	home string
	s    *team.Store

	mu         sync.Mutex
	challenges map[teamNativeID]string
	wake       chan struct{}
	locksMu    sync.Mutex
	locks      map[teamNativeID]*sync.Mutex
	exeMu      sync.Mutex
	codexExe   string
	heartbeat  atomic.Int64
}

func newTeamDispatch(home string, s *team.Store) *teamDispatch {
	return &teamDispatch{home: home, s: s, challenges: make(map[teamNativeID]string), wake: make(chan struct{}), locks: make(map[teamNativeID]*sync.Mutex)}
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
	value := d.challenges[id]
	delete(d.challenges, id)
	return value
}

func (d *teamDispatch) peekChallenge(platform, native string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.challenges[teamNativeID{platform, native}]
}

func (d *teamDispatch) putChallenge(platform, native, value string) {
	d.mu.Lock()
	d.challenges[teamNativeID{platform, native}] = value
	d.mu.Unlock()
	d.signal()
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
	switch r.Op {
	case "health-probe":
		return d.healthProbe(ctx)
	case "create", "join":
		response, err := d.s.Do(r)
		if err != nil {
			return team.Response{}, err
		}
		if response.Challenge != "" {
			d.putChallenge(r.Platform, r.Native, response.Challenge)
			response.Challenge = ""
		}
		d.signal()
		return response, nil
	case "verify", "send", "result":
		response, err := d.s.Do(r)
		if err == nil {
			if r.Op == "verify" {
				d.mu.Lock()
				delete(d.challenges, teamNativeID{r.Platform, r.Native})
				d.mu.Unlock()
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
		return d.s.Do(r)
	}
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
	if challenge := d.takeChallenge(r.Platform, r.Native); challenge != "" {
		return team.Response{Challenge: challenge}, nil
	}
	if identity.Self.State != "READY" {
		return team.Response{}, errors.New("team member is not READY")
	}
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
	challenge := d.peekChallenge("codex", nativeID)
	if challenge != "" {
		exe, err := d.codexExecutable(ctx)
		if err != nil || ctx.Err() != nil {
			return false
		}
		if d.takeChallenge("codex", nativeID) == "" {
			return false
		}
		if runTeamCodex(ctx, exe, nativeID, teamChallengePrompt("codex", challenge)) != nil {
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
	if err = runTeamCodex(ctx, exe, nativeID, nativeTeamContent(msg.ID, msg.From, msg.Text)); err == nil {
		state = "ATTEMPTED"
	}
	result := req
	result.Op, result.ID, result.State = "result", msg.ID, state
	_, _ = d.s.Do(result)
	return true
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
	return fmt.Sprintf("AgentLink message ID: %s. Immediately run %s using this session's native identity. Continue only if the returned message ID exactly matches %s; if it is missing or mismatched, stop. Verify the sender and project authorization, then acknowledge with `team ack --id %s`. Handle the message and save the required follow-up in durable project state. Only after saving, consume it with `team consume --id %s`. Do not consume it just because it arrived.", messageID, command, messageID, messageID, messageID), nil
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
	for ctx.Err() == nil {
		identity, err := teamIdentity(home, platform, native)
		if err != nil {
			if pauseTeam(ctx, 2*time.Second) != nil {
				return
			}
			continue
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
		if err == nil {
			writeMu.Lock()
			err = writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "method": "notifications/claude/channel", "params": map[string]string{"content": prompt}})
			writeMu.Unlock()
			if err == nil {
				state = "ATTEMPTED"
			}
		}
		result := identity
		result.Op, result.ID, result.State = "result", msg.ID, state
		_, _ = teamCallCLI(ctx, home, result)
		if err != nil {
			return
		}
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
