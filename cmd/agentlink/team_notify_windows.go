//go:build windows

package main

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wtsCurrentServerHandle = uintptr(0)
	wtsCurrentSession      = uint32(0xffffffff)
	wtsNotifyTimeout       = uint32(45)
	mbOK                   = uintptr(0x00000000)
	mbIconInformation      = uintptr(0x00000040)
)

type wtsNotifyFunc func(server uintptr, session uint32, title, message string, timeout uint32, wait bool) error

var sendWTSTeamMessage wtsNotifyFunc = sendWTSTeamMessageW

func notifyTeamMonitor(title, message string) error {
	title, message = strings.TrimSpace(title), strings.TrimSpace(message)
	if title == "" || message == "" || strings.ContainsRune(title, '\x00') || strings.ContainsRune(message, '\x00') {
		return errors.New("team monitor notification title and message are required")
	}
	if len([]rune(title)) > 128 || len([]rune(message)) > 4096 {
		return errors.New("team monitor notification is too long")
	}
	return sendWTSTeamMessage(wtsCurrentServerHandle, wtsCurrentSession, title, message, wtsNotifyTimeout, false)
}

func sendWTSTeamMessageW(server uintptr, session uint32, title, message string, timeout uint32, wait bool) error {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return err
	}
	messagePtr, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return err
	}
	titleBytes := len(syscall.StringToUTF16(title)) - 1
	messageBytes := len(syscall.StringToUTF16(message)) - 1
	proc := windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSSendMessageW")
	if err := proc.Find(); err != nil {
		return err
	}
	var response uint32
	style := mbOK | mbIconInformation
	waitValue := uintptr(0)
	if wait {
		waitValue = 1
	}
	result, _, callErr := proc.Call(
		server,
		uintptr(session),
		uintptr(unsafe.Pointer(titlePtr)), uintptr(titleBytes*2),
		uintptr(unsafe.Pointer(messagePtr)), uintptr(messageBytes*2),
		style, uintptr(timeout), uintptr(unsafe.Pointer(&response)), waitValue,
	)
	if result == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return fmt.Errorf("send notification to the current Windows session: %w", callErr)
		}
		return errors.New("send notification to the current Windows session failed")
	}
	return nil
}
