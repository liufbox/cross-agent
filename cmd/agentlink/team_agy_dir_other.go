//go:build !windows

package main

import "os"

func createAGYPrivateDir(path string) error { return os.Mkdir(path, 0700) }
func checkAGYPrivateDir(_ string, info os.FileInfo) error {
	if info.Mode().Perm()&0077 != 0 {
		return os.ErrPermission
	}
	return nil
}
