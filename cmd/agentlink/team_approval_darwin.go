//go:build darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const (
	darwinOsascriptPath    = "/usr/bin/osascript"
	darwinOsascriptTimeout = 120 * time.Second
)

const darwinConfirmDialogScript = `on run argv
	set dlgTitle to item 1 of argv
	set dlgMsg to item 2 of argv
	display dialog dlgMsg with title dlgTitle buttons {"取消", "确认"} default button "取消" cancel button "取消" with icon caution
	return "OK"
end run`

// runDarwinOsascript executes an AppleScript with untrusted text passed strictly via argv.
var runDarwinOsascript = defaultRunDarwinOsascript

func defaultRunDarwinOsascript(script string, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), darwinOsascriptTimeout)
	defer cancel()
	cmdArgs := append([]string{"-e", script, "--"}, args...)
	cmd := exec.CommandContext(ctx, darwinOsascriptPath, cmdArgs...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return out.String(), -1, err
		}
		if errBuf.Len() > 0 {
			return out.String(), exitCode, fmt.Errorf("%w: %s", err, strings.TrimSpace(errBuf.String()))
		}
	}
	return out.String(), exitCode, err
}

func confirmTeamMain(project, target string, version int) error {
	message := fmt.Sprintf("指定主控 / 交接确认\n\n项目：%s\n新主控目标：%s\n当前名册版本：%d\n\n后果：若项目已有旧主控，确认后 main_id 立即切换且 version、main_epoch 递增（旧主控不再有效，旧 version 切换请求将被拒绝），新主控须通过 team events 与 team status 核对未确认事件与未结消息。\n\n确认将此目标设为当前主控？", project, target, version)
	return confirmTeamDesktop("AgentLink 主控授权", message, "main change")
}

func confirmTeamRemove(project, target, memberID string, version int) error {
	message := fmt.Sprintf("移除项目成员\n\n项目：%s\n目标：%s\n成员 UUID：%s\n名册版本：%d\n\n后果：目标旧身份立即失效，不能再收件；未结原信及原始双方保留，由当前主控接手跟进元数据，不自动重发、改投或消费。此操作不能移除主控或本人。\n\n确认移除该成员？", project, target, memberID, version)
	return confirmTeamDesktop("AgentLink 成员移除确认", message, "member removal")
}

func confirmTeamTakeover(project, messageID, fromOwner, toOwner, worktree, branch, stage string, epoch int64) error {
	message := fmt.Sprintf("会话接管确认\n\n项目：%s\n任务消息 ID：%s\n原负责人：%s（代次 %d）\n新接管者：%s\n执行阶段：%s\nWorktree：%s\n分支：%s\n\n后果：任务所有权立即转移给新接管者（代次递增），保持已确认未消费状态不重新派发；原会话恢复后将被禁止重复执行。仅在原会话确认已终止时批准。\n\n确认批准此次接管？", project, messageID, fromOwner, epoch, toOwner, stage, worktree, branch)
	return confirmTeamDesktop("AgentLink 会话接管授权", message, "session takeover")
}

func confirmTeamMainRotate(projectName, fromAlias string, mainEpoch int64, ttlMinutes int, unsettledCount int) error {
	display := formatConfirmMemberTarget(fromAlias)
	message := fmt.Sprintf("总控主动瘦身换班确认\n\n项目：%s\n原主控：%s（当前主控代次 %d）\n待过户未结消息：%d 条\n授权有效期：%d 分钟（单次生效）\n\n后果：签发后仅在接班新会话执行 session-rotate 时原子切换 main_id、递增主控代次，并将原主控 %s 永久退役为 LEFT (SESSION_ROTATION)。新会话故意不读取百兆旧日志，只继承精简交接简报、分组结构、未结任务与未结消息。\n\n确认批准签发总控瘦身换班授权？", projectName, display, mainEpoch, unsettledCount, ttlMinutes, display)
	return confirmTeamDesktop("AgentLink 总控瘦身换班授权", message, "main session rotate")
}

func confirmTeamDesktop(title, message, action string) error {
	if strings.ContainsRune(title, '\x00') || strings.ContainsRune(message, '\x00') {
		return fmt.Errorf("%s approval dialog contains invalid NUL byte", action)
	}
	out, exitCode, err := runDarwinOsascript(darwinConfirmDialogScript, title, message)
	if err != nil {
		if exitCode == 1 && strings.Contains(err.Error(), "-128") {
			return fmt.Errorf("%s was not approved", action)
		}
		if exitCode > 0 {
			return fmt.Errorf("%s was not approved", action)
		}
		return fmt.Errorf("%s requires an interactive macOS desktop: %w", action, err)
	}
	if exitCode != 0 || strings.TrimSpace(out) != "OK" {
		return fmt.Errorf("%s was not approved", action)
	}
	return nil
}
