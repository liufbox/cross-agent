package main

import (
	"context"
	"crypto/rand"
	"embed"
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
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentlink/internal/team"
)

//go:embed dashboard.html
var teamDashboardFS embed.FS

const (
	teamDashboardIdle            = 24 * time.Hour
	teamDashboardCheckTimeout    = 8 * time.Second
	teamDashboardPresenceTimeout = 2500 * time.Millisecond
	teamDashboardStateName       = "dashboard-session.json"
	teamDashboardEndpointName    = "dashboard-endpoint.json"
	teamDashboardProbeTimeout    = time.Second
	teamDashboardLanTimeout      = 2 * time.Second
)

type teamDashboardState struct {
	PID   int    `json:"pid"`
	URL   string `json:"url"`
	Host  string `json:"host"`
	Token string `json:"token"`
}

type dashboardRemoteProjectStatus struct {
	Online            bool   `json:"online"`
	LastConnectedAt   int64  `json:"last_connected_at,omitempty"`
	LastError         string `json:"last_error,omitempty"`
	StagedOutboxCount int    `json:"staged_outbox_count,omitempty"`
	LanEpoch          int64  `json:"lan_epoch,omitempty"`
}

type teamDashboardEndpoint struct {
	URL   string `json:"url"`
	Host  string `json:"host"`
	Token string `json:"token"`
}

type teamDashboardSnapshot struct {
	Now           int64                                   `json:"now"`
	ServiceOK     bool                                    `json:"service_ok"`
	PresenceOK    bool                                    `json:"presence_ok"`
	WatchOK       bool                                    `json:"watch_ok"`
	DiskFreeBytes int64                                   `json:"disk_free_bytes"`
	Issues        []string                                `json:"issues"`
	Projects      []team.DashboardProject                 `json:"projects"`
	LAN           *lanLocalResponse                       `json:"lan,omitempty"`
	RemoteStatus  map[string]dashboardRemoteProjectStatus `json:"remote_status,omitempty"`
	Controls      *teamDashboardControls                  `json:"controls,omitempty"`
}

var (
	teamDashboardRead        = teamDashboardReadWithNames
	teamDashboardOpen        = openTeamDashboard
	teamDashboardListen      = net.Listen
	teamDashboardNow         = time.Now
	teamDashboardReadTimeout = teamDashboardCheckTimeout
	teamDashboardLanCall     = teamLanCall
)

func (c *command) teamDashboard(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team dashboard", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	noOpen := fs.Bool("no-open", false, "print the local URL instead of opening a browser")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: agentlink team dashboard [--no-open]")
	}
	home, err := teamHomePath()
	if err != nil {
		return errors.New("team dashboard cannot resolve its configured home")
	}
	if existingURL, ok := tryReuseRunningDashboard(ctx, home); ok {
		if *noOpen {
			_, _ = fmt.Fprintln(c.stdout, existingURL)
			return nil
		}
		if err := teamDashboardOpen(existingURL); err != nil {
			return errors.New("team dashboard could not open a local browser")
		}
		return nil
	}
	listener, host, token, err := listenTeamDashboardEndpoint(home)
	if err != nil {
		return err
	}
	defer listener.Close()
	baseURL := "http://" + host + "/" + token + "/"
	var lastAccess atomic.Int64
	lastAccess.Store(teamDashboardNow().UnixNano())
	server := &http.Server{
		Handler:           teamDashboardHandler(token, host, home, &lastAccess),
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       15 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	writeTeamDashboardState(home, teamDashboardState{PID: os.Getpid(), URL: baseURL, Host: host, Token: token})
	writeTeamDashboardEndpoint(home, teamDashboardEndpoint{URL: baseURL, Host: host, Token: token})
	maybeRegisterTeamRuntimeExe(ctx, home, "dashboard")
	defer removeTeamDashboardStateIfOwner(home, os.Getpid(), token)
	if *noOpen {
		_, _ = fmt.Fprintln(c.stdout, baseURL)
	} else if err := teamDashboardOpen(baseURL); err != nil {
		_ = server.Close()
		return errors.New("team dashboard could not open a local browser")
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = server.Close()
			return nil
		case err := <-serveErr:
			if !errors.Is(err, http.ErrServerClosed) {
				return errors.New("team dashboard local server stopped")
			}
			return nil
		case <-ticker.C:
			if teamDashboardExpired(teamDashboardNow(), lastAccess.Load()) {
				_ = server.Close()
				return nil
			}
		}
	}
}

