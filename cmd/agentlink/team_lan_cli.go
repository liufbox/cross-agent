package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentlink/internal/team"
)

const (
	teamLanMaxCodeBytes     = 64 << 10
	teamLanMaxSnapshotBytes = lanMaxSnapshotBytes
	teamLanMaxResponseBytes = lanMaxSnapshotBytes
)

const teamLanUsage = `usage: agentlink team lan <subcommand> [flags]

Subcommands:
  status         [--project <UUID>]
  team-init      --name "<Team>" [--directory <url>] [--machine-name "<MachineName>"]
  register       (--code-stdin | --file <path> | --from-package) [--name "<MachineName>"]
  rename         --name "<MachineName>"
  set-directory    --directory-url "<url>"
  rotate-team-code
  unregister       [--force]
  share          --project <UUID> [--rotate-token]
  unshare        --project <UUID> [--force]
  allowlist      --project <UUID> (--machines id1,id2 | --all)
  attach         (--code-stdin | --file <path>)
  detach         --project <UUID>
  backup         --project <UUID> (--on | --off | --now | --status)
  migrate        --project <UUID>
  export         --project <UUID> --out <file> [--retire]
  import         --in <file> [--activate]
  revoke-machine --machine <machine_id>

Security:
  Secrets (team codes and join codes) are never accepted as command-line arguments.
  Pass them via --code-stdin, --file <path>, or (for register) --from-package.`

var (
	teamLanCallCLI           = teamLanCall
	teamLanStdin   io.Reader = os.Stdin
)

func isTeamLanAdminOp(op string) bool {
	switch op {
	case "team-init",
		"register",
		"rename-machine",
		"set-directory",
		"rotate-team-code",
		"unregister",
		"share",
		"unshare",
		"allowlist",
		"attach",
		"detach",
		"backup",
		"migrate",
		"export",
		"import",
		"revoke-machine":
		return true
	default:
		return false
	}
}

func isTeamLanInitOp(op string) bool {
	switch op {
	case "team-init", "register", "attach", "import":
		return true
	default:
		return false
	}
}

func teamLanCall(ctx context.Context, home string, req lanLocalRequest) (lanLocalResponse, error) {
	home, err := filepath.Abs(home)
	if err != nil {
		return lanLocalResponse{}, err
	}
	if !filepath.IsAbs(home) {
		return lanLocalResponse{}, errors.New("team home must be absolute")
	}
	file := filepath.Join(home, teamDiscoveryName)
	noAutoStart := req.Op == "status"
	allowInit := isTeamLanInitOp(req.Op)

	discovery, err := readTeamDiscovery(file)
	if err != nil {
		if noAutoStart {
			if os.IsNotExist(err) {
				return lanLocalResponse{}, errors.New("team service is not running")
			}
			return lanLocalResponse{}, errors.New("team service discovery is invalid")
		}
		if !os.IsNotExist(err) {
			return lanLocalResponse{}, err
		}
		existing, err := teamStartupMode(home, allowInit)
		if err != nil {
			return lanLocalResponse{}, err
		}
		if err := startTeamService(home, existing); err != nil {
			return lanLocalResponse{}, err
		}
		discovery, err = awaitTeamDiscovery(ctx, file)
		if err != nil {
			return lanLocalResponse{}, err
		}
	}

	client := teamHTTPClient()
	if err := verifyTeamService(ctx, client, discovery); err != nil {
		if !isConnectionFailure(err) {
			return lanLocalResponse{}, err
		}
		if noAutoStart {
			return lanLocalResponse{}, errors.New("team service is not responding")
		}
		old := discovery
		existing, err := teamStartupMode(home, allowInit)
		if err != nil {
			return lanLocalResponse{}, err
		}
		if err := startTeamService(home, existing); err != nil {
			return lanLocalResponse{}, err
		}
		discovery, err = awaitChangedTeamDiscovery(ctx, file, old)
		if err != nil {
			return lanLocalResponse{}, err
		}
		if err := verifyTeamService(ctx, client, discovery); err != nil {
			return lanLocalResponse{}, err
		}
	}

	if isTeamLanAdminOp(req.Op) && req.AdminSecret == "" {
		adminKey, err := readToken(filepath.Join(home, teamMainAdminName))
		if err != nil {
			return lanLocalResponse{}, fmt.Errorf("read main admin credential: %w", err)
		}
		req.AdminSecret = adminKey
	}

	body, err := json.Marshal(req)
	if err != nil {
		return lanLocalResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, discovery.Address+teamLanLocalPath, bytes.NewReader(body))
	if err != nil {
		return lanLocalResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+discovery.Secret)

	reqClient := client
	if req.Op == "migrate" || req.Op == "export" || req.Op == "import" {
		reqClient = &http.Client{
			Timeout:       lanMigrateTimeout + 10*time.Second,
			CheckRedirect: client.CheckRedirect,
		}
	}
	resp, err := reqClient.Do(httpReq)
	if err != nil {
		return lanLocalResponse{}, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, teamLanMaxResponseBytes+1))
	if err != nil {
		return lanLocalResponse{}, err
	}
	if len(data) > teamLanMaxResponseBytes {
		return lanLocalResponse{}, errors.New("team LAN response too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &envelope) == nil && strings.TrimSpace(envelope.Error) != "" {
			return lanLocalResponse{}, fmt.Errorf("team LAN request failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(envelope.Error))
		}
		return lanLocalResponse{}, fmt.Errorf("team service returned HTTP %d", resp.StatusCode)
	}

	var out lanLocalResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return lanLocalResponse{}, errors.New("team service returned invalid LAN response")
	}
	return out, nil
}

