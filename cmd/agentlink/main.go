package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"agentlink/internal/native"
	"agentlink/internal/probe"
)

const defaultAddr = "127.0.0.1:17861"
const maxResponseBytes = 1 << 20

var uuidPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type command struct {
	baseURL string
	stdout  io.Writer
	stderr  io.Writer
	getenv  func(string) string
	client  *http.Client
}

type bindingFile struct {
	Binding  string `json:"binding"`
	Token    string `json:"token"`
	Project  string `json:"project"`
	Platform string `json:"platform"`
	NativeID string `json:"native_id"`
}

type adapterFile struct {
	Token    string `json:"token"`
	Platform string `json:"platform"`
	Binding  string `json:"binding"`
}

type inviteFile struct {
	Token    string `json:"token"`
	Project  string `json:"project"`
	Platform string `json:"platform"`
}

type connectManifest struct {
	ProjectID      string          `json:"project_id"`
	Addr           string          `json:"addr"`
	Directory      string          `json:"directory"`
	Slots          []connectSlot   `json:"slots"`
	DisplayName    string          `json:"display_name,omitempty"`
	BrokerPID      json.RawMessage `json:"broker_pid,omitempty"`
	JoinCommand    json.RawMessage `json:"join_command,omitempty"`
	ConnectCommand json.RawMessage `json:"connect_command,omitempty"`
}

type connectSlot struct {
	Name           string `json:"name"`
	Platform       string `json:"platform"`
	InvitationPath string `json:"invitation_path"`
	BindingPath    string `json:"binding_path"`
}

type whoamiResponse struct {
	Binding  string `json:"binding"`
	Project  string `json:"project"`
	Platform string `json:"platform"`
	State    string `json:"state"`
}

type wireRequest struct {
	Binding   string `json:"binding,omitempty"`
	Project   string `json:"project,omitempty"`
	Platform  string `json:"platform,omitempty"`
	NativeID  string `json:"native_id,omitempty"`
	Challenge string `json:"challenge,omitempty"`
	Target    string `json:"target,omitempty"`
	Text      string `json:"text,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Ticket    string `json:"ticket,omitempty"`
	CallID    string `json:"call_id,omitempty"`
	Model     string `json:"model,omitempty"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := command{baseURL: "http://" + defaultAddr, stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv}
	if err := c.run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func (c *command) run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: agentlink <serve|bind|adapter|invite|join|connect|main|challenge|inspect|bridge|agy-hook|team|ack|status|send|ask|report|reply|accept>")
	}
	if c.getenv == nil {
		c.getenv = os.Getenv
	}
	if c.stdout == nil {
		c.stdout = io.Discard
	}
	if c.stderr == nil {
		c.stderr = io.Discard
	}
	if c.baseURL == "" {
		c.baseURL = "http://" + defaultAddr
	}
	switch args[0] {
	case "serve":
		return c.serve(ctx, args[1:])
	case "bind":
		return c.adminOperation(ctx, "bind", args[1:])
	case "adapter":
		return c.adminOperation(ctx, "adapter", args[1:])
	case "invite":
		return c.adminOperation(ctx, "invite", args[1:])
	case "join":
		return c.join(ctx, args[1:])
	case "connect":
		return c.connect(ctx, args[1:])
	case "main", "challenge":
		return c.adminOperation(ctx, args[0], args[1:])
	case "inspect":
		return c.adminOperation(ctx, "inspect", args[1:])
	case "bridge":
		return c.bridge(ctx, args[1:])
	case "agy-hook":
		return c.agyHook(ctx, args[1:])
	case "team":
		return c.team(ctx, args[1:])
	case "ack", "status", "send", "ask", "report", "reply", "accept":
		return c.sessionOperation(ctx, args[0], args[1:])
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func (c *command) serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	addr := fs.String("addr", defaultAddr, "loopback listen address")
	adminPath := fs.String("admin-file", "", "private file for generated admin token")
	statePath := fs.String("state-file", "", "persistent probe state file")
	restore := fs.Bool("restore", false, "restore persistent probe state")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *adminPath == "" {
		return errors.New("usage: agentlink serve --admin-file path [--addr 127.0.0.1:port] [--state-file path [--restore]]")
	}
	if *restore && *statePath == "" {
		return errors.New("--restore requires --state-file")
	}
	if err := validateListenAddr(*addr); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	var handler http.Handler
	var unlock func()
	if *statePath == "" {
		token, err := randomToken()
		if err != nil {
			return err
		}
		if err := writePrivateFile(*adminPath, []byte(token+"\n")); err != nil {
			return fmt.Errorf("create admin credential: %w", err)
		}
		defer os.Remove(*adminPath)
		handler = probe.New(token)
	} else {
		unlock, err = lockStateFile(*statePath)
		if err != nil {
			return err
		}
		defer unlock()
		var token string
		credentialCreated := false
		if *restore {
			token, err = readToken(*adminPath)
			if err != nil {
				return err
			}
		} else {
			token, err = randomToken()
			if err != nil {
				return err
			}
			if err = writePrivateFile(*adminPath, []byte(token+"\n")); err != nil {
				return fmt.Errorf("create admin credential: %w", err)
			}
			credentialCreated = true
		}
		handler, err = probe.OpenPersistent(token, *statePath, !*restore)
		if err != nil {
			if credentialCreated {
				_ = os.Remove(*adminPath)
			}
			return err
		}
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(ln) }()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = server.Shutdown(shutdownCtx)
		if err != nil {
			return err
		}
		serveErr := <-errCh
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			return serveErr
		}
		return nil
	case err = <-errCh:
		_ = server.Close()
		return err
	}
}

func validateListenAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" || port == "" {
		return errors.New("listen address must use 127.0.0.1 and a port")
	}
	return nil
}

func (c *command) adminOperation(ctx context.Context, op string, args []string) error {
	fs := flag.NewFlagSet(op, flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	addr := fs.String("addr", c.defaultAddr(), "broker loopback address")
	adminPath := fs.String("admin-file", "", "admin credential file")
	project := fs.String("project", "", "project name")
	platform := fs.String("platform", "", "native platform")
	nativeID := fs.String("native-id", "", "native session UUID")
	binding := fs.String("binding", "", "binding ID")
	output := fs.String("out", "", "private output file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.useAddr(*addr); err != nil {
		return err
	}
	if fs.NArg() != 0 || *adminPath == "" {
		return fmt.Errorf("%s requires --admin-file", op)
	}
	var body any
	saveTo := ""
	switch op {
	case "bind":
		if *project == "" || !validPlatform(*platform) || !uuidPattern.MatchString(*nativeID) || *output == "" {
			return errors.New("bind requires --project, a valid --platform, UUID --native-id, and --out")
		}
		body = map[string]string{"project": *project, "platform": *platform, "native_id": *nativeID}
		saveTo = *output
	case "adapter":
		if !validPlatform(*platform) || *output == "" {
			return errors.New("adapter requires a valid --platform and --out")
		}
		request := map[string]string{"platform": *platform}
		if *binding != "" {
			request["binding"] = *binding
		}
		body, saveTo = request, *output
	case "invite":
		if *project == "" || !validPlatform(*platform) || *output == "" {
			return errors.New("invite requires --project, a valid --platform, and --out")
		}
		body = map[string]string{"project": *project, "platform": *platform}
		saveTo = *output
	case "main", "challenge":
		if *binding == "" {
			return fmt.Errorf("%s requires --binding", op)
		}
		body = map[string]string{"binding": *binding}
	case "inspect":
		if *project == "" {
			return errors.New("inspect requires --project")
		}
		body = map[string]string{"project": *project}
	default:
		return fmt.Errorf("unsupported admin operation %q", op)
	}
	token, err := readToken(*adminPath)
	if err != nil {
		return err
	}
	var reserved *os.File
	committed := false
	if saveTo != "" {
		reserved, err = reservePrivateFile(saveTo)
		if err != nil {
			return fmt.Errorf("reserve private response file: %w", err)
		}
		defer func() {
			_ = reserved.Close()
			if !committed {
				_ = os.Remove(reserved.Name())
			}
		}()
	}
	response, err := c.post(ctx, op, token, body)
	if err != nil {
		return err
	}
	if saveTo != "" {
		if err := writeReservedFile(reserved, append(response, '\n')); err != nil {
			return fmt.Errorf("save private response: %w", err)
		}
		committed = true
		return nil
	}
	return printJSON(c.stdout, response)
}

func (c *command) join(ctx context.Context, args []string) error {
	return c.joinWithOutput(ctx, args, false)
}

func (c *command) joinWithOutput(ctx context.Context, args []string, asConnect bool) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	addr := fs.String("addr", c.defaultAddr(), "broker loopback address")
	invitePath := fs.String("invite-file", "", "invite credential file")
	outPath := fs.String("out", "", "private binding file")
	ticket := fs.String("ticket", "", "single-use Antigravity hook ticket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.useAddr(*addr); err != nil {
		return err
	}
	if fs.NArg() != 0 || *invitePath == "" || *outPath == "" {
		return errors.New("join requires --invite-file and --out")
	}
	var invitation inviteFile
	if err := readJSONFile(*invitePath, &invitation); err != nil {
		return fmt.Errorf("read invite file: %w", err)
	}
	if invitation.Token == "" || invitation.Project == "" || !validPlatform(invitation.Platform) {
		return errors.New("invalid invite file")
	}
	reserved, err := reservePrivateFile(*outPath)
	if err != nil {
		return fmt.Errorf("reserve binding output: %w", err)
	}
	committed := false
	defer func() {
		_ = reserved.Close()
		if !committed {
			_ = os.Remove(reserved.Name())
		}
	}()
	req := wireRequest{Project: invitation.Project, Platform: invitation.Platform}
	if invitation.Platform == "antigravity" {
		if *ticket == "" {
			return errors.New("Antigravity join requires a hook ticket")
		}
		req.Ticket = *ticket
	} else {
		if *ticket != "" {
			return errors.New("--ticket is only valid for Antigravity")
		}
		id, err := c.nativeIdentity(invitation.Platform)
		if err != nil {
			return err
		}
		req.NativeID = id
	}
	response, err := c.post(ctx, "join", invitation.Token, req)
	if err != nil {
		return err
	}
	var binding bindingFile
	if err := json.Unmarshal(response, &binding); err != nil {
		return fmt.Errorf("invalid join response: %w", err)
	}
	if binding.Binding == "" || binding.Token == "" || binding.Project != invitation.Project || binding.Platform != invitation.Platform {
		return errors.New("join response did not include a valid binding")
	}
	if err := writeReservedFile(reserved, append(response, '\n')); err != nil {
		return fmt.Errorf("save private binding: %w", err)
	}
	committed = true
	if asConnect {
		return c.printConnectResult(whoamiResponse{Binding: binding.Binding, Project: binding.Project, Platform: binding.Platform, State: "PENDING"})
	}
	_, err = fmt.Fprintln(c.stdout, binding.Binding)
	return err
}