func teamDashboardExpired(now time.Time, lastAccess int64) bool {
	return now.Sub(time.Unix(0, lastAccess)) >= teamDashboardIdle
}

func validateTeamDashboardEndpoint(rawURL, host, token string) bool {
	if len(token) < 32 || strings.ContainsAny(token, "/ \t\r\n") {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
		return false
	}
	portNum, err := strconv.Atoi(u.Port())
	if err != nil || portNum < 1 || portNum > 65535 {
		return false
	}
	return u.Host == host && u.Path == "/"+token+"/" && u.RawQuery == "" && u.Fragment == ""
}

func validateTeamDashboardState(state teamDashboardState) bool {
	return validateTeamDashboardEndpoint(state.URL, state.Host, state.Token)
}

func readTeamDashboardStateFile(path string) (teamDashboardState, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return teamDashboardState{}, false
	}
	var state teamDashboardState
	if err := json.Unmarshal(raw, &state); err != nil {
		return teamDashboardState{}, false
	}
	if !validateTeamDashboardState(state) {
		return teamDashboardState{}, false
	}
	return state, true
}

func readPreferredDashboardEndpoint(home string) (teamDashboardEndpoint, bool) {
	if state, ok := readTeamDashboardStateFile(filepath.Join(home, teamDashboardEndpointName)); ok {
		return teamDashboardEndpoint{URL: state.URL, Host: state.Host, Token: state.Token}, true
	}
	// Seamless upgrade: inherit a leftover legacy dashboard-session.json endpoint once.
	if state, ok := readTeamDashboardStateFile(filepath.Join(home, teamDashboardStateName)); ok {
		return teamDashboardEndpoint{URL: state.URL, Host: state.Host, Token: state.Token}, true
	}
	return teamDashboardEndpoint{}, false
}

func listenTeamDashboardEndpoint(home string) (net.Listener, string, string, error) {
	if prev, ok := readPreferredDashboardEndpoint(home); ok {
		if ln, err := teamDashboardListen("tcp", prev.Host); err == nil {
			return ln, prev.Host, prev.Token, nil
		}
	}
	listener, err := teamDashboardListen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", "", errors.New("team dashboard cannot listen on loopback")
	}
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		_ = listener.Close()
		return nil, "", "", errors.New("team dashboard received an invalid local address")
	}
	token, err := newTeamDashboardToken()
	if err != nil {
		_ = listener.Close()
		return nil, "", "", errors.New("team dashboard cannot create a private local route")
	}
	return listener, net.JoinHostPort("127.0.0.1", port), token, nil
}

func tryReuseRunningDashboard(ctx context.Context, home string) (string, bool) {
	state, ok := readTeamDashboardStateFile(filepath.Join(home, teamDashboardStateName))
	if !ok {
		return "", false
	}
	probeCtx, cancel := context.WithTimeout(ctx, teamDashboardProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, state.URL+"ping", nil)
	if err != nil {
		return "", false
	}
	req.Host = state.Host
	req.Header.Set("X-AgentLink-Dashboard", "1")
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:   teamDashboardProbeTimeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	return state.URL, true
}

func writeTeamDashboardJSON(home, targetName, tmpPattern string, value any) {
	if err := os.MkdirAll(home, 0700); err != nil {
		return
	}
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(home, tmpPattern)
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Chmod(tmpPath, 0600)
	if err := os.Rename(tmpPath, filepath.Join(home, targetName)); err != nil {
		return
	}
	cleanup = false
}

