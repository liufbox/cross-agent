package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"

	"agentlink/internal/team"
)

type agyMemberTitle struct {
	Native      string `json:"native,omitempty"`
	NativeExact bool   `json:"native_exact,omitempty"`
	Manual      string `json:"manual,omitempty"`
}

func (c *command) teamAGYSessionName(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team session-name", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	name := fs.String("name", "", "manual name for this Antigravity root conversation")
	clear := fs.Bool("clear", false, "clear the manual name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var nameUsed bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "name" {
			nameUsed = true
		}
	})
	if fs.NArg() != 0 || *clear == nameUsed || nameUsed && strings.TrimSpace(*name) == "" {
		return errors.New("team session-name requires exactly one of --name \"名称\" or --clear")
	}
	clean := cleanTeamSessionName(*name)
	if nameUsed && (clean == "" || clean != strings.TrimSpace(*name)) {
		return errors.New("team session-name --name must be a nonblank safe name of at most 128 characters")
	}
	req, response, home, err := c.whoamiAGYRoot(ctx)
	if err != nil {
		return err
	}
	if err := writeAGYMemberTitle(home, response.Self.Project, response.Self.ID, req.Native, func(title *agyMemberTitle) {
		if *clear {
			title.Manual = ""
		} else {
			title.Manual = clean
		}
	}); err != nil {
		return err
	}
	return printTeamValue(c.stdout, map[string]string{"project": response.Self.Project, "member_id": response.Self.ID, "state": "SAVED"})
}

func (c *command) whoamiAGYRoot(ctx context.Context) (team.Request, team.Response, string, error) {
	platform, native, err := c.teamRuntimeIdentity("antigravity")
	if err != nil || platform != "antigravity" || !uuidPattern.MatchString(native) {
		return team.Request{}, team.Response{}, "", errors.New("team session-name requires the current Antigravity root conversation with matching UUIDs")
	}
	root := strings.TrimSpace(c.getenv("ANTIGRAVITY_ROOT_CONVERSATION_ID"))
	if !uuidPattern.MatchString(root) || !strings.EqualFold(native, root) {
		return team.Request{}, team.Response{}, "", errors.New("team session-name requires the current Antigravity root conversation with matching UUIDs")
	}
	home, err := teamHomeCLI()
	if err != nil {
		return team.Request{}, team.Response{}, "", err
	}
	req, err := teamIdentity(home, platform, native)
	if err != nil {
		return team.Request{}, team.Response{}, "", err
	}
	req.Op = "whoami"
	response, err := teamCallCLI(ctx, home, req)
	if err != nil {
		return team.Request{}, team.Response{}, "", err
	}
	if response.Self.State != "READY" || response.Self.Platform != "antigravity" || !uuidPattern.MatchString(response.Self.ID) || !uuidPattern.MatchString(response.Self.Project) {
		return team.Request{}, team.Response{}, "", errors.New("team session-name requires a READY Antigravity whoami identity")
	}
	return req, response, home, nil
}

func readAGYMemberTitle(home, project, memberID, native string) (name, source, exact string) {
	path, err := agyMemberTitlePath(home, project, memberID, native)
	if err != nil {
		return "", "", ""
	}
	var title agyMemberTitle
	if err := readAGYTitleFile(path, &title); err != nil {
		return "", "", ""
	}
	if title.Native != "" {
		clean := cleanTeamSessionName(title.Native)
		if clean != "" {
			if title.NativeExact && clean == title.Native {
				exact = clean
			}
			return clean, "agy", exact
		}
	}
	if title.Manual != "" {
		clean := cleanTeamSessionName(title.Manual)
		if clean != "" {
			if clean == title.Manual {
				exact = clean
			}
			return clean, "agy_manual", exact
		}
	}
	return "", "", ""
}

func cacheAGYMemberTitle(home string, member team.Member, native, value string) error {
	clean := cleanTeamSessionName(value)
	return writeAGYMemberTitle(home, member.Project, member.ID, native, func(title *agyMemberTitle) {
		title.Native = clean
		title.NativeExact = clean != "" && clean == value
	})
}

func writeAGYMemberTitle(home, project, memberID, native string, update func(*agyMemberTitle)) error {
	path, err := agyMemberTitlePath(home, project, memberID, native)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := ensureAGYPrivateDir(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := ensureAGYPrivateDir(dir); err != nil {
		return err
	}
	unlock, err := lockStateFile(filepath.Join(dir, ".update"))
	if err != nil {
		return err
	}
	defer unlock()
	var title agyMemberTitle
	if err := readAGYTitleFile(path, &title); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("could not read Antigravity title")
	}
	update(&title)
	if title.Native == "" {
		title.NativeExact = false
	}
	if title.Native == "" && title.Manual == "" {
		return removeAGYTitleFile(path)
	}
	data, err := json.Marshal(title)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".title-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := writeReservedFile(tmp, append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return errors.New("invalid Antigravity title file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(tmpPath, path)
}

func agyMemberTitlePath(home, project, memberID, native string) (string, error) {
	if !filepath.IsAbs(home) || !uuidPattern.MatchString(project) || !uuidPattern.MatchString(memberID) || !uuidPattern.MatchString(native) {
		return "", errors.New("invalid Antigravity title identity")
	}
	key := strings.ToLower(project) + "\x00" + strings.ToLower(memberID) + "\x00" + strings.ToLower(native)
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(home, "agy-titles", strings.ToLower(project), hex.EncodeToString(sum[:])+".json"), nil
}

func readAGYTitleFile(path string, title *agyMemberTitle) error {
	if err := checkAGYTitlePath(path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 2048 {
		return errors.New("invalid Antigravity title file")
	}
	if err := readLimitedJSONFile(path, title, true); err != nil {
		return err
	}
	if title.Native != "" && cleanTeamSessionName(title.Native) != title.Native || title.Manual != "" && cleanTeamSessionName(title.Manual) != title.Manual || title.Native == "" && title.NativeExact {
		return errors.New("invalid Antigravity title file")
	}
	return nil
}

func checkAGYTitlePath(path string) error {
	dir, base := filepath.Dir(path), filepath.Dir(filepath.Dir(path))
	for _, candidate := range []string{base, dir} {
		info, err := os.Lstat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("invalid Antigravity title directory")
		}
		if err := checkAGYPrivateDir(candidate, info); err != nil {
			return errors.New("invalid Antigravity title directory")
		}
	}
	return nil
}

func removeAGYTitleFile(path string) error {
	if err := checkAGYTitlePath(path); err != nil {
		return err
	}
	if info, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	} else if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid Antigravity title file")
	}
	return os.Remove(path)
}
