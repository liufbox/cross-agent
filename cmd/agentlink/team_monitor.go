package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"agentlink/internal/team"
)

const (
	teamMonitorInterval             = 30 * time.Second
	teamMonitorProbeTimeout         = 4 * time.Second
	teamMonitorCombinedProbeTimeout = 6 * time.Second
	teamMonitorDBTimeout            = 3 * time.Second
	teamMonitorMaxLogBytes   = 1 << 20
	teamMonitorMaxLogPending = 512
	teamMonitorQueueAge      = 120
	teamMonitorHeartbeatAge  = 150 * time.Second
)

var (
	teamMonitorDiskAvailable = diskAvailableBytes
	teamMonitorProbeService  func(context.Context, string) error
	teamMonitorReadHealth    = team.ReadHealth
	teamMonitorNotify        = notifyTeamMonitor
	teamMonitorNow           = time.Now
	teamMonitorLock          = lockStateFile
	teamMonitorUserConfigDir = os.UserConfigDir
	teamMonitorReadPresence  func(context.Context, string) ([]team.Presence, bool)
	teamMonitorUserHomeDir   = os.UserHomeDir
	teamMonitorCodexWarnBytes int64 = 256 * 1024 * 1024
)

type teamMonitorIssue struct {
	Code                  string `json:"code"`
	Project               string `json:"project,omitempty"`
	Count                 int64  `json:"count,omitempty"`
	OldestQueuedSeconds   int64  `json:"oldest_queued_seconds,omitempty"`
	OldestInFlightSeconds int64  `json:"oldest_in_flight_seconds,omitempty"`
	MaxDuplicateAcks      int64  `json:"max_duplicate_acks,omitempty"`
}

type teamMonitorWatchdog struct {
	State          string `json:"state"`
	LastSuccessUTC string `json:"last_success_utc,omitempty"`
	AgeSeconds     *int64 `json:"age_seconds,omitempty"`
}

type teamMonitorCodexStorage struct {
	TotalBytes  int64  `json:"total_bytes"`
	TotalMB     int64  `json:"total_mb"`
	LargestFile string `json:"largest_file,omitempty"`
	LargestMB   int64  `json:"largest_mb,omitempty"`
	Advisory    string `json:"advisory"`
}

type teamMonitorReport struct {
	MonitorKey        string                   `json:"monitor_key,omitempty"`
	ServiceCompatible *bool                    `json:"service_compatible,omitempty"`
	Executable        string                   `json:"executable,omitempty"`
	ServiceExecutable string                   `json:"service_executable,omitempty"`
	ExecutableMatch   *bool                    `json:"executable_match,omitempty"`
	Healthy           bool                     `json:"healthy"`
	ActiveHealthy     bool                     `json:"active_healthy"`
	HistoricalUnknown int64                    `json:"historical_unknown,omitempty"`
	CheckedAtUTC      string                   `json:"checked_at_utc"`
	DiskKnown         bool                     `json:"disk_known"`
	DiskFreeBytes     uint64                   `json:"disk_free_bytes,omitempty"`
	Watchdog          teamMonitorWatchdog      `json:"watchdog"`
	Projects          []team.HealthProject     `json:"projects"`
	Issues            []teamMonitorIssue       `json:"issues"`
	ActiveIssues      []teamMonitorIssue       `json:"active_issues,omitempty"`
	CodexStorage      *teamMonitorCodexStorage `json:"codex_storage,omitempty"`
	healthReadOK      bool
}

func finalizeTeamMonitorHealth(report *teamMonitorReport) {
	report.Healthy = len(report.Issues) == 0
	var historicalTotal int64
	activeUnknownByProject := make(map[string]int64, len(report.Projects))
	for _, project := range report.Projects {
		if project.AnomalyDetailLimited {
			activeUnknownByProject[project.Project] = project.Unknown
			continue
		}
		var activeUnknown, projectHistorical int64
		for _, anomaly := range project.Anomalies {
			if anomaly.Stage != "UNKNOWN" {
				continue
			}
			activeUnknown += anomaly.Recent + anomaly.Undated
			projectHistorical += anomaly.Historical
		}
		historicalTotal += projectHistorical
		if project.Unknown > 0 && activeUnknown == 0 && projectHistorical == 0 && len(project.Anomalies) == 0 {
			activeUnknown = project.Unknown
		}
		activeUnknownByProject[project.Project] = activeUnknown
	}
	report.HistoricalUnknown = historicalTotal
	var active []teamMonitorIssue
	for _, issue := range report.Issues {
		if issue.Code == "UNKNOWN" && issue.Project != "" {
			if count := activeUnknownByProject[issue.Project]; count > 0 {
				active = append(active, teamMonitorIssue{Code: issue.Code, Project: issue.Project, Count: count})
			}
			continue
		}
		active = append(active, issue)
	}
	report.ActiveIssues = active
	report.ActiveHealthy = len(active) == 0
}

type teamMonitorLogEvent struct {
	AtUTC   string `json:"at_utc"`
	Event   string `json:"event"`
	Code    string `json:"code"`
	Project string `json:"project,omitempty"`
	Count   int64  `json:"count,omitempty"`
}

type teamMonitorTransition struct {
	Event string
	Issue teamMonitorIssue
}

type teamMonitorAlertState struct {
	active       map[string]teamMonitorIssue
	failureRuns  map[string]int
	recoveryRuns map[string]int
}