func writeTeamDashboardState(home string, state teamDashboardState) {
	writeTeamDashboardJSON(home, teamDashboardStateName, ".dashboard-session-*.tmp", state)
}

func writeTeamDashboardEndpoint(home string, endpoint teamDashboardEndpoint) {
	writeTeamDashboardJSON(home, teamDashboardEndpointName, ".dashboard-endpoint-*.tmp", endpoint)
}

func removeTeamDashboardStateIfOwner(home string, pid int, token string) {
	target := filepath.Join(home, teamDashboardStateName)
	raw, err := os.ReadFile(target)
	if err != nil {
		return
	}
	var state teamDashboardState
	if err := json.Unmarshal(raw, &state); err != nil {
		return
	}
	if state.PID == pid && state.Token == token {
		_ = os.Remove(target)
	}
}

func teamDashboardHandler(token, host, home string, lastAccess *atomic.Int64) http.Handler {
	page, _ := teamDashboardFS.ReadFile("dashboard.html")
	rootPath := "/" + token + "/"
	snapshotPath := rootPath + "snapshot"
	pingPath := rootPath + "ping"
	apiPrefix := rootPath + "api/"
	type snapshotCall struct {
		done     chan struct{}
		snapshot teamDashboardSnapshot
		err      error
	}
	var snapMu sync.Mutex
	var inflight *snapshotCall
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setTeamDashboardHeaders(w)
		if r.Host != host {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, apiPrefix) {
			if r.Header.Get("Origin") != "http://"+host || r.Header.Get("X-AgentLink-Dashboard") != "1" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			lastAccess.Store(teamDashboardNow().UnixNano())
			handleTeamDashboardAPI(w, r, strings.TrimPrefix(r.URL.Path, apiPrefix), home)
			return
		}
		if r.Method != http.MethodGet || !teamDashboardOriginOK(r.Header.Get("Origin"), host) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.URL.Path != rootPath && r.URL.Path != snapshotPath && r.URL.Path != pingPath {
			http.NotFound(w, r)
			return
		}
		if (r.URL.Path == snapshotPath || r.URL.Path == pingPath) && r.Header.Get("X-AgentLink-Dashboard") != "1" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		lastAccess.Store(teamDashboardNow().UnixNano())
		if r.URL.Path == pingPath {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		if r.URL.Path == rootPath {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(page)
			return
		}
		snapMu.Lock()
		call := inflight
		leader := call == nil
		if leader {
			call = &snapshotCall{done: make(chan struct{})}
			inflight = call
		}
		snapMu.Unlock()
		if leader {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), teamDashboardReadTimeout)
				defer cancel()
				snapshot, err := readTeamDashboardSnapshot(ctx, home, teamDashboardNow())
				call.snapshot = snapshot
				call.err = err
				snapMu.Lock()
				if inflight == call {
					inflight = nil
				}
				snapMu.Unlock()
				close(call.done)
			}()
		}
		select {
		case <-call.done:
		case <-r.Context().Done():
			return
		}
		if call.err != nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"local dashboard data unavailable"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if err := json.NewEncoder(w).Encode(call.snapshot); err != nil {
			return
		}
	})
}

