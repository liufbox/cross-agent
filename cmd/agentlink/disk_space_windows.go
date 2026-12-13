//go:build windows

package main

import (
	"golang.org/x/sys/windows"
)

func diskAvailableBytes(path string) (uint64, error) {
	volumePath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var available uint64
	if err := windows.GetDiskFreeSpaceEx(volumePath, &available, nil, nil); err != nil {
		return 0, err
	}
	return available, nil
}
