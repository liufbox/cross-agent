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
	createdAt   time.Time
}
type teamChallengeFailure struct {
	reason      string
	callMS      int64
	fingerprint [32]byte
}

type claudeUnknownHintState struct {
	headID     string
	count      int
	lastSentAt time.Time
}

const teamChannelVersion = "3"

var (
	claudeUnknownHintGrace      = 60 * time.Second
	claudeUnknownHintCooldown   = 30 * time.Minute
	claudeUnknownHintMaxPerHead = 2
	claudeMaxInFlight            = 2
	claudeSilentDropThreshold    = 2
	claudeHalfOpenCooldown       = 5 * time.Minute
	claudeMaxSupersededInstances = 16
)

type teamDispatch struct {
	home string
	s    *team.Store
	lan  *lanManager
	now  func() time.Time

	bindingMu                 sync.Mutex
	agy                       map[string]*agyEndpoint
	agyPoll                   time.Time
	agyPresenceSnap           atomic.Pointer[agyPresenceSnapshot]
	agySidecarID              string
	agySidecarStarted  int64
	agySidecarSeen     time.Time
	agySidecarFails    int
	agyEvictedSidecars map[string]time.Time
	mu                 sync.Mutex
	challenges         map[teamNativeID]teamChallenge
	challengeFailures  map[teamNativeID]teamChallengeFailure
	claudeUnknownHints        map[teamNativeID]claudeUnknownHintState
	claudeSuspect             map[teamPresenceKey]bool
	claudeInboundHeal         map[teamPresenceKey]int64
	claudeChannelInstance     map[teamPresenceKey]string
	claudeSupersededInstances map[teamPresenceKey][]string
	claudeHalfOpenProbeAt     map[teamPresenceKey]int64
	channelEOF                map[teamPresenceKey]int64
	presence                  map[teamPresenceKey]team.Presence
	remoteCodexPending        map[string]string
	wake               chan struct{}
	locksMu            sync.Mutex
	locks              map[teamNativeID]*sync.Mutex
	codexQueueMu       sync.Mutex
	heartbeat          atomic.Int64
}

func newTeamDispatch(home string, s *team.Store) *teamDispatch {
	d := &teamDispatch{home: home, s: s, now: time.Now, agy: make(map[string]*agyEndpoint), challenges: make(map[teamNativeID]teamChallenge), challengeFailures: make(map[teamNativeID]teamChallengeFailure), claudeUnknownHints: make(map[teamNativeID]claudeUnknownHintState), claudeSuspect: make(map[teamPresenceKey]bool), claudeInboundHeal: make(map[teamPresenceKey]int64), claudeChannelInstance: make(map[teamPresenceKey]string), claudeSupersededInstances: make(map[teamPresenceKey][]string), claudeHalfOpenProbeAt: make(map[teamPresenceKey]int64), channelEOF: make(map[teamPresenceKey]int64), presence: make(map[teamPresenceKey]team.Presence), wake: make(chan struct{}), locks: make(map[teamNativeID]*sync.Mutex)}
	if home != "" && s != nil {
		d.loadAGYIdleState()
	}
	return d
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
	id := teamNativeID{platform, native}
	d.challenges[id] = teamChallenge{value: value, fingerprint: sha256.Sum256([]byte(secret)), createdAt: d.now()}
	delete(d.challengeFailures, id)
	d.mu.Unlock()
	d.signal()
}

func (d *teamDispatch) recordChallengeFailure(platform, native, secret, reason string, callMS int64) {
	d.mu.Lock()
	if d.challengeFailures == nil {
		d.challengeFailures = make(map[teamNativeID]teamChallengeFailure)
	}
	d.challengeFailures[teamNativeID{platform, native}] = teamChallengeFailure{
		reason:      reason,
		callMS:      callMS,
		fingerprint: sha256.Sum256([]byte(secret)),
	}
	d.mu.Unlock()
}

func (d *teamDispatch) clearChallengeFailure(platform, native string) {
	d.mu.Lock()
	delete(d.challengeFailures, teamNativeID{platform, native})
	d.mu.Unlock()
}

func (d *teamDispatch) challengeFailureFor(platform, native, secret string) (teamChallengeFailure, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	fail, ok := d.challengeFailures[teamNativeID{platform, native}]
	if !ok || fail.fingerprint != sha256.Sum256([]byte(secret)) {
		return teamChallengeFailure{}, false
	}
	return fail, true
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
	return teamDesktopCodexCLI(ctx)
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

func (d *teamDispatch) notifyLanIfMutated(op string, err error) {
	if err == nil && d.lan != nil && isLanMutatingOp(op) {
		d.lan.notifyRemoteWaiters()
	}
}

func isHostOnlyOp(op string) bool {
	if strings.HasPrefix(op, "admin-") {
		return true
	}
	switch op {
	case "create", "agy-create-now", "main", "set-main", "remove",
		"health-probe", "dashboard-presence",
		"agy-event", "agy-wait", "agy-check", "agy-finish", "agy-release", "agy-hint-check",
		"busy-schedule", "busy-check":
		return true
	default:
		return false
	}
}

func (d *teamDispatch) isHostOnlyOp(r team.Request) bool {
	// agy-event runs locally on the peer machine (calling whoami over LAN),
	// while remaining blocked over incoming /v1/lan/rpc requests.
	return r.Op != "agy-event" && isHostOnlyOp(r.Op)
}

func (d *teamDispatch) hasActiveLocalProject(ctx context.Context, projectOrName string) bool {
	if d.s == nil || d.home == "" || strings.TrimSpace(projectOrName) == "" {
		return false
	}
	if uuidPattern.MatchString(projectOrName) {
		cfg, err := d.s.GetLanProject(projectOrName)
		return err == nil && !cfg.Retired
	}
	projects, err := team.ReadHealth(ctx, filepath.Join(d.home, "team.db"), time.Now())
	if err != nil {
		return false
	}
	for _, hp := range projects {
		if strings.EqualFold(hp.Name, strings.TrimSpace(projectOrName)) {
			if cfg, lErr := d.s.GetLanProject(hp.Project); lErr == nil && !cfg.Retired {
				return true
			}
		}
	}
	return false
}

func (d *teamDispatch) remoteBinding(platform, native string) (string, bool, error) {
	if d.home == "" || platform == "" || native == "" {
		return "", false, nil
	}
	proj, ok, err := readLanSessionBinding(d.home, platform, native)
	if err != nil || !ok {
		return "", false, err
	}
	if d.s != nil {
		if cfg, lErr := d.s.GetLanProject(proj); lErr == nil && !cfg.Retired {
			return "", false, nil
		}
	}
	return proj, true, nil
}

func (d *teamDispatch) isRemoteMemberLocally(platform, native string) bool {
	_, ok, err := d.remoteBinding(platform, native)
	return err == nil && ok
}

func (d *teamDispatch) remoteProjectForRequest(ctx context.Context, r team.Request) (team.RemoteProject, bool, error) {
	if d.s == nil || d.isHostOnlyOp(r) {
		return team.RemoteProject{}, false, nil
	}
	if r.Project != "" {
		if uuidPattern.MatchString(r.Project) {
			if cfg, err := d.s.GetLanProject(r.Project); err == nil && !cfg.Retired {
				return team.RemoteProject{}, false, nil
			}
			rp, err := d.s.GetRemoteProject(r.Project)
			if err == nil {
				return rp, true, nil
			}
			return team.RemoteProject{}, false, nil
		}
		rp, err := d.s.FindRemoteProjectByNameOrID(r.Project)
		if err == nil {
			if d.hasActiveLocalProject(ctx, r.Project) {
				return team.RemoteProject{}, false, nil
			}
			return rp, true, nil
		}
		if strings.Contains(err.Error(), "ambiguous") && !d.hasActiveLocalProject(ctx, r.Project) {
			return team.RemoteProject{}, false, err
		}
		if r.Op == "join" || r.Op == "agy-join-now" {
			return team.RemoteProject{}, false, nil
		}
	}
	if r.Platform != "" && r.Native != "" {
		proj, ok, err := d.remoteBinding(r.Platform, r.Native)
		if err != nil {
			return team.RemoteProject{}, false, nil
		}
		if !ok {
			if retiredProj, found, rErr := d.s.RetiredMemberProject(r.Platform, r.Native); rErr == nil && found {
				proj = retiredProj
				ok = true
			}
		}
		if !ok {
			return team.RemoteProject{}, false, nil
		}
		rp, err := d.s.GetRemoteProject(proj)
		if err != nil {
			return team.RemoteProject{}, false, nil
		}
		return rp, true, nil
	}
	return team.RemoteProject{}, false, nil
}

func (d *teamDispatch) doStoreForRequest(ctx context.Context, r team.Request) (team.Response, string, bool, error) {
	rp, isRemote, err := d.remoteProjectForRequest(ctx, r)
	if err != nil {
		return team.Response{}, "", false, err
	}
	if !isRemote {
		resp, doErr := d.s.Do(r)
		return resp, "", false, doErr
	}
	if d.lan == nil {
		return team.Response{}, rp.Project, true, errors.New("LAN manager is not initialized")
	}
	r.Project = rp.Project
	resp, rpcErr := d.lan.ProxyRPC(ctx, rp.Project, r)
	return resp, rp.Project, true, rpcErr
}

func (d *teamDispatch) handleRemotePending(project string, items []team.PendingDispatch) {
	if len(items) == 0 {
		return
	}
	hasCodex := false
	for _, item := range items {
		if item.Platform == "codex" {
			hasCodex = true
			break
		}
	}
	if hasCodex && d.home != "" {
		if bindings, err := listLanSessionBindingsForProject(d.home, project); err == nil && len(bindings) > 0 {
			d.mu.Lock()
			if d.remoteCodexPending == nil {
				d.remoteCodexPending = make(map[string]string)
			}
			for _, b := range bindings {
				if b.Platform == "codex" {
					d.remoteCodexPending[b.Native] = project
				}
			}
			d.mu.Unlock()
		}
	}
	d.signal()
}

func (d *teamDispatch) remoteCodexTargets() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.remoteCodexPending) == 0 {
		return nil
	}
	ids := make([]string, 0, len(d.remoteCodexPending))
	for native := range d.remoteCodexPending {
		ids = append(ids, native)
	}
	return ids
}

func (d *teamDispatch) clearRemoteCodexPending(nativeID string) {
	d.mu.Lock()
	delete(d.remoteCodexPending, strings.ToLower(nativeID))
	d.mu.Unlock()
}