func readTeamDashboardSnapshot(ctx context.Context, home string, now time.Time) (teamDashboardSnapshot, error) {
	snapshot := teamDashboardSnapshot{Now: now.Unix(), DiskFreeBytes: -1, Issues: []string{}, Projects: []team.DashboardProject{}}
	if free, err := teamMonitorDiskAvailable(home); err == nil {
		if free <= uint64(^uint64(0)>>1) {
			snapshot.DiskFreeBytes = int64(free)
		}
		if free < teamRecommendedFree {
			snapshot.Issues = append(snapshot.Issues, "DISK_LOW")
		}
	} else {
		snapshot.Issues = append(snapshot.Issues, "STORAGE_CHECK_FAILED")
	}
	type probeResult struct {
		serviceErr error
		presence   []team.Presence
		presOK     bool
	}
	probeCh := make(chan probeResult, 1)
	go func() {
		var res probeResult
		res.serviceErr, res.presence, res.presOK = probeTeamMonitorWithPresence(ctx, home)
		probeCh <- res
	}()

	watchdog := inspectTeamMonitorHeartbeat(home, now)
	snapshot.WatchOK = watchdog.State == "fresh"
	if !snapshot.WatchOK {
		if watchdog.State == "stale" {
			snapshot.Issues = append(snapshot.Issues, "WATCHDOG_STALE")
		} else {
			snapshot.Issues = append(snapshot.Issues, "WATCHDOG_MISSING")
		}
	}
	dbCtx, cancelDB := context.WithTimeout(ctx, teamDashboardCheckTimeout)
	projects, err := teamDashboardRead(dbCtx, filepath.Join(home, "team.db"))
	cancelDB()
	if err != nil {
		return teamDashboardSnapshot{}, err
	}
	snapshot.Projects = projects
	probeRes := <-probeCh
	snapshot.ServiceOK = probeRes.serviceErr == nil
	if errors.Is(probeRes.serviceErr, errTeamIncompatible) {
		snapshot.Issues = append(snapshot.Issues, "SERVICE_INCOMPATIBLE")
	} else if !snapshot.ServiceOK {
		snapshot.Issues = append(snapshot.Issues, "SERVICE_UNAVAILABLE")
	}
	var presence []team.Presence
	if snapshot.ServiceOK {
		presence, snapshot.PresenceOK = probeRes.presence, probeRes.presOK
		lanCtx, cancelLan := context.WithTimeout(ctx, teamDashboardLanTimeout)
		lanResp, lanErr := teamDashboardLanCall(lanCtx, home, lanLocalRequest{Op: "status"})
		cancelLan()
		if lanErr == nil && lanResp.OK {
			snapshot.LAN = &lanResp
			for i := range snapshot.Projects {
				if snapshot.Projects[i].LanRole == "participant" {
					continue
				}
				if snapshot.Projects[i].CenterMachineID == "" && lanResp.MachineID != "" {
					snapshot.Projects[i].CenterMachineID = lanResp.MachineID
				}
				if snapshot.Projects[i].CenterMachineName == "" && lanResp.MachineName != "" {
					snapshot.Projects[i].CenterMachineName = lanResp.MachineName
				}
				for j := range snapshot.Projects[i].Members {
					if snapshot.Projects[i].Members[j].MachineID == "" && snapshot.Projects[i].Members[j].MachineName == "" {
						snapshot.Projects[i].Members[j].MachineName = snapshot.Projects[i].CenterMachineName
					}
				}
			}
			snapshot.Projects = hydrateDiscoveredRemoteProjects(ctx, home, snapshot.Projects, lanResp.RemoteProjects, lanResp.TeamMachines)
			snapshot.RemoteStatus = buildDashboardRemoteStatus(lanResp.RemoteProjects, lanResp.StagedOutbox)
		}
	}
	snapshot.Now = teamDashboardNow().Unix()
	applyTeamDashboardPresence(snapshot.Projects, presence, snapshot.Now)
	if err := appendAGYPresence(home, snapshot.Projects, snapshot.Now); err != nil {
		snapshot.Issues = append(snapshot.Issues, "AGY_PRESENCE_UNAVAILABLE")
	}
	snapshot.Issues = append(snapshot.Issues, teamMonitorChannelIssueCodes(home)...)
	ctrlCtx, cancelCtrl := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	snapshot.Controls = buildTeamDashboardControls(ctrlCtx, home, snapshot)
	cancelCtrl()
	return snapshot, nil
}