type teamMonitorChannelState struct {
	LogPending        []teamMonitorTransition `json:"log_pending,omitempty"`
	NotifyPending     []teamMonitorTransition `json:"notify_pending,omitempty"`
	AnomalyLogPending bool                    `json:"anomaly_log_pending,omitempty"`
	path              string
	persistFailed     bool
	dirty             bool
	notifyDeferred    map[string]bool
}

func (c *command) teamHealth(ctx context.Context) error {
	home, err := teamHomePath()
	if err != nil {
		return printTeamMonitorConfigError(c.stdout, err, teamMonitorNow())
	}
	report := collectTeamMonitorReport(ctx, home, teamMonitorNow())
	// The launcher must use the same physical-directory key for junctions.
	if lock, err := teamMonitorLockPath(home); err == nil {
		report.MonitorKey = filepath.Base(lock)
	}
	if err := writeTeamMonitorReport(c.stdout, report); err != nil {
		return err
	}
	if !report.Healthy {
		return errors.New("team health reported issues")
	}
	return nil
}

func (c *command) teamWatch(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("team watch", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	once := fs.Bool("once", false, "run one check and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: agentlink team watch [--once]")
	}
	home, err := teamHomePath()
	if err != nil {
		return errors.New("team watch cannot resolve its configured home")
	}
	if *once {
		report := collectTeamMonitorReport(ctx, home, teamMonitorNow())
		if err := writeTeamMonitorReport(c.stdout, report); err != nil {
			return err
		}
		if !report.Healthy {
			return errors.New("team watch reported issues")
		}
		return nil
	}
	lockBase, err := teamMonitorLockPath(home)
	if err != nil {
		return errors.New("team watch cannot resolve its per-user lock")
	}
	unlock, err := teamMonitorLock(lockBase)
	if err != nil {
		return errors.New("team watch is already running or cannot acquire its lock")
	}
	defer unlock()

	logPath := filepath.Join(home, "monitor.jsonl")
	state := newTeamMonitorAlertState()
	if err := loadTeamMonitorState(logPath, state); err != nil {
		writeTeamMonitorDiagnostic(c.stderr, "MONITOR_LOG_READ_FAILED")
	}
	channelState, channelErr := loadTeamMonitorChannelState(home)
	if channelErr != nil {
		channelState.persistFailed = true
		writeTeamMonitorDiagnostic(c.stderr, "ALERT_STATE_FAILED")
	}
	channelState.applyLogPending(state)
	anomalyState := newTeamMonitorAnomalyState()
	lastHeartbeat := time.Time{}
	heartbeatFailed := false
	check := func() (teamMonitorReport, error) {
		now := teamMonitorNow()
		report := collectTeamMonitorReport(ctx, home, now)
		if report.healthReadOK {
			events := anomalyState.UpdateAt(report.Projects, now)
			if channelState.AnomalyLogPending && len(events) == 0 {
				events = []teamMonitorAnomalyEvent{{Kind: "B1_LOG_RECHECK"}}
			}
			if len(events) > 0 {
				if err := appendTeamMonitorAnomalyEvents(logPath, now, events); err != nil {
					channelState.setAnomalyLogPending(true)
					writeTeamMonitorDiagnostic(c.stderr, "MONITOR_LOG_WRITE_FAILED")
				} else {
					anomalyState.ClearPending()
					channelState.setAnomalyLogPending(false)
				}
			}
		} else {
			anomalyState.ObserveFailure()
		}
		transitions := state.Update(teamMonitorWatchIssues(report))
		channelState.enqueue(transitions)
		channelState.reconcileNotifyPending(state)
		channelState.flush(logPath, now, teamMonitorNotify)
		if channelState.persistFailed {
			writeTeamMonitorDiagnostic(c.stderr, "ALERT_STATE_FAILED")
		}
		if len(channelState.LogPending) != 0 {
			writeTeamMonitorDiagnostic(c.stderr, "MONITOR_LOG_WRITE_FAILED")
		}
		if len(channelState.NotifyPending) != 0 {
			writeTeamMonitorDiagnostic(c.stderr, "MONITOR_NOTIFICATION_FAILED")
		}
		setTeamMonitorChannelIssues(&report, channelState.issueCodes())
		if !channelState.persistFailed && (lastHeartbeat.IsZero() || now.Sub(lastHeartbeat) >= time.Minute) {
			if err := touchTeamMonitorHeartbeat(home, now); err != nil {
				if !heartbeatFailed {
					writeTeamMonitorDiagnostic(c.stderr, "MONITOR_HEARTBEAT_WRITE_FAILED")
				}
				heartbeatFailed = true
			} else {
				if heartbeatFailed {
					writeTeamMonitorDiagnostic(c.stderr, "MONITOR_HEARTBEAT_RECOVERED")
				}
				heartbeatFailed = false
				lastHeartbeat = now
			}
		}
		report.Watchdog = inspectTeamMonitorHeartbeat(home, now)
		setTeamMonitorWatchdogIssue(&report)
		finalizeTeamMonitorHealth(&report)
		return report, nil
	}

	_, err = check()
	if err != nil {
		return err
	}
	ticker := time.NewTicker(teamMonitorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			_, _ = check()
		}
	}
}

