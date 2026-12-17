//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

func canonicalLocalPath(path string) (string, error) {
	if !filepath.IsAbs(path) || isUNCPath(path) {
		return "", errors.New("path must be absolute and local")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	size := uint32(260)
	for {
		buf := make([]uint16, size)
		n, callErr := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
		if callErr != nil {
			return "", callErr
		}
		if n >= uint32(len(buf)) {
			size = n + 1
			continue
		}
		resolved := string(utf16.Decode(buf[:n]))
		if strings.HasPrefix(resolved, `\\?\`) {
			resolved = strings.TrimPrefix(resolved, `\\?\`)
		}
		if strings.HasPrefix(resolved, `\\`) || len(resolved) < 3 || resolved[1] != ':' || resolved[2] != '\\' || !filepath.IsAbs(resolved) {
			return "", errors.New("path does not resolve to a local drive")
		}
		return filepath.Clean(resolved), nil
	}
}