func (c *command) connect(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	manifestPath := fs.String("manifest", "", "public project manifest")
	slotName := fs.String("slot", "", "named native session slot")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *manifestPath == "" || *slotName == "" {
		return errors.New("connect requires --manifest and --slot")
	}
	var manifest connectManifest
	if err := readLimitedJSONFile(*manifestPath, &manifest, false); err != nil {
		return fmt.Errorf("read project manifest: %w", err)
	}
	if !uuidPattern.MatchString(manifest.ProjectID) || manifest.Addr == "" || manifest.Directory == "" || len(manifest.Slots) == 0 {
		return errors.New("invalid project manifest")
	}
	if err := c.useAddr(manifest.Addr); err != nil {
		return fmt.Errorf("invalid manifest broker address: %w", err)
	}
	manifestAbs, err := filepath.Abs(*manifestPath)
	if err != nil {
		return err
	}
	manifestAbs, err = filepath.EvalSymlinks(manifestAbs)
	if err != nil {
		return fmt.Errorf("resolve project manifest: %w", err)
	}
	root := manifest.Directory
	if !filepath.IsAbs(root) {
		root = filepath.Join(filepath.Dir(manifestAbs), root)
	}
	root, err = filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return fmt.Errorf("resolve project directory: %w", err)
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return errors.New("manifest directory is not an accessible directory")
	}
	if !samePath(filepath.Dir(manifestAbs), root) {
		return errors.New("public manifest must be stored in its project directory")
	}

	var selected *connectSlot
	seen := make(map[string]bool, len(manifest.Slots))
	for i := range manifest.Slots {
		slot := &manifest.Slots[i]
		if slot.Name == "" || seen[slot.Name] {
			return errors.New("manifest contains an empty or duplicate slot name")
		}
		seen[slot.Name] = true
		if slot.Name == *slotName {
			selected = slot
		}
	}
	if selected == nil {
		return fmt.Errorf("manifest has no slot named %q", *slotName)
	}
	if selected.Platform != "codex" && selected.Platform != "claude" {
		return fmt.Errorf("manifest slot %q uses unsupported platform", selected.Name)
	}
	if selected.InvitationPath == "" || selected.BindingPath == "" {
		return fmt.Errorf("manifest slot %q has incomplete paths", selected.Name)
	}
	invitationPath, err := resolveConnectPath(root, selected.InvitationPath)
	if err != nil {
		return fmt.Errorf("invalid invitation path: %w", err)
	}
	bindingPath, err := resolveConnectPath(root, selected.BindingPath)
	if err != nil {
		return fmt.Errorf("invalid binding path: %w", err)
	}
	if samePath(invitationPath, bindingPath) {
		return errors.New("invitation and binding paths must be distinct")
	}
	if info, err := os.Stat(invitationPath); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("invitation path is not a regular file")
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect invitation path: %w", err)
	}
	info, statErr := os.Stat(bindingPath)
	if statErr == nil {
		if !info.Mode().IsRegular() {
			return errors.New("binding path is not a regular file")
		}
		var binding bindingFile
		if err := readLimitedJSONFile(bindingPath, &binding, true); err != nil {
			return fmt.Errorf("read existing binding: %w", err)
		}
		if binding.Binding == "" || binding.Token == "" || binding.Project != manifest.ProjectID || binding.Platform != selected.Platform || binding.NativeID == "" {
			return errors.New("existing binding does not match the manifest slot")
		}
		nativeID, err := c.nativeIdentity(selected.Platform)
		if err != nil {
			return err
		}
		if nativeID != binding.NativeID {
			return errors.New("runtime identity does not match the existing binding")
		}
		request := wireRequest{Binding: binding.Binding, Project: binding.Project, Platform: binding.Platform, NativeID: nativeID}
		response, err := c.post(ctx, "whoami", binding.Token, request)
		if err != nil {
			return err
		}
		var identity whoamiResponse
		if err := json.Unmarshal(response, &identity); err != nil {
			return fmt.Errorf("invalid whoami response: %w", err)
		}
		if identity.Binding != binding.Binding || identity.Project != binding.Project || identity.Platform != binding.Platform || identity.State == "" {
			return errors.New("whoami response does not match the existing binding")
		}
		return c.printConnectResult(identity)
	}
	if !os.IsNotExist(statErr) {
		return fmt.Errorf("inspect binding path: %w", statErr)
	}
	var invitation inviteFile
	if err := readLimitedJSONFile(invitationPath, &invitation, true); err != nil {
		return fmt.Errorf("read invite file: %w", err)
	}
	if invitation.Token == "" || invitation.Project != manifest.ProjectID || invitation.Platform != selected.Platform {
		return errors.New("invite does not match the manifest project and platform")
	}
	joinArgs := []string{"--addr", manifest.Addr, "--invite-file", invitationPath, "--out", bindingPath}
	return c.joinWithOutput(ctx, joinArgs, true)
}

