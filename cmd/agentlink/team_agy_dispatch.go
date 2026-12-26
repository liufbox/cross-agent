package main

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlink/internal/team"
)

const agySidecarKey = "agy-sidecar.key"
const agyBackgroundStopReason = "ROOT_BACKGROUND_STOP"
const agyHintCapability = "HINT_V1"
const agySidecarLeaseTTL = 35 * time.Second
const agyIdleTTL = 24 * time.Hour
const agyBusyTTL = 15 * time.Minute
const agyIdleStateFile = "agy-idle-state.json"
const agyColdStartHintDelay = 60 * time.Second
const agyColdStartHintCooldown = 30 * time.Minute
const agyColdStartMaxHints = 2
const agyBusyNoticeCooldown = 180 * time.Second
const agyIdleUnknownHintDelay = 60 * time.Second
const agyIdleUnknownHintCooldown = 30 * time.Minute
const agyIdleUnknownHintMax = 2

type agyPersistedState struct {
	MemberID string `json:"member_id"`
	State    string `json:"state"`
	EventAt  int64  `json:"event_at"`
	IdleAt   int64  `json:"idle_at,omitempty"`
}

func agyBusyNotifyEnvDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AGENTLINK_AGY_BUSY_NOTIFY"))) {
	case "0", "false", "off":
		return true
	default:
		return false
	}
}

func (d *teamDispatch) agyBusyNotifyEnabled(e *agyEndpoint) bool {
	if e != nil && e.busyNotifyExplicit {
		return !e.busyNotifyOff
	}
	return !agyBusyNotifyEnvDisabled()
}

// checkAGYSidecarLocked enforces single-active-sidecar fencing while staying
// compatible with legacy sidecars that omit SidecarID when no newer instance
// holds the lease. The caller holds d.bindingMu.
func (d *teamDispatch) checkAGYSidecarLocked(r team.Request, now time.Time) error {
	if r.SidecarID != "" && d.agyEvictedSidecars != nil {
		if evictedAt, ok := d.agyEvictedSidecars[r.SidecarID]; ok && now.Sub(evictedAt) < 2*time.Minute {
			return errors.New("superseded Sidecar instance")
		}
	}
	active := !d.agySidecarSeen.IsZero() && now.Sub(d.agySidecarSeen) <= agySidecarLeaseTTL
	if r.SidecarID != "" {
		if !active || r.SidecarID == d.agySidecarID || r.SidecarStarted > d.agySidecarStarted {
			if r.SidecarID != d.agySidecarID {
				d.agySidecarFails = 0
			}
			d.agySidecarID = r.SidecarID
			d.agySidecarStarted = r.SidecarStarted
			d.agySidecarSeen = now
			return nil
		}
		return errors.New("superseded Sidecar instance")
	}
	if active && d.agySidecarID != "" {
		return errors.New("superseded Sidecar instance")
	}
	return nil
}

