package team

import "strings"

const mainDefaultRole = "项目协调与任务分配"
const unassignedRole = "待分配"

// projectRole maps a stored role into its current display value without changing storage.
func projectRole(raw string, main bool) (role, source string) {
	if strings.TrimSpace(raw) != "" {
		cleaned := strings.Join(strings.Fields(raw), " ")
		if cleaned != unassignedRole {
			return raw, "explicit"
		}
	}
	if main {
		return mainDefaultRole, "main_default"
	}
	return unassignedRole, "unassigned"
}

func roleNeedsAttention(raw string, main bool, at, now int64) bool {
	_, source := projectRole(raw, false)
	if main || source != "unassigned" {
		return false
	}
	return at == 0 || now-at >= 24*60*60
}
