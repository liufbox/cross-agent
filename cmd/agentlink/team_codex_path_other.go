//go:build !windows

package main

import (
	"errors"
	"path/filepath"
)

func canonicalLocalPath(path string) (string, error) {
	if !filepath.IsAbs(path) || isUNCPath(path) {
		return "", errors.New("path must be absolute and local")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}
