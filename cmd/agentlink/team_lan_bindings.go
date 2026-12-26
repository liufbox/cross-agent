package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	lanBindingsDirName = "lan-bindings"
	lanBindingMaxBytes = 4096
)

var (
	lanNativeIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	lanBindingOrder    = []string{"codex", "claude", "antigravity"}
)

type lanSessionBinding struct {
	Project   string `json:"project"`
	Platform  string `json:"platform"`
	Native    string `json:"native"`
	UpdatedAt int64  `json:"updated_at"`
}

func normalizeLanPlatform(platform string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(platform))
	if !validPlatform(normalized) {
		return "", fmt.Errorf("invalid LAN binding platform %q", platform)
	}
	return normalized, nil
}

func normalizeLanNative(native string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(native))
	if normalized == "" || strings.Contains(normalized, "..") || !lanNativeIDPattern.MatchString(normalized) {
		return "", fmt.Errorf("invalid LAN binding native session id")
	}
	return normalized, nil
}

func normalizeLanProject(project string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(project))
	if !uuidPattern.MatchString(normalized) {
		return "", fmt.Errorf("invalid LAN binding project id %q", project)
	}
	return normalized, nil
}

func checkLanBindingHome(home string) (string, error) {
	if strings.TrimSpace(home) == "" {
		return "", errors.New("LAN binding home directory is required")
	}
	return home, nil
}

func ensureLanBindingDir(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("refusing symlink or non-directory LAN binding path %q", path)
	}
	return nil
}

func checkLanBindingDirIfExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("refusing symlink or non-directory LAN binding path %q", path)
	}
	return true, nil
}

func checkLanBindingFileIfExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, fmt.Errorf("refusing symlink or non-regular LAN binding file %q", path)
	}
	if info.Size() > lanBindingMaxBytes {
		return false, fmt.Errorf("LAN binding file %q exceeds size limit", path)
	}
	return true, nil
}

func readLanBindingFile(path, expectedPlatform, expectedNative string) (lanSessionBinding, bool, error) {
	exists, err := checkLanBindingFileIfExists(path)
	if err != nil || !exists {
		return lanSessionBinding{}, false, err
	}
	var binding lanSessionBinding
	if err := readLimitedJSONFile(path, &binding, true); err != nil {
		return lanSessionBinding{}, false, err
	}
	project, err := normalizeLanProject(binding.Project)
	if err != nil {
		return lanSessionBinding{}, false, err
	}
	platform, err := normalizeLanPlatform(binding.Platform)
	if err != nil || platform != expectedPlatform {
		return lanSessionBinding{}, false, fmt.Errorf("LAN binding platform mismatch in %q", path)
	}
	native, err := normalizeLanNative(binding.Native)
	if err != nil || native != expectedNative {
		return lanSessionBinding{}, false, fmt.Errorf("LAN binding native id mismatch in %q", path)
	}
	binding.Project = project
	binding.Platform = platform
	binding.Native = native
	return binding, true, nil
}

func saveLanSessionBinding(home, platform, native, project string) error {
	home, err := checkLanBindingHome(home)
	if err != nil {
		return err
	}
	normPlatform, err := normalizeLanPlatform(platform)
	if err != nil {
		return err
	}
	normNative, err := normalizeLanNative(native)
	if err != nil {
		return err
	}
	normProject, err := normalizeLanProject(project)
	if err != nil {
		return err
	}

	if err := ensureLanBindingDir(home); err != nil {
		return err
	}
	rootDir := filepath.Join(home, lanBindingsDirName)
	if err := ensureLanBindingDir(rootDir); err != nil {
		return err
	}
	platformDir := filepath.Join(rootDir, normPlatform)
	if err := ensureLanBindingDir(platformDir); err != nil {
		return err
	}
	target := filepath.Join(platformDir, normNative+".json")
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("refusing symlink or non-regular LAN binding file %q", target)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	payload, err := json.Marshal(lanSessionBinding{
		Project:   normProject,
		Platform:  normPlatform,
		Native:    normNative,
		UpdatedAt: time.Now().Unix(),
	})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(platformDir, ".binding-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	_ = tmp.Chmod(0600)
	if err := writeReservedFile(tmp, payload); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, target)
}

func readLanSessionBinding(home, platform, native string) (string, bool, error) {
	home, err := checkLanBindingHome(home)
	if err != nil {
		return "", false, err
	}
	normPlatform, err := normalizeLanPlatform(platform)
	if err != nil {
		return "", false, err
	}
	normNative, err := normalizeLanNative(native)
	if err != nil {
		return "", false, err
	}

	rootDir := filepath.Join(home, lanBindingsDirName)
	exists, err := checkLanBindingDirIfExists(rootDir)
	if err != nil || !exists {
		return "", false, err
	}
	platformDir := filepath.Join(rootDir, normPlatform)
	exists, err = checkLanBindingDirIfExists(platformDir)
	if err != nil || !exists {
		return "", false, err
	}
	target := filepath.Join(platformDir, normNative+".json")
	binding, found, err := readLanBindingFile(target, normPlatform, normNative)
	if err != nil || !found {
		return "", false, err
	}
	return binding.Project, true, nil
}

func deleteLanSessionBinding(home, platform, native string) error {
	home, err := checkLanBindingHome(home)
	if err != nil {
		return err
	}
	normPlatform, err := normalizeLanPlatform(platform)
	if err != nil {
		return err
	}
	normNative, err := normalizeLanNative(native)
	if err != nil {
		return err
	}

	rootDir := filepath.Join(home, lanBindingsDirName)
	exists, err := checkLanBindingDirIfExists(rootDir)
	if err != nil || !exists {
		return err
	}
	platformDir := filepath.Join(rootDir, normPlatform)
	exists, err = checkLanBindingDirIfExists(platformDir)
	if err != nil || !exists {
		return err
	}
	target := filepath.Join(platformDir, normNative+".json")
	exists, err = checkLanBindingFileIfExists(target)
	if err != nil || !exists {
		return err
	}
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func listLanSessionBindingsForProject(home, project string) ([]lanSessionBinding, error) {
	home, err := checkLanBindingHome(home)
	if err != nil {
		return nil, err
	}
	normProject, err := normalizeLanProject(project)
	if err != nil {
		return nil, err
	}

	rootDir := filepath.Join(home, lanBindingsDirName)
	exists, err := checkLanBindingDirIfExists(rootDir)
	if err != nil || !exists {
		return nil, err
	}

	var result []lanSessionBinding
	for _, platform := range lanBindingOrder {
		platformDir := filepath.Join(rootDir, platform)
		exists, err := checkLanBindingDirIfExists(platformDir)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		entries, err := os.ReadDir(platformDir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".json") {
				continue
			}
			nativeRaw := strings.TrimSuffix(name, filepath.Ext(name))
			normNative, err := normalizeLanNative(nativeRaw)
			if err != nil {
				return nil, fmt.Errorf("invalid LAN binding filename %q: %w", name, err)
			}
			binding, found, err := readLanBindingFile(filepath.Join(platformDir, name), platform, normNative)
			if err != nil {
				return nil, err
			}
			if found && binding.Project == normProject {
				result = append(result, binding)
			}
		}
	}

	sort.Slice(result, func(i, j int) bool {
		if result[i].Platform != result[j].Platform {
			return result[i].Platform < result[j].Platform
		}
		return result[i].Native < result[j].Native
	})
	return result, nil
}