func (d *teamDispatch) saveAGYIdleStateLocked() {
	if d.home == "" {
		return
	}
	states := make(map[string]agyPersistedState, len(d.agy))
	for native, e := range d.agy {
		if e == nil || e.member.ID == "" || e.member.State != "READY" {
			continue
		}
		switch {
		case !e.idleAt.IsZero():
			states[native] = agyPersistedState{
				MemberID: e.member.ID,
				State:    "IDLE",
				EventAt:  e.eventAt,
				IdleAt:   e.idleAt.UnixNano(),
			}
		case e.busy:
			states[native] = agyPersistedState{
				MemberID: e.member.ID,
				State:    "BUSY",
				EventAt:  e.eventAt,
			}
		}
	}
	data, err := json.Marshal(states)
	if err != nil {
		return
	}
	target := filepath.Join(d.home, agyIdleStateFile)
	tmp, err := os.CreateTemp(d.home, ".agy-idle-state-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Chmod(tmpPath, 0600)
	if err := os.Rename(tmpPath, target); err != nil {
		return
	}
	cleanup = false
}

func (d *teamDispatch) loadAGYIdleState() {
	if d.home == "" || d.s == nil {
		return
	}
	path := filepath.Join(d.home, agyIdleStateFile)
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 || len(data) > 1<<20 {
		return
	}
	var states map[string]agyPersistedState
	if err := json.Unmarshal(data, &states); err != nil || len(states) == 0 {
		return
	}
	ready, err := d.s.ReadyAGYMembers()
	if err != nil {
		return
	}
	byNative := make(map[string]team.Member, len(ready))
	for _, m := range ready {
		byNative[strings.ToLower(m.Native)] = m
	}
	now := time.Now()
	nowNano := now.UnixNano()
	d.bindingMu.Lock()
	defer d.bindingMu.Unlock()
	defer d.syncAGYPresenceLocked()
	for native, rec := range states {
		key := strings.ToLower(native)
		m, ok := byNative[key]
		if !ok || m.ID != rec.MemberID {
			continue
		}
		ev := rec.EventAt
		if ev > nowNano {
			continue
		}
		switch rec.State {
		case "IDLE":
			if rec.IdleAt <= 0 {
				continue
			}
			idleAt := time.Unix(0, rec.IdleAt)
			if idleAt.After(now) || now.Sub(idleAt) > agyIdleTTL {
				continue
			}
			d.agy[key] = &agyEndpoint{
				member:  m,
				eventAt: ev,
				idleAt:  idleAt,
			}
		case "BUSY":
			if ev <= 0 || now.Sub(time.Unix(0, ev)) >= agyBusyTTL {
				continue
			}
			d.agy[key] = &agyEndpoint{
				member:  m,
				eventAt: ev,
				busy:    true,
			}
		}
	}
}

// bindingMu serializes registration, lifecycle signals and dispatch grants.
// The lock is never held while polling or invoking the desktop app.
type agyEndpoint struct {
	member             team.Member
	eventAt            int64
	busy               bool
	idleAt             time.Time
	challengeDue       bool
	verifyNowUntil     time.Time
	fastInvalid        bool
	flight             *agyFlight
	busyNotifyExplicit bool
	busyNotifyOff      bool
	busyNoticeID       string
	busyNoticeAt       time.Time
	busyPullID         string
	coldStartHintID    string
	coldStartHintAt    time.Time
	coldStartHintCount int
	idleUnknownHintID  string
	idleUnknownHintAt  time.Time
	idleUnknownHintNum int
	rootPre            bool
	backgroundStop     bool
	hint               *agyHint
	schedule           *agySchedule
}
type agyHint struct {
	id, attempt string
	eventAt     int64
	deadline    time.Time
	started     bool
	coldStart   bool
	idleUnknown bool
}

func (e *agyEndpoint) invalidateBackground() {
	e.rootPre = false
	e.backgroundStop = false
	if e.hint != nil && !e.hint.started {
		e.hint = nil
	}
}

func (e *agyEndpoint) busyNoticeActive(id string, now time.Time) bool {
	if e == nil || e.busyNoticeID != id {
		return false
	}
	if e.busyNoticeAt.IsZero() {
		return true
	}
	return now.Sub(e.busyNoticeAt) < agyBusyNoticeCooldown
}

func (e *agyEndpoint) coldStartHintEligible(id string, now time.Time) bool {
	if e == nil || id == "" {
		return true
	}
	if e.coldStartHintID != id {
		return true
	}
	if e.coldStartHintCount >= agyColdStartMaxHints {
		return false
	}
	return now.Sub(e.coldStartHintAt) >= agyColdStartHintCooldown
}

func (e *agyEndpoint) idleUnknownHintEligible(id string, now time.Time) bool {
	if e == nil || id == "" {
		return false
	}
	if e.idleUnknownHintID != id {
		return true
	}
	if e.idleUnknownHintNum >= agyIdleUnknownHintMax {
		return false
	}
	return now.Sub(e.idleUnknownHintAt) >= agyIdleUnknownHintCooldown
}

type agySchedule struct {
	id      string
	expires time.Time
	checks  int
}
type agyFlight struct {
	id, attempt      string
	sidecarID        string
	eventAt          int64
	deadline         time.Time
	control, started bool
	remote           bool
	fast             bool
	fastDeadline     time.Time
}

type agyPresenceEntry struct {
	project        string
	alias          string
	eventAt        int64
	idleAt         time.Time
	busy           bool
	flightDeadline time.Time
}

type agyPresenceSnapshot struct {
	poll    time.Time
	entries []agyPresenceEntry
}

// syncAGYPresenceLocked publishes an immutable snapshot for lock-free reads.
// The caller holds d.bindingMu.
func (d *teamDispatch) syncAGYPresenceLocked() {
	snap := &agyPresenceSnapshot{poll: d.agyPoll}
	if len(d.agy) > 0 {
		snap.entries = make([]agyPresenceEntry, 0, len(d.agy))
		for _, e := range d.agy {
			if e == nil {
				continue
			}
			entry := agyPresenceEntry{
				project: e.member.Project,
				alias:   e.member.Alias,
				eventAt: e.eventAt,
				idleAt:  e.idleAt,
				busy:    e.busy,
			}
			if e.flight != nil {
				entry.flightDeadline = e.flight.deadline
			}
			snap.entries = append(snap.entries, entry)
		}
	}
	d.agyPresenceSnap.Store(snap)
}

// agyEnsureMember registers an already-READY Antigravity member after a service
// restart without fabricating either IDLE or a 15-minute BUSY blackout.
func (d *teamDispatch) agyEnsureMember(native string, m team.Member) {
	if d.agy[native] == nil {
		d.agy[native] = &agyEndpoint{member: m}
		d.syncAGYPresenceLocked()
	}
}

func (d *teamDispatch) agyJoined(native string, m team.Member) {
	e := d.agy[native]
	if e == nil || e.member.ID != m.ID {
		e = &agyEndpoint{}
		d.agy[native] = e
	} else if e.flight != nil && e.flight.fast && !e.flight.started {
		e.flight = nil
	}
	e.member = m
	e.challengeDue = m.State == "PENDING"
	e.fastInvalid = false
	e.verifyNowUntil = time.Time{}
	e.busy = true
	e.idleAt = time.Time{}
	e.busyNotifyExplicit = false
	e.busyNotifyOff = false
	e.busyNoticeID = ""
	e.busyNoticeAt = time.Time{}
	e.busyPullID = ""
	e.coldStartHintID = ""
	e.coldStartHintAt = time.Time{}
	e.coldStartHintCount = 0
	e.idleUnknownHintID = ""
	e.idleUnknownHintAt = time.Time{}
	e.idleUnknownHintNum = 0
	e.rootPre = false
	e.backgroundStop = false
	e.hint = nil
	e.schedule = nil
	e.eventAt = time.Now().UnixNano()
	d.syncAGYPresenceLocked()
	d.saveAGYIdleStateLocked()
}

func (d *teamDispatch) agyVerified(native string, m team.Member) {
	if e := d.agy[native]; e != nil && e.member.ID == m.ID {
		e.member = m
		e.challengeDue = false
		e.idleAt = time.Time{}
		e.invalidateBackground()
		e.eventAt = time.Now().UnixNano()
		e.verifyNowUntil = time.Time{}
		d.syncAGYPresenceLocked()
		d.saveAGYIdleStateLocked()
	}
}
func (d *teamDispatch) agyActivity(ctx context.Context, r team.Request) (team.Response, error) {
	if rp, isRemote, err := d.remoteProjectForRequest(ctx, r); err == nil && isRemote {
		if d.lan == nil {
			return team.Response{}, errors.New("LAN manager is not initialized")
		}
		return d.agyActivityRemote(ctx, rp.Project, r)
	}
	d.bindingMu.Lock()
	defer d.bindingMu.Unlock()
	defer d.syncAGYPresenceLocked()
	m, err := d.s.AGYMember(r)
	if err != nil {
		return team.Response{}, err
	}
	e := d.agy[r.Native]
	if e == nil || e.member.ID != m.ID {
		e = &agyEndpoint{member: m}
		d.agy[r.Native] = e
	}
	now := time.Now()
	if r.EventAt <= e.eventAt || r.EventAt > now.UnixNano() || now.Sub(time.Unix(0, r.EventAt)) > 30*time.Second {
		// A stale signal must never re-establish idle after another activity.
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
		e.coldStartHintID = ""
		e.coldStartHintAt = time.Time{}
		e.coldStartHintCount = 0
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
	out := team.Response{State: "RECORDED"}
	if r.State != "BUSY" || !r.BusyNotify || m.State != "READY" || !d.agyBusyNotifyEnabled(e) ||
		(e.flight != nil && now.Before(e.flight.deadline)) {
		return out, nil
	}
	queryCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	id, state, queryErr := d.s.AGYQueueHead(queryCtx, e.member.ID)
	cancel()
	if queryErr != nil || id == "" || (state != "QUEUED" && state != "UNKNOWN") || e.busyNoticeActive(id, now) {
		return out, nil
	}
	guard, acquired, guardErr := tryAGYClaimGuard(d.home, r.Native)
	if guardErr != nil || !acquired {
		return out, nil
	}
	defer guard.close()
	hintGuard, hintAcquired, hintErr := tryAGYHintGuard(d.home, r.Native)
	if hintErr != nil || !hintAcquired {
		return out, nil
	}
	hintGuard.close()
	countCtx, countCancel := context.WithTimeout(ctx, 250*time.Millisecond)
	qCount, _ := d.s.AGYQueuedCount(countCtx, e.member.ID)
	countCancel()
	if state == "UNKNOWN" {
		if qCount <= 0 {
			return out, nil
		}
		e.busyNoticeID, e.busyNoticeAt = id, now
		out.UnknownID = id
		out.QueuedRemaining = qCount
		return out, nil
	}
	e.busyNoticeID, e.busyNoticeAt, e.busyPullID = id, now, id
	out.BusyNoticeID = id
	out.QueuedRemaining = qCount
	return out, nil
}

func (e *agyEndpoint) idle(now time.Time) bool {
	return !e.idleAt.IsZero() && !now.Before(e.idleAt) && now.Sub(e.idleAt) <= agyIdleTTL
}
func (e *agyEndpoint) activeBusy(now time.Time) bool {
	return e != nil && e.busy && e.eventAt > 0 && now.Sub(time.Unix(0, e.eventAt)) < agyBusyTTL
}
func (e *agyEndpoint) activeBackgroundStop(now time.Time) bool {
	return e != nil && e.backgroundStop && e.eventAt > 0 && now.Sub(time.Unix(0, e.eventAt)) <= agyBusyTTL
}
func (d *teamDispatch) agyPresence(out *team.Response) {
	snap := d.agyPresenceSnap.Load()
	if snap == nil {
		return
	}
	now := time.Now()
	if !snap.poll.IsZero() && now.Sub(snap.poll) <= 60*time.Second {
		out.Presence = append(out.Presence, team.Presence{AGYState: "SIDECAR", LastChannel: snap.poll.Unix()})
	}
	for _, e := range snap.entries {
		p := team.Presence{Project: e.project, Alias: e.alias, AGYState: "UNKNOWN"}
		switch {
		case !e.flightDeadline.IsZero() && now.Before(e.flightDeadline):
			p.AGYState = "DELIVERING"
		case !e.idleAt.IsZero() && !now.Before(e.idleAt) && now.Sub(e.idleAt) <= agyIdleTTL:
			p.AGYState = "IDLE"
		case e.busy && e.eventAt > 0 && now.Sub(time.Unix(0, e.eventAt)) < agyBusyTTL:
			p.AGYState = "BUSY"
		}
		found := false
		for i, x := range out.Presence {
			if x.Project == p.Project && x.Alias == p.Alias {
				p.LastContact = x.LastContact
				out.Presence[i] = p
				found = true
				break
			}
		}
		if !found {
			out.Presence = append(out.Presence, p)
		}
	}
}

func (d *teamDispatch) agyClaim() (team.Response, error) {
	return d.agyClaimWithHints(false)
}

func (d *teamDispatch) agyClaimWithHints(allowHints bool) (team.Response, error) {
	return d.agyClaimForSidecar(allowHints, "")
}

func (d *teamDispatch) agyClaimForSidecar(allowHints bool, sidecarID string) (team.Response, error) {
	d.bindingMu.Lock()
	defer d.syncAGYPresenceLocked()
	now := time.Now()
	d.agyPoll = now
	var firstErr error
	for native, e := range d.agy {
		isRemote := d.isRemoteMemberLocally("antigravity", native)
		if isRemote && (d.lan == nil || e.member.State != "PENDING" || !e.challengeDue) {
			continue
		}
		if e.flight != nil {
			if now.Before(e.flight.deadline) {
				continue
			}
			// The worker disappeared. Never re-dispatch its previous notification.
			e.flight = nil
		}
		fast := e.member.State == "PENDING" && !e.verifyNowUntil.IsZero() && now.Before(e.verifyNowUntil) && !e.fastInvalid
		if !e.idle(now) && !fast {
			continue
		}
		if e.member.State == "PENDING" && !e.challengeDue {
			continue
		}
		// Probe only recipients that could be claimed. A persistent call in
		// another Team process must not be followed by a second queue claim.
		probe, acquired, probeErr := tryAGYClaimGuard(d.home, native)
		if probeErr != nil {
			if firstErr == nil {
				firstErr = probeErr
			}
			continue
		}
		if !acquired {
			continue
		}
		hintProbe, hintAcquired, hintErr := tryAGYHintGuard(d.home, native)
		if hintErr == nil && hintAcquired {
			hintProbe.close()
		}
		probe.close()
		if hintErr != nil || !hintAcquired {
			continue
		}
		token, err := randomToken()
		if err != nil {
			d.bindingMu.Unlock()
			return team.Response{}, err
		}
		f := &agyFlight{attempt: token, sidecarID: sidecarID, control: e.challengeDue, eventAt: e.eventAt, deadline: now.Add(120 * time.Second), fast: fast, fastDeadline: e.verifyNowUntil}
		if f.control && isRemote {
			f.remote = true
			proj, memberID := e.member.Project, e.member.ID
			e.flight = f
			e.challengeDue = false
			if fast {
				e.verifyNowUntil = time.Time{}
			}
			d.bindingMu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), lanRPCTimeout)
			pointer, beginErr := d.lan.BeginRemoteAGYChallenge(ctx, proj, memberID)
			cancel()
			d.bindingMu.Lock()
			if beginErr != nil || pointer == "" {
				if e.flight == f {
					e.flight = nil
					if e.member.State == "PENDING" {
						e.challengeDue = true
					}
				}
				if beginErr == nil {
					beginErr = errors.New("center returned empty Antigravity challenge pointer")
				}
				d.bindingMu.Unlock()
				return team.Response{}, beginErr
			}
			if e.flight != f {
				continue
			}
			f.id = pointer
			if e.busyPullID == f.id {
				e.busyPullID = ""
			}
			d.bindingMu.Unlock()
			return team.Response{State: "CLAIMED", ID: f.id, Attempt: token, Peer: native}, nil
		}
		if f.control {
			f.id, err = d.s.BeginAGYChallenge(e.member.ID)
		} else {
			f.id, err = d.s.ClaimAGY(e.member.ID, token)
		}
		if err != nil {
			// A stale binding must not prevent a different recipient from being served.
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if f.id == "" {
			continue
		}
		e.flight = f
		if e.busyPullID == f.id {
			e.busyPullID = ""
		}
		e.challengeDue = false
		if fast {
			e.verifyNowUntil = time.Time{}
		}
		d.bindingMu.Unlock()
		return team.Response{State: "CLAIMED", ID: f.id, Attempt: token, Peer: native}, nil
	}
	defer d.bindingMu.Unlock()
	if !allowHints {
		return team.Response{}, firstErr
	}
	for native, e := range d.agy {
		if d.isRemoteMemberLocally("antigravity", native) {
			continue
		}
		if e.hint != nil {
			if !e.hint.started && now.Before(e.hint.deadline) {
				continue
			}
			e.hint = nil
		}
		if !e.activeBackgroundStop(now) || !d.agyBusyNotifyEnabled(e) || e.member.State != "READY" ||
			(e.flight != nil && now.Before(e.flight.deadline)) {
			continue
		}
		probe, acquired, err := tryAGYClaimGuard(d.home, native)
		if err != nil || !acquired {
			continue
		}
		hintProbe, hintAcquired, hintErr := tryAGYHintGuard(d.home, native)
		if hintErr == nil && hintAcquired {
			hintProbe.close()
		}
		probe.close()
		if hintErr != nil || !hintAcquired {
			continue
		}
		queryCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		id, state, queryErr := d.s.AGYQueueHead(queryCtx, e.member.ID)
		cancel()
		if queryErr != nil || id == "" || state != "QUEUED" || e.busyNoticeActive(id, now) {
			continue
		}
		token, err := randomToken()
		if err != nil {
			return team.Response{}, err
		}
		e.hint = &agyHint{id: id, attempt: token, eventAt: e.eventAt, deadline: now.Add(120 * time.Second)}
		return team.Response{State: "HINT", ID: id, Attempt: token, Peer: native}, nil
	}
	// Cold-start fallback: if a READY Antigravity member has no lifecycle event
	// since service start (or restart) and its queue head has waited >= 60s,
	// emit one bounded HINT pointer without fabricating IDLE state.
	readyMembers, readyErr := d.s.ReadyAGYMembers()
	if readyErr == nil {
		for _, m := range readyMembers {
			native := strings.ToLower(m.Native)
			e := d.agy[native]
			if e != nil && e.member.ID != m.ID {
				continue
			}
			if e != nil {
				if e.hint != nil {
					if !e.hint.started && now.Before(e.hint.deadline) {
						continue
					}
					e.hint = nil
				}
				if e.idle(now) || e.activeBusy(now) || e.activeBackgroundStop(now) ||
					(e.flight != nil && now.Before(e.flight.deadline)) {
					continue
				}
			}
			if !d.agyBusyNotifyEnabled(e) {
				continue
			}
			queryCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			id, state, createdAt, queryErr := d.s.AGYQueueHeadWithAge(queryCtx, m.ID)
			cancel()
			if queryErr != nil || id == "" || state != "QUEUED" || createdAt <= 0 ||
				now.Unix()-createdAt < int64(agyColdStartHintDelay.Seconds()) ||
				e.busyNoticeActive(id, now) || !e.coldStartHintEligible(id, now) {
				continue
			}
			probe, acquired, err := tryAGYClaimGuard(d.home, native)
			if err != nil || !acquired {
				continue
			}
			hintProbe, hintAcquired, hintErr := tryAGYHintGuard(d.home, native)
			if hintErr == nil && hintAcquired {
				hintProbe.close()
			}
			probe.close()
			if hintErr != nil || !hintAcquired {
				continue
			}
			token, err := randomToken()
			if err != nil {
				return team.Response{}, err
			}
			if e == nil {
				e = &agyEndpoint{member: m}
				d.agy[native] = e
			}
			e.hint = &agyHint{id: id, attempt: token, eventAt: e.eventAt, deadline: now.Add(120 * time.Second), coldStart: true}
			return team.Response{State: "HINT", ID: id, Attempt: token, Peer: native}, nil
		}
	}
	// IDLE/cold-start UNKNOWN head recovery: when a READY Antigravity member
	// (including one absent from d.agy after a service restart) has an UNKNOWN
	// queue head blocking >=1 QUEUED message behind it, emit a strictly bounded
	// pointer HINT (60s grace after unknown_at, 30m cooldown, max 2 per head ID)
	// without skipping ordering or changing message state.
	if readyErr == nil {
		for _, m := range readyMembers {
			native := strings.ToLower(m.Native)
			if d.isRemoteMemberLocally("antigravity", native) {
				continue
			}
			e := d.agy[native]
			if e != nil && e.member.ID != m.ID {
				continue
			}
			if e != nil {
				if e.member.State != "READY" || (e.flight != nil && now.Before(e.flight.deadline)) {
					continue
				}
				if !e.idle(now) && (e.activeBusy(now) || e.activeBackgroundStop(now)) {
					continue
				}
				if e.hint != nil {
					if !e.hint.started && now.Before(e.hint.deadline) {
						continue
					}
					e.hint = nil
				}
			}
			if !d.agyBusyNotifyEnabled(e) {
				continue
			}
			queryCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			id, unknownAt, hasQueued, queryErr := d.s.AGYUnknownHeadInfo(queryCtx, m.ID)
			cancel()
			if queryErr != nil || id == "" || !hasQueued || (e != nil && (!e.idleUnknownHintEligible(id, now) || e.busyNoticeActive(id, now))) {
				continue
			}
			if unknownAt > 0 && now.Unix()-unknownAt < int64(agyIdleUnknownHintDelay.Seconds()) {
				continue
			}
			probe, acquired, err := tryAGYClaimGuard(d.home, native)
			if err != nil || !acquired {
				continue
			}
			hintProbe, hintAcquired, hintErr := tryAGYHintGuard(d.home, native)
			if hintErr == nil && hintAcquired {
				hintProbe.close()
			}
			probe.close()
			if hintErr != nil || !hintAcquired {
				continue
			}
			token, err := randomToken()
			if err != nil {
				return team.Response{}, err
			}
			if e == nil {
				e = &agyEndpoint{member: m}
				d.agy[native] = e
			}
			e.hint = &agyHint{id: id, attempt: token, eventAt: e.eventAt, deadline: now.Add(120 * time.Second), idleUnknown: true}
			return team.Response{State: "HINT", ID: id, UnknownID: id, Attempt: token, Peer: native}, nil
		}
	}
	return team.Response{}, firstErr
}

func (d *teamDispatch) agyTransport(ctx context.Context, r team.Request) (team.Response, error) {
	var key teamCredential
	if err := readLimitedJSONFile(filepath.Join(d.home, agySidecarKey), &key, true); err != nil || key.Secret == "" || !hmac.Equal([]byte(key.Secret), []byte(r.Secret)) {
		return team.Response{}, errors.New("unauthorized Sidecar")
	}
	if r.Op == "agy-wait" {
		deadline := time.NewTimer(20 * time.Second)
		defer deadline.Stop()
		for {
			d.bindingMu.Lock()
			fenceErr := d.checkAGYSidecarLocked(r, time.Now())
			d.bindingMu.Unlock()
			if fenceErr != nil {
				return team.Response{}, fenceErr
			}
			wake := d.wakeChannel()
			out, err := d.agyClaimForSidecar(r.State == agyHintCapability, r.SidecarID)
			if err != nil || out.ID != "" {
				return out, err
			}
			select {
			case <-ctx.Done():
				return team.Response{}, ctx.Err()
			case <-deadline.C:
				return team.Response{}, nil
			case <-wake:
			}
		}
	}
	if r.Op == "agy-hint-check" {
		return d.agyHintCheck(ctx, r)
	}
	d.bindingMu.Lock()
	defer d.bindingMu.Unlock()
	defer d.syncAGYPresenceLocked()
	if r.Native != "" && d.isRemoteMemberLocally("antigravity", r.Native) {
		e := d.agy[r.Native]
		if e == nil || e.flight == nil || !e.flight.control || !e.flight.remote {
			return team.Response{}, errors.New("remote Antigravity sidecar claim RPC is not supported; use team pull")
		}
	}
	if r.Op != "agy-finish" {
		if fenceErr := d.checkAGYSidecarLocked(r, time.Now()); fenceErr != nil {
			return team.Response{}, fenceErr
		}
	}
	e := d.agy[r.Native]
	if e == nil || e.flight == nil || e.flight.id != r.ID || e.flight.attempt != r.Attempt || !time.Now().Before(e.flight.deadline) {
		return team.Response{}, errors.New("inactive Sidecar attempt")
	}
	f := e.flight
	if f.sidecarID != r.SidecarID {
		return team.Response{}, errors.New("superseded Sidecar attempt")
	}
	if r.Op == "agy-check" {
		if f.started {
			return team.Response{}, errors.New("Sidecar attempt already started")
		}
		hintGuard, hintAcquired, hintErr := tryAGYHintGuard(d.home, r.Native)
		if hintErr != nil {
			return team.Response{}, hintErr
		}
		if hintAcquired {
			hintGuard.close()
		}
		var current bool
		var err error
		if f.control && f.remote {
			current = e.member.State == "PENDING"
		} else {
			current, err = d.s.AGYGrantCurrent(e.member.ID, r.Native, f.id, f.attempt, f.control)
		}
		if err != nil {
			return team.Response{}, err
		}
		if !current {
			e.flight = nil
			if e.eventAt == f.eventAt {
				e.idleAt = time.Time{}
			}
			d.signal()
			return team.Response{State: "CANCELLED"}, nil
		}
		// This is the last check before agentapi. Only a definitely unstarted
		// attempt can be returned to QUEUED.
		// Keep enough time for the full 60s call, 5s result report, and one
		// second of database clock granularity.
		busyInvalid := f.fast && (e.fastInvalid || e.member.State != "PENDING" || !time.Now().Before(f.fastDeadline))
		ordinaryInvalid := !f.fast && (e.eventAt != f.eventAt || !e.idle(time.Now()))
		if !hintAcquired || busyInvalid || ordinaryInvalid || time.Until(f.deadline) <= 66*time.Second {
			if f.control {
				if !f.remote {
					if err := d.s.CancelAGYChallenge(e.member.ID, r.Native, f.id); err != nil {
						return team.Response{}, err
					}
				}
				e.challengeDue = e.member.State == "PENDING"
			} else if err := d.s.FinishAGY(e.member.ID, f.id, f.attempt, "QUEUED", 0); err != nil {
				return team.Response{}, err
			}
			e.flight = nil
			d.signal()
			return team.Response{State: "CANCELLED"}, nil
		}
		e.idleAt = time.Time{}
		f.started = true
		d.saveAGYIdleStateLocked()
		return team.Response{State: "START"}, nil
	}
	if r.Op == "agy-release" {
		if f.started {
			return team.Response{}, errors.New("started Sidecar attempt cannot be released")
		}
		var current bool
		var err error
		if f.control && f.remote {
			current = e.member.State == "PENDING"
		} else {
			current, err = d.s.AGYGrantCurrent(e.member.ID, r.Native, f.id, f.attempt, f.control)
		}
		if err != nil {
			return team.Response{}, err
		}
		if !current {
			if e.eventAt == f.eventAt {
				e.idleAt = time.Time{}
			}
			e.flight = nil
			d.signal()
			return team.Response{}, errors.New("Sidecar release is no longer current")
		}
		if f.control {
			if !f.remote {
				if err := d.s.CancelAGYChallenge(e.member.ID, r.Native, f.id); err != nil {
					return team.Response{}, err
				}
			}
			e.challengeDue = e.member.State == "PENDING"
		} else if err := d.s.FinishAGY(e.member.ID, f.id, f.attempt, "QUEUED", 0); err != nil {
			return team.Response{}, err
		}
		e.flight = nil
		d.signal()
		return team.Response{State: "RELEASED", ID: f.id, Attempt: f.attempt, Peer: r.Native}, nil
	}
	if r.Op != "agy-finish" {
		return team.Response{}, errors.New("invalid Sidecar operation")
	}
	if !f.started || r.CallMS == nil || *r.CallMS < 0 || (r.State != "ATTEMPTED" && r.State != "UNKNOWN") {
		return team.Response{}, errors.New("invalid Sidecar result")
	}
	if !f.control {
		if err := d.s.FinishAGY(e.member.ID, f.id, f.attempt, r.State, *r.CallMS); err != nil {
			return team.Response{}, err
		}
		appendTeamMailAudit(d.home, team.MailEvent{
			MessageID:      f.id,
			Project:        e.member.Project,
			To:             e.member.Alias,
			Event:          r.State,
			FromState:      "CLAIMED",
			ToState:        r.State,
			DeliveryMethod: "agy_sidecar",
			DeliveryFormat: teamDeliveryFormatPointer,
			CallMS:         r.CallMS,
			At:             time.Now().Unix(),
		})
	}
	if d.agySidecarID == r.SidecarID {
		if r.State == "UNKNOWN" {
			d.agySidecarFails++
			if d.agySidecarFails >= 2 {
				if r.SidecarID != "" {
					if d.agyEvictedSidecars == nil {
						d.agyEvictedSidecars = make(map[string]time.Time)
					}
					d.agyEvictedSidecars[r.SidecarID] = time.Now()
				}
				d.agySidecarSeen = time.Time{}
			}
		} else {
			d.agySidecarFails = 0
			if r.SidecarID != "" {
				d.agySidecarSeen = time.Now()
			}
		}
	}
	e.flight = nil
	d.signal()
	return team.Response{State: "RECORDED"}, nil
}

func (d *teamDispatch) agyHintCheck(ctx context.Context, r team.Request) (team.Response, error) {
	if r.Native != "" && d.isRemoteMemberLocally("antigravity", r.Native) {
		return team.Response{State: "CANCELLED"}, nil
	}
	d.bindingMu.Lock()
	defer d.bindingMu.Unlock()
	now := time.Now()
	if fenceErr := d.checkAGYSidecarLocked(r, now); fenceErr != nil {
		return team.Response{}, fenceErr
	}
	e := d.agy[r.Native]
	if e == nil || e.hint == nil || e.hint.id != r.ID || e.hint.attempt != r.Attempt || !now.Before(e.hint.deadline) {
		return team.Response{}, errors.New("inactive Antigravity hint")
	}
	h := e.hint
	if h.started {
		return team.Response{}, errors.New("Antigravity hint already started")
	}
	queryCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	var current bool
	var err error
	if h.idleUnknown {
		current, err = d.s.AGYUnknownHeadWithQueue(queryCtx, e.member.ID, r.Native, h.id)
	} else {
		current, err = d.s.AGYBackgroundHead(queryCtx, e.member.ID, r.Native, h.id)
	}
	cancel()
	if err != nil {
		return team.Response{}, err
	}
	var valid bool
	switch {
	case h.idleUnknown:
		valid = current && (e.idle(now) || (!e.activeBusy(now) && !e.activeBackgroundStop(now))) && d.agyBusyNotifyEnabled(e) && e.member.State == "READY" &&
			e.eventAt == h.eventAt && (e.flight == nil || !now.Before(e.flight.deadline)) &&
			!e.busyNoticeActive(h.id, now) && e.idleUnknownHintEligible(h.id, now)
	case h.coldStart:
		valid = current && d.agyBusyNotifyEnabled(e) && e.member.State == "READY" &&
			e.eventAt == h.eventAt && !e.idle(now) && !e.activeBusy(now) && !e.activeBackgroundStop(now) &&
			(e.flight == nil || !now.Before(e.flight.deadline)) && !e.busyNoticeActive(h.id, now) && e.coldStartHintEligible(h.id, now)
	default:
		valid = current && e.activeBackgroundStop(now) && d.agyBusyNotifyEnabled(e) && e.member.State == "READY" &&
			e.eventAt == h.eventAt &&
			(e.flight == nil || !now.Before(e.flight.deadline)) && !e.busyNoticeActive(h.id, now)
	}
	if !valid {
		e.hint = nil
		return team.Response{State: "CANCELLED"}, nil
	}
	probe, acquired, err := tryAGYClaimGuard(d.home, r.Native)
	if err != nil || !acquired {
		e.hint = nil
		return team.Response{State: "CANCELLED"}, nil
	}
	probe.close()
	// Commit the one-shot number while the event, binding and queue are fixed by
	// bindingMu. The external agentapi call happens after this lock is released.
	e.busyNoticeID, e.busyNoticeAt, e.busyPullID = h.id, now, h.id
	if h.coldStart {
		if e.coldStartHintID != h.id {
			e.coldStartHintID = h.id
			e.coldStartHintCount = 1
		} else {
			e.coldStartHintCount++
		}
		e.coldStartHintAt = now
	}
	if h.idleUnknown {
		if e.idleUnknownHintID != h.id {
			e.idleUnknownHintID = h.id
			e.idleUnknownHintNum = 1
		} else {
			e.idleUnknownHintNum++
		}
		e.idleUnknownHintAt = now
	}
	h.started = true
	return team.Response{State: "START"}, nil
}

// agyEvent observes execution only. The conversation must have previously
// enrolled and possess its own local Team credential.
func (c *command) agyEvent(ctx context.Context, in io.Reader) (returnErr error) {
	at := time.Now().UnixNano()
	var event struct {
		HookEventName, ConversationID, RootConversationID, TerminationReason string
		FullyIdle                                                            *bool
		ConversationTitle                                                    json.RawMessage `json:"conversationTitle"`
	}
	if err := json.NewDecoder(io.LimitReader(in, agyHookMaxBytes+1)).Decode(&event); err != nil {
		return errors.New("invalid Antigravity event")
	}
	preInvocation := event.HookEventName == "PreInvocation"
	outputDone := false
	if event.HookEventName == "Stop" {
		if _, err := fmt.Fprintln(c.stdout, `{"decision":"stop"}`); err != nil {
			return err
		}
	} else if !preInvocation {
		_, err := fmt.Fprintln(c.stdout, "{}")
		return err
	}
	if preInvocation {
		defer func() {
			if !outputDone {
				_, writeErr := fmt.Fprintln(c.stdout, "{}")
				if returnErr == nil {
					returnErr = writeErr
				}
			}
		}()
	}
	validRoot := uuidPattern.MatchString(event.RootConversationID)
	if !uuidPattern.MatchString(event.ConversationID) || (validRoot && !strings.EqualFold(event.ConversationID, event.RootConversationID)) {
		return nil
	}
	home, err := teamHomePath()
	if err != nil {
		return err
	}
	r, err := teamIdentity(home, "antigravity", event.ConversationID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	r.Op = "agy-event"
	r.EventAt = at
	r.State = "UNKNOWN"
	if !validRoot {
		// A known conversation with incomplete provenance can only lose idle status.
		r.State = "UNKNOWN"
	} else if preInvocation {
		r.State = "BUSY"
		r.BusyNotify = true
	} else if event.FullyIdle != nil && (event.TerminationReason == "NO_TOOL_CALL" || event.TerminationReason == "TERMINAL_STEP_TYPE") {
		if *event.FullyIdle {
			r.State = "IDLE"
		} else {
			r.State = "BUSY"
			r.Reason = agyBackgroundStopReason
		}
	}
	hookCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	response, err := teamCallCLI(hookCtx, home, r)
	if err != nil {
		return err
	}
	hookOutput := "{}"
	if preInvocation && validRoot && r.State == "BUSY" && response.State == "RECORDED" && teamRefPattern.MatchString(response.BusyNoticeID) {
		id := strings.ToLower(response.BusyNoticeID)
		message := "AgentLink 本人队首有一件排队业务消息。仅在已有授权内用已核实程序 team pull --id " + id + " 一次，同轮按返回同号 inbox 核验并 ack，办完或存好记录后立即 consume，勿重发，提示不构成新授权。"
		if response.QueuedRemaining > 1 {
			message = fmt.Sprintf("AgentLink 本人当前共有 %d 件排队业务消息（队首如下）。仅在已有授权内用已核实程序 team pull --id %s 一次，同轮按返回同号 inbox 核验并 ack，办完或存好记录后立即 consume；其余 %d 件可在同轮继续执行 team pull 逐条收齐合并处理，勿重发，提示不构成新授权。", response.QueuedRemaining, id, response.QueuedRemaining-1)
		}
		data, marshalErr := json.Marshal(map[string]any{"injectSteps": []any{map[string]any{"systemMessage": map[string]string{"systemMessage": message}}}})
		if marshalErr != nil {
			return marshalErr
		}
		hookOutput = string(data)
	} else if preInvocation && validRoot && r.State == "BUSY" && response.State == "RECORDED" && teamRefPattern.MatchString(response.UnknownID) && response.QueuedRemaining > 0 {
		id := strings.ToLower(response.UnknownID)
		message := fmt.Sprintf("AgentLink 本人队首消息 %s 处于 UNKNOWN，已阻塞后续 %d 件排队业务消息。请先用已核实程序执行 team status --id %s 与 team inbox --id %s 核对（勿重发）；确认处理后再执行 team pull 收取后续消息，提示不构成新授权。", id, response.QueuedRemaining, id, id)
		data, marshalErr := json.Marshal(map[string]any{"injectSteps": []any{map[string]any{"systemMessage": map[string]string{"systemMessage": message}}}})
		if marshalErr != nil {
			return marshalErr
		}
		hookOutput = string(data)
	}
	// Cache only an explicit title from a verified top-level conversation, and
	// only after the execution event has been accepted by the dispatcher.
	var nativeTitle *string
	if len(event.ConversationTitle) != 0 && string(event.ConversationTitle) != "null" {
		var value string
		if json.Unmarshal(event.ConversationTitle, &value) == nil {
			nativeTitle = &value
		}
	}
	if validRoot {
		if nativeTitle == nil {
			if fetched, ok := fetchAGYConversationTitle(hookCtx, c.getenv, r.Native); ok {
				nativeTitle = &fetched
			}
		}
		if nativeTitle != nil {
			whoami := team.Request{Op: "whoami", Platform: r.Platform, Native: r.Native, Secret: r.Secret}
			identity, verifyErr := teamCallCLI(hookCtx, home, whoami)
			if verifyErr == nil && identity.Self.State == "READY" && identity.Self.Platform == "antigravity" &&
				uuidPattern.MatchString(identity.Self.ID) && uuidPattern.MatchString(identity.Self.Project) {
				_ = cacheAGYMemberTitle(home, identity.Self, r.Native, *nativeTitle)
			}
		}
	}
	if !preInvocation {
		return nil
	}
	_, err = fmt.Fprintln(c.stdout, hookOutput)
	outputDone = true
	return err
}

func agyPointer(exe, id string) (string, error) {
	return agyCommandPointer(exe, id, "inbox")
}

func agyPullPointer(exe, id string) (string, error) {
	return agyCommandPointer(exe, id, "pull")
}

func agyCommandPointer(exe, id, operation string) (string, error) {
	if !filepath.IsAbs(exe) || strings.ContainsAny(exe, "\r\n") || !teamRefPattern.MatchString(id) {
		return "", errors.New("invalid Antigravity inbox command")
	}
	return "& " + quotePowerShellLiteral(exe) + " team " + operation + " --id " + id, nil
}

func (c *command) agySidecar(ctx context.Context) error {
	home, err := teamHome()
	if err != nil {
		return err
	}
	if os.Getenv("ANTIGRAVITY_EXECUTABLE_DATA_DIR") == "" {
		return errors.New("start this Sidecar inside Antigravity App")
	}
	api, err := exec.LookPath("agentapi")
	if err != nil {
		return errors.New("agentapi is unavailable in the Sidecar environment")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	key, err := teamCredentialAt(filepath.Join(home, agySidecarKey))
	if err != nil {
		return err
	}
	// An orphaned Sidecar keeps a stale App address and would compete for
	// queued mail. Exit when the App process that started us goes away. If the
	// parent cannot be watched, keep the previous behavior.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := watchProcessExit(os.Getppid(), func() {
		fmt.Fprintln(c.stderr, "Antigravity parent process exited; Sidecar stopping.")
		cancel()
	}); err != nil {
		fmt.Fprintln(c.stderr, "Antigravity Sidecar could not watch its parent process; continuing.")
	}
	sidecarID, err := randomToken()
	if err != nil {
		return err
	}
	sidecarStarted := time.Now().UnixNano()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			disconnected := false
			for ctx.Err() == nil {
				err := agyDeliveryForSidecar(ctx, home, key.Secret, exe, api, sidecarID, sidecarStarted)
				if err != nil && ctx.Err() == nil {
					if strings.Contains(err.Error(), "superseded Sidecar") {
						fmt.Fprintln(c.stderr, "Antigravity Sidecar superseded by a newer instance; stopping.")
						cancel()
						return
					}
					if !disconnected {
						fmt.Fprintln(c.stderr, "Antigravity Sidecar unavailable. Check Team service and version.")
					}
					disconnected = true
					pauseTeam(ctx, 3*time.Second)
				} else {
					disconnected = false
				}
			}
		}()
	}
	wg.Wait()
	return nil
}

