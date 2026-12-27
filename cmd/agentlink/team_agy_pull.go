package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentlink/internal/team"
)

const agyBusyNotifyWarning = "忙时提醒默认开启（仅限 READY Antigravity 根会话），可用 team busy-notify --off 或环境变量 AGENTLINK_AGY_BUSY_NOTIFY=0 关闭；服务重启或重新 join 后会清理旧条件领取资格与定时窗口。开关不授予收件权限，关闭后不重放旧提示；旧提示失效时仍可显式执行无参 team pull。"
const agyBusyScheduleWarning = "服务仅创建本会话内存检查窗口，未调用 App、未创建原生任务。CLI 已按本次发起查询的同一程序和 Team 目录生成固定计划；仅在本人授权下执行一条 schedule_command，并确认 Scheduled Active；不得重复创建，过期、关闭、错误或完成时仅由本人取消，不自动续期。"
const agyBusyScheduleExhausted = "本会话窗口已达到10次检查上限；不得创建或续期原生任务。若已创建，仅由本人取消；窗口到期或关闭后再明确请求新窗口。"
const agyBusyScheduleStop = "busy schedule check is inactive, expired, or exhausted; cancel this native schedule and do not retry"

var agyExecutableCLI = os.Executable

func (c *command) teamAGYBusyNotify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team busy-notify", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	on := fs.Bool("on", false, "enable experimental busy notifications")
	off := fs.Bool("off", false, "disable experimental busy notifications")
	schedule := fs.Bool("schedule", false, "authorize one native schedule for this session")
	check := fs.String("check", "", "check the queue once inside a schedule window UUID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	checkUsed := false
	fs.Visit(func(current *flag.Flag) {
		if current.Name == "check" {
			checkUsed = true
		}
	})
	modes := 0
	for _, selected := range []bool{*on, *off, *schedule, checkUsed} {
		if selected {
			modes++
		}
	}
	if fs.NArg() != 0 || modes > 1 {
		return errors.New("team busy-notify accepts only one of --on, --off, --schedule, or --check UUID")
	}
	if checkUsed && !uuidPattern.MatchString(*check) {
		return errors.New("team busy-notify --check requires a window UUID")
	}
	req, err := c.teamCurrentIdentity()
	if err != nil {
		return err
	}
	if req.Platform != "antigravity" {
		return errors.New("team busy-notify is only supported in Antigravity")
	}
	req.Op = "busy-notify"
	switch {
	case *on:
		req.State = "ON"
	case *off:
		req.State = "OFF"
	case *schedule:
		req.Op = "busy-schedule"
	case checkUsed:
		req.Op, req.Window = "busy-check", strings.ToLower(*check)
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
		if d.agyBusyNotifyEnabled(e) {
			out.State = "ON"
		}
		return out, nil
	}
	if e == nil {
		e = &agyEndpoint{member: m}
		d.agy[r.Native] = e
		d.syncAGYPresenceLocked()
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

func newAGYScheduleWindowID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	raw[6] = raw[6]&0x0f | 0x40
	raw[8] = raw[8]&0x3f | 0x80
	encoded := hex.EncodeToString(raw[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32], nil
}

func agyBusyScheduleCommand(exe, home string, out team.Response) (string, error) {
	if !filepath.IsAbs(exe) || !filepath.IsAbs(home) || strings.ContainsAny(exe, "\r\n\x00") || strings.ContainsAny(home, "\r\n\x00") ||
		!uuidPattern.MatchString(out.Window) || out.ChecksRemaining <= 0 {
		return "", errors.New("cannot confirm the same AgentLink executable and Team home; do not create a native schedule")
	}
	program := formatCLIInvokeWithHome(home, exe)
	shellName := "PowerShell"
	if strings.HasPrefix(strings.TrimSpace(exe), "/") {
		shellName = "终端"
	}
	expires := time.Unix(out.ExpiresAt, 0)
	return "/schedule 仅按本人本次授权创建一项原生定时任务，CronExpression=\"* * * * *\"，MaxIterations=10，IsDaemon=false。每分钟在 " + shellName + " 中用本次 CLI 的同一 AgentLink 程序和同一 Team 目录执行 `" + program + " team busy-notify --check " + out.Window + "`；EMPTY 本次安静结束，BLOCKED 不换号不重试。仅返回本人 QUEUED 队首 UUID 且 Hook 尚未处理同件时，才在原收件授权内执行 `" + program + " team pull --id <返回UUID>` 一次；仅 ATTEMPTED 同号才执行 `" + program + " team inbox --id <同号>`，不得自动 ACK/consume、不得重发。窗口截至 " + expires.UTC().Format(time.RFC3339) + "；过期、任何错误、达到10次或任务完成时仅由本人取消本项，不无限续期，不重复创建。", nil
}

// The caller holds bindingMu. Scheduling only returns data for a native command;
// it never invokes Antigravity or claims that a native task was created.
func (d *teamDispatch) agyBusySchedule(r team.Request) (team.Response, error) {
	if r != (team.Request{Op: "busy-schedule", Platform: r.Platform, Native: r.Native, Secret: r.Secret}) {
		return team.Response{}, errors.New("busy-schedule accepts only Antigravity identity credentials")
	}
	m, err := d.s.AGYMember(r)
	if err != nil {
		return team.Response{}, err
	}
	e := d.agy[r.Native]
	if m.State != "READY" || !d.agyBusyNotifyEnabled(e) {
		return team.Response{}, errors.New("busy-schedule requires an enabled READY Antigravity root binding")
	}
	if e == nil || e.member.ID != m.ID {
		e = &agyEndpoint{member: m}
		d.agy[r.Native] = e
		d.syncAGYPresenceLocked()
	}
	now := d.now()
	exists := e.schedule != nil && now.Before(e.schedule.expires)
	if !exists {
		window, idErr := newAGYScheduleWindowID()
		if idErr != nil {
			return team.Response{}, idErr
		}
		e.schedule = &agySchedule{id: window, expires: now.Add(12 * time.Minute)}
	}
	out := team.Response{Project: m.Project, State: "AUTHORIZED", Window: e.schedule.id, ExpiresAt: e.schedule.expires.Unix(), ChecksRemaining: 10 - e.schedule.checks, ScheduleExists: exists, Warning: agyBusyScheduleWarning}
	if out.ChecksRemaining == 0 {
		out.State = "EXHAUSTED"
		out.Warning = agyBusyScheduleExhausted
	}
	return out, nil
}

// The caller holds bindingMu. A valid request consumes one of ten checks even
// when contention returns BLOCKED; expiry and switch lifecycle never reset it.
func (d *teamDispatch) agyBusyCheck(ctx context.Context, r team.Request) (team.Response, error) {
	if r != (team.Request{Op: "busy-check", Platform: r.Platform, Native: r.Native, Secret: r.Secret, Window: r.Window}) || !uuidPattern.MatchString(r.Window) {
		return team.Response{}, errors.New("busy-check accepts only a window UUID and Antigravity identity credentials")
	}
	m, err := d.s.AGYMember(r)
	if err != nil {
		return team.Response{}, err
	}
	e := d.agy[r.Native]
	now := d.now()
	if m.State != "READY" || e == nil || e.member.ID != m.ID || !d.agyBusyNotifyEnabled(e) || e.schedule == nil ||
		!strings.EqualFold(e.schedule.id, r.Window) || !now.Before(e.schedule.expires) || e.schedule.checks >= 10 {
		return team.Response{}, errors.New(agyBusyScheduleStop)
	}
	e.schedule.checks++
	out := team.Response{Project: m.Project, State: "EMPTY", Window: e.schedule.id, ExpiresAt: e.schedule.expires.Unix(), ChecksRemaining: 10 - e.schedule.checks}
	if e.flight != nil && now.Before(e.flight.deadline) {
		out.State = "BLOCKED"
		return out, nil
	}
	guard, acquired, err := tryAGYClaimGuard(d.home, r.Native)
	if err != nil {
		return team.Response{}, err
	}
	if !acquired {
		out.State = "BLOCKED"
		return out, nil
	}
	defer guard.close()
	queryCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	id, state, err := d.s.AGYQueueHead(queryCtx, m.ID)
	cancel()
	if err != nil {
		return team.Response{}, err
	}
	if id == "" {
		return out, nil
	}
	if state != "QUEUED" || !teamRefPattern.MatchString(id) {
		out.State = "BLOCKED"
		return out, nil
	}
	if e.busyNoticeActive(id, now) {
		if e.busyPullID != id {
			out.State = "BLOCKED"
			return out, nil
		}
	} else {
		e.busyNoticeID, e.busyNoticeAt, e.busyPullID = id, now, id
	}
	out.State, out.ID = state, id
	return out, nil
}

func validateAGYBusyScheduleResponse(req team.Request, out team.Response) error {
	if len(out.Messages) != 0 || out.Challenge != "" || out.ScheduleCommand != "" {
		return errors.New("busy schedule returned message content, a challenge, or a server command; stop")
	}
	switch req.Op {
	case "busy-schedule":
		active := out.State == "AUTHORIZED" && out.ChecksRemaining > 0 && out.ChecksRemaining <= 10 && (out.ScheduleExists || out.ChecksRemaining == 10) && out.Warning == agyBusyScheduleWarning
		exhausted := out.State == "EXHAUSTED" && out.ChecksRemaining == 0 && out.ScheduleExists && out.Warning == agyBusyScheduleExhausted
		if (!active && !exhausted) || !uuidPattern.MatchString(out.Window) || out.ExpiresAt <= time.Now().Unix() {
			return errors.New("busy-schedule returned an invalid plan; do not create or retry a native schedule")
		}
	case "busy-check":
		if !strings.EqualFold(out.Window, req.Window) || out.ChecksRemaining < 0 || out.ChecksRemaining > 9 {
			return errors.New("busy-check returned an invalid window; cancel this native schedule")
		}
		switch out.State {
		case "EMPTY", "BLOCKED":
			if out.ID != "" {
				return errors.New("busy-check returned an unavailable message ID; cancel this native schedule")
			}
		case "QUEUED":
			if !teamRefPattern.MatchString(out.ID) {
				return errors.New("busy-check returned an invalid queue head; cancel this native schedule")
			}
		default:
			return errors.New("busy-check returned an invalid state; cancel this native schedule")
		}
	}
	return nil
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
		if e == nil || !d.agyBusyNotifyEnabled(e) || e.busyPullID != r.ID {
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
	if err == nil && r.Op == "pull-id" && out.State == "BLOCKED" && e != nil && e.busyPullID == r.ID {
		e.busyPullID = ""
	}
	if err == nil && out.ID != "" && e != nil {
		e.idleAt = time.Time{}
		// A pull is newer activity, not a fresh root PreInvocation; its timestamp
		// must not extend the previous background evidence.
		e.invalidateBackground()
		e.eventAt = time.Now().UnixNano()
		if e.busyPullID == out.ID {
			e.busyPullID = ""
		}
		if e.busyNoticeID == out.ID {
			e.busyNoticeID = ""
			e.busyNoticeAt = time.Time{}
		}
		d.syncAGYPresenceLocked()
		d.saveAGYIdleStateLocked()
	}
	return out, err
}