func (c *command) teamLan(ctx context.Context, args []string) error {
	if len(args) == 0 || (len(args) == 1 && isTeamLanHelp(args[0])) {
		_, err := io.WriteString(c.stdout, teamLanUsage+"\n")
		return err
	}
	sub := args[0]
	rest := args[1:]
	if len(rest) == 1 && isTeamLanHelp(rest[0]) {
		_, err := io.WriteString(c.stdout, teamLanUsage+"\n")
		return err
	}

	errOut := c.stderr
	if errOut == nil {
		errOut = io.Discard
	}

	var (
		req          lanLocalRequest
		filterBackup bool
		filterProj   string
		filterStatus bool
	)

	switch sub {
	case "status":
		fs := newTeamLanFlagSet(sub, errOut)
		project := fs.String("project", "", "filter status to project UUID")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		p := strings.TrimSpace(*project)
		req = lanLocalRequest{Op: "status", Project: p}
		if p != "" {
			filterStatus = true
			filterProj = p
		}

	case "team-init":
		fs := newTeamLanFlagSet(sub, errOut)
		name := fs.String("name", "", "team display name")
		dirURL := fs.String("directory", "", "optional directory service URL")
		machineName := fs.String("machine-name", "", "optional display name for this machine")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		teamName := strings.TrimSpace(*name)
		if teamName == "" {
			return errors.New("team lan team-init requires --name")
		}
		req = lanLocalRequest{
			Op:           "team-init",
			Name:         teamName,
			DirectoryURL: strings.TrimSpace(*dirURL),
			MachineName:  strings.TrimSpace(*machineName),
		}

	case "rename":
		fs := newTeamLanFlagSet(sub, errOut)
		machineName := fs.String("name", "", "new display name for this machine")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		clean := strings.TrimSpace(*machineName)
		if clean == "" {
			return errors.New("team lan rename requires --name")
		}
		req = lanLocalRequest{
			Op:          "rename-machine",
			Name:        clean,
			MachineName: clean,
		}

	case "set-directory":
		fs := newTeamLanFlagSet(sub, errOut)
		dirURL := fs.String("directory-url", "", "center registry server URL (empty string clears it)")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		dirSet := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "directory-url" {
				dirSet = true
			}
		})
		if !dirSet {
			return errors.New("team lan set-directory requires --directory-url")
		}
		req = lanLocalRequest{
			Op:           "set-directory",
			DirectoryURL: strings.TrimSpace(*dirURL),
		}

	case "rotate-team-code":
		fs := newTeamLanFlagSet(sub, errOut)
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		req = lanLocalRequest{Op: "rotate-team-code"}

	case "register":
		if hasForbiddenLanCodeArg(rest) {
			return errors.New("team lan register does not accept --code on the command line; use --code-stdin, --file, or --from-package")
		}
		fs := newTeamLanFlagSet(sub, errOut)
		codeStdin := fs.Bool("code-stdin", false, "read team code from stdin")
		filePath := fs.String("file", "", "read team code from file")
		fromPackage := fs.Bool("from-package", false, "read lan-team.txt from package directory")
		machineName := fs.String("name", "", "display name for this machine")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		fileSet := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "file" {
				fileSet = true
			}
		})
		sources := boolToInt(*codeStdin) + boolToInt(fileSet) + boolToInt(*fromPackage)
		if sources == 0 {
			return errors.New("team lan register requires exactly one of --code-stdin, --file, or --from-package")
		}
		if sources > 1 {
			return errors.New("team lan register accepts only one of --code-stdin, --file, or --from-package")
		}
		req = lanLocalRequest{Op: "register", Name: strings.TrimSpace(*machineName)}
		switch {
		case *codeStdin:
			code, err := readTeamLanCodeStdin(teamLanStdin)
			if err != nil {
				return err
			}
			req.Code = code
		case fileSet:
			code, err := readTeamLanCodeFile(strings.TrimSpace(*filePath))
			if err != nil {
				return err
			}
			req.Code = code
		case *fromPackage:
			req.FromPackage = true
		}

	case "unregister":
		fs := newTeamLanFlagSet(sub, errOut)
		force := fs.Bool("force", false, "force unregister even when shared projects or staged messages exist")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		req = lanLocalRequest{Op: "unregister", Force: *force}

	case "share":
		fs := newTeamLanFlagSet(sub, errOut)
		project := fs.String("project", "", "project UUID")
		rotateToken := fs.Bool("rotate-token", false, "rotate the join token")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		p := strings.TrimSpace(*project)
		if p == "" {
			return errors.New("team lan share requires --project")
		}
		req = lanLocalRequest{Op: "share", Project: p, RotateToken: *rotateToken}

	case "unshare":
		fs := newTeamLanFlagSet(sub, errOut)
		project := fs.String("project", "", "project UUID")
		force := fs.Bool("force", false, "force unshare even with active peers")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		p := strings.TrimSpace(*project)
		if p == "" {
			return errors.New("team lan unshare requires --project")
		}
		req = lanLocalRequest{Op: "unshare", Project: p, Force: *force}

	case "allowlist":
		fs := newTeamLanFlagSet(sub, errOut)
		project := fs.String("project", "", "project UUID")
		machines := fs.String("machines", "", "comma-separated machine IDs")
		all := fs.Bool("all", false, "allow all team machines")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		p := strings.TrimSpace(*project)
		if p == "" {
			return errors.New("team lan allowlist requires --project")
		}
		machinesSet := false
		allSet := false
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "machines":
				machinesSet = true
			case "all":
				allSet = true
			}
		})
		if machinesSet && allSet {
			return errors.New("team lan allowlist --machines and --all are mutually exclusive")
		}
		if !machinesSet && !allSet {
			return errors.New("team lan allowlist requires either --machines or --all")
		}
		if allSet && !*all {
			return errors.New("team lan allowlist --all cannot be set to false; use --machines instead")
		}
		req = lanLocalRequest{Op: "allowlist", Project: p}
		if machinesSet {
			parsed := parseMachineIDList(*machines)
			if len(parsed) == 0 {
				return errors.New("team lan allowlist --machines requires at least one machine ID (use --all to allow every machine)")
			}
			req.Machines = parsed
		} else {
			req.Machines = []string{}
		}

	case "attach":
		if hasForbiddenLanCodeArg(rest) {
			return errors.New("team lan attach does not accept --code on the command line; use --code-stdin or --file")
		}
		fs := newTeamLanFlagSet(sub, errOut)
		codeStdin := fs.Bool("code-stdin", false, "read join code from stdin")
		filePath := fs.String("file", "", "read join code from file")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		fileSet := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "file" {
				fileSet = true
			}
		})
		sources := boolToInt(*codeStdin) + boolToInt(fileSet)
		if sources == 0 {
			return errors.New("team lan attach requires exactly one of --code-stdin or --file")
		}
		if sources > 1 {
			return errors.New("team lan attach accepts only one of --code-stdin or --file")
		}
		var (
			code string
			err  error
		)
		if *codeStdin {
			code, err = readTeamLanCodeStdin(teamLanStdin)
		} else {
			code, err = readTeamLanCodeFile(strings.TrimSpace(*filePath))
		}
		if err != nil {
			return err
		}
		req = lanLocalRequest{Op: "attach", Code: code}

	case "detach":
		fs := newTeamLanFlagSet(sub, errOut)
		project := fs.String("project", "", "project UUID")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		p := strings.TrimSpace(*project)
		if p == "" {
			return errors.New("team lan detach requires --project")
		}
		req = lanLocalRequest{Op: "detach", Project: p}

	case "backup":
		fs := newTeamLanFlagSet(sub, errOut)
		project := fs.String("project", "", "project UUID")
		on := fs.Bool("on", false, "enable periodic backup")
		off := fs.Bool("off", false, "disable periodic backup")
		now := fs.Bool("now", false, "pull a backup snapshot now")
		status := fs.Bool("status", false, "show backup status for the project")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		p := strings.TrimSpace(*project)
		if p == "" {
			return errors.New("team lan backup requires --project")
		}
		modes := boolToInt(*on) + boolToInt(*off) + boolToInt(*now) + boolToInt(*status)
		if modes != 1 {
			return errors.New("team lan backup requires exactly one of --on, --off, --now, or --status")
		}
		switch {
		case *status:
			req = lanLocalRequest{Op: "status", Project: p}
			filterBackup = true
			filterProj = p
		case *on:
			req = lanLocalRequest{Op: "backup", Project: p, BackupOn: true}
		case *off:
			req = lanLocalRequest{Op: "backup", Project: p, BackupOn: false}
		case *now:
			req = lanLocalRequest{Op: "backup", Project: p, BackupNow: true}
		}

	case "migrate":
		fs := newTeamLanFlagSet(sub, errOut)
		project := fs.String("project", "", "project UUID")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		p := strings.TrimSpace(*project)
		if p == "" {
			return errors.New("team lan migrate requires --project")
		}
		req = lanLocalRequest{Op: "migrate", Project: p}

	case "export":
		fs := newTeamLanFlagSet(sub, errOut)
		project := fs.String("project", "", "project UUID")
		outFile := fs.String("out", "", "output snapshot file path")
		retire := fs.Bool("retire", false, "retire this host after exporting")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		p := strings.TrimSpace(*project)
		if p == "" {
			return errors.New("team lan export requires --project")
		}
		out := strings.TrimSpace(*outFile)
		if out == "" {
			return errors.New("team lan export requires --out")
		}
		absOut, err := filepath.Abs(out)
		if err != nil {
			return err
		}
		if err := checkTeamLanOutputPath(absOut); err != nil {
			return err
		}
		req = lanLocalRequest{
			Op:       "export",
			Project:  p,
			FilePath: absOut,
			Retire:   *retire,
		}

	case "import":
		fs := newTeamLanFlagSet(sub, errOut)
		inFile := fs.String("in", "", "input snapshot JSON file path")
		activate := fs.Bool("activate", false, "activate imported project as host")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		in := strings.TrimSpace(*inFile)
		if in == "" {
			return errors.New("team lan import requires --in")
		}
		data, err := readTeamLanSafeFile(in, teamLanMaxSnapshotBytes)
		if err != nil {
			return err
		}
		var snap team.ProjectSnapshot
		if err := json.Unmarshal(data, &snap); err != nil {
			return fmt.Errorf("invalid snapshot JSON: %w", err)
		}
		req = lanLocalRequest{
			Op:       "import",
			Snapshot: &snap,
			Activate: *activate,
		}

	case "revoke-machine":
		fs := newTeamLanFlagSet(sub, errOut)
		machineID := fs.String("machine", "", "machine ID to revoke")
		if err := parseTeamLanFlags(fs, rest); err != nil {
			return err
		}
		id := strings.TrimSpace(*machineID)
		if id == "" {
			return errors.New("team lan revoke-machine requires --machine")
		}
		req = lanLocalRequest{Op: "revoke-machine", MachineID: id}

	default:
		return fmt.Errorf("unknown team lan subcommand %q\n%s", sub, teamLanUsage)
	}

	home, err := teamHomeCLI()
	if err != nil {
		return err
	}
	resp, err := teamLanCallCLI(ctx, home, req)
	if err != nil {
		return err
	}
	if !resp.OK {
		if strings.TrimSpace(resp.Error) != "" {
			return errors.New(strings.TrimSpace(resp.Error))
		}
		return errors.New("team LAN operation failed")
	}

	if resp.Warning != "" {
		_, _ = fmt.Fprintf(errOut, "警告：%s\n", resp.Warning)
	}
	if filterBackup {
		resp = filterLanBackupStatus(resp, filterProj)
	} else if filterStatus {
		resp = filterLanStatusByProject(resp, filterProj)
	}
	return printTeamValue(c.stdout, resp)
}