func collectTeamMonitorReport(ctx context.Context, home string, now time.Time) teamMonitorReport {
	report := teamMonitorReport{
		CheckedAtUTC: now.UTC().Format(time.RFC3339Nano),
		Projects:     []team.HealthProject{},
		Issues:       []teamMonitorIssue{},
	}
	free, err := teamMonitorDiskAvailable(home)
	if err != nil {
		report.Issues = append(report.Issues, teamMonitorIssue{Code: "STORAGE_CHECK_FAILED", Count: 1})
	} else {
		report.DiskKnown, report.DiskFreeBytes = true, free
		if free < teamRecommendedFree {
			report.Issues = append(report.Issues, teamMonitorIssue{Code: "DISK_LOW", Count: 1})
		}
	}
	if exe, err := currentCanonicalExecutable(); err == nil {
		report.Executable = exe
	}
	probeErr, presence, presOK, serviceExe := probeTeamMonitorWithPresenceAndExe(ctx, home)
	if probeErr == nil || errors.Is(probeErr, errTeamIncompatible) {
		compatible := probeErr == nil
		report.ServiceCompatible = &compatible
		if !compatible {
			report.Issues = append(report.Issues, teamMonitorIssue{Code: "SERVICE_INCOMPATIBLE", Count: 1})
		} else if serviceExe != "" {
			report.ServiceExecutable = serviceExe
			match := report.Executable != "" && sameCanonicalLocalPath(report.Executable, serviceExe)
			report.ExecutableMatch = &match
			if !match {
				report.Issues = append(report.Issues, teamMonitorIssue{Code: "EXECUTABLE_MISMATCH", Count: 1})
			}
		}
	} else {
		report.Issues = append(report.Issues, teamMonitorIssue{Code: "SERVICE_UNAVAILABLE", Count: 1})
	}

	var livePresence map[dashboardPresenceKey]team.Presence
	if probeErr == nil && presOK {
		livePresence = make(map[dashboardPresenceKey]team.Presence, len(presence))
		for _, signal := range presence {
			if signal.AGYState == "SIDECAR" || signal.Project == "" || signal.Alias == "" {
				continue
			}
			livePresence[dashboardPresenceKey{project: signal.Project, alias: signal.Alias}] = signal
		}
	}

	dbCtx, cancelDB := context.WithTimeout(ctx, teamMonitorDBTimeout)
	projects, err := teamMonitorReadHealth(dbCtx, filepath.Join(home, "team.db"), now)
	cancelDB()
	if err != nil {
		report.Issues = append(report.Issues, teamMonitorIssue{Code: "DATABASE_UNAVAILABLE", Count: 1})
	} else {
		report.healthReadOK = true
		if livePresence != nil {
			nowUnix := now.UTC().Unix()
			for i := range projects {
				if len(projects[i].SilentDropClaude) == 0 {
					continue
				}
				filtered := make([]team.ClaudeSilentDropSummary, 0, len(projects[i].SilentDropClaude))
				for _, entry := range projects[i].SilentDropClaude {
					if signal, ok := livePresence[dashboardPresenceKey{project: projects[i].Project, alias: entry.Alias}]; ok &&
						signal.LastChannel > 0 &&
						nowUnix-signal.LastChannel <= 60 &&
						signal.LastChannel >= entry.LatestTimeoutAt &&
						!signal.ChannelSuspect {
						continue
					}
					filtered = append(filtered, entry)
				}
				if len(filtered) == 0 {
					projects[i].SilentDropClaude = nil
				} else {
					projects[i].SilentDropClaude = filtered
				}
			}
		}
		report.Projects = projects
		for _, project := range projects {
			if project.Unknown > 0 {
				report.Issues = append(report.Issues, teamMonitorIssue{Code: "UNKNOWN", Project: project.Project, Count: project.Unknown})
			}
			if project.Unconfirmed > 0 {
				report.Issues = append(report.Issues, teamMonitorIssue{Code: "UNCONFIRMED", Project: project.Project, Count: project.Unconfirmed})
			}
			if project.Stalled > 0 || project.QueuedOver120 > 0 || project.OldestQueuedSeconds > teamMonitorQueueAge {
				count := project.QueuedOver120
				if count == 0 {
					count = project.Stalled
				}
				if count == 0 {
					count = project.Queued
				}
				report.Issues = append(report.Issues, teamMonitorIssue{Code: "QUEUED_OVER_120S", Project: project.Project, Count: count, OldestQueuedSeconds: project.OldestQueuedSeconds})
			}
			if project.StalledInFlight > 0 {
				report.Issues = append(report.Issues, teamMonitorIssue{Code: "ATTEMPTED_OVER_120S", Project: project.Project, Count: project.StalledInFlight, OldestInFlightSeconds: project.OldestInFlightSeconds})
			}
			if project.HighDuplicateAcks > 0 {
				report.Issues = append(report.Issues, teamMonitorIssue{Code: "HIGH_DUPLICATE_ACKS", Project: project.Project, Count: project.HighDuplicateAcks, MaxDuplicateAcks: project.MaxDuplicateAcks})
			}
			if len(project.SilentDropClaude) > 0 {
				report.Issues = append(report.Issues, teamMonitorIssue{Code: "CLAUDE_CHANNEL_SUSPECT", Project: project.Project, Count: int64(len(project.SilentDropClaude))})
			}
		}
	}
	report.CodexStorage = inspectCodexStorage()
	report.Watchdog = inspectTeamMonitorHeartbeat(home, now)
	setTeamMonitorWatchdogIssue(&report)
	setTeamMonitorChannelIssues(&report, teamMonitorChannelIssueCodes(home))
	sortTeamMonitorReport(&report)
	finalizeTeamMonitorHealth(&report)
	return report
}

