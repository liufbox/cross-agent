//go:build darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const darwinChooseFolderScript = `on run argv
	set p to item 1 of argv
	return POSIX path of (choose folder with prompt p)
end run`

const darwinOpenTerminalScript = `on run argv
	set cmdText to item 1 of argv
	tell application "Terminal"
		activate
		do script cmdText
	end tell
	return "OK"
end run`

var runDarwinPSComm = defaultRunDarwinPSComm

func defaultRunDarwinPSComm(pid int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-p", strconv.Itoa(pid), "-o", "comm=")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

func posixSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func windowsPowerShellPath() string { return "" }

func isLiveClaudeProcess(pid int, startedAtMillis int64) bool {
	if pid <= 0 || startedAtMillis <= 0 {
		return false
	}
	if err := unix.Kill(pid, 0); err != nil && !errors.Is(err, unix.EPERM) {
		return false
	}
	comm, err := runDarwinPSComm(pid)
	if err != nil || comm == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.TrimSpace(comm)))
	return base == "claude" || base == "node"
}

func startVisibleConsoleProcess(app string, args []string, env []string, dir string) error {
	if strings.TrimSpace(app) == "" {
		return errors.New("application path is required")
	}
	var parts []string
	if strings.TrimSpace(dir) != "" {
		parts = append(parts, "cd "+posixSingleQuote(dir))
	}
	var cmdTokens []string
	if len(env) > 0 {
		var envAssigns []string
		for _, entry := range env {
			if strings.IndexByte(entry, 0) >= 0 {
				continue
			}
			k, v, ok := strings.Cut(entry, "=")
			if !ok || !isSafePOSIXEnvName(k) {
				continue
			}
			envAssigns = append(envAssigns, k+"="+posixSingleQuote(v))
		}
		if len(envAssigns) > 0 {
			cmdTokens = append(cmdTokens, "env")
			cmdTokens = append(cmdTokens, envAssigns...)
		}
	}
	cmdTokens = append(cmdTokens, posixSingleQuote(app))
	for _, a := range args {
		cmdTokens = append(cmdTokens, posixSingleQuote(a))
	}
	parts = append(parts, strings.Join(cmdTokens, " "))
	scriptCmd := strings.Join(parts, " && ")
	out, exitCode, err := runDarwinOsascript(darwinOpenTerminalScript, scriptCmd)
	if err != nil {
		return fmt.Errorf("launch Terminal session: %w", err)
	}
	if exitCode != 0 || strings.TrimSpace(out) != "OK" {
		return errors.New("launch Terminal session failed")
	}
	return nil
}

func isSafePOSIXEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func findWindowsTerminalPath() string { return "" }

func startWindowsTerminalProcess(wtPath, dir, title, app string, args []string, env []string) error {
	return errors.New("Windows Terminal launch is only supported on Windows")
}

func applyDetachedHiddenSysProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func confirmTeamAdminRemove(projectName, alias, memberID string, version int64, incoming, outgoing int64, isPending bool) error {
	display := formatConfirmMemberTarget(alias)
	title := "AgentLink 成员移出确认"
	actionText := "确认移出该成员？"
	msg := fmt.Sprintf(
		"项目：%s\n成员：%s\n成员 UUID：%s\n名册版本：%d\n未结来信：%d · 未结发信：%d\n\n后果：旧身份立即失效，不能再收件；全部历史消息和交接元数据完整保留，不删信、不重发、不伪造确认。该老会话日后可重新加入。\n\n%s",
		projectName, display, memberID, version, incoming, outgoing, actionText,
	)
	if isPending {
		title = "AgentLink 撤回待验证成员"
		msg = fmt.Sprintf(
			"项目：%s\n待验证成员：%s\n成员 UUID：%s\n名册版本：%d\n\n后果：撤回该待验证登记，不删除任何消息。\n\n确认撤回？",
			projectName, display, memberID, version,
		)
	}
	return confirmTeamDesktop(title, msg, "admin member removal")
}

func pickWindowsFolderDialog(description string) (string, error) {
	prompt := strings.TrimSpace(strings.ReplaceAll(description, "\x00", ""))
	if prompt == "" {
		prompt = "选择项目根目录"
	}
	out, exitCode, err := runDarwinOsascript(darwinChooseFolderScript, prompt)
	if err != nil {
		if exitCode == 1 && (strings.Contains(err.Error(), "-128") || strings.TrimSpace(out) == "") {
			return "", nil
		}
		return "", errors.New("folder picker is unavailable")
	}
	picked := strings.TrimRight(strings.TrimSpace(out), "/")
	if picked == "" {
		return "", nil
	}
	cleaned, ok := cleanOrdinaryLocalDir(picked)
	if !ok {
		return "", errors.New("selected directory is invalid")
	}
	return cleaned, nil
}