func hydrateDiscoveredRemoteProjects(ctx context.Context, home string, projects []team.DashboardProject, remote []team.RemoteProject, machines []team.LanMachine) []team.DashboardProject {
	if len(remote) == 0 {
		return projects
	}
	machineNames := make(map[string]string, len(machines))
	for _, m := range machines {
		if id := strings.ToLower(strings.TrimSpace(m.MachineID)); id != "" && strings.TrimSpace(m.MachineName) != "" {
			machineNames[id] = strings.TrimSpace(m.MachineName)
		}
	}
	seen := make(map[string]struct{}, len(projects))
	for _, p := range projects {
		seen[strings.ToLower(strings.TrimSpace(p.Project))] = struct{}{}
	}
	for _, rp := range remote {
		id := strings.TrimSpace(rp.Project)
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		snapCtx, cancelSnap := context.WithTimeout(ctx, 1500*time.Millisecond)
		snapResp, snapErr := teamDashboardLanCall(snapCtx, home, lanLocalRequest{Op: "remote-snapshot", Project: rp.Project})
		cancelSnap()
		if snapErr == nil && snapResp.OK && snapResp.RemoteProjectSnapshot != nil {
			proj := *snapResp.RemoteProjectSnapshot
			proj.LanRole = "participant"
			proj.LanEnabled = true
			if proj.LanEpoch == 0 {
				proj.LanEpoch = rp.LanEpoch
			}
			if proj.CenterMachineID == "" {
				proj.CenterMachineID = rp.CenterPin
			}
			if proj.CenterMachineName == "" {
				proj.CenterMachineName = machineNames[strings.ToLower(strings.TrimSpace(proj.CenterMachineID))]
			}
			projects = append(projects, proj)
			continue
		}
		centerID := strings.TrimSpace(rp.CenterPin)
		projects = append(projects, team.DashboardProject{
			Project:           rp.Project,
			Name:              rp.Name,
			LanEnabled:        true,
			LanEpoch:          rp.LanEpoch,
			LanRole:           "participant",
			CenterMachineID:   centerID,
			CenterMachineName: machineNames[strings.ToLower(centerID)],
		})
	}
	return projects
}

