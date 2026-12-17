package main

import (
	"context"
	"errors"
	"flag"
	"time"

	"agentlink/internal/team"
)

const agyBusyNotifyWarning = "实验性提示默认关闭；服务重启或重新 join 后须由本人再次手动开启。开关不授予收件权限，关闭后不重放旧提示；旧提示失效时仍可显式执行无参 team pull。"

func (c *command) teamAGYBusyNotify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team busy-notify", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	on := fs.Bool("on", false, "enable experimental busy notifications")
	off := fs.Bool("off", false, "disable experimental busy notifications")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *on && *off {
		return errors.New("team busy-notify accepts only one of --on or --off")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	if req.Platform != "antigravity" {
		return errors.New("team busy-notify is only supported in Antigravity")
	}
	req.Op = "busy-notify"
	if *on {
		req.State = "ON"
	} else if *off {
		req.State = "OFF"
	}
	return c.teamCallPrint(ctx, req)
}

func (d *teamDispatch) agyBusyNotify(r team.Request) (team.Response, error) {
	if r.State != "" && r.State != "ON" && r.State != "OFF" {
		return team.Response{}, errors.New("busy notification state must be ON or OFF")
	}
	if r != (team.Request{Op: "busy-notify", Platform: r.Platform, Native: r.Native, Secret: r.Secret, State: r.State}) {
		return team.Response{}, errors.New("busy-notify accepts only the switch and Antigravity identity credentials")
	}
	m, err := d.s.AGYMember(r)
	if err != nil {
		return team.Response{}, err
	}
	if m.State != "READY" {
		return team.Response{}, errors.New("busy-notify requires a READY Antigravity recipient")
	}
	out := team.Response{Project: m.Project, State: "OFF", Warning: agyBusyNotifyWarning}
	e := d.agy[r.Native]
	if e != nil && e.member.ID != m.ID {
		e = nil
	}
	if r.State == "" {
		if e != nil && e.busyNotify {
			out.State = "ON"
		}
		return out, nil
	}
	if e == nil {
		e = &agyEndpoint{member: m}
		d.agy[r.Native] = e
	}
	e.busyNotify = r.State == "ON"
	if !e.busyNotify {
		e.busyPullID = ""
	}
	out.State = r.State
	return out, nil
}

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
	if r.Op == "pull-id" {
		if e != nil && e.member.ID != m.ID {
			e = nil
		}
		if e == nil || !e.busyNotify || e.busyPullID != r.ID {
			return team.Response{State: "BLOCKED", Project: m.Project}, nil
		}
	}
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
		if e.busyPullID == out.ID {
			e.busyPullID = ""
		}
	}
	return out, err
}
