package main

import (
	"fmt"
	"strings"
)

// formatCLIInvoke formats an AgentLink executable path for copy-paste prompts:
// POSIX single-quoted invocation on macOS/Linux absolute paths starting with '/',
// and PowerShell '&' invocation on Windows paths.
func formatCLIInvoke(exePath string) string {
	clean := strings.TrimSpace(exePath)
	if strings.HasPrefix(clean, "/") {
		return "'" + strings.ReplaceAll(clean, "'", `'\''`) + "'"
	}
	return fmt.Sprintf("& '%s'", strings.ReplaceAll(clean, "'", "''"))
}

// formatCLIInvokeWithHome prefixes formatCLIInvoke with AGENTLINK_HOME assignment
// using POSIX syntax for '/' paths and PowerShell syntax for Windows paths.
func formatCLIInvokeWithHome(home, exePath string) string {
	cleanExe := strings.TrimSpace(exePath)
	cleanHome := strings.TrimSpace(home)
	if strings.HasPrefix(cleanExe, "/") {
		return "AGENTLINK_HOME='" + strings.ReplaceAll(cleanHome, "'", `'\''`) + "' " + formatCLIInvoke(cleanExe)
	}
	return "$env:AGENTLINK_HOME = '" + strings.ReplaceAll(cleanHome, "'", "''") + "'; " + formatCLIInvoke(cleanExe)
}