func buildDashboardRemoteStatus(remote []team.RemoteProject, staged []team.OutboxItem) map[string]dashboardRemoteProjectStatus {
	if len(remote) == 0 {
		return nil
	}
	stagedCounts := make(map[string]int, len(staged))
	for _, item := range staged {
		if !strings.EqualFold(strings.TrimSpace(item.State), "STAGED") {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(item.Project))
		if key != "" {
			stagedCounts[key]++
		}
	}
	out := make(map[string]dashboardRemoteProjectStatus, len(remote))
	for _, rp := range remote {
		id := strings.TrimSpace(rp.Project)
		if id == "" {
			continue
		}
		rawErr := strings.TrimSpace(rp.LastError)
		friendlyErr := ""
		if rawErr != "" {
			friendlyErr = teamLanFriendlyError(errors.New(rawErr))
		}
		out[id] = dashboardRemoteProjectStatus{
			Online:            rp.LastConnectedAt > 0 && rawErr == "",
			LastConnectedAt:   rp.LastConnectedAt,
			LastError:         friendlyErr,
			StagedOutboxCount: stagedCounts[strings.ToLower(id)],
			LanEpoch:          rp.LanEpoch,
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func readTeamDashboardPresence(ctx context.Context, home string) ([]team.Presence, bool) {
	ctx, cancel := context.WithTimeout(ctx, teamDashboardPresenceTimeout)
	defer cancel()
	discovery, err := readTeamDiscovery(filepath.Join(home, teamDiscoveryName))
	if err != nil {
		return nil, false
	}
	client := teamHTTPClient()
	if err := verifyTeamService(ctx, client, discovery); err != nil {
		return nil, false
	}
	var response team.Response
	if err := teamHTTPCall(ctx, client, discovery, team.Request{Op: "dashboard-presence"}, &response); err != nil || response.State != "READY" {
		return nil, false
	}
	return response.Presence, true
}

func applyTeamDashboardPresence(projects []team.DashboardProject, presence []team.Presence, now int64) {
	byMember := make(map[dashboardPresenceKey]team.Presence, len(presence))
	var agyPoll int64
	for _, signal := range presence {
		if signal.AGYState == "SIDECAR" {
			agyPoll = validDashboardEvidence(signal.LastChannel, now)
			continue
		}
		byMember[dashboardPresenceKey{project: signal.Project, alias: signal.Alias}] = signal
	}
	for i := range projects {
		for j := range projects[i].Members {
			member := &projects[i].Members[j]
			if member.Platform == "antigravity" {
				member.LastChannel = agyPoll
				member.SessionStatus = "UNKNOWN"
			}
			if member.State != "READY" {
				if member.State == "PENDING" {
					member.SessionStatus = "PENDING"
				} else {
					member.SessionStatus = "UNKNOWN"
				}
				continue
			}
			signal, ok := byMember[dashboardPresenceKey{project: projects[i].Project, alias: member.Alias}]
			if member.Platform == "antigravity" && !ok {
				continue
			}
			if ok {
				member.LastContact = validDashboardEvidence(signal.LastContact, now)
				if member.Platform == "antigravity" {
					member.SessionStatus = signal.AGYState
					if member.SessionStatus == "" {
						member.SessionStatus = "UNKNOWN"
					}
					continue
				}
				if strings.EqualFold(member.Platform, "claude") {
					member.LastChannel = validDashboardEvidence(signal.LastChannel, now)
					member.ChannelSuspect = signal.ChannelSuspect
					member.ChannelSuspectCount = signal.ChannelSuspectCount
					member.ChannelVersion = signal.ChannelVersion
				}
			}
			if strings.EqualFold(member.Platform, "claude") && member.LastChannel > 0 {
				age := now - member.LastChannel
				if age <= 60 {
					member.SessionStatus = "CHANNEL"
					continue
				}
				member.SessionStatus = "STALE"
				continue
			}
			activity := validDashboardEvidence(member.LastActivity, now)
			if member.LastContact > activity {
				activity = member.LastContact
			}
			if activity > 0 && now-activity <= 900 {
				member.SessionStatus = "ACTIVE"
			} else {
				member.SessionStatus = "UNKNOWN"
			}
		}
		if len(projects[i].Groups) > 0 {
			onlineByGroup := make(map[string]int64, len(projects[i].Groups))
			for _, member := range projects[i].Members {
				if member.GroupID == "" {
					continue
				}
				online := false
				switch member.Platform {
				case "claude":
					online = member.SessionStatus == "CHANNEL"
				case "antigravity":
					online = member.SessionStatus == "IDLE" || member.SessionStatus == "BUSY" || member.SessionStatus == "DELIVERING"
				default:
					online = member.SessionStatus == "ACTIVE"
				}
				if online {
					onlineByGroup[member.GroupID]++
				}
			}
			for j := range projects[i].Groups {
				projects[i].Groups[j].OnlineCount = onlineByGroup[projects[i].Groups[j].GroupID]
			}
		}
	}
}

type dashboardPresenceKey struct {
	project string
	alias   string
}

func validDashboardEvidence(at, now int64) int64 {
	if at <= 0 || at > now || now-at > 7200 {
		return 0
	}
	return at
}

func setTeamDashboardHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; connect-src 'self'; font-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
}

func teamDashboardOriginOK(origin, host string) bool {
	return origin == "" || origin == "http://"+host
}

func newTeamDashboardToken() (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(random[:]), nil
}

func openTeamDashboard(url string) error {
	if runtime.GOOS == "windows" {
		if edge := discoverTeamEdge(); edge != "" {
			return exec.Command(edge, "--app="+url).Start()
		}
		return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url).Start()
	}
	if runtime.GOOS == "darwin" {
		return exec.Command("open", url).Start()
	}
	return exec.Command("xdg-open", url).Start()
}

func discoverTeamEdge() string {
	if path, err := exec.LookPath("msedge.exe"); err == nil {
		return path
	}
	for _, root := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LOCALAPPDATA")} {
		if root == "" {
			continue
		}
		for _, relative := range []string{filepath.Join("Microsoft", "Edge", "Application", "msedge.exe")} {
			path := filepath.Join(root, relative)
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				return path
			}
		}
	}
	return ""
}