func (d *teamDispatch) handle(ctx context.Context, r team.Request) (team.Response, error) {
	if uuidPattern.MatchString(r.Native) {
		r.Native = strings.ToLower(r.Native)
	}
	rp, isRemote, err := d.remoteProjectForRequest(ctx, r)
	if err != nil {
		return team.Response{}, err
	}
	if !isRemote {
		return d.handleLocal(ctx, r)
	}
	if d.lan == nil {
		return team.Response{}, errors.New("LAN manager is not initialized")
	}
	r.Project = rp.Project
	switch r.Op {
	case "join", "agy-join-now":
		verifyNow := r.Op == "agy-join-now"
		if verifyNow && r.Platform != "antigravity" {
			return team.Response{}, errors.New("immediate verification is Antigravity only")
		}
		response, err := d.lan.ProxyRPC(ctx, rp.Project, r)
		if err != nil {
			return team.Response{}, err
		}
		if d.home != "" && r.Platform != "" && r.Native != "" {
			if err := saveLanSessionBinding(d.home, r.Platform, r.Native, rp.Project); err != nil {
				return team.Response{}, err
			}
		}
		d.bindingMu.Lock()
		if r.Platform == "antigravity" {
			d.agyJoined(r.Native, response.Self)
			if verifyNow && response.Self.State == "PENDING" {
				if e := d.agy[r.Native]; e != nil && e.member.ID == response.Self.ID {
					if e.flight != nil && e.flight.control && !e.flight.started {
						e.flight = nil
						e.challengeDue = true
					}
					e.verifyNowUntil = time.Now().Add(90 * time.Second)
					e.fastInvalid = false
				}
			}
		}
		if response.Challenge != "" {
			d.putChallengeFor(r.Platform, r.Native, response.Challenge, r.Secret)
			response.Challenge = ""
		}
		d.bindingMu.Unlock()
		d.signal()
		d.recordPresence(response, false)
		return response, nil
	case "resolve":
		response, err := d.lan.ProxyRPC(ctx, rp.Project, r)
		if err != nil {
			if isLanConnectionFailure(err) {
				return team.Response{
					Project: rp.Project,
					State:   "OFFLINE_STAGE",
					Route:   "center",
					Target:  r.Query,
				}, nil
			}
			return team.Response{}, err
		}
		return response, nil
	case "send":
		stageOffline := func() (team.Response, error) {
			if _, stageErr := d.s.StageOutbox(team.OutboxItem{
				RequestID:      r.ID,
				Project:        rp.Project,
				SenderPlatform: r.Platform,
				SenderNative:   r.Native,
				SenderSecret:   r.Secret,
				Target:         r.Target,
				TargetID:       r.Query,
				Text:           r.Text,
				Ref:            r.Ref,
				TaskID:         r.TaskID,
				MsgType:        r.MsgType,
				Scope:          r.Scope,
				Acceptance:     r.Acceptance,
				BypassTier:     r.BypassTier,
			}); stageErr != nil {
				return team.Response{}, stageErr
			}
			return team.Response{
				Project: rp.Project,
				ID:      r.ID,
				State:   "STAGED_OFFLINE",
				Warning: "center unreachable; message staged locally and will be submitted idempotently on reconnect",
			}, nil
		}
		if strings.TrimSpace(r.Query) == "" {
			resolved, rErr := d.lan.ProxyRPC(ctx, rp.Project, team.Request{
				Op:         "resolve",
				Project:    rp.Project,
				Platform:   r.Platform,
				Native:     r.Native,
				Secret:     r.Secret,
				Target:     r.Target,
				Ref:        r.Ref,
				TaskID:     r.TaskID,
				BypassTier: r.BypassTier,
			})
			if rErr != nil {
				if isLanConnectionFailure(rErr) {
					return stageOffline()
				}
				return team.Response{}, rErr
			}
			if resolved.Route == "native" {
				return team.Response{}, errors.New("same-machine same-agent communication must use native messaging directly instead of agentlink team send")
			}
			if resolved.Route != "" {
				r.Route = resolved.Route
			}
			if resolved.Target != "" {
				r.Query = resolved.Target
			}
		}
		response, err := d.lan.ProxyRPC(ctx, rp.Project, r)
		if err != nil {
			if isLanConnectionFailure(err) {
				return stageOffline()
			}
			return team.Response{}, err
		}
		d.signal()
		return response, nil
	case "leave":
		response, err := d.lan.ProxyRPC(ctx, rp.Project, r)
		if err == nil && (response.State == "WITHDRAWN" || response.State == "LEFT") {
			if d.home != "" && r.Platform != "" && r.Native != "" {
				_ = deleteLanSessionBinding(d.home, r.Platform, r.Native)
			}
			d.bindingMu.Lock()
			d.takeChallengeFor(r.Platform, r.Native, r.Secret)
			d.clearChallengeFailure(r.Platform, r.Native)
			if r.Platform == "antigravity" {
				delete(d.agy, r.Native)
				d.saveAGYIdleStateLocked()
			}
			d.bindingMu.Unlock()
			d.mu.Lock()
			delete(d.presence, teamPresenceKey{project: response.Project, alias: response.Self.Alias})
			d.mu.Unlock()
			d.clearRemoteCodexPending(r.Native)
			d.signal()
		}
		return response, err
	case "wait":
		if r.Platform != "claude" {
			return team.Response{}, errors.New("wait is only supported for Claude channel sessions")
		}
		return d.waitRemote(ctx, rp.Project, r)
	case "pull", "pull-id":
		if r.Platform != "antigravity" {
			return team.Response{}, errors.New("pull is only supported in Antigravity")
		}
		return d.agyPullRemote(ctx, rp.Project, r)
	case "busy-notify":
		if r.Platform != "antigravity" {
			return team.Response{}, errors.New("busy-notify is only supported in Antigravity")
		}
		return d.agyBusyNotifyRemote(ctx, rp.Project, r)
	case "agy-event":
		return d.agyActivityRemote(ctx, rp.Project, r)
	default:
		response, err := d.lan.ProxyRPC(ctx, rp.Project, r)
		if err == nil {
			if r.Op == "verify" {
				d.bindingMu.Lock()
				d.clearChallengeFor(r.Platform, r.Native, r.Secret, r.Challenge)
				d.clearChallengeFailure(r.Platform, r.Native)
				if r.Platform == "antigravity" {
					d.agyVerified(r.Native, response.Self)
				}
				d.bindingMu.Unlock()
				d.recordPresence(response, false)
				d.signal()
			} else if clientPresenceOperation(r.Op) {
				if r.Op == "whoami" && r.Platform == "antigravity" && response.Self.State == "READY" {
					d.bindingMu.Lock()
					if d.agy[r.Native] == nil {
						d.agyEnsureMember(r.Native, response.Self)
					}
					d.bindingMu.Unlock()
				}
				if r.Op == "whoami" && response.Self.State == "PENDING" {
					if fail, ok := d.challengeFailureFor(r.Platform, r.Native, r.Secret); ok && response.Warning == "" {
						if fail.reason == "CODEX_CHALLENGE_TIMEOUT" {
							response.Warning = fmt.Sprintf("Codex 验证挑战投递超时（CODEX_CHALLENGE_TIMEOUT，耗时 %dms），请检查 Codex Desktop 队列延迟或 ~/.codex 历史体积后重新执行 team join。", fail.callMS)
						} else {
							response.Warning = fmt.Sprintf("Codex 验证挑战投递失败（%s，耗时 %dms），请检查 Codex Desktop 状态后重新执行 team join。", fail.reason, fail.callMS)
						}
					}
				}
				d.recordPresence(response, false)
				if r.Op == "inbox" && r.ID != "" && response.Self.State == "READY" && response.Project == response.Self.Project && len(response.Messages) == 1 {
					m := response.Messages[0]
					response.RecipientChecked = m.ID == r.ID && m.To == response.Self.Alias && m.To != "" && m.Text != "" && (m.State == "CLAIMED" || m.State == "ATTEMPTED")
				}
				if r.Op == "inbox" || r.Op == "mail-inbox-batch" || r.Op == "status" {
					response.Self = team.Member{}
				}
			}
			if r.Op == "session-rotate" && response.SessionRotate != nil && response.SessionRotate.PreviousOwnerRetired {
				d.mu.Lock()
				delete(d.presence, teamPresenceKey{project: response.Project, alias: response.SessionRotate.PreviousOwnerAlias})
				d.mu.Unlock()
				d.signal()
			}
			if r.Op == "session-takeover" && response.SessionTakeover != nil && response.SessionTakeover.PreviousOwnerRetired {
				d.mu.Lock()
				delete(d.presence, teamPresenceKey{project: response.Project, alias: response.SessionTakeover.PreviousOwnerAlias})
				d.mu.Unlock()
				d.signal()
			}
		}
		return response, err
	}
}