func isTeamLanHelp(arg string) bool {
	return arg == "help" || arg == "-h" || arg == "--help"
}

func newTeamLanFlagSet(name string, errOut io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("team lan "+name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	return fs
}

func parseTeamLanFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

func hasForbiddenLanCodeArg(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "--code" || arg == "-code" || strings.HasPrefix(arg, "--code=") || strings.HasPrefix(arg, "-code=") {
			return true
		}
	}
	return false
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func parseMachineIDList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		id := strings.ToLower(strings.TrimSpace(part))
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func readTeamLanCodeStdin(r io.Reader) (string, error) {
	if r == nil {
		return "", errors.New("stdin reader is unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(r, teamLanMaxCodeBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > teamLanMaxCodeBytes {
		return "", errors.New("code from stdin exceeds 64 KiB limit")
	}
	code := strings.TrimSpace(string(data))
	if code == "" {
		return "", errors.New("code from stdin is empty")
	}
	return code, nil
}

func readTeamLanCodeFile(path string) (string, error) {
	if path == "" {
		return "", errors.New("--file path must not be empty")
	}
	data, err := readTeamLanSafeFile(path, teamLanMaxCodeBytes)
	if err != nil {
		return "", err
	}
	code := strings.TrimSpace(string(data))
	if code == "" {
		return "", errors.New("code file is empty")
	}
	return code, nil
}

func readTeamLanSafeFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing to read symlink %q", path)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing to read non-regular file %q", path)
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("file %q exceeds size limit (%d bytes)", path, maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds size limit (%d bytes)", path, maxBytes)
	}
	return data, nil
}

