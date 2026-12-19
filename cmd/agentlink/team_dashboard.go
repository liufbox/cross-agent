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
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"agentlink/internal/team"
)

//go:embed dashboard.html
var teamDashboardFS embed.FS

const (
	teamDashboardIdle            = 30 * time.Minute
	teamDashboardCheckTimeout    = 4 * time.Second
	teamDashboardPresenceTimeout = 2500 * time.Millisecond
)

type teamDashboardSnapshot struct {
	Now           int64                   `json:"now"`
	ServiceOK     bool                    `json:"service_ok"`
	PresenceOK    bool                    `json:"presence_ok"`
	WatchOK       bool                    `json:"watch_ok"`
	DiskFreeBytes int64                   `json:"disk_free_bytes"`
	Issues        []string                `json:"issues"`
	Projects      []team.DashboardProject `json:"projects"`
	Controls      *teamDashboardControls  `json:"controls,omitempty"`
}

var (
	teamDashboardRead        = teamDashboardReadWithNames
	teamDashboardOpen        = openTeamDashboard
	teamDashboardListen      = net.Listen
	teamDashboardNow         = time.Now
	teamDashboardReadTimeout = teamDashboardCheckTimeout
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
	listener, err := teamDashboardListen("tcp", "127.0.0.1:0")
	if err != nil {
		return errors.New("team dashboard cannot listen on loopback")
	}
	defer listener.Close()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return errors.New("team dashboard received an invalid local address")
	}
	token, err := newTeamDashboardToken()
	if err != nil {
		return errors.New("team dashboard cannot create a private local route")
	}
	host := net.JoinHostPort("127.0.0.1", port)
	baseURL := "http://" + host + "/" + token + "/"
	var lastAccess atomic.Int64
	lastAccess.Store(teamDashboardNow().UnixNano())
	server := &http.Server{
		Handler:           teamDashboardHandler(token, host, home, &lastAccess),
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       8 * time.Second,
		WriteTimeout:      8 * time.Second,
		IdleTimeout:       15 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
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

func teamDashboardHandler(token, host, home string, lastAccess *atomic.Int64) http.Handler {
	page, _ := teamDashboardFS.ReadFile("dashboard.html")
	rootPath := "/" + token + "/"
	snapshotPath := rootPath + "snapshot"
	apiPrefix := rootPath + "api/"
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
		if r.URL.Path != rootPath && r.URL.Path != snapshotPath {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == snapshotPath && r.Header.Get("X-AgentLink-Dashboard") != "1" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		lastAccess.Store(teamDashboardNow().UnixNano())
		if r.URL.Path == rootPath {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(page)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), teamDashboardReadTimeout)
		defer cancel()
		snapshot, err := readTeamDashboardSnapshot(ctx, home, teamDashboardNow())
		if err != nil {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"local dashboard data unavailable"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if err := json.NewEncoder(w).Encode(snapshot); err != nil {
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
	probeCtx, cancel := context.WithTimeout(ctx, teamMonitorProbeTimeout)
	serviceErr := teamMonitorProbeService(probeCtx, home)
	snapshot.ServiceOK = serviceErr == nil
	cancel()
	if errors.Is(serviceErr, errTeamIncompatible) {
		snapshot.Issues = append(snapshot.Issues, "SERVICE_INCOMPATIBLE")
	} else if !snapshot.ServiceOK {
		snapshot.Issues = append(snapshot.Issues, "SERVICE_UNAVAILABLE")
	}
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
	var presence []team.Presence
	if snapshot.ServiceOK {
		presence, snapshot.PresenceOK = readTeamDashboardPresence(ctx, home)
	}
	snapshot.Now = teamDashboardNow().Unix()
	applyTeamDashboardPresence(snapshot.Projects, presence, snapshot.Now)
	if err := appendAGYPresence(home, snapshot.Projects, snapshot.Now); err != nil {
		snapshot.Issues = append(snapshot.Issues, "AGY_PRESENCE_UNAVAILABLE")
	}
	snapshot.Issues = append(snapshot.Issues, teamMonitorChannelIssueCodes(home)...)
	snapshot.Controls = buildTeamDashboardControls(ctx, home, snapshot)
	return snapshot, nil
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