func (c *command) printConnectResult(result whoamiResponse) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return printJSON(c.stdout, data)
}

func resolveConnectPath(root, raw string) (string, error) {
	candidate := raw
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	candidate = filepath.Clean(candidate)
	if !pathWithin(root, candidate) {
		return "", errors.New("path escapes the project directory")
	}
	info, lstatErr := os.Lstat(candidate)
	if lstatErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("symbolic-link slot paths are not allowed")
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if !os.IsNotExist(err) || !os.IsNotExist(lstatErr) {
			return "", err
		}
		parent, parentErr := filepath.EvalSymlinks(filepath.Dir(candidate))
		if parentErr != nil {
			return "", parentErr
		}
		resolved = filepath.Join(parent, filepath.Base(candidate))
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	if !pathWithin(root, resolved) {
		return "", errors.New("resolved path escapes the project directory")
	}
	return resolved, nil
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func samePath(a, b string) bool {
	if filepath.Separator == '\\' {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func (c *command) sessionOperation(ctx context.Context, op string, args []string) error {
	fs := flag.NewFlagSet(op, flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	addr := fs.String("addr", c.defaultAddr(), "broker loopback address")
	bindingPath := fs.String("binding-file", "", "session binding credential file")
	target := fs.String("target", "", "target binding")
	textValue := fs.String("text", "", "message text")
	challenge := fs.String("challenge", "", "probe challenge")
	ref := fs.String("ref", "", "message reference")
	ticket := fs.String("ticket", "", "single-use Antigravity hook ticket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.useAddr(*addr); err != nil {
		return err
	}
	if fs.NArg() != 0 || *bindingPath == "" {
		return fmt.Errorf("%s requires --binding-file", op)
	}
	var binding bindingFile
	if err := readJSONFile(*bindingPath, &binding); err != nil {
		return fmt.Errorf("read binding file: %w", err)
	}
	if binding.Binding == "" || binding.Token == "" || binding.Project == "" || !validPlatform(binding.Platform) {
		return errors.New("invalid binding file")
	}
	req := wireRequest{Binding: binding.Binding, Project: binding.Project, Platform: binding.Platform, Target: *target, Text: *textValue, Challenge: *challenge, Ref: *ref}
	if binding.Platform == "antigravity" {
		if *ticket == "" {
			return errors.New("Antigravity command requires a hook ticket")
		}
		req.Ticket = *ticket
	} else {
		if *ticket != "" {
			return errors.New("--ticket is only valid for Antigravity")
		}
		id, err := c.nativeIdentity(binding.Platform)
		if err != nil {
			return err
		}
		if binding.NativeID != id {
			return errors.New("runtime identity does not match the binding")
		}
		req.NativeID = id
	}
	switch op {
	case "ack":
		if (*challenge == "") == (*ref == "") {
			return errors.New("ack requires exactly one of --challenge or --ref")
		}
	case "status":
		if *target != "" || *textValue != "" || *challenge != "" || *ref != "" {
			return errors.New("status accepts only --binding-file")
		}
	case "send":
		if *target == "" || *textValue == "" {
			return errors.New("send requires --target and --text")
		}
	case "ask", "report", "reply", "accept":
		if *target == "" || *ref == "" || *textValue == "" {
			return fmt.Errorf("%s requires --target, --ref, and --text", op)
		}
	}
	response, err := c.post(ctx, op, binding.Token, req)
	if err != nil {
		return err
	}
	return printJSON(c.stdout, response)
}

func (c *command) nativeIdentity(platform string) (string, error) {
	var key string
	switch platform {
	case "codex":
		key = "CODEX_THREAD_ID"
	case "claude":
		key = "CLAUDE_CODE_SESSION_ID"
	case "antigravity":
		return "", errors.New("Antigravity identity must come from a PreToolUse ticket")
	default:
		return "", errors.New("unsupported platform")
	}
	value := strings.TrimSpace(c.getenv(key))
	if value == "" {
		return "", fmt.Errorf("runtime identity %s is unavailable", key)
	}
	return value, nil
}

func (c *command) bridge(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("bridge", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	addr := fs.String("addr", c.defaultAddr(), "broker loopback address")
	adapterPath := fs.String("adapter-file", "", "adapter credential file")
	exe := fs.String("exe", "", "native executable path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := c.useAddr(*addr); err != nil {
		return err
	}
	if fs.NArg() != 0 || *adapterPath == "" {
		return errors.New("bridge requires --adapter-file")
	}
	var adapter adapterFile
	if err := readJSONFile(*adapterPath, &adapter); err != nil {
		return fmt.Errorf("read adapter file: %w", err)
	}
	if adapter.Token == "" || !validPlatform(adapter.Platform) || adapter.Platform == "claude" && adapter.Binding == "" {
		return errors.New("invalid adapter file")
	}
	return native.Run(ctx, adapter.Platform, c.baseURL, adapter.Token, adapter.Binding, *exe)
}

func (c *command) post(ctx context.Context, op, token string, body any) ([]byte, error) {
	if token == "" {
		return nil, errors.New("empty credential")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.baseURL, "/")+"/v1/"+url.PathEscape(op), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	client := c.client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	response, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(response) > maxResponseBytes {
		return nil, errors.New("server response too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("server returned HTTP %d", resp.StatusCode)
	}
	if !json.Valid(response) {
		return nil, errors.New("server returned invalid JSON")
	}
	return response, nil
}

func readJSONFile(path string, dest any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dest)
}

func readLimitedJSONFile(path string, dest any, strict bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil {
		return err
	}
	if len(data) > 1<<20 {
		return errors.New("JSON file too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if strict {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(dest); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func readToken(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read admin credential: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("empty admin credential")
	}
	return token, nil
}

func writePrivateFile(path string, data []byte) error {
	f, err := reservePrivateFile(path)
	if err != nil {
		return err
	}
	err = writeReservedFile(f, data)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(f.Name())
		if err != nil {
			return err
		}
		return closeErr
	}
	return nil
}

func randomToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func validPlatform(platform string) bool {
	return platform == "codex" || platform == "claude" || platform == "antigravity"
}

func (c *command) useAddr(addr string) error {
	if err := validateListenAddr(addr); err != nil {
		return err
	}
	c.baseURL = "http://" + addr
	return nil
}

func (c *command) defaultAddr() string {
	if strings.HasPrefix(c.baseURL, "http://") {
		addr := strings.TrimPrefix(c.baseURL, "http://")
		if validateListenAddr(addr) == nil {
			return addr
		}
	}
	return defaultAddr
}

func flagSet(name string, output io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(output)
	return fs
}

func reservePrivateFile(path string) (*os.File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return nil, err
	}
	return os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
}

func writeReservedFile(file *os.File, data []byte) error {
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	return nil
}

func printJSON(out io.Writer, data []byte) error {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	redactJSONSecrets(value)
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func redactJSONSecrets(value any) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			switch strings.ToLower(key) {
			case "token", "ticket", "secret", "credential":
				delete(v, key)
			default:
				redactJSONSecrets(child)
			}
		}
	case []any:
		for _, child := range v {
			redactJSONSecrets(child)
		}
	}
}
