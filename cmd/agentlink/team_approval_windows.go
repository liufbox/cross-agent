//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

type teamUserObjectFlags struct {
	Inherit  uint32
	Reserved uint32
	Flags    uint32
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
	user32 := syscall.NewLazyDLL("user32.dll")
	getStation := user32.NewProc("GetProcessWindowStation")
	station, _, _ := getStation.Call()
	if station == 0 {
		return fmt.Errorf("%s requires an interactive Windows desktop", action)
	}
	getFlags := user32.NewProc("GetUserObjectInformationW")
	var flags teamUserObjectFlags
	var needed uint32
	result, _, _ := getFlags.Call(station, 1, uintptr(unsafe.Pointer(&flags)), uintptr(unsafe.Sizeof(flags)), uintptr(unsafe.Pointer(&needed)))
	if result == 0 || flags.Flags&1 == 0 {
		return fmt.Errorf("%s requires an interactive Windows desktop", action)
	}

	messagePointer, err := syscall.UTF16PtrFromString(message)
	if err != nil {
		return err
	}
	titlePointer, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return err
	}
	messageBox := user32.NewProc("MessageBoxW")
	const (
		mbYesNo         = 0x00000004
		mbIconQuestion  = 0x00000020
		mbDefButton2    = 0x00000100
		mbTaskModal     = 0x00002000
		mbSetForeground = 0x00010000
		mbTopMost       = 0x00040000
		idYes           = 6
	)
	result, _, callErr := messageBox.Call(0, uintptr(unsafe.Pointer(messagePointer)), uintptr(unsafe.Pointer(titlePointer)), mbYesNo|mbIconQuestion|mbDefButton2|mbTaskModal|mbSetForeground|mbTopMost)
	if result == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return fmt.Errorf("show %s approval dialog: %w", action, callErr)
		}
		return fmt.Errorf("could not show %s approval dialog", action)
	}
	if result != idYes {
		return fmt.Errorf("%s was not approved", action)
	}
	return nil
}