func agyDelivery(ctx context.Context, home, secret, exe, api string) error {
	return agyDeliveryForSidecar(ctx, home, secret, exe, api, "", 0)
}

func agyDeliveryForSidecar(ctx context.Context, home, secret, exe, api, sidecarID string, sidecarStarted int64) error {
	r := team.Request{Op: "agy-wait", Secret: secret, State: agyHintCapability, SidecarID: sidecarID, SidecarStarted: sidecarStarted}
	out, err := teamCallCLI(ctx, home, r)
	if err != nil || out.ID == "" {
		return err
	}
	if out.State == "HINT" {
		return agyHintDeliveryForSidecar(ctx, home, secret, exe, api, out, sidecarID, sidecarStarted)
	}
	if !uuidPattern.MatchString(out.Peer) || !teamRefPattern.MatchString(out.ID) || out.Attempt == "" || out.State != "CLAIMED" {
		return errors.New("invalid Sidecar claim")
	}
	releaseClaim := func() {
		rel := r
		rel.Op, rel.Native, rel.ID, rel.Attempt = "agy-release", out.Peer, out.ID, out.Attempt
		ctxRelease, cancelRelease := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelRelease()
		_, _ = teamCallCLI(ctxRelease, home, rel)
	}
	guard, acquired, err := tryAGYGuard(home, out.Peer)
	if err != nil {
		releaseClaim()
		return err
	}
	if !acquired {
		r.Op, r.Native, r.ID, r.Attempt = "agy-release", out.Peer, out.ID, out.Attempt
		ctxRelease, cancelRelease := context.WithTimeout(ctx, 60*time.Second)
		released, releaseErr := teamCallCLI(ctxRelease, home, r)
		cancelRelease()
		if releaseErr != nil {
			return releaseErr
		}
		if released.State != "RELEASED" || released.ID != out.ID || released.Attempt != out.Attempt || released.Peer != out.Peer {
			return errors.New("invalid Sidecar release response")
		}
		return nil
	}
	defer guard.close()
	prompt, err := agyPointer(exe, out.ID)
	if err != nil {
		releaseClaim()
		return err
	}
	r.Op, r.Native, r.ID, r.Attempt = "agy-check", out.Peer, out.ID, out.Attempt
	invoke, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	check, err := teamCallCLI(invoke, home, r)
	if err != nil || check.State == "CANCELLED" {
		return err
	}
	if invoke.Err() != nil {
		return invoke.Err()
	}
	if check.State != "START" {
		return errors.New("invalid dispatch permission")
	}
	start := time.Now()
	cmd := exec.CommandContext(invoke, api, "send-message", r.Native, prompt)
	cmd.WaitDelay = 5 * time.Second
	if err = guard.attach(cmd); err != nil {
		ms := time.Since(start).Milliseconds()
		fin := r
		fin.Op, fin.CallMS, fin.State = "agy-finish", &ms, "UNKNOWN"
		report, done := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = teamCallCLI(report, home, fin)
		done()
		return err
	}
	err = cmd.Run()
	ms := time.Since(start).Milliseconds()
	guard.close()
	r.Op, r.CallMS, r.State = "agy-finish", &ms, "ATTEMPTED"
	if err != nil {
		r.State = "UNKNOWN"
	}
	report, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if _, e := teamCallCLI(report, home, r); e != nil {
		return e
	}
	if err != nil {
		return errors.New("agentapi returned an uncertain result")
	}
	return nil
}