func inspectCodexStorage() *teamMonitorCodexStorage {
	codexDir := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexDir == "" {
		home, err := teamMonitorUserHomeDir()
		if err != nil || home == "" {
			return nil
		}
		codexDir = filepath.Join(home, ".codex")
	}
	files := []string{
		"thread_history_1.sqlite",
		"thread_history_1.sqlite-wal",
		"state_5.sqlite",
		"state_5.sqlite-wal",
		"logs_2.sqlite",
		"logs_2.sqlite-wal",
	}
	var total, largestBytes int64
	var largestName string
	for _, name := range files {
		info, err := os.Stat(filepath.Join(codexDir, name))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		size := info.Size()
		total += size
		if size > largestBytes {
			largestBytes = size
			largestName = name
		}
	}
	if total < teamMonitorCodexWarnBytes {
		return nil
	}
	totalMB := total / (1024 * 1024)
	largestMB := largestBytes / (1024 * 1024)
	return &teamMonitorCodexStorage{
		TotalBytes:  total,
		TotalMB:     totalMB,
		LargestFile: largestName,
		LargestMB:   largestMB,
		Advisory:    fmt.Sprintf("Codex local SQLite storage totals %d MB (largest: %s, %d MB); large history DBs can slow codex_queue calls to 5-10s (client-side storage, not an AgentLink fault).", totalMB, largestName, largestMB),
	}
}

func teamMonitorWatchIssues(report teamMonitorReport) []teamMonitorIssue {
	issues := append([]teamMonitorIssue(nil), report.Issues...)
	for _, project := range report.Projects {
		if project.RoleReminders > 0 {
			issues = append(issues, teamMonitorIssue{Code: "ROLE_REMINDER", Project: project.Project, Count: project.RoleReminders})
		}
	}
	return issues
}

func probeTeamMonitorWithPresence(ctx context.Context, home string) (error, []team.Presence, bool) {
	err, presence, presOK, _ := probeTeamMonitorWithPresenceAndExe(ctx, home)
	return err, presence, presOK
}

func probeTeamMonitorWithPresenceAndExe(ctx context.Context, home string) (error, []team.Presence, bool, string) {
	if teamMonitorProbeService == nil && teamMonitorReadPresence == nil {
		return probeTeamServiceAndPresenceWithExe(ctx, home)
	}
	probeFn := teamMonitorProbeService
	if probeFn == nil {
		probeFn = probeTeamMonitorService
	}
	probeCtx, cancelProbe := context.WithTimeout(ctx, teamMonitorProbeTimeout)
	probeErr := probeFn(probeCtx, home)
	cancelProbe()
	if probeErr != nil || ctx.Err() != nil {
		return probeErr, nil, false, ""
	}
	presFn := teamMonitorReadPresence
	if presFn == nil {
		presFn = readTeamDashboardPresence
	}
	presCtx, cancelPres := context.WithTimeout(ctx, teamDashboardPresenceTimeout)
	presence, presOK := presFn(presCtx, home)
	cancelPres()
	return nil, presence, presOK, ""
}

func probeTeamServiceAndPresence(ctx context.Context, home string) (error, []team.Presence, bool) {
	err, presence, presOK, _ := probeTeamServiceAndPresenceWithExe(ctx, home)
	return err, presence, presOK
}

func probeTeamServiceAndPresenceWithExe(ctx context.Context, home string) (error, []team.Presence, bool, string) {
	totalCtx, cancelTotal := context.WithTimeout(ctx, teamMonitorCombinedProbeTimeout)
	defer cancelTotal()
	discovery, err := readTeamDiscovery(filepath.Join(home, teamDiscoveryName))
	if err != nil {
		return err, nil, false, ""
	}
	client := &http.Client{Timeout: teamMonitorProbeTimeout, Transport: teamLoopbackTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	probeCtx, cancelProbe := context.WithTimeout(totalCtx, teamMonitorProbeTimeout)
	defer cancelProbe()
	if err := verifyTeamService(probeCtx, client, discovery); err != nil {
		return err, nil, false, ""
	}
	var healthResp team.Response
	if err := teamHTTPCall(probeCtx, client, discovery, team.Request{Op: "health-probe"}, &healthResp); err != nil {
		return err, nil, false, ""
	}
	if healthResp.State != "READY" {
		return errors.New("team health probe is not ready"), nil, false, ""
	}
	serviceExe := strings.TrimSpace(healthResp.ServiceExecutable)
	presCtx, cancelPres := context.WithTimeout(totalCtx, teamDashboardPresenceTimeout)
	defer cancelPres()
	var presResp team.Response
	if err := teamHTTPCall(presCtx, client, discovery, team.Request{Op: "dashboard-presence"}, &presResp); err != nil || presResp.State != "READY" {
		return nil, nil, false, serviceExe
	}
	return nil, presResp.Presence, true, serviceExe
}

func probeTeamMonitorService(ctx context.Context, home string) error {
	discovery, err := readTeamDiscovery(filepath.Join(home, teamDiscoveryName))
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: teamMonitorProbeTimeout, Transport: teamLoopbackTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if err := verifyTeamService(ctx, client, discovery); err != nil {
		return err
	}
	var response team.Response
	if err := teamHTTPCall(ctx, client, discovery, team.Request{Op: "health-probe"}, &response); err != nil {
		return err
	}
	if response.State != "READY" {
		return errors.New("team health probe is not ready")
	}
	return nil
}

func teamMonitorLockPath(home string) (string, error) {
	config, err := teamMonitorUserConfigDir()
	if err != nil {
		return "", err
	}
	base := filepath.Join(config, "AgentLink")
	normalized := resolveTeamMonitorHomeAlias(home)
	if runtime.GOOS == "windows" {
		normalized = strings.ToLower(normalized)
	}
	digest := sha256.Sum256([]byte(normalized))
	return filepath.Join(base, "team-monitor-"+hex.EncodeToString(digest[:12])), nil
}

func resolveTeamMonitorHomeAlias(home string) string {
	normalized := filepath.Clean(home)
	probe := normalized
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(probe)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved)
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return normalized
		}
		missing = append(missing, filepath.Base(probe))
		probe = parent
	}
}

