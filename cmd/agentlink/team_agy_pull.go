package main

import (
	"errors"
	"time"

	"agentlink/internal/team"
)

// The caller holds bindingMu. Keep the native guard through commit, including
// after a service restart when an earlier Sidecar could still be in agentapi.
func (d *teamDispatch) agyPull(r team.Request) (team.Response, error) {
	m, err := d.s.AGYMember(r)
	if err != nil {
		return team.Response{}, err
	}
	if m.State != "READY" {
		return team.Response{}, errors.New("pull requires a READY Antigravity recipient")
	}
	now := time.Now()
	e := d.agy[r.Native]
	if e != nil && e.flight != nil && now.Before(e.flight.deadline) {
		return team.Response{State: "BLOCKED", Project: m.Project}, nil
	}
	guard, acquired, err := tryAGYClaimGuard(d.home, r.Native)
	if err != nil {
		return team.Response{}, err
	}
	if !acquired {
		return team.Response{State: "BLOCKED", Project: m.Project}, nil
	}
	defer guard.close()
	out, err := d.s.PullAGY(r)
	if err == nil && out.ID != "" && e != nil {
		e.idleAt = time.Time{}
		e.eventAt = time.Now().UnixNano()
	}
	return out, err
}