func (d *teamDispatch) waitRemote(ctx context.Context, project string, r team.Request) (team.Response, error) {
	if challenge := d.takeChallengeFor(r.Platform, r.Native, r.Secret); challenge != "" {
		return team.Response{Challenge: challenge}, nil
	}
	who := r
	who.Op = "whoami"
	who.Project = project
	identity, err := d.lan.ProxyRPC(ctx, project, who)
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
		if challenge := d.takeChallengeFor(r.Platform, r.Native, r.Secret); challenge != "" {
			return team.Response{Challenge: challenge}, nil
		}
		wake := d.wakeChannel()
		next := team.Request{
			Op:       "next",
			Project:  project,
			Platform: r.Platform,
			Native:   r.Native,
			Secret:   r.Secret,
		}
		response, err := d.lan.ProxyRPC(ctx, project, next)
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

func (d *teamDispatch) agyPullRemote(ctx context.Context, project string, r team.Request) (team.Response, error) {
	who, err := d.lan.ProxyRPC(ctx, project, team.Request{
		Op:       "whoami",
		Project:  project,
		Platform: r.Platform,
		Native:   r.Native,
		Secret:   r.Secret,
	})
	if err != nil {
		return team.Response{}, err
	}
	m := who.Self
	if m.State != "READY" {
		return team.Response{}, errors.New("pull requires a READY Antigravity recipient")
	}
	now := time.Now()
	d.bindingMu.Lock()
	e := d.agy[r.Native]
	if r.Op == "pull-id" {
		if e != nil && e.member.ID != m.ID {
			e = nil
		}
		if e == nil || !d.agyBusyNotifyEnabled(e) || e.busyPullID != r.ID {
			d.bindingMu.Unlock()
			return team.Response{State: "BLOCKED", Project: m.Project}, nil
		}
	}
	if e != nil && e.flight != nil && now.Before(e.flight.deadline) {
		d.bindingMu.Unlock()
		return team.Response{State: "BLOCKED", Project: m.Project}, nil
	}
	guard, acquired, err := tryAGYClaimGuard(d.home, r.Native)
	d.bindingMu.Unlock()
	if err != nil {
		return team.Response{}, err
	}
	if !acquired {
		return team.Response{State: "BLOCKED", Project: m.Project}, nil
	}
	defer guard.close()

	proxyReq := team.Request{
		Op:       "pull",
		Project:  project,
		Platform: r.Platform,
		Native:   r.Native,
		Secret:   r.Secret,
	}
	out, err := d.lan.ProxyRPC(ctx, project, proxyReq)
	d.bindingMu.Lock()
	e = d.agy[r.Native]
	if err == nil && r.Op == "pull-id" && out.State == "BLOCKED" && e != nil && e.busyPullID == r.ID {
		e.busyPullID = ""
	}
	if err == nil && out.ID != "" && e != nil {
		e.idleAt = time.Time{}
		e.invalidateBackground()
		e.eventAt = time.Now().UnixNano()
		if e.busyPullID == out.ID {
			e.busyPullID = ""
		}
		if e.busyNoticeID == out.ID {
			e.busyNoticeID = ""
			e.busyNoticeAt = time.Time{}
		}
		d.saveAGYIdleStateLocked()
	}
	d.bindingMu.Unlock()
	return out, err
}

func (d *teamDispatch) agyBusyNotifyRemote(ctx context.Context, project string, r team.Request) (team.Response, error) {
	if r.State != "" && r.State != "ON" && r.State != "OFF" {
		return team.Response{}, errors.New("busy notification state must be ON or OFF")
	}
	who, err := d.lan.ProxyRPC(ctx, project, team.Request{
		Op:       "whoami",
		Project:  project,
		Platform: r.Platform,
		Native:   r.Native,
		Secret:   r.Secret,
	})
	if err != nil {
		return team.Response{}, err
	}
	m := who.Self
	if m.State != "READY" {
		return team.Response{}, errors.New("busy-notify requires a READY Antigravity recipient")
	}
	out := team.Response{Project: m.Project, State: "OFF", Warning: agyBusyNotifyWarning}
	d.bindingMu.Lock()
	defer d.bindingMu.Unlock()
	e := d.agy[r.Native]
	if e != nil && e.member.ID != m.ID {
		e = nil
	}
	if r.State == "" {
		if d.agyBusyNotifyEnabled(e) {
			out.State = "ON"
		}
		return out, nil
	}
	if e == nil {
		e = &agyEndpoint{member: m}
		d.agy[r.Native] = e
	}
	e.busyNotifyExplicit = true
	e.busyNotifyOff = r.State == "OFF"
	if e.busyNotifyOff {
		e.invalidateBackground()
		e.busyPullID = ""
		e.schedule = nil
	}
	out.State = r.State
	return out, nil
}

func (d *teamDispatch) agyActivityRemote(ctx context.Context, project string, r team.Request) (team.Response, error) {
	whoCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	who, err := d.lan.ProxyRPC(whoCtx, project, team.Request{
		Op:       "whoami",
		Project:  project,
		Platform: r.Platform,
		Native:   r.Native,
		Secret:   r.Secret,
	})
	cancel()
	if err != nil {
		return team.Response{}, err
	}
	m := who.Self
	d.bindingMu.Lock()
	defer d.bindingMu.Unlock()
	e := d.agy[r.Native]
	if e == nil || e.member.ID != m.ID {
		e = &agyEndpoint{member: m}
		d.agy[r.Native] = e
	}
	now := time.Now()
	if r.EventAt <= e.eventAt || r.EventAt > now.UnixNano() || now.Sub(time.Unix(0, r.EventAt)) > 30*time.Second {
		e.idleAt = time.Time{}
		e.busy = false
		e.fastInvalid = true
		e.verifyNowUntil = time.Time{}
		e.invalidateBackground()
		d.saveAGYIdleStateLocked()
		return team.Response{}, errors.New("stale Antigravity activity")
	}
	previousRootPre := e.rootPre && r.EventAt-e.eventAt <= int64(15*time.Minute)
	e.invalidateBackground()
	e.eventAt = r.EventAt
	e.idleAt = time.Time{}
	switch r.State {
	case "BUSY":
		e.busy = true
		if r.BusyNotify && r.Reason == "" {
			e.rootPre = true
		}
		if !r.BusyNotify && r.Reason == agyBackgroundStopReason && previousRootPre {
			e.backgroundStop = true
		}
	case "IDLE":
		e.idleAt = now
		e.busy = false
	default:
		e.busy = false
		e.fastInvalid = true
	}
	d.saveAGYIdleStateLocked()
	d.signal()
	return team.Response{Project: project, State: "RECORDED"}, nil
}

func (d *teamDispatch) handleLocal(ctx context.Context, r team.Request) (resp team.Response, err error) {
	if uuidPattern.MatchString(r.Native) {
		r.Native = strings.ToLower(r.Native)
	}
	defer func() {
		d.notifyLanIfMutated(r.Op, err)
	}()
	// Binding changes and their challenge cache changes must be ordered together.
	// Neither a long poll nor a native subprocess runs under this lock.
	bindingLocked := false
	unlockBinding := func() {
		if bindingLocked {
			bindingLocked = false
			d.bindingMu.Unlock()
		}
	}
	switch r.Op {
	case "create", "join", "agy-create-now", "agy-join-now", "verify", "leave", "remove", "admin-remove-preview", "admin-remove", "inbox", "mail-inbox-batch", "ack", "mail-ack-batch", "checkpoint", "takeover-preview", "takeover-authorize", "takeover", "takeover-escalate", "session-takeover-preview", "session-takeover-authorize", "session-takeover", "admin-session-takeover-preview", "admin-session-takeover-authorize", "handoff-brief", "session-rotate", "admin-session-rotate-preview", "admin-session-rotate-authorize", "admin-session-rotate-revoke", "consume", "close-unknown", "whoami", "pull", "pull-id", "busy-notify", "busy-schedule", "busy-check", "task-create", "task-update", "task-accept", "task-list", "task-show", "task-tracker", "group-create", "group-update", "group-delete", "group-disband", "group-list", "group-lead", "group-assign", "project-tier", "admin-group-create", "admin-group-update", "admin-group-delete", "admin-group-disband", "admin-group-set-lead", "admin-group-assign-member", "admin-project-tier", "admin-group-notify":
		d.bindingMu.Lock()
		bindingLocked = true
		defer unlockBinding()
	}
	switch r.Op {
	case "agy-event":
		return d.agyActivity(ctx, r)
	case "agy-wait", "agy-check", "agy-finish", "agy-release", "agy-hint-check":
		return d.agyTransport(ctx, r)
	case "pull", "pull-id":
		return d.agyPull(r)
	case "busy-notify":
		return d.agyBusyNotify(r)
	case "busy-schedule":
		return d.agyBusySchedule(r)
	case "busy-check":
		return d.agyBusyCheck(ctx, r)
	case "dashboard-presence":
		out, err := d.dashboardPresence()
		if err == nil {
			d.agyPresence(&out)
		}
		return out, err
	case "health-probe":
		return d.healthProbe(ctx)
	case "create", "join", "agy-create-now", "agy-join-now":
		verifyNow := r.Op == "agy-create-now" || r.Op == "agy-join-now"
		if verifyNow {
			if r.Platform != "antigravity" {
				return team.Response{}, errors.New("immediate verification is Antigravity only")
			}
			if r.Op == "agy-create-now" {
				r.Op = "create"
			} else {
				r.Op = "join"
			}
		}
		response, err := d.s.Do(r)
		if err != nil {
			return team.Response{}, err
		}
		if r.Platform == "antigravity" && r.MachineID == "" {
			d.agyJoined(r.Native, response.Self)
			if verifyNow && response.Self.State == "PENDING" {
				if e := d.agy[r.Native]; e != nil && e.member.ID == response.Self.ID && e.flight != nil && e.flight.control && !e.flight.started {
					// Rejoin already invalidated the old PENDING challenge in Store.Do.
					// Drop only its unstarted control placeholder so a fresh fast grant can be claimed.
					e.flight = nil
					e.challengeDue = true
				}
				d.agy[r.Native].verifyNowUntil = time.Now().Add(90 * time.Second)
				d.agy[r.Native].fastInvalid = false
				d.syncAGYPresenceLocked()
			}
		}
		if r.MachineID == "" && d.home != "" && r.Platform != "" && r.Native != "" {
			_ = deleteLanSessionBinding(d.home, r.Platform, r.Native)
		}
		if response.Challenge != "" && r.MachineID == "" {
			d.putChallengeFor(r.Platform, r.Native, response.Challenge, r.Secret)
			response.Challenge = ""
		}
		d.signal()
		d.recordPresence(response, false)
		return response, nil
	case "admin-remove-preview", "admin-remove":
		response, err := d.s.AdminRemove(r.Project, r.ID, int64(r.Limit), r.Op == "admin-remove-preview")
		if err == nil && (response.State == "WITHDRAWN" || response.State == "LEFT") {
			d.cleanupRetiredMemberLocked(response.Project, response.Self.Alias, response.ExitPlatform, response.ExitNative)
		}
		return response, err
	case "leave", "remove":
		response, err := d.s.Do(r)
		if err == nil && (response.State == "WITHDRAWN" || response.State == "LEFT") {
			platform, native := r.Platform, r.Native
			if r.Op == "remove" {
				platform, native = response.ExitPlatform, response.ExitNative
			}
			d.cleanupRetiredMemberLocked(response.Project, response.Self.Alias, platform, native)
		}
		return response, err
	case "admin-group-create":
		response, err := d.s.AdminGroupCreate(r)
		if err == nil {
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "admin-group-update":
		response, err := d.s.AdminGroupUpdate(r)
		if err == nil {
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "admin-group-delete":
		response, err := d.s.AdminGroupDelete(r.Project, r.GroupID)
		if err == nil {
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "admin-group-disband":
		response, err := d.s.AdminGroupDisband(r.Project, r.GroupID)
		if err == nil {
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "admin-group-set-lead":
		response, err := d.s.AdminGroupSetLead(r)
		if err == nil {
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "admin-group-assign-member":
		response, err := d.s.AdminGroupAssignMember(r)
		if err == nil {
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "admin-group-notify":
		response, err := d.s.AdminGroupNotify(r)
		if err == nil && len(response.Messages) > 0 {
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "admin-close-historical-unknown":
		response, err := d.s.AdminCloseHistoricalUnknown(r.Project, r.Target)
		if err == nil && len(response.Messages) > 0 {
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "admin-project-tier":
		response, err := d.s.AdminProjectTier(r)
		if err == nil {
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "admin-session-takeover-preview":
		response, err := d.s.AdminSessionTakeoverPreview(r.Project, r.Target)
		if err == nil && response.SessionTakeoverPreview != nil && response.SessionTakeoverPreview.BlockReason != "ALREADY_OWNER" {
			if _, ownerAlias, ownerPlatform, ownerNative, _, bErr := d.s.MemberBindingByAlias(response.Project, response.SessionTakeoverPreview.FromAlias); bErr == nil {
				if running, detail := d.checkOwnerRunning(response.Project, ownerAlias, ownerPlatform, ownerNative); running {
					response.SessionTakeoverPreview.CanTakeover = false
					response.SessionTakeoverPreview.BlockReason = "OWNER_STILL_RUNNING: " + detail
					response.SessionTakeoverPreview.CanReleaseAttemptedLease = false
				}
			}
		}
		return response, err
	case "admin-session-takeover-authorize":
		if _, ownerAlias, ownerPlatform, ownerNative, _, bErr := d.s.MemberBindingByAlias(r.Project, r.Target); bErr == nil {
			if running, detail := d.checkOwnerRunning(r.Project, ownerAlias, ownerPlatform, ownerNative); running {
				return team.Response{}, fmt.Errorf("cannot authorize session takeover: previous session @%s is still running (%s)", ownerAlias, detail)
			}
		}
		response, err := d.s.AdminSessionTakeoverAuthorizeWithOptions(r.Project, r.Target, r.Reason, r.ReleaseAttemptedLease)
		if err == nil {
			d.signal()
		}
		return response, err
	case "admin-session-rotate-preview":
		response, err := d.s.AdminSessionRotatePreview(r.Project, r.Target)
		if err == nil && response.SessionTakeoverPreview != nil && response.SessionTakeoverPreview.BlockReason != "ALREADY_OWNER" {
			if _, ownerAlias, ownerPlatform, ownerNative, _, bErr := d.s.MemberBindingByAlias(response.Project, response.SessionTakeoverPreview.FromAlias); bErr == nil {
				if running, detail := d.checkOwnerRunning(response.Project, ownerAlias, ownerPlatform, ownerNative); running {
					response.SessionTakeoverPreview.CanTakeover = false
					response.SessionTakeoverPreview.BlockReason = "OWNER_STILL_RUNNING: " + detail
					response.SessionTakeoverPreview.CanReleaseAttemptedLease = false
				}
			}
		}
		return response, err
	case "admin-session-rotate-authorize":
		if _, ownerAlias, ownerPlatform, ownerNative, _, bErr := d.s.MemberBindingByAlias(r.Project, r.Target); bErr == nil {
			if running, detail := d.checkOwnerRunning(r.Project, ownerAlias, ownerPlatform, ownerNative); running {
				return team.Response{}, fmt.Errorf("cannot authorize session rotation: previous session @%s is still running (%s)", ownerAlias, detail)
			}
		}
		response, err := d.s.AdminSessionRotateAuthorize(r.Project, r.Target, r.ToAlias, r.Reason, r.ReleaseAttemptedLease)
		if err == nil {
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "admin-session-rotate-revoke":
		response, err := d.s.AdminSessionRotateRevoke(r.Project, r.Target)
		if err == nil {
			d.signal()
		}
		return response, err
	case "verify", "send", "result", "ack", "mail-ack-batch", "checkpoint", "takeover-preview", "takeover-authorize", "takeover", "takeover-escalate", "session-takeover-preview", "session-takeover-authorize", "session-takeover", "handoff-brief", "session-rotate", "consume", "close-unknown":
		if (r.Op == "takeover-authorize" || r.Op == "takeover") && r.ID != "" {
			checkProj := r.Project
			crossProjectMismatch := false
			if r.Platform != "" && r.Native != "" && r.AdminSecret == "" {
				if who, wErr := d.s.Do(team.Request{Op: "whoami", Platform: r.Platform, Native: r.Native, Secret: r.Secret}); wErr == nil {
					if checkProj != "" && checkProj != who.Project {
						crossProjectMismatch = true
					} else {
						checkProj = who.Project
					}
				} else {
					checkProj = ""
				}
			}
			if !crossProjectMismatch && checkProj != "" {
				if _, ownerAlias, ownerPlatform, ownerNative, _, _, bErr := d.s.MessageOwnerBinding(checkProj, r.ID); bErr == nil {
					if running, detail := d.checkOwnerRunning(checkProj, ownerAlias, ownerPlatform, ownerNative); running {
						return team.Response{}, fmt.Errorf("original agent @%s is still running (%s); concurrent takeover blocked", ownerAlias, detail)
					}
				}
			}
		}
		if r.Op == "session-takeover-authorize" || r.Op == "session-takeover" || r.Op == "session-rotate" {
			checkProj := r.Project
			if checkProj == "" && r.Platform != "" && r.Native != "" {
				if who, wErr := d.s.Do(team.Request{Op: "whoami", Platform: r.Platform, Native: r.Native, Secret: r.Secret}); wErr == nil {
					checkProj = who.Project
				}
			}
			fromRef := r.Target
			if r.Op == "session-takeover-authorize" {
				if strings.TrimSpace(r.Ref) != "" {
					fromRef = r.Ref
				} else if strings.TrimSpace(r.Alias) != "" {
					fromRef = r.Alias
				}
			}
			if checkProj != "" && fromRef != "" {
				if _, ownerAlias, ownerPlatform, ownerNative, _, bErr := d.s.MemberBindingByAlias(checkProj, fromRef); bErr == nil {
					if running, detail := d.checkOwnerRunning(checkProj, ownerAlias, ownerPlatform, ownerNative); running {
						return team.Response{}, fmt.Errorf("original agent @%s is still running (%s); concurrent session takeover blocked", ownerAlias, detail)
					}
				}
			}
		}
		response, err := d.s.Do(r)
		if err == nil {
			if r.Op == "takeover-preview" && response.TakeoverPreview != nil && response.TakeoverPreview.CanTakeover {
				if _, ownerAlias, ownerPlatform, ownerNative, _, _, bErr := d.s.MessageOwnerBinding(response.Project, r.ID); bErr == nil {
					if running, _ := d.checkOwnerRunning(response.Project, ownerAlias, ownerPlatform, ownerNative); running {
						response.TakeoverPreview.CanTakeover = false
						response.TakeoverPreview.BlockReason = "ORIGINAL_AGENT_RUNNING"
					}
				}
			}
			if r.Op == "session-takeover-preview" && response.SessionTakeoverPreview != nil && response.SessionTakeoverPreview.BlockReason != "ALREADY_OWNER" {
				if _, ownerAlias, ownerPlatform, ownerNative, _, bErr := d.s.MemberBindingByAlias(response.Project, response.SessionTakeoverPreview.FromAlias); bErr == nil {
					if running, detail := d.checkOwnerRunning(response.Project, ownerAlias, ownerPlatform, ownerNative); running {
						response.SessionTakeoverPreview.CanTakeover = false
						response.SessionTakeoverPreview.BlockReason = "OWNER_STILL_RUNNING: " + detail
						response.SessionTakeoverPreview.CanReleaseAttemptedLease = false
					}
				}
			}
			if r.Op == "session-takeover" && response.SessionTakeover != nil {
				st := response.SessionTakeover
				takeoverFromNative := response.FromNative
				response.FromNative = ""
				if st.PreviousOwnerRetired && takeoverFromNative != "" {
					d.cleanupRetiredMemberLocked(response.Project, st.PreviousOwnerAlias, st.PreviousOwnerPlatform, takeoverFromNative)
				}
				unlockBinding()
				if st.CrossMachine {
					// Cross-machine takeover must not expose or probe host-local filesystem/log paths.
					st.WorkingDir = ""
					st.Worktree = ""
					st.MemoryPaths = nil
					st.PreviousSessionLog = ""
				} else {
					if st.WorkingDir == "" && st.Worktree == "" {
						if dir, _ := resolveProjectDefaultDir(d.home, response.Project, nil); dir != "" {
							st.WorkingDir = dir
						}
					}
					st.MemoryPaths, st.PreviousSessionLog = discoverCrossAgentContext(d.home, st.WorkingDir, st.Worktree, st.PreviousOwnerPlatform, takeoverFromNative)
				}
			}
			if r.Op == "session-rotate" && response.SessionRotate != nil {
				sr := response.SessionRotate
				if sr.PreviousOwnerRetired && response.FromNative != "" {
					d.cleanupRetiredMemberLocked(response.Project, sr.PreviousOwnerAlias, sr.PreviousOwnerPlatform, response.FromNative)
				}
			}
			response.FromNative = ""
			if r.Op == "verify" {
				if r.MachineID == "" {
					d.clearChallengeFor(r.Platform, r.Native, r.Secret, r.Challenge)
					d.clearChallengeFailure(r.Platform, r.Native)
					if r.Platform == "antigravity" {
						d.agyVerified(r.Native, response.Self)
					}
				}
				d.recordPresence(response, false)
			} else if r.Op == "mail-ack-batch" {
				for _, item := range response.BatchAck {
					if !item.OK {
						continue
					}
					appendTeamMailAudit(d.home, team.MailEvent{
						MessageID:   item.ID,
						Project:     response.Project,
						Event:       "ACK",
						ToState:     item.State,
						Disposition: item.Disposition,
						WorkStage:   item.WorkStage,
						AnomalyKind: item.AnomalyKind,
						Note:        item.WorkNote,
					})
				}
			} else if r.Op != "result" && r.Op != "takeover-preview" && r.Op != "session-takeover-preview" {
				ev := team.MailEvent{
					MessageID:   response.ID,
					Project:     response.Project,
					Event:       strings.ToUpper(strings.ReplaceAll(r.Op, "-", "_")),
					ToState:     response.State,
					Disposition: response.Disposition,
					WorkStage:   response.WorkStage,
					AnomalyKind: response.AnomalyKind,
					Note:        response.WorkNote,
				}
				if response.Takeover != nil {
					ev.From = response.Takeover.PreviousOwnerAlias
					ev.To = response.Takeover.NewOwnerAlias
					ev.Note = fmt.Sprintf("epoch=%d by=%s", response.Takeover.OwnerEpoch, response.Takeover.AuthorizedBy)
				}
				if response.SessionTakeover != nil {
					ev.MessageID = "session:" + response.SessionTakeover.PreviousOwnerAlias
					ev.From = response.SessionTakeover.PreviousOwnerAlias
					ev.To = response.SessionTakeover.NewOwnerAlias
					ev.Note = fmt.Sprintf("transferred=%d skipped=%d by=%s retired=%v", response.SessionTakeover.TransferredCount, response.SessionTakeover.SkippedCount, response.SessionTakeover.AuthorizedBy, response.SessionTakeover.PreviousOwnerRetired)
				}
				appendTeamMailAudit(d.home, ev)
			}
			if r.Op == "ack" && response.State == "ACKED" {
				d.recordInboundHeal(response.ContactMember, "INBOUND_ACK")
			} else if r.Op == "mail-ack-batch" {
				for _, item := range response.BatchAck {
					if item.OK && item.State == "ACKED" {
						d.recordInboundHeal(response.ContactMember, "INBOUND_ACK")
						break
					}
				}
			}
			d.recordContact(response.ContactMember)
			d.signal()
			d.notifyLanIfMutated(r.Op, nil)
		}
		return response, err
	case "next":
		if r.Platform != "codex" && !(r.MachineID != "" && r.Platform == "claude") {
			return team.Response{}, errors.New("next is reserved for Codex dispatch")
		}
		return d.s.Do(r)
	case "wait":
		if r.Platform != "claude" {
			return team.Response{}, errors.New("wait is only supported for Claude channel sessions")
		}
		return d.wait(ctx, r)
	default:
		isChannelWhoami := r.Op == "whoami" && r.ChannelVersion != ""
		r.ChannelVersion = ""
		r.ChannelInstance = ""
		response, err := d.s.Do(r)
		if err == nil && !isChannelWhoami {
			d.recordContact(response.ContactMember)
		}
		if err == nil && !isChannelWhoami && clientPresenceOperation(r.Op) {
			if r.Op == "whoami" && r.MachineID == "" && r.Platform == "antigravity" && response.Self.State == "READY" && d.agy[r.Native] == nil {
				d.agyEnsureMember(r.Native, response.Self)
			}
			if r.Op == "whoami" && response.Self.State == "PENDING" {
				if fail, ok := d.challengeFailureFor(r.Platform, r.Native, r.Secret); ok && response.Warning == "" {
					if fail.reason == "CODEX_CHALLENGE_TIMEOUT" {
						response.Warning = fmt.Sprintf("Codex 验证挑战投递超时（CODEX_CHALLENGE_TIMEOUT，耗时 %dms），请检查 Codex Desktop 队列延迟或 ~/.codex 历史体积后重新执行 team join。", fail.callMS)
					} else {
						response.Warning = fmt.Sprintf("Codex 验证挑战投递失败（%s，耗时 %dms），请检查 Codex Desktop 状态后重新执行 team join。", fail.reason, fail.callMS)
					}
				}
			}
			d.recordPresence(response, false)
			if r.Op == "inbox" && r.ID != "" && response.Self.State == "READY" && response.Project == response.Self.Project && len(response.Messages) == 1 {
				m := response.Messages[0]
				response.RecipientChecked = m.ID == r.ID && m.To == response.Self.Alias && m.To != "" && m.Text != "" && (m.State == "CLAIMED" || m.State == "ATTEMPTED")
			}
			if r.Op == "inbox" || r.Op == "mail-inbox-batch" || r.Op == "status" {
				response.Self = team.Member{}
			}
		}
		return response, err
	}
}

func clientPresenceOperation(op string) bool {
	switch op {
	case "whoami", "members", "find", "profile", "profile-bound", "inbox", "mail-inbox-batch", "mail-ack-batch", "handoff-brief", "session-rotate", "status", "task-create", "task-update", "task-accept", "task-list", "task-show", "task-tracker", "group-create", "group-update", "group-delete", "group-disband", "group-list", "group-lead", "group-assign", "project-tier":
		return true
	default:
		return false
	}
}

func (d *teamDispatch) cleanupRetiredMemberLocked(project, alias, platform, native string) {
	if uuidPattern.MatchString(native) {
		native = strings.ToLower(native)
	}
	if platform != "" && native != "" {
		d.takeChallenge(platform, native)
		d.clearChallengeFailure(platform, native)
		if strings.EqualFold(platform, "antigravity") {
			delete(d.agy, native)
			d.syncAGYPresenceLocked()
			d.saveAGYIdleStateLocked()
		}
	}
	d.mu.Lock()
	if project != "" && alias != "" {
		key := teamPresenceKey{project: project, alias: alias}
		delete(d.presence, key)
		delete(d.claudeSuspect, key)
		delete(d.claudeInboundHeal, key)
		delete(d.claudeChannelInstance, key)
		delete(d.claudeSupersededInstances, key)
		delete(d.claudeHalfOpenProbeAt, key)
	}
	if platform != "" && native != "" {
		delete(d.claudeUnknownHints, teamNativeID{platform: platform, native: native})
	}
	d.mu.Unlock()
	d.signal()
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
	if !channel {
		self.Project = project
		d.recordContact(self)
		return
	}
	key := teamPresenceKey{project: project, alias: self.Alias}
	now := d.now().UTC().Unix()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.presence == nil {
		d.presence = make(map[teamPresenceKey]team.Presence)
	}
	entry := d.presence[key]
	entry.Project = project
	entry.Alias = self.Alias
	entry.LastChannel = now
	d.presence[key] = entry
}

func (d *teamDispatch) recordContact(member team.Member) {
	if (member.State != "READY" && member.State != "HANDOFF") || member.Project == "" || member.Alias == "" {
		return
	}
	key := teamPresenceKey{project: member.Project, alias: member.Alias}
	now := d.now().UTC().Unix()
	d.mu.Lock()
	if d.presence == nil {
		d.presence = make(map[teamPresenceKey]team.Presence)
	}
	entry := d.presence[key]
	entry.Project = member.Project
	entry.Alias = member.Alias
	entry.LastContact = now
	// Do NOT clear ChannelSuspect here: outbound CLI/Hook contact does not
	// prove that the inbound Claude MCP channel is delivering messages.
	d.presence[key] = entry
	d.mu.Unlock()
}

func (d *teamDispatch) recordInboundHeal(member team.Member, reason string) {
	if (member.State != "READY" && member.State != "HANDOFF") || member.Project == "" || member.Alias == "" {
		return
	}
	key := teamPresenceKey{project: member.Project, alias: member.Alias}
	now := d.now().UTC().Unix()
	recovered := false
	d.mu.Lock()
	if d.claudeInboundHeal == nil {
		d.claudeInboundHeal = make(map[teamPresenceKey]int64)
	}
	if d.presence == nil {
		d.presence = make(map[teamPresenceKey]team.Presence)
	}
	if now > d.claudeInboundHeal[key] {
		d.claudeInboundHeal[key] = now
	}
	entry := d.presence[key]
	entry.Project = member.Project
	entry.Alias = member.Alias
	if entry.ChannelSuspect || d.claudeSuspect[key] {
		entry.ChannelSuspect = false
		entry.ChannelSuspectCount = 0
		delete(d.claudeSuspect, key)
		recovered = true
	}
	d.presence[key] = entry
	d.mu.Unlock()
	if recovered {
		appendTeamMailAudit(d.home, team.MailEvent{
			MessageID:      "channel:" + member.Alias,
			Project:        member.Project,
			To:             member.Alias,
			Event:          "CHANNEL_RECOVERED",
			Reason:         reason,
			DeliveryMethod: "claude_channel",
			At:             now,
		})
		d.signal()
	}
}

func (d *teamDispatch) inboundHealFor(project, alias string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.claudeInboundHeal[teamPresenceKey{project: project, alias: alias}]
}

func (d *teamDispatch) canHalfOpenProbe(project, alias string, latestTimeoutAt, nowUnix int64) bool {
	if claudeHalfOpenCooldown <= 0 {
		return false
	}
	cool := int64(claudeHalfOpenCooldown.Seconds())
	if latestTimeoutAt > 0 && nowUnix-latestTimeoutAt < cool {
		return false
	}
	d.mu.Lock()
	lastProbe := d.claudeHalfOpenProbeAt[teamPresenceKey{project: project, alias: alias}]
	d.mu.Unlock()
	return lastProbe == 0 || nowUnix-lastProbe >= cool
}

func (d *teamDispatch) recordHalfOpenProbe(member team.Member, nowUnix int64, msgID string) {
	key := teamPresenceKey{project: member.Project, alias: member.Alias}
	d.mu.Lock()
	if d.claudeHalfOpenProbeAt == nil {
		d.claudeHalfOpenProbeAt = make(map[teamPresenceKey]int64)
	}
	d.claudeHalfOpenProbeAt[key] = nowUnix
	d.mu.Unlock()
	appendTeamMailAudit(d.home, team.MailEvent{
		MessageID:      msgID,
		Project:        member.Project,
		To:             member.Alias,
		Event:          "CHANNEL_HALF_OPEN_PROBE",
		Reason:         "CLAUDE_CHANNEL_HALF_OPEN",
		DeliveryMethod: "claude_channel",
		At:             nowUnix,
	})
}

func (d *teamDispatch) observeChannelInstance(member team.Member, instance string) bool {
	if member.Project == "" || member.Alias == "" {
		return false
	}
	stored := instance
	if stored == "" {
		stored = "legacy"
	}
	key := teamPresenceKey{project: member.Project, alias: member.Alias}
	replaced := false
	d.mu.Lock()
	if d.claudeChannelInstance == nil {
		d.claudeChannelInstance = make(map[teamPresenceKey]string)
	}
	if d.claudeSupersededInstances == nil {
		d.claudeSupersededInstances = make(map[teamPresenceKey][]string)
	}
	for _, old := range d.claudeSupersededInstances[key] {
		if old == stored {
			d.mu.Unlock()
			return true
		}
	}
	prev := d.claudeChannelInstance[key]
	if prev == stored {
		d.mu.Unlock()
		return false
	}
	if instance == "" && prev != "" && prev != "legacy" {
		d.mu.Unlock()
		return true
	}
	d.claudeChannelInstance[key] = stored
	if instance != "" && prev != "" && prev != stored {
		sup := append(d.claudeSupersededInstances[key], prev)
		if len(sup) > claudeMaxSupersededInstances {
			sup = append([]string(nil), sup[len(sup)-claudeMaxSupersededInstances:]...)
		}
		d.claudeSupersededInstances[key] = sup
		replaced = true
	}
	d.mu.Unlock()
	if replaced {
		connectAt := d.now().UTC().Unix()
		d.recordInboundHeal(member, "NEW_CHANNEL_INSTANCE")
		if released, err := d.s.ReleaseSupersededClaudeInFlight(member.Project, member.ID, connectAt, connectAt); err == nil && released > 0 {
			appendTeamMailAudit(d.home, team.MailEvent{
				MessageID:      "channel:" + member.Alias,
				Project:        member.Project,
				To:             member.Alias,
				Event:          "CHANNEL_REPLACED",
				AnomalyKind:    "SESSION_INTERRUPTED",
				Reason:         "SESSION_INTERRUPTED",
				DeliveryMethod: "claude_channel",
				Note:           fmt.Sprintf("released_in_flight=%d", released),
				At:             connectAt,
			})
		}
		d.signal()
	}
	return false
}

func (d *teamDispatch) recordChannelState(identity team.Response, channelVersion string, suspect bool, suspectCount int64) {
	self := identity.Self
	project := self.Project
	if project == "" {
		project = identity.Project
	}
	if project == "" || self.Alias == "" || self.ID == "" {
		return
	}
	key := teamPresenceKey{project: project, alias: self.Alias}
	now := d.now().UTC().Unix()
	var auditEvent string
	d.mu.Lock()
	if d.presence == nil {
		d.presence = make(map[teamPresenceKey]team.Presence)
	}
	if d.claudeSuspect == nil {
		d.claudeSuspect = make(map[teamPresenceKey]bool)
	}
	entry := d.presence[key]
	entry.Project = project
	entry.Alias = self.Alias
	if self.State == "READY" {
		entry.LastChannel = now
	}
	entry.ChannelVersion = channelVersion
	entry.ChannelSuspect = suspect
	entry.ChannelSuspectCount = suspectCount
	if suspect && !d.claudeSuspect[key] {
		d.claudeSuspect[key] = true
		auditEvent = "CHANNEL_SUSPECT"
	} else if !suspect && d.claudeSuspect[key] {
		delete(d.claudeSuspect, key)
		auditEvent = "CHANNEL_RECOVERED"
	}
	d.presence[key] = entry
	d.mu.Unlock()
	if auditEvent == "CHANNEL_SUSPECT" {
		appendTeamMailAudit(d.home, team.MailEvent{
			MessageID:      "channel:" + self.Alias,
			Project:        project,
			To:             self.Alias,
			Event:          "CHANNEL_SUSPECT",
			AnomalyKind:    "ACK_TIMEOUT",
			Reason:         "CLAUDE_CHANNEL_SILENT_DROP",
			DeliveryMethod: "claude_channel",
			Note:           fmt.Sprintf("consecutive_timeouts=%d channel_version=%s", suspectCount, channelVersion),
			At:             now,
		})
	} else if auditEvent == "CHANNEL_RECOVERED" {
		appendTeamMailAudit(d.home, team.MailEvent{
			MessageID:      "channel:" + self.Alias,
			Project:        project,
			To:             self.Alias,
			Event:          "CHANNEL_RECOVERED",
			DeliveryMethod: "claude_channel",
			At:             now,
		})
	}
}

func (d *teamDispatch) dashboardPresence() (team.Response, error) {
	now := time.Now().Unix()
	d.mu.Lock()
	defer d.mu.Unlock()
	response := team.Response{State: "READY"}
	for key, entry := range d.presence {
		out := entry
		out.LastContact = validDashboardEvidence(out.LastContact, now)
		out.LastChannel = validDashboardEvidence(out.LastChannel, now)
		if out.LastContact == 0 && out.LastChannel == 0 {
			// Only prune map entries older than 24h so breaker state stays intact.
			if (entry.LastContact == 0 || now-entry.LastContact > 86400) &&
				(entry.LastChannel == 0 || now-entry.LastChannel > 86400) &&
				!d.claudeSuspect[key] {
				delete(d.presence, key)
			}
			continue
		}
		response.Presence = append(response.Presence, out)
	}
	return response, nil
}

func (d *teamDispatch) healthProbe(ctx context.Context) (team.Response, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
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

func (d *teamDispatch) nextClaudeUnknownReminder(project string, self team.Member, native string) (string, string, int64, bool) {
	if d.s == nil || self.Platform != "claude" || self.State != "READY" || project == "" || self.ID == "" {
		return "", "", 0, false
	}
	now := d.now()
	info, err := d.s.ClaudeAckTimeoutUnknown(project, self.ID, now.Unix())
	if err != nil || info.Count <= 0 || !uuidPattern.MatchString(info.OldestID) {
		return "", "", 0, false
	}
	if info.OldestUnknownAt <= 0 || now.Unix()-info.OldestUnknownAt < int64(claudeUnknownHintGrace.Seconds()) {
		return "", "", 0, false
	}
	key := teamNativeID{platform: "claude", native: native}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.claudeUnknownHints == nil {
		d.claudeUnknownHints = make(map[teamNativeID]claudeUnknownHintState)
	}
	prev := d.claudeUnknownHints[key]
	if !prev.lastSentAt.IsZero() && now.Sub(prev.lastSentAt) < claudeUnknownHintCooldown {
		return "", "", 0, false
	}
	count := 1
	if prev.headID == info.OldestID {
		if prev.count >= claudeUnknownHintMaxPerHead {
			return "", "", 0, false
		}
		count = prev.count + 1
	}
	d.claudeUnknownHints[key] = claudeUnknownHintState{headID: info.OldestID, count: count, lastSentAt: now}
	return info.OldestID, info.LatestID, info.Count, true
}

func (d *teamDispatch) wait(ctx context.Context, r team.Request) (team.Response, error) {
	who := r
	who.Op = "whoami"
	who.ChannelVersion = ""
	who.ChannelInstance = ""
	identity, err := d.s.Do(who)
	if err != nil {
		if strings.Contains(err.Error(), "authentication failed") && d.s.IsRetiredSecret(r.Platform, r.Secret) {
			return team.Response{}, errors.New("member_retired: this session has been retired")
		}
		return team.Response{}, err
	}
	waitKey := teamPresenceKey{project: identity.Project, alias: identity.Self.Alias}
	if waitKey.project != "" && waitKey.alias != "" {
		d.mu.Lock()
		delete(d.channelEOF, waitKey)
		d.mu.Unlock()
	}
	if challenge := d.takeChallengeFor(r.Platform, r.Native, r.Secret); challenge != "" {
		return team.Response{Challenge: challenge}, nil
	}
	if identity.Self.State != "READY" && identity.Self.State != "HANDOFF" {
		return team.Response{}, errors.New("team member is not READY")
	}
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	first := true
	for {
		wake := d.wakeChannel()
		nowUnix := d.now().Unix()
		lock := d.targetLock(teamNativeID{"claude", r.Native})
		lock.Lock()
		whoNow, whoErr := d.s.Do(who)
		if whoErr != nil {
			lock.Unlock()
			if strings.Contains(whoErr.Error(), "authentication failed") && d.s.IsRetiredSecret(r.Platform, r.Secret) {
				return team.Response{}, errors.New("member_retired: this session has been retired")
			}
			return team.Response{}, whoErr
		}
		if whoNow.Self.ID != identity.Self.ID || (whoNow.Self.State != "READY" && whoNow.Self.State != "HANDOFF") {
			lock.Unlock()
			return team.Response{}, errors.New("team member is not READY")
		}
		identity = whoNow
		if d.observeChannelInstance(identity.Self, r.ChannelInstance) {
			lock.Unlock()
			return team.Response{Project: identity.Project}, nil
		}
		lastHeal := d.inboundHealFor(identity.Project, identity.Self.Alias)
		sd, sdErr := d.s.ClaudeSilentDropState(identity.Project, identity.Self.ID, nowUnix, lastHeal)
		if sdErr != nil {
			lock.Unlock()
			return team.Response{}, sdErr
		}
		if sd.ExpiredInFlight > 0 {
			_ = d.s.CleanupExpired()
			sd, sdErr = d.s.ClaudeSilentDropState(identity.Project, identity.Self.ID, d.now().Unix(), lastHeal)
			if sdErr != nil {
				lock.Unlock()
				return team.Response{}, sdErr
			}
		}
		suspect := sd.ConsecutiveTimeouts >= int64(claudeSilentDropThreshold)
		d.recordChannelState(identity, r.ChannelVersion, suspect, sd.ConsecutiveTimeouts)
		allowClaim := !suspect && sd.InFlight < int64(claudeMaxInFlight)
		isHalfOpenProbe := false
		if suspect && sd.InFlight == 0 && d.canHalfOpenProbe(identity.Project, identity.Self.Alias, sd.LatestTimeoutAt, d.now().Unix()) {
			allowClaim = true
			isHalfOpenProbe = true
		}
		var response team.Response
		var nextErr error
		if allowClaim {
			next := r
			next.Op = "next"
			next.ChannelVersion = ""
			next.ChannelInstance = ""
			response, nextErr = d.s.Do(next)
			if nextErr == nil && isHalfOpenProbe && len(response.Messages) > 0 {
				d.recordHalfOpenProbe(identity.Self, d.now().Unix(), response.ID)
			}
		}
		lock.Unlock()
		if nextErr != nil {
			return team.Response{}, nextErr
		}
		if len(response.Messages) != 0 {
			return response, nil
		}
		if first {
			first = false
			if oldestID, latestID, count, ok := d.nextClaudeUnknownReminder(identity.Project, identity.Self, r.Native); ok {
				return team.Response{Project: identity.Project, UnknownID: oldestID, LatestUnknownID: latestID, UnknownCount: count}, nil
			}
		}
		select {
		case <-ctx.Done():
			if waitKey.project != "" && waitKey.alias != "" {
				d.mu.Lock()
				if d.channelEOF == nil {
					d.channelEOF = make(map[teamPresenceKey]int64)
				}
				d.channelEOF[waitKey] = d.now().UTC().Unix()
				d.mu.Unlock()
			}
			return team.Response{}, ctx.Err()
		case <-deadline.C:
			return team.Response{Project: identity.Project}, nil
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

func rotateCodexTargets(ids []string, last string) []string {
	if last == "" || len(ids) <= 1 {
		return ids
	}
	for i, id := range ids {
		if id == last {
			rotated := make([]string, 0, len(ids))
			rotated = append(rotated, ids[i+1:]...)
			rotated = append(rotated, ids[:i+1]...)
			return rotated
		}
	}
	return ids
}

func (d *teamDispatch) run(ctx context.Context) {
	type finished struct {
		native  string
		worked  bool
		backoff time.Duration
	}
	sem := make(chan struct{}, 1)
	done := make(chan finished, 1)
	active := make(map[string]bool)
	retryAfter := make(map[string]time.Time)
	lastDispatched := ""
	cleanupTicker := time.NewTicker(time.Minute)
	defer cleanupTicker.Stop()
	for ctx.Err() == nil {
		wake := d.wakeChannel()
		var nextRetry time.Time
		ids, err := d.s.QueuedCodex()
		if err == nil {
			d.heartbeat.Store(time.Now().UnixNano())
			seen := make(map[string]bool)
			for _, id := range ids {
				seen[id] = true
			}
			for _, id := range d.challengeTargets() {
				if !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
			for _, id := range d.remoteCodexTargets() {
				if !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
			now := time.Now()
			for _, nativeID := range rotateCodexTargets(ids, lastDispatched) {
				if active[nativeID] {
					continue
				}
				if until := retryAfter[nativeID]; now.Before(until) {
					if nextRetry.IsZero() || until.Before(nextRetry) {
						nextRetry = until
					}
					continue
				}
				select {
				case sem <- struct{}{}:
				default:
					continue
				}
				active[nativeID] = true
				lastDispatched = nativeID
				go func(nativeID string) {
					lock := d.targetLock(teamNativeID{"codex", nativeID})
					lock.Lock()
					worked, backoff := d.dispatchCodexWithBackoff(ctx, nativeID)
					lock.Unlock()
					select {
					case done <- finished{nativeID, worked, backoff}:
					case <-ctx.Done():
					}
					<-sem
				}(nativeID)
			}
		}
		wait := 20 * time.Second
		if !nextRetry.IsZero() {
			if rem := time.Until(nextRetry); rem < wait {
				if rem < 10*time.Millisecond {
					rem = 10 * time.Millisecond
				}
				wait = rem
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case result := <-done:
			delete(active, result.native)
			timer.Stop()
			if result.backoff > 0 {
				retryAfter[result.native] = time.Now().Add(result.backoff)
			} else {
				delete(retryAfter, result.native)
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
	worked, _ := d.dispatchCodexWithBackoff(ctx, nativeID)
	return worked
}

func (d *teamDispatch) dispatchCodexWithBackoff(ctx context.Context, nativeID string) (bool, time.Duration) {
	if d.lan != nil {
		if rpProject, ok, _ := d.remoteBinding("codex", nativeID); ok {
			return d.dispatchRemoteCodexWithBackoff(ctx, rpProject, nativeID)
		}
	}
	req, err := teamIdentity(d.home, "codex", nativeID)
	if err != nil {
		return false, 2 * time.Second
	}
	challenge := d.challengeFor("codex", nativeID, req.Secret)
	if challenge != "" {
		exe, err := d.codexExecutable(ctx)
		if err != nil || ctx.Err() != nil {
			return false, 2 * time.Second
		}
		if !d.claimCodexChallenge(req, challenge) {
			return false, 2 * time.Second
		}
		callStarted := time.Now()
		d.codexQueueMu.Lock()
		err = teamRunCodex(ctx, exe, nativeID, teamChallengePrompt("codex", challenge))
		d.codexQueueMu.Unlock()
		callMS := time.Since(callStarted).Milliseconds()
		if err != nil {
			// A failed invocation has an ambiguous outcome; never replay the one-time challenge.
			reason := "CODEX_CHALLENGE_FAILED"
			if errors.Is(err, errTeamCodexQueueTimeout) {
				reason = "CODEX_CHALLENGE_TIMEOUT"
			}
			d.recordChallengeFailure("codex", nativeID, req.Secret, reason, callMS)
			fmt.Fprintf(os.Stderr, "agentlink team delivery: challenge path=codex_queue error=%s call_ms=%d\n", reason, callMS)
			return true, 10 * time.Second
		}
		d.clearChallengeFailure("codex", nativeID)
		return true, 0
	}
	exe, err := d.codexExecutable(ctx)
	if err != nil || ctx.Err() != nil {
		return false, 2 * time.Second
	}
	next := req
	next.Op = "next"
	response, err := d.s.Do(next)
	if err != nil || len(response.Messages) == 0 {
		return false, 2 * time.Second
	}
	msg := response.Messages[0]
	agentlinkExe, _ := os.Executable()
	senderName := resolveProjectNameLookupCLI(ctx, d.home, response.Project, []string{msg.From}, nil).alias(msg.From)
	payload := formatCodexPointerNoticeWithSenderName(agentlinkExe, response.Name, msg.ID, msg.From, senderName, msg.MsgType)
	deliveryDigest := sha256Hex(payload)
	state := "UNKNOWN"
	reason := "CODEX_QUEUE_FAILED"
	anomalyKind := "DELIVERY_FAILED"
	callStarted := time.Now()
	d.codexQueueMu.Lock()
	err = teamRunCodex(ctx, exe, nativeID, payload)
	d.codexQueueMu.Unlock()
	callMS := time.Since(callStarted).Milliseconds()
	callDone := time.Now()
	backoff := time.Duration(0)
	if err == nil {
		state = "ATTEMPTED"
		reason = ""
		anomalyKind = ""
	} else {
		backoff = 10 * time.Second
		if errors.Is(err, errTeamModelResponseBlocked) {
			reason = "RESPONSE_BLOCKED"
			anomalyKind = "RESPONSE_BLOCKED"
		} else if errors.Is(err, errTeamCodexQueueTimeout) {
			reason = "CODEX_QUEUE_TIMEOUT"
			anomalyKind = "DELIVERY_TIMEOUT"
		}
	}
	result := req
	result.Op, result.Project, result.ID, result.State, result.Reason = "result", response.Project, msg.ID, state, reason
	result.DeliveryDigest, result.DeliveryFormat, result.AnomalyKind = deliveryDigest, teamDeliveryFormatPointer, anomalyKind
	result.CallMS, result.ResultAt = &callMS, 0
	recordTeamCenterResult(ctx, result, callDone.Unix(), "codex_queue", d.s.Do)
	appendTeamMailAudit(d.home, team.MailEvent{
		MessageID:      msg.ID,
		Project:        response.Project,
		From:           msg.From,
		To:             msg.To,
		Event:          state,
		FromState:      "CLAIMED",
		ToState:        state,
		AnomalyKind:    anomalyKind,
		Reason:         reason,
		DeliveryMethod: "codex_queue",
		DeliveryFormat: teamDeliveryFormatPointer,
		BodyDigest:     msg.BodyDigest,
		DeliveryDigest: deliveryDigest,
		CallMS:         &callMS,
		At:             callDone.Unix(),
	})
	return true, backoff
}

func (d *teamDispatch) dispatchRemoteCodexWithBackoff(ctx context.Context, rpProject, nativeID string) (bool, time.Duration) {
	if d.lan == nil {
		return false, 2 * time.Second
	}
	req, err := teamIdentity(d.home, "codex", nativeID)
	if err != nil {
		return false, 2 * time.Second
	}
	challenge := d.challengeFor("codex", nativeID, req.Secret)
	if challenge != "" {
		exe, err := d.codexExecutable(ctx)
		if err != nil || ctx.Err() != nil {
			return false, 2 * time.Second
		}
		if !d.claimCodexChallenge(req, challenge) {
			return false, 2 * time.Second
		}
		callStarted := time.Now()
		d.codexQueueMu.Lock()
		err = teamRunCodex(ctx, exe, nativeID, teamChallengePrompt("codex", challenge))
		d.codexQueueMu.Unlock()
		callMS := time.Since(callStarted).Milliseconds()
		if err != nil {
			reason := "CODEX_CHALLENGE_FAILED"
			if errors.Is(err, errTeamCodexQueueTimeout) {
				reason = "CODEX_CHALLENGE_TIMEOUT"
			}
			d.recordChallengeFailure("codex", nativeID, req.Secret, reason, callMS)
			fmt.Fprintf(os.Stderr, "agentlink team delivery: challenge path=codex_queue error=%s call_ms=%d\n", reason, callMS)
			return true, 10 * time.Second
		}
		d.clearChallengeFailure("codex", nativeID)
		return true, 0
	}
	exe, err := d.codexExecutable(ctx)
	if err != nil || ctx.Err() != nil {
		return false, 2 * time.Second
	}
	next := req
	next.Op = "next"
	next.Project = rpProject
	response, err := d.lan.ProxyRPC(ctx, rpProject, next)
	if err != nil {
		if isLanConnectionFailure(err) {
			return false, 5 * time.Second
		}
		return false, 2 * time.Second
	}
	if len(response.Messages) == 0 {
		d.clearRemoteCodexPending(nativeID)
		return false, 0
	}
	msg := response.Messages[0]
	agentlinkExe, _ := os.Executable()
	payload := formatCodexPointerNotice(agentlinkExe, response.Name, msg.ID, msg.From, msg.MsgType)
	deliveryDigest := sha256Hex(payload)
	state := "UNKNOWN"
	reason := "CODEX_QUEUE_FAILED"
	anomalyKind := "DELIVERY_FAILED"
	callStarted := time.Now()
	d.codexQueueMu.Lock()
	err = teamRunCodex(ctx, exe, nativeID, payload)
	d.codexQueueMu.Unlock()
	callMS := time.Since(callStarted).Milliseconds()
	callDone := time.Now()
	backoff := time.Duration(0)
	if err == nil {
		state = "ATTEMPTED"
		reason = ""
		anomalyKind = ""
	} else {
		backoff = 10 * time.Second
		if errors.Is(err, errTeamModelResponseBlocked) {
			reason = "RESPONSE_BLOCKED"
			anomalyKind = "RESPONSE_BLOCKED"
		} else if errors.Is(err, errTeamCodexQueueTimeout) {
			reason = "CODEX_QUEUE_TIMEOUT"
			anomalyKind = "DELIVERY_TIMEOUT"
		}
	}
	result := req
	result.Op, result.Project, result.ID, result.State, result.Reason = "result", response.Project, msg.ID, state, reason
	result.DeliveryDigest, result.DeliveryFormat, result.AnomalyKind = deliveryDigest, teamDeliveryFormatPointer, anomalyKind
	result.CallMS, result.ResultAt = &callMS, 0
	recordTeamCenterResult(ctx, result, callDone.Unix(), "codex_queue", func(rr team.Request) (team.Response, error) {
		rr.Project = rpProject
		return d.lan.ProxyRPC(ctx, rpProject, rr)
	})
	appendTeamMailAudit(d.home, team.MailEvent{
		MessageID:      msg.ID,
		Project:        response.Project,
		From:           msg.From,
		To:             msg.To,
		Event:          state,
		FromState:      "CLAIMED",
		ToState:        state,
		AnomalyKind:    anomalyKind,
		Reason:         reason,
		DeliveryMethod: "codex_queue",
		DeliveryFormat: teamDeliveryFormatPointer,
		BodyDigest:     msg.BodyDigest,
		DeliveryDigest: deliveryDigest,
		CallMS:         &callMS,
		At:             callDone.Unix(),
	})
	return true, backoff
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
	status := team.Request{
		Op:       "status-id",
		Project:  result.Project,
		Platform: result.Platform,
		Native:   result.Native,
		Secret:   result.Secret,
		ID:       result.ID,
	}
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
	if rpProject, ok, err := d.remoteBinding("codex", req.Native); err == nil && ok {
		if d.lan == nil || expected == "" {
			return false
		}
		who := req
		who.Op = "whoami"
		who.Project = rpProject
		identity, err := d.lan.ProxyRPC(context.Background(), rpProject, who)
		if err != nil || identity.Self.State != "PENDING" {
			return false
		}
		d.bindingMu.Lock()
		defer d.bindingMu.Unlock()
		if d.challengeFor("codex", req.Native, req.Secret) != expected {
			return false
		}
		return d.takeChallengeFor("codex", req.Native, req.Secret) == expected
	}
	d.bindingMu.Lock()
	defer d.bindingMu.Unlock()
	if expected == "" || d.challengeFor("codex", req.Native, req.Secret) != expected {
		return false
	}
	d.mu.Lock()
	createdAt := d.challenges[teamNativeID{"codex", req.Native}].createdAt
	d.mu.Unlock()
	if !createdAt.IsZero() && d.now().Sub(createdAt) > 5*time.Minute {
		d.takeChallengeFor("codex", req.Native, req.Secret)
		return false
	}
	req.Op = "whoami"
	identity, err := d.s.Do(req)
	if err != nil || identity.Self.State != "PENDING" {
		d.takeChallengeFor("codex", req.Native, req.Secret)
		return false
	}
	return d.takeChallengeFor("codex", req.Native, req.Secret) == expected
}

func desktopCodex(ctx context.Context) (string, error) {
	switch runtimeOS() {
	case "windows":
		return verifiedDesktopCodex(ctx)
	case "darwin":
		return verifiedDarwinCodex(ctx)
	default:
		return "", errors.New("desktop Codex discovery is supported on Windows and macOS only")
	}
}

var darwinCodexCandidates = defaultDarwinCodexCandidates

func defaultDarwinCodexCandidates() []string {
	var candidates []string
	candidates = append(candidates, "/Applications/Codex.app/Contents/Resources/codex")
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, "Applications", "Codex.app", "Contents", "Resources", "codex"))
	}
	candidates = append(candidates, "/opt/homebrew/bin/codex", "/usr/local/bin/codex")
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", "codex"))
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(dir) && !isUNCPath(dir) {
			candidates = append(candidates, filepath.Join(dir, "codex"))
		}
	}
	return candidates
}

func isValidDarwinCodexCandidate(path string) (string, os.FileInfo, bool) {
	if !filepath.IsAbs(path) || isUNCPath(path) {
		return "", nil, false
	}
	resolved, err := canonicalLocalPath(path)
	if err != nil || filepath.Base(resolved) != "codex" {
		return "", nil, false
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		return "", nil, false
	}
	if runtime.GOOS != "windows" && info.Mode()&0111 == 0 {
		return "", nil, false
	}
	return resolved, info, true
}

func verifiedDarwinCodex(ctx context.Context) (string, error) {
	desktopCodexCacheMu.Lock()
	defer desktopCodexCacheMu.Unlock()
	cached := desktopCodexCache
	staleValid := false
	if cached.path != "" {
		if info, err := os.Stat(cached.path); err == nil && !info.IsDir() && info.Size() == cached.size && info.ModTime().Equal(cached.modified) {
			staleValid = true
			if time.Since(cached.checked) < desktopCodexMemoryTTL {
				return cached.path, nil
			}
		}
	}
	reuseStale := func(err error) (string, error) {
		if staleValid {
			cached.checked = time.Now().Add(-desktopCodexMemoryTTL + desktopCodexStaleRetryBackoff)
			desktopCodexCache = cached
			fmt.Fprintln(os.Stderr, "agentlink team delivery: codex path revalidation failed, reusing verified binary")
			return cached.path, nil
		}
		return "", err
	}
	if cached.path == "" {
		if path, info, fresh := readCodexPathCacheState(); path != "" && filepath.Base(path) == "codex" {
			if fresh {
				desktopCodexCache = codexDiscoveryCache{path, info.Size(), info.ModTime(), time.Now()}
				return path, nil
			}
			cached = codexDiscoveryCache{path: path, size: info.Size(), modified: info.ModTime()}
			staleValid = true
		}
	}
	seen := make(map[string]struct{})
	foundFile := false
	for _, raw := range darwinCodexCandidates() {
		resolved, info, ok := isValidDarwinCodexCandidate(raw)
		if !ok {
			continue
		}
		if _, dup := seen[resolved]; dup {
			continue
		}
		seen[resolved] = struct{}{}
		foundFile = true
		if !desktopCodexPreflight(ctx, resolved) {
			continue
		}
		desktopCodexCache = codexDiscoveryCache{resolved, info.Size(), info.ModTime(), time.Now()}
		writeCodexPathCache(resolved, info)
		return resolved, nil
	}
	if foundFile {
		return reuseStale(errors.New("discovered Codex does not support the required queue options (--thread and --message)"))
	}
	return reuseStale(errors.New("Codex executable was not found in Codex.app, Homebrew, or PATH"))
}

type codexDiscoveryCache struct {
	path     string
	size     int64
	modified time.Time
	checked  time.Time
}

var desktopCodexCache codexDiscoveryCache
var desktopCodexCacheMu sync.Mutex
var desktopCodexPackageRoot = appxCodexRoot
var desktopCodexPreflight = preflightCodexQueue

const desktopCodexMemoryTTL = codexPathCacheTTL
const desktopCodexStaleRetryBackoff = time.Minute

func appxCodexRoot(ctx context.Context) (string, error) {
	command := `$p = @(Get-AppxPackage -Name OpenAI.Codex); if ($p.Count -ne 1) { exit 1 }; $p[0].InstallLocation`
	callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var out boundedOutput
	cmd := exec.CommandContext(callCtx, windowsPowerShellPath(), "-NoProfile", "-NonInteractive", "-Command", command)
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("find desktop Codex package: %w", err)
	}
	root := strings.TrimSpace(out.String())
	if root == "" || !filepath.IsAbs(root) || isUNCPath(root) {
		return "", errors.New("desktop Codex package was not found")
	}
	return canonicalLocalPath(root)
}

func verifiedDesktopCodex(ctx context.Context) (string, error) {
	desktopCodexCacheMu.Lock()
	defer desktopCodexCacheMu.Unlock()
	cached := desktopCodexCache
	staleValid := false
	if cached.path != "" {
		if info, err := os.Stat(cached.path); err == nil && !info.IsDir() && info.Size() == cached.size && info.ModTime().Equal(cached.modified) {
			staleValid = true
			if time.Since(cached.checked) < desktopCodexMemoryTTL {
				return cached.path, nil
			}
		}
	}
	reuseStale := func(err error) (string, error) {
		if staleValid {
			cached.checked = time.Now().Add(-desktopCodexMemoryTTL + desktopCodexStaleRetryBackoff)
			desktopCodexCache = cached
			fmt.Fprintln(os.Stderr, "agentlink team delivery: codex path revalidation failed, reusing verified binary")
			return cached.path, nil
		}
		return "", err
	}
	// The file cache serves cold processes only (short-lived CLI runs). Once this
	// process has held a memory entry, the in-memory revalidation contract stays.
	if cached.path == "" {
		if path, info, fresh := readCodexPathCacheState(); path != "" {
			if fresh {
				desktopCodexCache = codexDiscoveryCache{path, info.Size(), info.ModTime(), time.Now()}
				return path, nil
			}
			cached = codexDiscoveryCache{path: path, size: info.Size(), modified: info.ModTime()}
			staleValid = true
		}
	}
	root, err := desktopCodexPackageRoot(ctx)
	if err != nil {
		return reuseStale(err)
	}
	root, err = canonicalLocalPath(root)
	if err != nil {
		return reuseStale(fmt.Errorf("invalid desktop Codex package root: %w", err))
	}
	var candidates []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(dir) && !isUNCPath(dir) {
			candidates = append(candidates, filepath.Join(dir, "codex.exe"))
		}
	}
	candidates = append(candidates, filepath.Join(root, "app", "resources", "codex.exe"))
	var candidate string
	for _, path := range candidates {
		if resolved, ok := resolvePackagedCodex(root, path); ok {
			candidate = resolved
			break
		}
	}
	if candidate == "" {
		return reuseStale(errors.New("desktop Codex executable was not found inside its Appx package"))
	}
	info, err := os.Stat(candidate)
	if err != nil || info.IsDir() {
		return reuseStale(errors.New("desktop Codex executable disappeared"))
	}
	if !desktopCodexPreflight(ctx, candidate) {
		return reuseStale(errors.New("packaged Codex does not support the required queue options (--thread and --message)"))
	}
	desktopCodexCache = codexDiscoveryCache{candidate, info.Size(), info.ModTime(), time.Now()}
	writeCodexPathCache(candidate, info)
	return candidate, nil
}

const codexPathCacheName = "codex-path-cache.json"

// codexPathCacheTTL bounds how long a cross-process verified path may be reused without revalidation.
const codexPathCacheTTL = 10 * time.Minute

// codexPathCacheStaleMaxAge bounds how long an expired on-disk verified path may serve as
// a last-resort fallback when live revalidation fails transiently on a cold start.
const codexPathCacheStaleMaxAge = 24 * time.Hour

type codexPathCacheEntry struct {
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	ModUnixNano int64  `json:"mod_unix_nano"`
	CheckedUnix int64  `json:"checked_unix"`
}

// readCodexPathCache returns the cached executable and its current stat when the
// on-disk entry parses, is recent, names codex.exe, and still matches the file.
// Every cache problem reads as a miss so discovery never fails because of the cache.
func readCodexPathCache() (string, os.FileInfo) {
	path, info, fresh := readCodexPathCacheState()
	if !fresh {
		return "", nil
	}
	return path, info
}

func readCodexPathCacheState() (string, os.FileInfo, bool) {
	home, err := teamHomePath()
	if err != nil {
		return "", nil, false
	}
	data, err := os.ReadFile(filepath.Join(home, codexPathCacheName))
	if err != nil {
		return "", nil, false
	}
	var entry codexPathCacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return "", nil, false
	}
	if entry.Path == "" || !filepath.IsAbs(entry.Path) || isUNCPath(entry.Path) {
		return "", nil, false
	}
	base := filepath.Base(entry.Path)
	if !strings.EqualFold(base, "codex.exe") && !(runtimeOS() == "darwin" && base == "codex") {
		return "", nil, false
	}
	age := time.Now().Unix() - entry.CheckedUnix
	if age < 0 || age > int64(codexPathCacheStaleMaxAge/time.Second) {
		return "", nil, false
	}
	info, err := os.Stat(entry.Path)
	if err != nil || info.IsDir() {
		return "", nil, false
	}
	if info.Size() != entry.Size || info.ModTime().UnixNano() != entry.ModUnixNano {
		return "", nil, false
	}
	return entry.Path, info, age <= int64(codexPathCacheTTL/time.Second)
}

// writeCodexPathCache stores a freshly verified executable for other processes via
// a temp file plus rename. The entry holds only path and stat facts, never secrets.
// All failures are ignored; the next call simply rediscovers.
func writeCodexPathCache(path string, info os.FileInfo) {
	home, err := teamHomePath()
	if err != nil {
		return
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		return
	}
	data, err := json.Marshal(codexPathCacheEntry{path, info.Size(), info.ModTime().UnixNano(), time.Now().Unix()})
	if err != nil {
		return
	}
	target := filepath.Join(home, codexPathCacheName)
	tmp, err := os.CreateTemp(home, ".codex-path-cache-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Rename(name, target)
}

func isUNCPath(path string) bool {
	return strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, `//`)
}
func resolvePackagedCodex(root, path string) (string, bool) {
	if !lexicallyWithinPackage(root, path) {
		return "", false
	}
	resolved, err := canonicalLocalPath(path)
	if err != nil || !strings.EqualFold(filepath.Base(resolved), "codex.exe") {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		return "", false
	}
	root, err = canonicalLocalPath(root)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(root, resolved)
	return resolved, err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
func lexicallyWithinPackage(root, path string) bool {
	if !filepath.IsAbs(root) || !filepath.IsAbs(path) || isUNCPath(root) || isUNCPath(path) {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

type boundedOutput struct{ b strings.Builder }

func (w *boundedOutput) Write(p []byte) (int, error) {
	const limit = 64 << 10
	remaining := limit - w.b.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = w.b.Write(p[:remaining])
		} else {
			_, _ = w.b.Write(p)
		}
	}
	return len(p), nil
}
func (w *boundedOutput) String() string { return w.b.String() }
func preflightCodexQueue(ctx context.Context, exe string) bool {
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var out boundedOutput
	cmd := exec.CommandContext(callCtx, exe, "queue", "--help")
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdout = &out
	cmd.Stderr = &out
	if cmd.Run() != nil {
		return false
	}
	return hasQueueOption(out.String(), "--thread") && hasQueueOption(out.String(), "--message")
}
func hasQueueOption(help, option string) bool {
	for _, line := range strings.Split(help, "\n") {
		line = strings.TrimSpace(line)
		candidate := line
		if len(line) >= 5 && line[0] == '-' && line[2] == ',' && (line[3] == ' ' || line[3] == '\t') && ((line[1] >= 'a' && line[1] <= 'z') || (line[1] >= 'A' && line[1] <= 'Z') || (line[1] >= '0' && line[1] <= '9')) {
			candidate = strings.TrimLeft(line[4:], " \t")
		}
		if strings.HasPrefix(candidate, option) {
			tail := strings.TrimPrefix(candidate, option)
			if tail == "" || strings.HasPrefix(tail, " ") || strings.HasPrefix(tail, "\t") || strings.HasPrefix(tail, "=") {
				return true
			}
		}
	}
	return false
}

// runtimeOS is a variable so path discovery can be tested without invoking PowerShell.
var runtimeOS = func() string { return runtime.GOOS }

func teamChallengePrompt(platform, challenge string) string {
	exe, err := os.Executable()
	if err != nil {
		return "agentlink team verify --challenge " + challenge
	}
	if (platform == "codex" || platform == "antigravity") && runtime.GOOS == "windows" {
		return "& '" + strings.ReplaceAll(exe, "'", "''") + "' team verify --challenge " + challenge
	}
	return shellQuote(filepath.ToSlash(exe)) + " team verify --challenge " + challenge
}

func teamChannelMessagePrompt(messageID string) (string, error) {
	return teamChannelMessagePromptForMessage("", team.Message{ID: messageID})
}

func teamChannelMessagePromptForMessage(project string, msg team.Message) (string, error) {
	if !teamRefPattern.MatchString(msg.ID) {
		return "", errors.New("invalid team channel message ID")
	}
	id := strings.ToLower(msg.ID)
	var b strings.Builder
	b.WriteString("[AgentLink 收件事件]\n")
	b.WriteString("ID: " + id + "\n")
	from := strings.TrimPrefix(strings.TrimSpace(msg.From), "@")
	if from != "" && teamChannelAliasPattern.MatchString(from) {
		if sn := cleanNoticeSessionName(msg.FromSessionName); sn != "" {
			b.WriteString("From: @" + from + "（" + sn + "）\n")
		} else {
			b.WriteString("From: @" + from + "\n")
		}
	}
	proj := strings.ToLower(strings.TrimSpace(project))
	if proj != "" && uuidPattern.MatchString(proj) {
		b.WriteString("Project: " + proj + "\n")
	}
	msgType := strings.ToLower(strings.TrimSpace(msg.MsgType))
	if msgType != "" && teamChannelAllowedMsgType(msgType) {
		b.WriteString("Type: " + msgType + "\n")
	}
	fmt.Fprintf(&b, "说明：收到发往本会话的跨 Agent 消息。请调用 agentlink MCP 只读工具 inbox(id=\"%s\") 读取正文并核验 recipient_checked，确认来源与职责后再调用 ack(id=\"%s\")（完成或保存后调用 consume(id=\"%s\")）；若当前会话未加载 MCP 工具，可用原 CLI `team inbox --id %s` 兜底。", id, id, id, id)
	return b.String(), nil
}

func teamChannelUnknownReminderPrompt(oldestID, latestID string, count int64) (string, error) {
	if count <= 0 || !teamRefPattern.MatchString(oldestID) {
		return "", errors.New("invalid team channel unknown reminder ID")
	}
	if latestID != "" && !teamRefPattern.MatchString(latestID) {
		return "", errors.New("invalid team channel unknown latest ID")
	}
	oldest := strings.ToLower(oldestID)
	latest := strings.ToLower(latestID)
	var b strings.Builder
	b.WriteString("[AgentLink 未签收状态提醒]\n")
	fmt.Fprintf(&b, "Pending-Count: %d\n", count)
	b.WriteString("Oldest-ID: " + oldest + "\n")
	if latest != "" && latest != oldest {
		b.WriteString("Latest-ID: " + latest + "\n")
	}
	fmt.Fprintf(&b, "说明：本会话近 24 小时有未完成签收（ACK_TIMEOUT）的跨 Agent 来信。空闲时请调用只读 MCP 工具 recover_list(state=\"UNKNOWN\") 或 inbox(id=\"%s\") 核对（均为只读查询，不修改共享状态）；勿要求发件人重发，已处理项无需重复执行。", oldest)
	return b.String(), nil
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

type teamChannelRPC struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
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
	ensureClaudeChannelMCPPermissions(home, *session)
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
				err := writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{"listChanged": false}, "experimental": map[string]any{"claude/channel": map[string]any{}}}, "serverInfo": map[string]string{"name": "agentlink-team-channel", "version": "0.2.0"}}})
				writeMu.Unlock()
				if err != nil {
					return err
				}
			case "notifications/initialized":
				if !pollStarted {
					pollStarted = true
					go func() {
						c.pollTeamChannel(ctx, home, "claude", *session, &writeMu)
						cancel()
					}()
				}
			case "ping", "tools/list":
				if len(req.ID) != 0 {
					result := any(map[string]any{})
					if req.Method == "tools/list" {
						result = map[string]any{"tools": teamChannelMCPTools()}
					}
					writeMu.Lock()
					err := writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
					writeMu.Unlock()
					if err != nil {
						return err
					}
				}
			case "tools/call":
				if len(req.ID) != 0 {
					go c.handleTeamChannelToolCall(ctx, cancel, home, *session, req, &writeMu)
				}
			default:
				if len(req.ID) != 0 {
					writeMu.Lock()
					err := writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "Method not found"}})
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
	channelInstance, _ := randomToken()
	resumeAttempted := false
	if identity, err := teamIdentity(home, "claude", native); err == nil {
		if err := resumePendingClaude(ctx, home, identity); err != nil {
			c.reportClaudeResumeFailure()
		} else {
			resumeAttempted = true
		}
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
			} else {
				resumeAttempted = true
			}
		}
		req := identity
		req.Op = "wait"
		req.ChannelVersion = teamChannelVersion
		req.ChannelInstance = channelInstance
		response, err := teamCallCLI(ctx, home, req)
		if err != nil {
			if strings.Contains(err.Error(), "member_retired") {
				_, _ = fmt.Fprintln(c.stderr, "agentlink team channel: this session has been retired; stopping channel polling.")
				return
			}
			if pauseTeam(ctx, time.Second) != nil {
				return
			}
			continue
		}
		if response.Challenge != "" {
			writeMu.Lock()
			writeErr := writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "method": "notifications/claude/channel", "params": map[string]string{"content": teamChallengePrompt("claude", response.Challenge)}})
			writeMu.Unlock()
			if writeErr != nil {
				return
			}
			continue
		}
		if len(response.Messages) == 0 {
			if response.UnknownCount > 0 && teamRefPattern.MatchString(response.UnknownID) {
				if reminder, remErr := teamChannelUnknownReminderPrompt(response.UnknownID, response.LatestUnknownID, response.UnknownCount); remErr == nil {
					writeMu.Lock()
					writeErr := writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "method": "notifications/claude/channel", "params": map[string]string{"content": reminder}})
					writeMu.Unlock()
					if writeErr != nil {
						return
					}
					appendTeamMailAudit(home, team.MailEvent{
						MessageID:      response.UnknownID,
						Project:        response.Project,
						Event:          "UNKNOWN_REMINDER",
						FromState:      "UNKNOWN",
						ToState:        "UNKNOWN",
						AnomalyKind:    "ACK_TIMEOUT",
						DeliveryMethod: "claude_channel",
						DeliveryFormat: teamDeliveryFormatPointer,
						Note:           fmt.Sprintf("count=%d latest=%s", response.UnknownCount, response.LatestUnknownID),
						At:             time.Now().Unix(),
					})
				}
			}
			continue
		}
		msg := response.Messages[0]
		state := "UNKNOWN"
		if sn := resolveProjectNameLookupCLI(ctx, home, response.Project, []string{msg.From}, nil).alias(msg.From); sn != "" {
			msg.FromSessionName = sn
		}
		prompt, promptErr := teamChannelMessagePromptForMessage(response.Project, msg)
		var writeErr error
		var callMS *int64
		var callDone time.Time
		if promptErr == nil {
			writeMu.Lock()
			callStarted := time.Now()
			writeErr = writeTeamRPC(c.stdout, map[string]any{"jsonrpc": "2.0", "method": "notifications/claude/channel", "params": map[string]string{"content": prompt}})
			measured := time.Since(callStarted).Milliseconds()
			callDone = time.Now()
			writeMu.Unlock()
			callMS = &measured
			if writeErr == nil {
				state = "ATTEMPTED"
			}
		}
		result := identity
		result.Op, result.Project, result.ID, result.State = "result", response.Project, msg.ID, state
		result.DeliveryFormat = teamDeliveryFormatPointer
		if promptErr == nil {
			result.DeliveryDigest = sha256Hex(prompt)
		}
		if state == "UNKNOWN" {
			result.Reason = "CLAUDE_CHANNEL_FAILED"
			result.AnomalyKind = "DELIVERY_FAILED"
		}
		if callDone.IsZero() {
			callDone = time.Now()
		}
		result.CallMS, result.ResultAt = callMS, 0
		reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
		recordTeamCenterResult(reportCtx, result, callDone.Unix(), "claude_channel", func(r team.Request) (team.Response, error) { return teamCallCLI(reportCtx, home, r) })
		reportCancel()
		appendTeamMailAudit(home, team.MailEvent{
			MessageID:      msg.ID,
			Project:        response.Project,
			From:           msg.From,
			To:             msg.To,
			Event:          state,
			FromState:      "CLAIMED",
			ToState:        state,
			AnomalyKind:    result.AnomalyKind,
			Reason:         result.Reason,
			DeliveryMethod: "claude_channel",
			DeliveryFormat: teamDeliveryFormatPointer,
			BodyDigest:     msg.BodyDigest,
			DeliveryDigest: result.DeliveryDigest,
			CallMS:         callMS,
			At:             callDone.Unix(),
		})
		if writeErr != nil {
			return
		}
		if promptErr != nil {
			if pauseTeam(ctx, time.Second) != nil {
				return
			}
			continue
		}
	}
}

func resumePendingClaude(ctx context.Context, home string, identity team.Request) error {
	whoami := identity
	whoami.Op = "whoami"
	whoami.ChannelVersion = teamChannelVersion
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