func teamMonitorHeartbeatPath(home string) (string, error) {
	lockPath, err := teamMonitorLockPath(home)
	if err != nil {
		return "", err
	}
	return lockPath + ".heartbeat", nil
}

func touchTeamMonitorHeartbeat(home string, now time.Time) error {
	path, err := teamMonitorHeartbeatPath(home)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Chtimes(path, now, now)
}

func inspectTeamMonitorHeartbeat(home string, now time.Time) teamMonitorWatchdog {
	path, err := teamMonitorHeartbeatPath(home)
	if err != nil {
		return teamMonitorWatchdog{State: "missing"}
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return teamMonitorWatchdog{State: "missing"}
		}
		return teamMonitorWatchdog{State: "stale"}
	}
	modified := info.ModTime()
	if modified.After(now) {
		return teamMonitorWatchdog{State: "stale"}
	}
	age := int64(now.Sub(modified).Seconds())
	watchdog := teamMonitorWatchdog{State: "fresh", LastSuccessUTC: modified.UTC().Format(time.RFC3339), AgeSeconds: &age}
	if now.Sub(modified) > teamMonitorHeartbeatAge {
		watchdog.State = "stale"
	}
	return watchdog
}

func setTeamMonitorWatchdogIssue(report *teamMonitorReport) {
	filtered := report.Issues[:0]
	for _, issue := range report.Issues {
		if issue.Code != "WATCHDOG_MISSING" && issue.Code != "WATCHDOG_STALE" {
			filtered = append(filtered, issue)
		}
	}
	report.Issues = filtered
	if report.Watchdog.State == "missing" {
		report.Issues = append(report.Issues, teamMonitorIssue{Code: "WATCHDOG_MISSING", Count: 1})
	} else if report.Watchdog.State == "stale" {
		report.Issues = append(report.Issues, teamMonitorIssue{Code: "WATCHDOG_STALE", Count: 1})
	}
	sortTeamMonitorReport(report)
}

func setTeamMonitorChannelIssues(report *teamMonitorReport, codes []string) {
	filtered := report.Issues[:0]
	for _, issue := range report.Issues {
		if issue.Code != "ALERT_LOG_FAILED" && issue.Code != "ALERT_NOTIFY_FAILED" && issue.Code != "ALERT_STATE_FAILED" {
			filtered = append(filtered, issue)
		}
	}
	report.Issues = filtered
	for _, code := range codes {
		report.Issues = append(report.Issues, teamMonitorIssue{Code: code, Count: 1})
	}
	sortTeamMonitorReport(report)
	finalizeTeamMonitorHealth(report)
}

func isTeamMonitorChannelIssue(code string) bool {
	switch code {
	case "ALERT_LOG_FAILED", "ALERT_NOTIFY_FAILED", "ALERT_STATE_FAILED":
		return true
	default:
		return false
	}
}

func teamMonitorChannelIssueCodes(home string) []string {
	state, err := loadTeamMonitorChannelState(home)
	if err != nil || state.persistFailed {
		return []string{"ALERT_STATE_FAILED"}
	}
	return state.issueCodes()
}

func teamMonitorAlertStatePath(home string) (string, error) {
	lockPath, err := teamMonitorLockPath(home)
	if err != nil {
		return "", err
	}
	return lockPath + ".alerts.json", nil
}

func loadTeamMonitorChannelState(home string) (*teamMonitorChannelState, error) {
	path, err := teamMonitorAlertStatePath(home)
	state := &teamMonitorChannelState{path: path}
	if err != nil {
		state.persistFailed = true
		return state, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		state.persistFailed = true
		return state, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		state.persistFailed = true
		return state, err
	}
	if info.Size() > 256<<10 {
		_ = f.Close()
		state.persistFailed = true
		return state, errors.New("monitor alert state is too large")
	}
	data, err := io.ReadAll(io.LimitReader(f, (256<<10)+1))
	closeErr := f.Close()
	if err != nil {
		state.persistFailed = true
		return state, err
	}
	if closeErr != nil {
		state.persistFailed = true
		return state, closeErr
	}
	if len(data) > 256<<10 {
		state.persistFailed = true
		return state, errors.New("monitor alert state is too large")
	}
	if err := json.Unmarshal(data, state); err != nil {
		state.persistFailed = true
		state.path = path
		return state, err
	}
	state.path = path
	for _, pending := range append(append([]teamMonitorTransition{}, state.LogPending...), state.NotifyPending...) {
		if !validTeamMonitorTransition(pending) {
			state.persistFailed = true
			return state, errors.New("monitor alert state is invalid")
		}
	}
	state.filterNotifyPending()
	return state, nil
}