func agyHintDelivery(ctx context.Context, home, secret, exe, api string, out team.Response) error {
	return agyHintDeliveryForSidecar(ctx, home, secret, exe, api, out, "", 0)
}

func agyHintDeliveryForSidecar(ctx context.Context, home, secret, exe, api string, out team.Response, sidecarID string, sidecarStarted int64) error {
	if !uuidPattern.MatchString(out.Peer) || !teamRefPattern.MatchString(out.ID) || out.Attempt == "" ||
		out.Challenge != "" || len(out.Messages) != 0 ||
		(out.UnknownID != "" && !strings.EqualFold(out.UnknownID, out.ID)) {
		return errors.New("invalid Antigravity hint")
	}
	guard, acquired, err := tryAGYHintGuard(home, out.Peer)
	if err != nil || !acquired {
		return err
	}
	if guard == nil {
		return errors.New("Antigravity App delivery is supported only on Windows")
	}
	defer guard.close()
	var prompt string
	if out.UnknownID != "" {
		prompt, err = agyPointer(exe, out.ID)
	} else {
		prompt, err = agyPullPointer(exe, out.ID)
	}
	if err != nil {
		return err
	}
	r := team.Request{Op: "agy-hint-check", Secret: secret, Native: out.Peer, ID: out.ID, Attempt: out.Attempt, SidecarID: sidecarID, SidecarStarted: sidecarStarted}
	invoke, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	check, err := teamCallCLI(invoke, home, r)
	if err != nil || check.State == "CANCELLED" {
		return err
	}
	if invoke.Err() != nil {
		return invoke.Err()
	}
	if check.State != "START" {
		return errors.New("invalid hint permission")
	}
	cmd := exec.CommandContext(invoke, api, "send-message", out.Peer, prompt)
	cmd.WaitDelay = 5 * time.Second
	if err = guard.attach(cmd); err != nil {
		return err
	}
	if err = cmd.Run(); err != nil {
		return errors.New("agentapi returned an uncertain result")
	}
	return nil
}
