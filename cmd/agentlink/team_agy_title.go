package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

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
	syncAll := fs.Bool("sync", false, "sync native titles for all active Antigravity members from local ConversationService")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var nameUsed bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "name" {
			nameUsed = true
		}
	})
	modes := 0
	for _, used := range []bool{nameUsed, *clear, *syncAll} {
		if used {
			modes++
		}
	}
	if fs.NArg() != 0 || modes != 1 || nameUsed && strings.TrimSpace(*name) == "" {
		return errors.New("team session-name requires exactly one of --name \"名称\", --clear, or --sync")
	}
	if *syncAll {
		return c.syncAllAGYMemberTitles(ctx)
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

func fetchAGYConversationTitle(ctx context.Context, getenv func(string) string, conversationID string) (string, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	conversationID = strings.ToLower(strings.TrimSpace(conversationID))
	if !uuidPattern.MatchString(conversationID) {
		return "", false
	}
	addr := strings.TrimSpace(getenv("ANTIGRAVITY_LS_ADDRESS"))
	csrf := strings.TrimSpace(getenv("ANTIGRAVITY_CSRF_TOKEN"))
	if addr == "" || csrf == "" {
		return "", false
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", false
	}
	lowerHost := strings.ToLower(host)
	if lowerHost != "127.0.0.1" && lowerHost != "localhost" && lowerHost != "::1" {
		return "", false
	}
	callCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	body, err := json.Marshal(map[string]string{"conversationId": conversationID})
	if err != nil {
		return "", false
	}
	endpoint := "http://" + net.JoinHostPort(host, portStr) + "/product.v1.ConversationService/GetConversation"
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("x-antigravity-csrf-token", csrf)
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 1500 * time.Millisecond, Transport: transport}
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", false
	}
	var parsed struct {
		Annotations struct {
			Title string `json:"title"`
		} `json:"annotations"`
		State struct {
			Summary string `json:"summary"`
		} `json:"state"`
		Conversation struct {
			Annotations struct {
				Title string `json:"title"`
			} `json:"annotations"`
			State struct {
				Summary string `json:"summary"`
			} `json:"state"`
		} `json:"conversation"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", false
	}
	title := strings.TrimSpace(parsed.Annotations.Title)
	if title == "" {
		title = strings.TrimSpace(parsed.Conversation.Annotations.Title)
	}
	if title == "" {
		title = strings.TrimSpace(parsed.State.Summary)
	}
	if title == "" {
		title = strings.TrimSpace(parsed.Conversation.State.Summary)
	}
	if title == "" {
		return "", false
	}
	return title, true
}

func syncAGYMemberNativeTitle(ctx context.Context, home string, member team.Member, native string, getenv func(string) string) {
	if member.Platform != "antigravity" || member.State != "READY" ||
		!uuidPattern.MatchString(member.ID) || !uuidPattern.MatchString(member.Project) ||
		!uuidPattern.MatchString(native) {
		return
	}
	if title, ok := fetchAGYConversationTitle(ctx, getenv, native); ok {
		_ = cacheAGYMemberTitle(home, member, native, title)
	}
}

func (c *command) syncAllAGYMemberTitles(ctx context.Context) error {
	getenv := c.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.TrimSpace(getenv("ANTIGRAVITY_LS_ADDRESS")) == "" || strings.TrimSpace(getenv("ANTIGRAVITY_CSRF_TOKEN")) == "" {
		return errors.New("team session-name --sync requires ANTIGRAVITY_LS_ADDRESS and ANTIGRAVITY_CSRF_TOKEN")
	}
	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	dbPath, err := filepath.Abs(filepath.Join(home, "team.db"))
	if err != nil {
		return err
	}
	p := filepath.ToSlash(filepath.Clean(dbPath))
	u := url.URL{Scheme: "file"}
	if runtime.GOOS == "windows" && len(p) >= 3 && p[1] == ':' && p[2] == '/' {
		u.Path = "/" + p
	} else {
		u.Path = p
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(2500)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(context.Background(), `PRAGMA query_only=ON`); err != nil {
		return err
	}
	var hasExits bool
	_ = db.QueryRowContext(context.Background(), `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='member_exits')`).Scan(&hasExits)
	exitJoin := ""
	exitFilter := ""
	if hasExits {
		exitJoin = ` LEFT JOIN member_exits e ON e.member_id=m.id`
		exitFilter = ` AND COALESCE(e.state,'') IN ('','HANDOFF')`
	}
	rows, err := db.QueryContext(context.Background(), `SELECT m.id,m.project,m.native,m.alias FROM members m`+exitJoin+` WHERE m.platform='antigravity' AND m.state='READY' AND m.native NOT LIKE 'retired:%'`+exitFilter)
	if err != nil {
		return err
	}
	defer rows.Close()
	type target struct {
		id, project, native, alias string
	}
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.id, &t.project, &t.native, &t.alias); err != nil {
			return err
		}
		targets = append(targets, t)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	synced := 0
	for _, t := range targets {
		title, ok := fetchAGYConversationTitle(ctx, getenv, t.native)
		if !ok {
			continue
		}
		if err := cacheAGYMemberTitle(home, team.Member{ID: t.id, Project: t.project, Platform: "antigravity", Alias: t.alias, State: "READY"}, t.native, title); err == nil {
			synced++
		}
	}
	return printTeamValue(c.stdout, map[string]int{"synced": synced, "total": len(targets)})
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