func validTeamMonitorTransition(transition teamMonitorTransition) bool {
	if transition.Event != "ALERT" && transition.Event != "RECOVERY" {
		return false
	}
	switch transition.Issue.Code {
	case "STORAGE_CHECK_FAILED", "SERVICE_UNAVAILABLE", "SERVICE_INCOMPATIBLE", "DATABASE_UNAVAILABLE", "DISK_LOW":
		return transition.Issue.Project == ""
	case "UNKNOWN", "UNCONFIRMED", "QUEUED_OVER_120S", "ATTEMPTED_OVER_120S", "HIGH_DUPLICATE_ACKS", "CLAUDE_CHANNEL_SUSPECT", "ROLE_REMINDER":
		return uuidPattern.MatchString(transition.Issue.Project)
	default:
		return false
	}
}

func (s *teamMonitorChannelState) applyLogPending(alerts *teamMonitorAlertState) {
	for _, transition := range s.LogPending {
		key := teamMonitorIssueKey(transition.Issue)
		if transition.Event == "ALERT" {
			alerts.active[key] = transition.Issue
		} else {
			delete(alerts.active, key)
		}
	}
}

func (s *teamMonitorChannelState) enqueue(transitions []teamMonitorTransition) {
	for _, transition := range transitions {
		if !validTeamMonitorTransition(transition) {
			continue
		}
		s.LogPending = append(s.LogPending, transition)
		if isTeamMonitorNotifiableAlert(transition) {
			s.NotifyPending = upsertTeamMonitorTransition(s.NotifyPending, transition)
		} else {
			s.removeNotifyPending(teamMonitorIssueKey(transition.Issue))
		}
		s.dirty = true
	}
}

func isTeamMonitorNotifiableAlert(transition teamMonitorTransition) bool {
	if transition.Event != "ALERT" || transition.Issue.Project != "" {
		return false
	}
	switch transition.Issue.Code {
	case "SERVICE_UNAVAILABLE", "SERVICE_INCOMPATIBLE", "DATABASE_UNAVAILABLE":
		return true
	default:
		return false
	}
}

func (s *teamMonitorChannelState) filterNotifyPending() {
	filtered := s.NotifyPending[:0]
	for _, transition := range s.NotifyPending {
		if isTeamMonitorNotifiableAlert(transition) {
			filtered = append(filtered, transition)
		}
	}
	if len(filtered) != len(s.NotifyPending) {
		s.NotifyPending = filtered
		s.dirty = true
	}
}

func (s *teamMonitorChannelState) removeNotifyPending(key string) {
	filtered := s.NotifyPending[:0]
	for _, transition := range s.NotifyPending {
		if teamMonitorIssueKey(transition.Issue) != key {
			filtered = append(filtered, transition)
		}
	}
	if len(filtered) != len(s.NotifyPending) {
		s.NotifyPending = filtered
		s.dirty = true
	}
}

func (s *teamMonitorChannelState) reconcileNotifyPending(alerts *teamMonitorAlertState) {
	s.filterNotifyPending()
	s.notifyDeferred = make(map[string]bool)
	filtered := s.NotifyPending[:0]
	for _, transition := range s.NotifyPending {
		key := teamMonitorIssueKey(transition.Issue)
		if _, active := alerts.active[key]; !active {
			s.dirty = true
			continue
		}
		filtered = append(filtered, transition)
		if alerts.recoveryRuns[key] > 0 {
			s.notifyDeferred[key] = true
		}
	}
	s.NotifyPending = filtered
}

func upsertTeamMonitorTransition(pending []teamMonitorTransition, next teamMonitorTransition) []teamMonitorTransition {
	key := teamMonitorIssueKey(next.Issue)
	for i := range pending {
		if teamMonitorIssueKey(pending[i].Issue) == key {
			pending[i] = next
			return pending
		}
	}
	return append(pending, next)
}

func (s *teamMonitorChannelState) flush(logPath string, now time.Time, notify func(string, string) error) {
	before := s.pendingJSON()
	s.filterNotifyPending()
	for len(s.LogPending) > 0 {
		if err := appendTeamMonitorEvent(logPath, now, s.LogPending[0]); err != nil {
			break
		}
		s.LogPending = s.LogPending[1:]
	}
	if len(s.LogPending) > teamMonitorMaxLogPending {
		s.LogPending = append([]teamMonitorTransition(nil), s.LogPending[len(s.LogPending)-teamMonitorMaxLogPending:]...)
		s.dirty = true
	}
	var batch []teamMonitorTransition
	for _, transition := range s.NotifyPending {
		if !s.notifyDeferred[teamMonitorIssueKey(transition.Issue)] {
			batch = append(batch, transition)
		}
	}
	if len(batch) > 0 {
		if notify(teamMonitorNoticeTitle(batch), teamMonitorNoticeText(batch)) == nil {
			filtered := s.NotifyPending[:0]
			for _, transition := range s.NotifyPending {
				if s.notifyDeferred[teamMonitorIssueKey(transition.Issue)] {
					filtered = append(filtered, transition)
				}
			}
			s.NotifyPending = filtered
		}
	}
	if s.dirty || before != s.pendingJSON() || s.persistFailed {
		if err := s.persist(); err != nil {
			s.persistFailed = true
		} else {
			s.persistFailed = false
			s.dirty = false
		}
	}
}

