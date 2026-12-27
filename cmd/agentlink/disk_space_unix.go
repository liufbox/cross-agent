//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func diskAvailableBytes(path string) (uint64, error) {
	probe := path
	if probe == "" {
		return 0, errors.New("disk path is empty")
	}
	for {
		if _, err := os.Stat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	var st unix.Statfs_t
	if err := unix.Statfs(probe, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 {
		return 0, errors.New("invalid filesystem block size")
	}
	return st.Bavail * uint64(st.Bsize), nil
}
