//go:build windows

package main

import (
	"errors"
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
	user32 := syscall.NewLazyDLL("user32.dll")
	getStation := user32.NewProc("GetProcessWindowStation")
	station, _, _ := getStation.Call()
	if station == 0 {
		return errors.New("main change requires an interactive Windows desktop")
	}
	getFlags := user32.NewProc("GetUserObjectInformationW")
	var flags teamUserObjectFlags
	var needed uint32
	result, _, _ := getFlags.Call(station, 1, uintptr(unsafe.Pointer(&flags)), uintptr(unsafe.Sizeof(flags)), uintptr(unsafe.Pointer(&needed)))
	if result == 0 || flags.Flags&1 == 0 {
		return errors.New("main change requires an interactive Windows desktop")
	}

	message, err := syscall.UTF16PtrFromString(fmt.Sprintf("指定主控\n\n项目：%s\n目标：%s\n当前主控版本：%d\n\n确认将此目标设为主控？", project, target, version))
	if err != nil {
		return err
	}
	title, err := syscall.UTF16PtrFromString("AgentLink 主控授权")
	if err != nil {
		return err
	}
	messageBox := user32.NewProc("MessageBoxW")
	const (
		mbYesNo        = 0x00000004
		mbIconQuestion = 0x00000020
		mbDefButton2   = 0x00000100
		mbTaskModal    = 0x00002000
		idYes          = 6
	)
	result, _, callErr := messageBox.Call(0, uintptr(unsafe.Pointer(message)), uintptr(unsafe.Pointer(title)), mbYesNo|mbIconQuestion|mbDefButton2|mbTaskModal)
	if result == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return fmt.Errorf("show main approval dialog: %w", callErr)
		}
		return errors.New("could not show main approval dialog")
	}
	if result != idYes {
		return errors.New("main change was not approved")
	}
	return nil
}
