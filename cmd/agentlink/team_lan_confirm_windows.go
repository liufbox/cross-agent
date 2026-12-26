//go:build windows

package main

import (
	"fmt"
	"strings"
)

func confirmTeamLanMigrate(projectName, targetMachineName, targetMachineID string) error {
	idPrefix := strings.TrimSpace(targetMachineID)
	if len(idPrefix) > 12 {
		idPrefix = idPrefix[:12]
	}
	message := fmt.Sprintf("局域网中心迁移确认\n\n项目：%s\n目标中心机器：%s\n目标机器 ID 前缀：%s\n\n后果：确认后本机将卸任该项目的局域网中心角色，并将权威控制权（lan_epoch+1）移交至目标机器。\n\n确认迁移该项目中心？", projectName, targetMachineName, idPrefix)
	return confirmTeamDesktop("AgentLink 局域网中心迁移确认", message, "LAN center migration")
}
