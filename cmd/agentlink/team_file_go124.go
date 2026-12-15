//go:build go1.24

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

type teamFileReference struct {
	Version int    `json:"version"`
	Path    string `json:"path"`
	Bytes   int64  `json:"bytes"`
	SHA256  string `json:"sha256"`
}

func teamFileBody(summary, name string) (string, error) {
	if strings.TrimSpace(summary) == "" || !utf8.ValidString(summary) {
		return "", errors.New("file reference summary is invalid")
	}
	relative, err := teamFileRelativePath(name)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(".")
	if err != nil {
		return "", errors.New("cannot open project directory")
	}
	defer root.Close()

	before, err := root.Stat(relative)
	if err != nil || !before.Mode().IsRegular() {
		return "", errors.New("file reference must name a regular file")
	}
	f, err := root.Open(relative)
	if err != nil {
		return "", errors.New("file reference could not be read")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return "", errors.New("file reference changed while opening")
	}
	h := sha256.New()
	read, err := io.Copy(h, f)
	if err != nil {
		return "", errors.New("file reference could not be read")
	}
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || read != opened.Size() || after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return "", errors.New("file reference changed while reading")
	}

	ref := teamFileReference{Version: 1, Path: filepath.ToSlash(relative), Bytes: read, SHA256: hex.EncodeToString(h.Sum(nil))}
	encoded, err := json.Marshal(ref)
	if err != nil {
		return "", errors.New("file reference could not be described")
	}
	body := summary + "\n\n[AgentLink file reference v1]\n" + string(encoded)
	if len([]byte(body)) > teamFileBodyLimit {
		return "", errors.New("file reference message exceeds 8 KiB")
	}
	return body, nil
}

func teamFileRelativePath(name string) (string, error) {
	if !utf8.ValidString(name) {
		return "", errors.New("file reference path must be a safe relative path")
	}
	for strings.HasPrefix(name, "./") || strings.HasPrefix(name, `.\`) {
		name = name[2:]
	}
	if name == "" || hasTeamFileControl(name) || !filepath.IsLocal(name) || filepath.IsAbs(name) || strings.HasPrefix(name, `\`) || strings.HasPrefix(name, "/") || strings.Contains(name, ":") {
		return "", errors.New("file reference path must be a safe relative path")
	}
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) == 0 {
		return "", errors.New("file reference path must be a safe relative path")
	}
	for _, part := range parts {
		if part == "." || part == ".." || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || isWindowsDeviceName(part) {
			return "", errors.New("file reference path must be a safe relative path")
		}
	}
	relative := filepath.Join(parts...)
	if filepath.IsAbs(relative) || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("file reference path must be a safe relative path")
	}
	return relative, nil
}

func isWindowsDeviceName(part string) bool {
	base := strings.ToUpper(strings.TrimSuffix(part, filepath.Ext(part)))
	if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" {
		return true
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9' {
		return true
	}
	return false
}

func hasTeamFileControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
