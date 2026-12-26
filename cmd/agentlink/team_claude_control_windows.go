//go:build windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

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

func createUTF16EnvBlock(env []string) []uint16 {
	if len(env) == 0 {
		return nil
	}
	var block []uint16
	for _, entry := range env {
		if entry == "" || strings.IndexByte(entry, 0) >= 0 {
			continue
		}
		u, err := windows.UTF16FromString(entry)
		if err != nil {
			continue
		}
		block = append(block, u...)
	}
	block = append(block, 0)
	return block
}

func startVisibleConsoleProcess(app string, args []string, env []string, dir string) error {
	appPtr, err := windows.UTF16PtrFromString(app)
	if err != nil {
		return err
	}
	cmdLine := windows.ComposeCommandLine(append([]string{app}, args...))
	cmdLinePtr, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return err
	}
	var dirPtr *uint16
	if dir != "" {
		dirPtr, err = windows.UTF16PtrFromString(dir)
		if err != nil {
			return err
		}
	}
	var envPtr *uint16
	var flags uint32 = windows.CREATE_NEW_CONSOLE
	if envBlock := createUTF16EnvBlock(env); len(envBlock) > 0 {
		envPtr = &envBlock[0]
		flags |= windows.CREATE_UNICODE_ENVIRONMENT
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESHOWWINDOW
	si.ShowWindow = windows.SW_SHOWNORMAL
	var pi windows.ProcessInformation
	// Do NOT set STARTF_USESTDHANDLES and pass inheritHandles=false so the new
	// console process attaches its stdin/stdout/stderr directly to its visible
	// console rather than NUL handles inherited from a hidden dashboard daemon.
	if err := windows.CreateProcess(appPtr, cmdLinePtr, nil, nil, false, flags, envPtr, dirPtr, &si, &pi); err != nil {
		return err
	}
	_ = windows.CloseHandle(pi.Thread)
	_ = windows.CloseHandle(pi.Process)
	return nil
}

func findWindowsTerminalPath() string {
	if p, err := exec.LookPath("wt.exe"); err == nil && p != "" {
		return p
	}
	if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
		candidate := filepath.Join(local, "Microsoft", "WindowsApps", "wt.exe")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func cleanWindowsTerminalTitle(title string) string {
	replacer := strings.NewReplacer(";", " ", "\r", " ", "\n", " ", "\x00", "")
	return strings.TrimSpace(replacer.Replace(title))
}

func startWindowsTerminalProcess(wtPath, dir, title, app string, args []string, env []string) error {
	wtArgs := []string{"-w", "new", "new-tab", "-d", dir}
	if clean := cleanWindowsTerminalTitle(title); clean != "" {
		wtArgs = append(wtArgs, "--title", clean, "--suppressApplicationTitle")
	}
	wtArgs = append(wtArgs, "--", app)
	wtArgs = append(wtArgs, args...)
	cmd := exec.Command(wtPath, wtArgs...)
	cmd.Dir = dir
	cmd.Env = env
	return cmd.Start()
}

func applyDetachedHiddenSysProcAttr(cmd *exec.Cmd) {
	const createNoWindow = 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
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
	safeDesc := strings.ReplaceAll(strings.ReplaceAll(description, "'", "''"), "\n", " ")
	ps := fmt.Sprintf(`
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
$owner = New-Object System.Windows.Forms.Form
$owner.TopMost = $true
$owner.StartPosition = 'CenterScreen'
$owner.ShowInTaskbar = $false
$owner.Width = 1
$owner.Height = 1
$owner.Opacity = 0
$d = New-Object System.Windows.Forms.FolderBrowserDialog
$d.Description = '%s'
$d.ShowNewFolderButton = $false
try {
    $owner.Show()
    $owner.Activate()
    if ($d.ShowDialog($owner) -eq [System.Windows.Forms.DialogResult]::OK -and $d.SelectedPath) {
        [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
        [Console]::Write($d.SelectedPath)
    }
} finally {
    $d.Dispose()
    $owner.Dispose()
}
`, safeDesc)
	cmd := exec.Command(windowsPowerShellPath(), "-NoProfile", "-STA", "-EncodedCommand", encodePSUTF16(ps))
	var out bytes.Buffer
	cmd.Stdout = &out
	applyDetachedHiddenSysProcAttr(cmd)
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