func checkTeamLanOutputPath(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to overwrite symlink %q", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to overwrite non-regular file %q", path)
	}
	return nil
}

func filterLanBackupStatus(resp lanLocalResponse, project string) lanLocalResponse {
	filtered := make([]team.LanBackupState, 0)
	for _, b := range resp.Backups {
		if strings.EqualFold(b.Project, project) {
			filtered = append(filtered, b)
		}
	}
	return lanLocalResponse{
		OK:                 true,
		LanProtocolVersion: resp.LanProtocolVersion,
		Backups:            filtered,
	}
}

func filterLanStatusByProject(resp lanLocalResponse, project string) lanLocalResponse {
	out := resp
	if resp.SharedProjects != nil {
		shared := make([]team.LanProjectConfig, 0)
		for _, p := range resp.SharedProjects {
			if strings.EqualFold(p.Project, project) {
				shared = append(shared, p)
			}
		}
		out.SharedProjects = shared
	}
	if resp.RemoteProjects != nil {
		remote := make([]team.RemoteProject, 0)
		for _, p := range resp.RemoteProjects {
			if strings.EqualFold(p.Project, project) {
				remote = append(remote, p)
			}
		}
		out.RemoteProjects = remote
	}
	if resp.StagedOutbox != nil {
		outbox := make([]team.OutboxItem, 0)
		for _, item := range resp.StagedOutbox {
			if strings.EqualFold(item.Project, project) {
				outbox = append(outbox, item)
			}
		}
		out.StagedOutbox = outbox
	}
	if resp.Backups != nil {
		backups := make([]team.LanBackupState, 0)
		for _, b := range resp.Backups {
			if strings.EqualFold(b.Project, project) {
				backups = append(backups, b)
			}
		}
		out.Backups = backups
	}
	return out
}
