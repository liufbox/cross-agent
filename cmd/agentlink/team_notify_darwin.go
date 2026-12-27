//go:build darwin

package main

import (
	"errors"
	"fmt"
	"strings"
)

const darwinNotifyScript = `on run argv
	set nTitle to item 1 of argv
	set nMsg to item 2 of argv
	display notification nMsg with title nTitle
	return "OK"
end run`

func notifyTeamMonitor(title, message string) error {
	title, message = strings.TrimSpace(title), strings.TrimSpace(message)
	if title == "" || message == "" || strings.ContainsRune(title, '\x00') || strings.ContainsRune(message, '\x00') {
		return errors.New("team monitor notification title and message are required")
	}
	if len([]rune(title)) > 128 || len([]rune(message)) > 4096 {
		return errors.New("team monitor notification is too long")
	}
	out, exitCode, err := runDarwinOsascript(darwinNotifyScript, title, message)
	if err != nil {
		return fmt.Errorf("send notification to the current macOS session: %w", err)
	}
	if exitCode != 0 || strings.TrimSpace(out) != "OK" {
		return errors.New("send notification to the current macOS session failed")
	}
	return nil
}
