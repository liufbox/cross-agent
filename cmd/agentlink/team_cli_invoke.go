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
