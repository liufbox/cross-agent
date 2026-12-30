package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agentlink/internal/team"
)

const teamRuntimeExeName = "runtime-exe.json"

type teamRuntimeExe struct {
	Executable string `json:"executable"`
	Source     string `json:"source"`
	PID        int    `json:"pid,omitempty"`
	UpdatedAt  int64  `json:"updated_at"`
}

func currentCanonicalExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return canonicalLocalPath(exe)
}

func sameCanonicalLocalPath(a, b string) bool {
	ca := strings.TrimSpace(a)
	cb := strings.TrimSpace(b)
	if ca == "" || cb == "" {
		return false
	}
	ca = filepath.Clean(ca)
	cb = filepath.Clean(cb)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func writeTeamRuntimeExe(home, exe, source string, pid int) error {
	if strings.TrimSpace(home) == "" {
		return errors.New("team home is empty")
	}
	canon, err := canonicalLocalPath(exe)
	if err != nil {
		return err
	}
	if strings.TrimSpace(source) == "" {
		source = "cli"
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	rec := teamRuntimeExe{
		Executable: canon,
		Source:     source,
		PID:        pid,
		UpdatedAt:  time.Now().Unix(),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	target := filepath.Join(home, teamRuntimeExeName)
	tmp, err := os.CreateTemp(home, ".runtime-exe-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, target)
}

func readTeamRuntimeExe(home string) (teamRuntimeExe, error) {
	if strings.TrimSpace(home) == "" {
		return teamRuntimeExe{}, errors.New("team home is empty")
	}
	raw, err := os.ReadFile(filepath.Join(home, teamRuntimeExeName))
	if err != nil {
		return teamRuntimeExe{}, err
	}
	var rec teamRuntimeExe
	if err := json.Unmarshal(raw, &rec); err != nil {
		return teamRuntimeExe{}, err
	}
	rec.Executable = strings.TrimSpace(rec.Executable)
	if rec.Executable == "" || !filepath.IsAbs(rec.Executable) || isUNCPath(rec.Executable) {
		return teamRuntimeExe{}, errors.New("runtime-exe.json contains an invalid executable path")
	}
	return rec, nil
}

// teamServiceRegistrationState returns one of:
// - "absent": team-service.json definitively does not exist
// - "live": running service passed protocol and health-probe checks (with optional serviceExe)
// - "uncertain": discovery file exists or stat failed, and live service could not be confirmed
func teamServiceRegistrationState(ctx context.Context, home string) (string, string) {
	discPath := filepath.Join(home, teamDiscoveryName)
	if _, err := os.Stat(discPath); err != nil {
		if os.IsNotExist(err) {
			return "absent", ""
		}
		return "uncertain", ""
	}
	discovery, err := readTeamDiscovery(discPath)
	if err != nil {
		return "uncertain", ""
	}
	probeCtx, cancel := context.WithTimeout(ctx, teamMonitorProbeTimeout)
	defer cancel()
	client := &http.Client{
		Timeout:       teamMonitorProbeTimeout,
		Transport:     teamLoopbackTransport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if err := verifyTeamService(probeCtx, client, discovery); err != nil {
		return "uncertain", ""
	}
	var resp team.Response
	if err := teamHTTPCall(probeCtx, client, discovery, team.Request{Op: "health-probe"}, &resp); err != nil {
		return "uncertain", ""
	}
	if resp.State != "READY" {
		return "uncertain", ""
	}
	return "live", strings.TrimSpace(resp.ServiceExecutable)
}

func maybeRegisterTeamRuntimeExe(ctx context.Context, home, source string) {
	exe, err := currentCanonicalExecutable()
	if err != nil {
		return
	}
	state, serviceExe := teamServiceRegistrationState(ctx, home)
	switch state {
	case "absent":
		_ = writeTeamRuntimeExe(home, exe, source, os.Getpid())
	case "live":
		if serviceExe != "" && sameCanonicalLocalPath(exe, serviceExe) {
			if existing, err := readTeamRuntimeExe(home); err != nil || !sameCanonicalLocalPath(existing.Executable, exe) {
				_ = writeTeamRuntimeExe(home, exe, source, os.Getpid())
			}
		}
	default:
		// "uncertain": never overwrite existing registration.
	}
}
