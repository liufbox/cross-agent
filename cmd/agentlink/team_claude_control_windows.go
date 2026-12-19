//go:build windows

package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

func windowsPowerShellPath() string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
}

func isLiveClaudeProcess(pid int, startedAtMillis int64) bool {
	if pid <= 0 || startedAtMillis <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)

	var exitCode uint32
	if err := windows.GetExitCodeProcess(h, &exitCode); err != nil || exitCode != 259 { // STILL_ACTIVE
		return false
	}
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil || size == 0 {
		return false
	}
	base := strings.ToLower(filepath.Base(syscall.UTF16ToString(buf[:size])))
	if base != "claude.exe" && base != "node.exe" {
		return false
	}
	var createTime, exitTime, kernelTime, userTime windows.Filetime
	if err := windows.GetProcessTimes(h, &createTime, &exitTime, &kernelTime, &userTime); err != nil {
		return false
	}
	procStart := time.Unix(0, createTime.Nanoseconds())
	recStart := time.UnixMilli(startedAtMillis)
	return math.Abs(procStart.Sub(recStart).Seconds()) <= 120
}

func applyNewConsoleSysProcAttr(cmd *exec.Cmd) {
	const createNewConsole = 0x00000010
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewConsole}
}

func applyDetachedHiddenSysProcAttr(cmd *exec.Cmd) {
	const createNoWindow = 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

func confirmTeamAdminRemove(projectName, alias, memberID string, version int64, incoming, outgoing int64, isPending bool) error {
	title := "AgentLink 成员移出确认"
	actionText := "确认移出该成员？"
	msg := fmt.Sprintf(
		"项目：%s\n成员：@%s\n成员 UUID：%s\n名册版本：%d\n未结来信：%d · 未结发信：%d\n\n后果：旧身份立即失效，不能再收件；全部历史消息和交接元数据完整保留，不删信、不重发、不伪造确认。该老会话日后可重新加入。\n\n%s",
		projectName, alias, memberID, version, incoming, outgoing, actionText,
	)
	if isPending {
		title = "AgentLink 撤回待验证成员"
		msg = fmt.Sprintf(
			"项目：%s\n待验证成员：@%s\n成员 UUID：%s\n名册版本：%d\n\n后果：撤回该待验证登记，不删除任何消息。\n\n确认撤回？",
			projectName, alias, memberID, version,
		)
	}
	return confirmTeamDesktop(title, msg, "admin member removal")
}

func encodePSUTF16(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		b[i*2] = byte(v)
		b[i*2+1] = byte(v >> 8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func pickWindowsFolderDialog(description string) (string, error) {
	safeDesc := strings.ReplaceAll(strings.ReplaceAll(description, "'", "''"), "\n", " ")
	ps := fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
$d = New-Object System.Windows.Forms.FolderBrowserDialog
$d.Description = '%s'
$d.ShowNewFolderButton = $false
try {
    if ($d.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK -and $d.SelectedPath) {
        [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
        [Console]::Write($d.SelectedPath)
    }
} finally {
    $d.Dispose()
}
`, safeDesc)
	cmd := exec.Command(windowsPowerShellPath(), "-NoProfile", "-STA", "-EncodedCommand", encodePSUTF16(ps))
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Run(); err != nil {
		return "", errors.New("folder picker is unavailable")
	}
	picked := strings.TrimSpace(out.String())
	if picked == "" {
		return "", nil
	}
	cleaned, ok := cleanOrdinaryLocalDir(picked)
	if !ok {
		return "", errors.New("selected directory is invalid")
	}
	return cleaned, nil
}