func (s *teamMonitorChannelState) setAnomalyLogPending(pending bool) {
	if s.AnomalyLogPending != pending {
		s.AnomalyLogPending = pending
		s.dirty = true
	}
}

func (s *teamMonitorChannelState) pendingJSON() string {
	data, _ := json.Marshal(struct {
		LogPending        []teamMonitorTransition `json:"log_pending,omitempty"`
		NotifyPending     []teamMonitorTransition `json:"notify_pending,omitempty"`
		AnomalyLogPending bool                    `json:"anomaly_log_pending,omitempty"`
	}{s.LogPending, s.NotifyPending, s.AnomalyLogPending})
	return string(data)
}

func (s *teamMonitorChannelState) persist() error {
	if s.path == "" {
		return errors.New("monitor alert state path is unavailable")
	}
	if len(s.LogPending) == 0 && len(s.NotifyPending) == 0 && !s.AnomalyLogPending {
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(struct {
		LogPending        []teamMonitorTransition `json:"log_pending,omitempty"`
		NotifyPending     []teamMonitorTransition `json:"notify_pending,omitempty"`
		AnomalyLogPending bool                    `json:"anomaly_log_pending,omitempty"`
	}{s.LogPending, s.NotifyPending, s.AnomalyLogPending})
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(s.path), ".team-monitor-alert-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(append(data, '\n')); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, s.path)
}

func (s *teamMonitorChannelState) issueCodes() []string {
	var codes []string
	if len(s.LogPending) != 0 || s.AnomalyLogPending {
		codes = append(codes, "ALERT_LOG_FAILED")
	}
	if len(s.NotifyPending) != 0 {
		codes = append(codes, "ALERT_NOTIFY_FAILED")
	}
	if s.persistFailed {
		codes = append(codes, "ALERT_STATE_FAILED")
	}
	return codes
}

func sortTeamMonitorReport(report *teamMonitorReport) {
	sort.Slice(report.Projects, func(i, j int) bool { return report.Projects[i].Project < report.Projects[j].Project })
	sort.Slice(report.Issues, func(i, j int) bool {
		if report.Issues[i].Project != report.Issues[j].Project {
			return report.Issues[i].Project < report.Issues[j].Project
		}
		return report.Issues[i].Code < report.Issues[j].Code
	})
}

func printTeamMonitorConfigError(out io.Writer, _ error, now time.Time) error {
	report := teamMonitorReport{CheckedAtUTC: now.UTC().Format(time.RFC3339Nano), Watchdog: teamMonitorWatchdog{State: "missing"}, Projects: []team.HealthProject{}, Issues: []teamMonitorIssue{{Code: "CONFIG_UNAVAILABLE", Count: 1}, {Code: "WATCHDOG_MISSING", Count: 1}}}
	report.Healthy = false
	if err := writeTeamMonitorReport(out, report); err != nil {
		return err
	}
	return errors.New("team health reported issues")
}

func writeTeamMonitorReport(out io.Writer, report teamMonitorReport) error {
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = out.Write(append(data, '\n'))
	return err
}

func (s *teamMonitorAlertState) Update(issues []teamMonitorIssue) []teamMonitorTransition {
	if s.active == nil {
		s.active = make(map[string]teamMonitorIssue)
		s.failureRuns = make(map[string]int)
		s.recoveryRuns = make(map[string]int)
	}
	raw := make(map[string]teamMonitorIssue)
	for _, issue := range issues {
		if issue.Code == "WATCHDOG_MISSING" || issue.Code == "WATCHDOG_STALE" || isTeamMonitorChannelIssue(issue.Code) {
			continue
		}
		raw[teamMonitorIssueKey(issue)] = issue
	}
	candidate := make(map[string]teamMonitorIssue, len(raw)+len(s.active))
	for key, issue := range raw {
		if isTeamMonitorTransientFailure(issue.Code) {
			s.failureRuns[key]++
			s.recoveryRuns[key] = 0
			if s.failureRuns[key] >= 2 {
				candidate[key] = issue
			}
		} else {
			s.failureRuns[key] = 0
			s.recoveryRuns[key] = 0
			candidate[key] = issue
		}
	}
	for key := range s.failureRuns {
		if _, present := raw[key]; !present {
			s.failureRuns[key] = 0
		}
	}
	for key, old := range s.active {
		if _, present := candidate[key]; present {
			continue
		}
		if isTeamMonitorObservationBlocked(old, raw) {
			candidate[key] = old
			continue
		}
		if isTeamMonitorTransientFailure(old.Code) {
			if _, stillFailing := raw[key]; stillFailing {
				candidate[key] = old
				continue
			}
			s.recoveryRuns[key]++
			if s.recoveryRuns[key] < 2 {
				candidate[key] = old
				continue
			}
		} else {
			s.recoveryRuns[key] = 0
		}
	}
	var transitions []teamMonitorTransition
	for key, issue := range candidate {
		if _, wasActive := s.active[key]; !wasActive {
			transitions = append(transitions, teamMonitorTransition{Event: "ALERT", Issue: issue})
		}
	}
	for key, issue := range s.active {
		if _, remains := candidate[key]; !remains {
			transitions = append(transitions, teamMonitorTransition{Event: "RECOVERY", Issue: issue})
		}
	}
	s.active = candidate
	sort.Slice(transitions, func(i, j int) bool {
		if transitions[i].Issue.Project != transitions[j].Issue.Project {
			return transitions[i].Issue.Project < transitions[j].Issue.Project
		}
		return transitions[i].Issue.Code < transitions[j].Issue.Code
	})
	return transitions
}

func isTeamMonitorObservationBlocked(issue teamMonitorIssue, raw map[string]teamMonitorIssue) bool {
	switch issue.Code {
	case "UNKNOWN", "UNCONFIRMED", "QUEUED_OVER_120S", "ATTEMPTED_OVER_120S", "HIGH_DUPLICATE_ACKS", "CLAUDE_CHANNEL_SUSPECT", "ROLE_REMINDER":
		_, unavailable := raw[teamMonitorIssueKey(teamMonitorIssue{Code: "DATABASE_UNAVAILABLE"})]
		return unavailable
	case "DISK_LOW":
		_, unavailable := raw[teamMonitorIssueKey(teamMonitorIssue{Code: "STORAGE_CHECK_FAILED"})]
		return unavailable
	default:
		return false
	}
}

func isTeamMonitorTransientFailure(code string) bool {
	switch code {
	case "SERVICE_UNAVAILABLE", "SERVICE_INCOMPATIBLE", "DATABASE_UNAVAILABLE", "STORAGE_CHECK_FAILED":
		return true
	default:
		return false
	}
}

func teamMonitorIssueKey(issue teamMonitorIssue) string {
	return issue.Project + "\x00" + issue.Code
}

func newTeamMonitorAlertState() *teamMonitorAlertState {
	return &teamMonitorAlertState{active: make(map[string]teamMonitorIssue), failureRuns: make(map[string]int), recoveryRuns: make(map[string]int)}
}

func loadTeamMonitorState(path string, state *teamMonitorAlertState) error {
	state.active = make(map[string]teamMonitorIssue)
	for _, file := range []string{path + ".1", path} {
		f, err := os.Open(file)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		scanner := bufio.NewScanner(io.LimitReader(f, teamMonitorMaxLogBytes+1))
		scanner.Buffer(make([]byte, 1024), 64<<10)
		for scanner.Scan() {
			var event teamMonitorLogEvent
			if json.Unmarshal(scanner.Bytes(), &event) != nil || event.Code == "" {
				continue
			}
			issue := teamMonitorIssue{Code: event.Code, Project: event.Project, Count: event.Count}
			key := teamMonitorIssueKey(issue)
			if event.Event == "ALERT" {
				state.active[key] = issue
			} else if event.Event == "RECOVERY" {
				delete(state.active, key)
			}
		}
		scanErr := scanner.Err()
		closeErr := f.Close()
		if scanErr != nil {
			return scanErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	state.failureRuns = make(map[string]int)
	state.recoveryRuns = make(map[string]int)
	return nil
}

func appendTeamMonitorEvent(path string, now time.Time, transition teamMonitorTransition) error {
	event := teamMonitorLogEvent{AtUTC: now.UTC().Format(time.RFC3339Nano), Event: transition.Event, Code: transition.Issue.Code, Project: transition.Issue.Project, Count: transition.Issue.Count}
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	info, err := os.Stat(path)
	if err == nil && info.Size()+int64(len(data)) > teamMonitorMaxLogBytes {
		if err := os.Remove(path + ".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(path, path+".1"); err != nil {
			return err
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func teamMonitorNoticeTitle(transitions []teamMonitorTransition) string {
	return "AgentLink 健康告警"
}

func teamMonitorNoticeText(transitions []teamMonitorTransition) string {
	ordered := make([]teamMonitorTransition, 0, len(transitions))
	for _, transition := range transitions {
		if isTeamMonitorNotifiableAlert(transition) {
			ordered = append(ordered, transition)
		}
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Issue.Code < ordered[j].Issue.Code })
	parts := make([]string, 0, len(ordered))
	for _, transition := range ordered {
		label := transition.Issue.Code
		switch transition.Issue.Code {
		case "ATTEMPTED_OVER_120S":
			label = "在途卡滞超120秒(" + transition.Issue.Code + ")"
		case "HIGH_DUPLICATE_ACKS":
			label = "高频重复确认(" + transition.Issue.Code + ")"
		case "CLAUDE_CHANNEL_SUSPECT":
			label = "Claude通道疑似静默失活(" + transition.Issue.Code + ")"
		}
		parts = append(parts, "告警 "+label)
	}
	return strings.Join(parts, "；") + "。运行 agentlink team health 排查。"
}

func writeTeamMonitorDiagnostic(out io.Writer, code string) {
	if out == nil {
		return
	}
	_, _ = fmt.Fprintf(out, "agentlink team watch: %s\n", code)
}
