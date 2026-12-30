package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlink/internal/team"
)

const (
	teamProtocolVersion     = 3
	teamPath                = "/v1/team"
	teamMaxRequestBytes     = 64 << 10
	lanMaxLocalRequestBytes = lanMaxSnapshotBytes
	teamDiscoveryName       = "team-service.json"
	teamMainAdminName       = "main-admin.key"
)

const (
	teamMinSendFreeBytes = uint64(1 << 30)
	teamRecommendedFree  = uint64(8 << 30)
)

var (
	errTeamIncompatible = errors.New("incompatible AgentLink service; close the old Team service at a safe point before using this version")
	errTeamStorageProbe = errors.New("storage space could not be checked")
	errTeamLowStorage   = errors.New("message was not accepted because disk space is low")
)

type teamStorageProbeError struct{ cause error }

func (e teamStorageProbeError) Error() string        { return errTeamStorageProbe.Error() }
func (e teamStorageProbeError) Unwrap() error        { return e.cause }
func (e teamStorageProbeError) Is(target error) bool { return target == errTeamStorageProbe }

type teamDiscovery struct {
	Address string `json:"address"`
	Secret  string `json:"secret"`
}

func teamHome() (string, error) {
	root, err := teamHomePath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	if err := os.Chmod(root, 0700); err != nil {
		return "", err
	}
	return root, nil
}

func teamHomePath() (string, error) {
	root := strings.TrimSpace(os.Getenv("AGENTLINK_HOME"))
	if root != "" {
		if !filepath.IsAbs(root) {
			return "", errors.New("AGENTLINK_HOME must be absolute")
		}
	} else {
		base, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("locate user config directory: %w", err)
		}
		root = filepath.Join(base, "AgentLink", "team")
	}
	root, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return "", err
	}
	return root, nil
}

func teamCall(ctx context.Context, home string, r team.Request) (team.Response, error) {
	home, err := filepath.Abs(home)
	if err != nil {
		return team.Response{}, err
	}
	if !filepath.IsAbs(home) {
		return team.Response{}, errors.New("team home must be absolute")
	}
	file := filepath.Join(home, teamDiscoveryName)
	agyRegistration := r.Op == "agy-create-now" || r.Op == "agy-join-now"
	readOnlyDiagnostic := (strings.HasPrefix(r.Op, "agy-") && !agyRegistration) || r.Op == "status-id" || r.Op == "status-unknown" || r.Op == "recover" || r.Op == "result-retry" || r.Op == "busy-schedule" || r.Op == "busy-check" || r.Op == "departures" || (r.Op == "remove" && r.ID == "")
	// Long-poll wait must not spawn a Team service during a planned restart or
	// upgrade window; otherwise an older Claude Channel can restart its old exe.
	noAutoStart := readOnlyDiagnostic || r.Op == "wait" || (r.Op == "whoami" && r.ChannelVersion != "")
	discovery, err := readTeamDiscovery(file)
	if err != nil {
		if noAutoStart {
			if os.IsNotExist(err) {
				if r.Op == "wait" {
					return team.Response{}, errors.New("team service is not running")
				}
				return team.Response{}, errors.New("team service is not running; start it explicitly before querying message status")
			}
			if r.Op == "wait" {
				return team.Response{}, errors.New("team service discovery is invalid")
			}
			return team.Response{}, errors.New("team service discovery is invalid; repair it explicitly before querying message status")
		}
		if !os.IsNotExist(err) {
			return team.Response{}, err
		}
		existing, err := teamStartupMode(home, r.Op == "create" || r.Op == "agy-create-now")
		if err != nil {
			return team.Response{}, err
		}
		if err := startTeamService(home, existing); err != nil {
			return team.Response{}, err
		}
		discovery, err = awaitTeamDiscovery(ctx, file)
		if err != nil {
			return team.Response{}, err
		}
	}
	client := teamHTTPClient()
	if err := verifyTeamService(ctx, client, discovery); err != nil {
		if !isConnectionFailure(err) {
			return team.Response{}, err
		}
		if noAutoStart {
			if r.Op == "wait" {
				return team.Response{}, errors.New("team service is not responding")
			}
			return team.Response{}, errors.New("team service is not responding; restart it explicitly before querying message status")
		}
		old := discovery
		existing, err := teamStartupMode(home, false)
		if err != nil {
			return team.Response{}, err
		}
		if err := startTeamService(home, existing); err != nil {
			return team.Response{}, err
		}
		discovery, err = awaitChangedTeamDiscovery(ctx, file, old)
		if err != nil {
			return team.Response{}, err
		}
		if err := verifyTeamService(ctx, client, discovery); err != nil {
			return team.Response{}, err
		}
	}
	var response team.Response
	if err := teamHTTPCall(ctx, client, discovery, r, &response); err != nil {
		return team.Response{}, err
	}
	return response, nil
}

func readTeamDiscovery(path string) (teamDiscovery, error) {
	var d teamDiscovery
	if err := readLimitedJSONFile(path, &d, true); err != nil {
		return d, err
	}
	if d.Secret == "" {
		return d, errors.New("invalid team service discovery record")
	}
	u, err := urlParseLoopback(d.Address)
	if err != nil {
		return d, err
	}
	d.Address = u
	return d, nil
}

func urlParseLoopback(address string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" || port == "" {
		return "", errors.New("invalid team service address")
	}
	return "http://" + address, nil
}

var teamLoopbackTransport = func() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr := base.Clone()
		tr.Proxy = nil
		return tr
	}
	return &http.Transport{Proxy: nil}
}()

func teamHTTPClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: teamLoopbackTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func teamHandshakeMAC(secret, nonce string) string {
	m := hmac.New(sha256.New, []byte(secret))
	_, _ = m.Write([]byte(nonce))
	return hex.EncodeToString(m.Sum(nil))
}

func verifyTeamService(ctx context.Context, client *http.Client, d teamDiscovery) error {
	nonce, err := randomToken()
	if err != nil {
		return err
	}
	req := team.Request{Op: "handshake", Challenge: nonce, Secret: teamHandshakeClientMAC(d.Secret, nonce)}
	var response team.Response
	if err := teamHTTPCall(ctx, client, d, req, &response); err != nil {
		return err
	}
	want := teamHandshakeServerMAC(d.Secret, nonce)
	if !hmac.Equal([]byte(response.Challenge), []byte(want)) {
		return errors.New("team service identity verification failed")
	}
	if response.Version != teamProtocolVersion {
		return errTeamIncompatible
	}
	return nil
}

func teamHandshakeServerMAC(secret, nonce string) string {
	return teamHandshakeMAC(secret, "server:"+nonce)
}

func teamHandshakeClientMAC(secret, nonce string) string {
	return teamHandshakeMAC(secret, "client:"+nonce)
}

func teamHTTPCall(ctx context.Context, client *http.Client, d teamDiscovery, value team.Request, result *team.Response) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Address+teamPath, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if value.Op != "handshake" {
		req.Header.Set("Authorization", "Bearer "+d.Secret)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxResponseBytes {
		return errors.New("team service response too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return teamHTTPStatusError(resp.StatusCode, data)
	}
	if err := json.Unmarshal(data, result); err != nil {
		return errors.New("team service returned invalid response")
	}
	return nil
}

func cleanSamePlatformField(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= maxLen {
			break
		}
	}
	return b.String()
}

func teamHTTPStatusError(status int, body []byte) error {
	var envelope struct {
		Error           string `json:"error"`
		Platform        string `json:"platform,omitempty"`
		Alias           string `json:"alias,omitempty"`
		Peer            string `json:"peer,omitempty"`
		Native          string `json:"native,omitempty"`
		GroupID         string `json:"group_id,omitempty"`
		Name            string `json:"name,omitempty"`
		FromGroup       string `json:"from_group,omitempty"`
		FromGroupName   string `json:"from_group_name,omitempty"`
		ToGroup         string `json:"to_group,omitempty"`
		ToGroupName     string `json:"to_group_name,omitempty"`
		SuggestedTarget string `json:"suggested_target,omitempty"`
		SuggestedName   string `json:"suggested_name,omitempty"`
		Reason          string `json:"reason,omitempty"`
	}
	if json.Unmarshal(body, &envelope) == nil {
		switch envelope.Error {
		case "same_platform_native":
			return errors.New(team.FormatSamePlatformNativeMessage(
				cleanSamePlatformField(envelope.Platform, 32),
				cleanSamePlatformField(envelope.Alias, 128),
				cleanSamePlatformField(envelope.Peer, 256),
				cleanSamePlatformField(envelope.Native, 256),
			))
		case "tier_route_blocked":
			return errors.New(team.FormatTierRouteBlockedMessage(
				cleanSamePlatformField(envelope.FromGroup, 64),
				cleanSamePlatformField(envelope.FromGroupName, 128),
				cleanSamePlatformField(envelope.ToGroup, 64),
				cleanSamePlatformField(envelope.ToGroupName, 128),
				cleanSamePlatformField(envelope.SuggestedTarget, 128),
				cleanSamePlatformField(envelope.SuggestedName, 128),
				cleanSamePlatformField(envelope.Reason, 64),
			))
		case "group_lead_unavailable":
			return errors.New(team.FormatGroupLeadUnavailableMessage(
				cleanSamePlatformField(envelope.GroupID, 64),
				cleanSamePlatformField(envelope.Name, 128),
			))
		case "group_not_found":
			return errors.New("group was not found in this project (group_not_found)")
		case "group_already_exists":
			return errors.New("group ID already exists in this project (group_already_exists)")
		case "group_not_empty":
			return errors.New("group is not empty; use disband to release members and tasks without closing sessions (group_not_empty)")
		case "group_lead_conflict":
			return errors.New("member is currently a tier-2 group lead; vacate lead first or confirm force_vacate_lead (group_lead_conflict)")
		case "group_reassign_rejected":
			return errors.New("cannot change group via team join; use team group assign or the dashboard (group_reassign_rejected)")
		case "group_unauthorized":
			return errors.New("only @master or local administrator can manage groups (group_unauthorized)")
		case "group_invalid_field":
			return errors.New("invalid group field value (group_invalid_field)")
		case "credential_retired":
			return team.ErrRetiredCredential
		case "project_retired":
			return errors.New("project has been migrated and retired on this machine")
		case "leave_identity_mismatch":
			return errors.New("team leave project and member ID must match the current identity")
		case "leave_not_started":
			return errors.New("team leave cancel requires a current handoff; run team leave to refresh the preview")
		case "withdraw_not_pending":
			return errors.New("team leave withdraw is only for an unverified pending member")
		case "event_not_found":
			return errors.New("team event was not found in this project")
		case "event_id_invalid":
			return errors.New("team events --id requires a positive event number")
		case "main_transfer_required":
			return errors.New("current main must transfer first with team main")
		case "unsettled_messages":
			return errors.New("unsettled messages block exit; inspect team inbox and status before retrying")
		case "member_not_ready":
			return errors.New("team member is not READY")
		case "events_for_main_only":
			return errors.New("only the current project main can confirm team events")
		case "project_not_found":
			return errors.New("team project was not found; check its name or UUID")
		case "project_name_ambiguous":
			return errors.New("team project name is ambiguous; use its UUID")
		case "target_not_ready":
			return errors.New("team target is not READY")
		case "native_peer_unavailable":
			return errors.New("team target has no verified native peer")
		case "stale_version":
			return errors.New("team directory changed; refresh and retry")
		case "storage_space_unavailable":
			return errors.New("team storage space could not be checked")
		case "insufficient_storage":
			return errors.New("message was not accepted because disk space is low")
		case "invalid_reference":
			return errors.New("team --ref only for a reply to the original sender; omit --ref for a new task to another member")
		case "request_id_conflict":
			return errors.New("team request ID conflicts with a previous request; check its status before trying again")
		case "request_id_expired":
			return errors.New("team request ID has expired; check its status before creating a new request")
		case "request_id_invalid":
			return errors.New("team request ID is invalid; check its status before retrying")
		case "schedule_inactive":
			return errors.New(agyBusyScheduleStop)
		case "sidecar_superseded":
			return errors.New("superseded Sidecar instance")
		case "ownership_taken_over":
			return errors.New("message ownership was transferred to another session; stop immediately and do not duplicate work")
		case "task_not_found":
			return errors.New("task was not found in this project")
		case "task_duplicate_id":
			return errors.New("task ID already exists in this project (case-insensitive)")
		case "task_version_conflict":
			return errors.New("task version conflict; refresh with team task show and retry")
		case "task_unauthorized":
			return errors.New("not authorized for this task operation")
		case "task_cycle":
			return errors.New("task dependency would introduce a cycle")
		case "task_self_accept":
			return errors.New("task owner cannot accept their own task; assign an independent reviewer")
		case "task_not_in_review":
			return errors.New("task must be in IN_REVIEW state before acceptance")
		case "task_invalid_dep":
			return errors.New("invalid or missing dependency task ID in this project")
		case "task_invalid_state":
			return errors.New("invalid task state; use TODO, IN_PROGRESS, BLOCKED, IN_REVIEW, or CANCELLED (DONE requires accept)")
		case "task_invalid_field":
			return errors.New("invalid task field value")
		case "task_target_not_ready":
			return errors.New("target member is not READY in this project")
		case "task_terminal_state":
			return errors.New("task is DONE or CANCELLED; only @master can modify or reopen it")
		case "owner_still_running":
			return errors.New("original agent is still running (OWNER_STILL_RUNNING); stop or close the previous session before taking over")
		case "active_delivery_lease":
			return errors.New("active delivery lease blocks takeover (ACTIVE_DELIVERY_LEASE); wait for the lease to expire or release ATTEMPTED leases from Dashboard after confirming the previous session has stopped")
		case "takeover_auth_required":
			return errors.New("session takeover requires dashboard pre-authorization or master authorization")
		case "takeover_already_owner":
			return errors.New("caller already owns this message or session (ALREADY_OWNER)")
		case "takeover_already_closed":
			return errors.New("message is already closed or consumed and cannot be taken over (ALREADY_CLOSED)")
		case "takeover_not_dispatched":
			return errors.New("message has not yet been dispatched (NOT_YET_DISPATCHED)")
		case "takeover_body_unavailable":
			return errors.New("message body is unavailable and cannot be taken over (BODY_UNAVAILABLE)")
		case "takeover_epoch_mismatch":
			return errors.New("takeover owner_epoch mismatch; refresh takeover --preview before retrying")
		case "takeover_conflict":
			return errors.New("takeover conflicted with a concurrent update; refresh preview and retry")
		case "takeover_master_only":
			return errors.New("only the current project master may authorize a session takeover")
		case "consume_blocked_work_stage":
			return errors.New("cannot consume message while work_stage is BLOCKED, NEEDS_VERIFICATION, INTERRUPTED, or ESCALATED; verify and update checkpoint to SAVED before consuming")
		case "closed_unknown_unconsumable":
			return errors.New("CLOSED_UNKNOWN message cannot be consumed as a delivered message")
		case "agy_queued_unreadable":
			return errors.New("QUEUED AGY message cannot be acknowledged or consumed; pull or claim it first")
		case "agy_read_required":
			return errors.New("AGY message must be read by exact ID with team inbox --id before acknowledgment")
		case "agy_ack_required":
			return errors.New("AGY message must be acknowledged with team ack before consumption")
		case "agy_claim_required":
			return errors.New("AGY message must be claimed or pulled before it can be read")
		case "recipient_only":
			return errors.New("only the actual recipient may acknowledge, consume, or record a checkpoint for this message")
		case "checkpoint_consumed":
			return errors.New("CONSUMED message cannot accept new checkpoints")
		case "checkpoint_closed_unknown":
			return errors.New("CLOSED_UNKNOWN message cannot accept new checkpoints")
		case "checkpoint_invalid_state":
			return errors.New("checkpoint requires ATTEMPTED, UNKNOWN, or ACKED state")
		case "checkpoint_unacked_stage":
			return errors.New("unacknowledged message may only record work_stage BLOCKED, NEEDS_VERIFICATION, INTERRUPTED, or ESCALATED")
		case "self_send":
			return errors.New("self-send is not allowed; choose a different member address")
		case "member_in_handoff":
			return errors.New("member is in handoff; new mail or registration operations are blocked")
		case "identity_already_registered":
			return errors.New("native identity is already registered with a different project or credential")
		case "member_already_ready":
			return errors.New("member is already READY")
		case "member_not_pending":
			return errors.New("member is not PENDING")
		case "invalid_challenge":
			return errors.New("verification challenge is invalid or expired; re-run join to get a fresh challenge")
		case "no_verification_message":
			return errors.New("no current verification message is available")
		case "member_not_found":
			return errors.New("target member was not found or is already retired in this project")
		case "member_not_active":
			return errors.New("target member is not active")
		case "main_required":
			return errors.New("a READY current main in the same project is required")
		case "sender_only":
			return errors.New("only the original sender may close this notification")
		case "close_unknown_invalid_state":
			return errors.New("only UNKNOWN notifications can be closed")
		case "unsupported_operation":
			return errors.New("remote host or team service does not support this operation; upgrade and restart team serve on both machines")
		case "host_only_operation":
			return errors.New("this operation is restricted to the project host machine")
		case "machine_unauthorized":
			return errors.New("this machine is not authorized for the remote project; re-attach the project invite code")
		case "machine_ownership_mismatch":
			return errors.New("member binding belongs to a different machine and cannot be updated from this host")
		case "profile_scope_required":
			return errors.New("scoped team profile requires both --project <UUID> and --alias <exact personal alias>")
		case "profile_scope_mismatch":
			return errors.New("profile --project or --alias does not match the authenticated member; run team whoami to verify")
		case "profile_invalid_alias":
			return errors.New("profile --alias must be an exact personal alias without @; dynamic aliases are not allowed")
		case "profile_role_too_long":
			return errors.New("profile --role exceeds the 256-character limit; shorten the role description and retry")
		case "profile_role_empty":
			return errors.New("profile --role cannot be empty")
		case "profile_self_only_required":
			return errors.New("updating your own role with --project/--alias requires --self-only")
		case "profile_master_only":
			return errors.New("only the current READY project @master may update another member's role; ordinary members must use --self-only for their own role")
		case "too_large":
			return errors.New("request payload exceeds service limit")
		case "unauthorized":
			return errors.New("team request was rejected")
		}
	}
	return fmt.Errorf("team service returned HTTP %d", status)
}

func isConnectionFailure(err error) bool {
	var op *net.OpError
	return errors.As(err, &op)
}

func awaitChangedTeamDiscovery(ctx context.Context, path string, old teamDiscovery) (teamDiscovery, error) {
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if d, err := readTeamDiscovery(path); err == nil && (d.Address != old.Address || d.Secret != old.Secret) {
			return d, nil
		}
		select {
		case <-ctx.Done():
			return teamDiscovery{}, ctx.Err()
		case <-deadline.C:
			return teamDiscovery{}, errors.New("team service restart did not become ready")
		case <-tick.C:
		}
	}
}

func teamStartupMode(home string, allowInitialize bool) (bool, error) {
	homeInfo, err := os.Stat(home)
	if errors.Is(err, os.ErrNotExist) {
		if allowInitialize {
			return false, nil
		}
		return false, errors.New("existing team state is required")
	}
	if err != nil {
		return false, fmt.Errorf("inspect team home: %w", err)
	}
	if !homeInfo.IsDir() {
		return false, errors.New("team home is not a directory")
	}
	_, dbErr := os.Lstat(filepath.Join(home, "team.db"))
	_, keyErr := os.Lstat(filepath.Join(home, teamMainAdminName))
	dbExists := dbErr == nil
	keyExists := keyErr == nil
	if dbErr != nil && !errors.Is(dbErr, os.ErrNotExist) {
		return false, fmt.Errorf("inspect existing team database: %w", dbErr)
	}
	if keyErr != nil && !errors.Is(keyErr, os.ErrNotExist) {
		return false, fmt.Errorf("inspect existing team credential: %w", keyErr)
	}
	if dbExists != keyExists {
		return false, errors.New("team database and main admin credential must both exist")
	}
	if !dbExists {
		if allowInitialize {
			return false, nil
		}
		return false, errors.New("existing team database and main admin credential are required")
	}
	if _, err := validateExistingTeam(home); err != nil {
		return false, err
	}
	return true, nil
}

func startTeamService(home string, existing bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd, err := startTeamCommand(exe, home, existing)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start team service: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func awaitTeamDiscovery(ctx context.Context, path string) (teamDiscovery, error) {
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if d, err := readTeamDiscovery(path); err == nil {
			return d, nil
		}
		select {
		case <-ctx.Done():
			return teamDiscovery{}, ctx.Err()
		case <-deadline.C:
			return teamDiscovery{}, errors.New("team service did not become ready")
		case <-tick.C:
		}
	}
}

func (c *command) teamService(ctx context.Context, op string, args []string) error {
	switch op {
	case "channel":
		home, err := teamHome()
		if err != nil {
			return err
		}
		return c.teamChannel(ctx, home, args)
	case "serve":
		switch len(args) {
		case 0:
			home, err := teamHome()
			if err != nil {
				return err
			}
			return serveTeam(ctx, home)
		case 1:
			if args[0] != "--existing" {
				return errors.New("team serve accepts only --existing")
			}
			home, err := teamHomePath()
			if err != nil {
				return err
			}
			return serveExistingTeam(ctx, home)
		default:
			return errors.New("team serve accepts no arguments or --existing")
		}
	default:
		return errors.New("unknown team service operation")
	}
}

func serveTeam(ctx context.Context, home string) error {
	return serveTeamMode(ctx, home, false)
}

func serveExistingTeam(ctx context.Context, home string) error {
	return serveTeamMode(ctx, home, true)
}

func serveTeamMode(ctx context.Context, home string, existing bool) error {
	dbPath := filepath.Join(home, "team.db")
	var mainAdminKey string
	var err error
	if existing {
		mainAdminKey, err = validateExistingTeam(home)
		if err != nil {
			return err
		}
	} else if err := rejectPartialTeamState(home); err != nil {
		return err
	}
	unlock, err := lockStateFile(dbPath)
	if err != nil {
		return err
	}
	defer unlock()
	if existing {
		mainAdminKey, err = validateExistingTeam(home)
	} else {
		if err = rejectPartialTeamState(home); err == nil {
			mainAdminKey, err = teamMainAdminKey(home)
		}
	}
	if err != nil {
		return err
	}
	s, err := team.Open(dbPath)
	if err != nil {
		return err
	}
	defer s.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	secret, err := randomToken()
	if err != nil {
		return err
	}
	d := newTeamDispatch(home, s)
	d.lan = newLanManager(home, s, lanManagerCallbacks{
		localHandle:     d.handleLocal,
		onRemotePending: d.handleRemotePending,
		readLocalSnapshot: func(ctx context.Context, project string) (*team.DashboardProject, error) {
			projects, err := team.ReadDashboard(ctx, dbPath)
			if err != nil {
				return nil, err
			}
			for i := range projects {
				if strings.EqualFold(projects[i].Project, project) {
					snap := projects[i]
					return &snap, nil
				}
			}
			return nil, errors.New("project not found")
		},
	})
	discovery := teamDiscovery{Address: listener.Addr().String(), Secret: secret}
	path := filepath.Join(home, teamDiscoveryName)
	if err := writeTeamDiscovery(path, discovery); err != nil {
		return err
	}
	defer os.Remove(path)
	if exe, err := currentCanonicalExecutable(); err == nil {
		_ = writeTeamRuntimeExe(home, exe, "service", os.Getpid())
	}
	dispatchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	d.lan.Start(dispatchCtx)
	defer d.lan.Stop()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.run(dispatchCtx)
	}()
	adminHandle := teamAdminHandler(s, mainAdminKey, d.handle)
	handle := teamStorageHandler(home, diskAvailableBytes, adminHandle)
	httpHandler := teamLanLocalHTTPHandler(secret, mainAdminKey, d.lan, teamHTTPHandler(secret, handle))
	server := &http.Server{
		Handler:           httpHandler,
		BaseContext:       func(net.Listener) context.Context { return dispatchCtx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
		cancel()
		d.signal()
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		err := server.Shutdown(shutdown)
		wg.Wait()
		return err
	case err := <-errCh:
		cancel()
		d.signal()
		wg.Wait()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func rejectPartialTeamState(home string) error {
	dbInfo, dbErr := os.Lstat(filepath.Join(home, "team.db"))
	keyInfo, keyErr := os.Lstat(filepath.Join(home, teamMainAdminName))
	dbExists, keyExists := dbErr == nil, keyErr == nil
	if dbErr != nil && !errors.Is(dbErr, os.ErrNotExist) {
		return dbErr
	}
	if keyErr != nil && !errors.Is(keyErr, os.ErrNotExist) {
		return keyErr
	}
	if dbExists != keyExists {
		return errors.New("team database and main admin credential must both exist")
	}
	if dbExists && (!dbInfo.Mode().IsRegular() || !keyInfo.Mode().IsRegular() || dbInfo.Size() == 0 || keyInfo.Size() == 0) {
		return errors.New("team database and main admin credential must be non-empty regular files")
	}
	return nil
}

func validateExistingTeam(home string) (string, error) {
	homeInfo, err := os.Stat(home)
	if err != nil {
		return "", fmt.Errorf("existing team home is unavailable: %w", err)
	}
	if !homeInfo.IsDir() {
		return "", errors.New("existing team home is not a directory")
	}
	dbPath := filepath.Join(home, "team.db")
	dbInfo, err := os.Lstat(dbPath)
	if err != nil {
		return "", fmt.Errorf("existing team database is unavailable: %w", err)
	}
	if !dbInfo.Mode().IsRegular() || dbInfo.Size() == 0 {
		return "", errors.New("existing team database is not a non-empty regular file")
	}
	keyPath := filepath.Join(home, teamMainAdminName)
	keyInfo, err := os.Lstat(keyPath)
	if err != nil {
		return "", fmt.Errorf("existing main admin credential is unavailable: %w", err)
	}
	if !keyInfo.Mode().IsRegular() || keyInfo.Size() == 0 {
		return "", errors.New("existing main admin credential is not a non-empty regular file")
	}
	key, err := readToken(keyPath)
	if err != nil {
		return "", err
	}
	if len(key) < 32 {
		return "", errors.New("invalid main admin credential")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	projects, err := team.ReadHealth(ctx, dbPath, time.Now())
	if err != nil {
		return "", fmt.Errorf("existing team database is invalid: %w", err)
	}
	if len(projects) == 0 {
		return "", errors.New("existing team database contains no projects")
	}
	return key, nil
}

func teamMainAdminKey(home string) (string, error) {
	path := filepath.Join(home, teamMainAdminName)
	key, err := readToken(path)
	if err == nil {
		if len(key) < 32 {
			return "", errors.New("invalid main admin credential")
		}
		if err := os.Chmod(path, 0600); err != nil {
			return "", err
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	key, err = randomToken()
	if err != nil {
		return "", err
	}
	if err := writePrivateFile(path, []byte(key+"\n")); err != nil {
		if os.IsExist(err) {
			return readToken(path)
		}
		return "", err
	}
	return key, nil
}

func teamAdminHandler(s *team.Store, adminKey string, handle func(context.Context, team.Request) (team.Response, error)) func(context.Context, team.Request) (team.Response, error) {
	return func(ctx context.Context, r team.Request) (team.Response, error) {
		if r.Op == "set-main" {
			if r.Platform != "" || r.Native != "" || !hmac.Equal([]byte(r.Secret), []byte(adminKey)) {
				return team.Response{}, errors.New("unauthorized main change")
			}
			return s.SetMain(r.Project, r.Target, int64(r.Limit))
		}
		if r.Op == "remove" && r.ID != "" {
			allowed := team.Request{Op: r.Op, Project: r.Project, Platform: r.Platform, Native: r.Native, Secret: r.Secret, AdminSecret: r.AdminSecret, Target: r.Target, ID: r.ID, Limit: r.Limit}
			if r != allowed || r.Platform == "" || r.Native == "" || r.Secret == "" || r.Limit < 1 || !hmac.Equal([]byte(r.AdminSecret), []byte(adminKey)) {
				return team.Response{}, errors.New("unauthorized member removal")
			}
			return handle(ctx, r)
		}
		if r.Op == "admin-remove-preview" || r.Op == "admin-remove" {
			if r.Platform != "" || r.Native != "" || r.Secret != "" || !hmac.Equal([]byte(r.AdminSecret), []byte(adminKey)) {
				return team.Response{}, errors.New("unauthorized member removal")
			}
			return handle(ctx, r)
		}
		if r.Op == "admin-session-takeover-preview" || r.Op == "admin-session-takeover-authorize" || r.Op == "admin-session-rotate-preview" || r.Op == "admin-session-rotate-authorize" || r.Op == "admin-session-rotate-revoke" {
			if r.Platform != "" || r.Native != "" || r.Secret != "" || !hmac.Equal([]byte(r.AdminSecret), []byte(adminKey)) {
				return team.Response{}, errors.New("unauthorized session takeover request")
			}
			return handle(ctx, r)
		}
		if r.Op == "admin-group-create" || r.Op == "admin-group-update" || r.Op == "admin-group-delete" || r.Op == "admin-group-disband" || r.Op == "admin-group-set-lead" || r.Op == "admin-group-assign-member" || r.Op == "admin-project-tier" || r.Op == "admin-group-notify" || r.Op == "admin-close-historical-unknown" {
			if r.Platform != "" || r.Native != "" || r.Secret != "" || !hmac.Equal([]byte(r.AdminSecret), []byte(adminKey)) {
				return team.Response{}, errors.New("unauthorized group management request")
			}
			return handle(ctx, r)
		}
		if (r.Op == "takeover" || r.Op == "session-takeover") && r.AdminSecret != "" {
			if !hmac.Equal([]byte(r.AdminSecret), []byte(adminKey)) {
				return team.Response{}, errors.New("unauthorized takeover approval")
			}
			return handle(ctx, r)
		}
		if r.AdminSecret != "" {
			return team.Response{}, errors.New("unexpected administrator credential")
		}
		return handle(ctx, r)
	}
}

func teamStorageHandler(path string, available func(string) (uint64, error), handle func(context.Context, team.Request) (team.Response, error)) func(context.Context, team.Request) (team.Response, error) {
	return func(ctx context.Context, r team.Request) (team.Response, error) {
		registration := r.Op == "create" || r.Op == "join" || r.Op == "agy-create-now" || r.Op == "agy-join-now"
		if !registration && r.Op != "send" {
			return handle(ctx, r)
		}
		free, err := available(path)
		if err != nil {
			return team.Response{}, teamStorageProbeError{cause: err}
		}
		if r.Op == "send" && free < teamMinSendFreeBytes {
			return team.Response{}, errTeamLowStorage
		}
		response, err := handle(ctx, r)
		if err != nil {
			return team.Response{}, err
		}
		if registration && free < teamRecommendedFree {
			response.Warning = "Less than 8 GiB is free on the AgentLink storage volume; reserve at least 8 GiB for reliable operation."
		}
		return response, nil
	}
}

func writeTeamDiscovery(path string, d teamDiscovery) error {
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".team-service-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func teamLanLocalHTTPHandler(installSecret, mainAdminKey string, lanMgr *lanManager, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != teamLanLocalPath {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			teamJSON(w, http.StatusMethodNotAllowed, lanLocalResponse{OK: false, Error: "method_not_allowed"})
			return
		}
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil || host != "127.0.0.1" || r.Header.Get("Origin") != "" {
			teamJSON(w, http.StatusForbidden, lanLocalResponse{OK: false, Error: "forbidden"})
			return
		}
		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		if ct != "application/json" && !strings.HasPrefix(ct, "application/json;") {
			teamJSON(w, http.StatusUnsupportedMediaType, lanLocalResponse{OK: false, Error: "content_type"})
			return
		}
		if !validTeamAuthorization(r.Header.Get("Authorization"), installSecret) {
			teamJSON(w, http.StatusForbidden, lanLocalResponse{OK: false, Error: "unauthorized"})
			return
		}
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(lanMigrateTimeout + 10*time.Second))
		r.Body = http.MaxBytesReader(w, r.Body, lanMaxLocalRequestBytes)
		defer r.Body.Close()
		var req lanLocalRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				teamJSON(w, http.StatusRequestEntityTooLarge, lanLocalResponse{OK: false, Error: "too_large"})
			} else {
				teamJSON(w, http.StatusBadRequest, lanLocalResponse{OK: false, Error: "invalid_json"})
			}
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			teamJSON(w, http.StatusBadRequest, lanLocalResponse{OK: false, Error: "invalid_json"})
			return
		}
		if req.Op != "status" && req.Op != "remote-snapshot" {
			if mainAdminKey == "" || subtle.ConstantTimeCompare([]byte(req.AdminSecret), []byte(mainAdminKey)) != 1 {
				teamJSON(w, http.StatusForbidden, lanLocalResponse{OK: false, Error: "unauthorized"})
				return
			}
		}
		req.AdminSecret = ""
		if lanMgr == nil {
			teamJSON(w, http.StatusInternalServerError, lanLocalResponse{OK: false, Error: "lan_unavailable"})
			return
		}
		resp := lanMgr.HandleLocalOp(r.Context(), req)
		teamJSON(w, http.StatusOK, resp)
	})
}

func teamHTTPHandler(installSecret string, handle func(context.Context, team.Request) (team.Response, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != teamPath {
			teamHTTPError(w, http.StatusNotFound, "not_found")
			return
		}
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil || host != "127.0.0.1" || r.Header.Get("Origin") != "" {
			teamHTTPError(w, http.StatusForbidden, "forbidden")
			return
		}
		if r.Header.Get("Content-Type") != "application/json" {
			teamHTTPError(w, http.StatusUnsupportedMediaType, "content_type")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, teamMaxRequestBytes)
		defer r.Body.Close()
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(readErr, &maxErr) {
				teamHTTPError(w, http.StatusRequestEntityTooLarge, "too_large")
			} else {
				teamHTTPError(w, http.StatusBadRequest, "invalid_json")
			}
			return
		}
		var request team.Request
		decoder := json.NewDecoder(strings.NewReader(string(body)))
		if err := decoder.Decode(&request); err != nil {
			teamHTTPError(w, http.StatusBadRequest, "invalid_json")
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			teamHTTPError(w, http.StatusBadRequest, "invalid_json")
			return
		}
		if request.Op == "handshake" {
			if request.Challenge == "" || !hmac.Equal([]byte(request.Secret), []byte(teamHandshakeClientMAC(installSecret, request.Challenge))) {
				teamHTTPError(w, http.StatusForbidden, "unauthorized")
				return
			}
			teamJSON(w, http.StatusOK, team.Response{State: "VERIFIED", Version: teamProtocolVersion, Challenge: teamHandshakeServerMAC(installSecret, request.Challenge)})
			return
		}
		if !validTeamAuthorization(r.Header.Get("Authorization"), installSecret) {
			teamHTTPError(w, http.StatusForbidden, "unauthorized")
			return
		}
		response, err := handle(r.Context(), request)
		if err != nil {
			var tierBlocked *team.TierRouteBlockedError
			if errors.As(err, &tierBlocked) {
				payload := map[string]string{"error": "tier_route_blocked"}
				if v := cleanSamePlatformField(tierBlocked.FromGroup, 64); v != "" {
					payload["from_group"] = v
				}
				if v := cleanSamePlatformField(tierBlocked.FromGroupName, 128); v != "" {
					payload["from_group_name"] = v
				}
				if v := cleanSamePlatformField(tierBlocked.ToGroup, 64); v != "" {
					payload["to_group"] = v
				}
				if v := cleanSamePlatformField(tierBlocked.ToGroupName, 128); v != "" {
					payload["to_group_name"] = v
				}
				if v := cleanSamePlatformField(tierBlocked.SuggestedTarget, 128); v != "" {
					payload["suggested_target"] = v
				}
				if v := cleanSamePlatformField(tierBlocked.SuggestedName, 128); v != "" {
					payload["suggested_name"] = v
				}
				if v := cleanSamePlatformField(tierBlocked.Reason, 64); v != "" {
					payload["reason"] = v
				}
				teamJSON(w, http.StatusBadRequest, payload)
				return
			}
			var groupErr *team.GroupError
			if errors.As(err, &groupErr) && groupErr.Code == "group_lead_unavailable" {
				payload := map[string]string{"error": "group_lead_unavailable"}
				if v := cleanSamePlatformField(groupErr.GroupID, 64); v != "" {
					payload["group_id"] = v
				}
				if v := cleanSamePlatformField(groupErr.Name, 128); v != "" {
					payload["name"] = v
				}
				teamJSON(w, http.StatusBadRequest, payload)
				return
			}
			var samePlat *team.SamePlatformNativeError
			if errors.As(err, &samePlat) {
				payload := map[string]string{"error": "same_platform_native"}
				if v := cleanSamePlatformField(samePlat.Platform, 32); v != "" {
					payload["platform"] = v
				}
				if v := cleanSamePlatformField(samePlat.Alias, 128); v != "" {
					payload["alias"] = v
				}
				if v := cleanSamePlatformField(samePlat.Peer, 256); v != "" {
					payload["peer"] = v
				}
				if v := cleanSamePlatformField(samePlat.Native, 256); v != "" {
					payload["native"] = v
				}
				teamJSON(w, http.StatusBadRequest, payload)
				return
			}
			teamHTTPError(w, http.StatusBadRequest, publicTeamErrorCode(err))
			return
		}
		teamJSON(w, http.StatusOK, response)
	})
}

func publicTeamErrorCode(err error) string {
	if errors.Is(err, team.ErrRetiredCredential) {
		return "credential_retired"
	}
	if errors.Is(err, errTeamStorageProbe) {
		return "storage_space_unavailable"
	}
	if errors.Is(err, errTeamLowStorage) {
		return "insufficient_storage"
	}
	if code := team.TaskErrorCode(err); code != "" {
		return code
	}
	if code := team.GroupErrorCode(err); code != "" {
		return code
	}
	var tierBlocked *team.TierRouteBlockedError
	if errors.As(err, &tierBlocked) {
		return "tier_route_blocked"
	}
	var samePlat *team.SamePlatformNativeError
	if errors.As(err, &samePlat) {
		return "same_platform_native"
	}
	message := err.Error()
	if strings.HasPrefix(message, "target not found or not READY:") {
		return "target_not_ready"
	}
	if strings.Contains(strings.ToLower(message), "project") && strings.Contains(strings.ToLower(message), "retired") {
		return "project_retired"
	}
	if strings.Contains(strings.ToLower(message), "same-machine same-agent") {
		return "same_platform_native"
	}
	if strings.HasPrefix(message, "reference ") {
		return "invalid_reference"
	}
	if strings.Contains(message, "ownership was taken over") || strings.Contains(message, "stop immediately and do not duplicate work") {
		return "ownership_taken_over"
	}
	if strings.Contains(message, "is still running") {
		return "owner_still_running"
	}
	if strings.Contains(message, "ACTIVE_DELIVERY_LEASE") {
		return "active_delivery_lease"
	}
	if strings.Contains(message, "requires dashboard pre-authorization") || strings.Contains(message, "takeover requires master authorization") {
		return "takeover_auth_required"
	}
	if strings.Contains(message, "ALREADY_OWNER") {
		return "takeover_already_owner"
	}
	if strings.Contains(message, "ALREADY_CLOSED") {
		return "takeover_already_closed"
	}
	if strings.Contains(message, "NOT_YET_DISPATCHED") {
		return "takeover_not_dispatched"
	}
	if strings.Contains(message, "BODY_UNAVAILABLE") {
		return "takeover_body_unavailable"
	}
	if strings.Contains(message, "stale owner_epoch") || strings.Contains(message, "owner_epoch mismatch") {
		return "takeover_epoch_mismatch"
	}
	if strings.HasPrefix(message, "takeover conflict:") || strings.HasPrefix(message, "session takeover conflict:") || strings.HasPrefix(message, "session takeover lease release conflict:") {
		return "takeover_conflict"
	}
	if strings.Contains(message, "only the current project master may authorize") {
		return "takeover_master_only"
	}
	if strings.HasPrefix(message, "cannot consume message while work_stage is ") {
		return "consume_blocked_work_stage"
	}
	if strings.HasPrefix(message, "checkpoint requires ATTEMPTED, UNKNOWN, or ACKED state") {
		return "checkpoint_invalid_state"
	}
	if strings.Contains(message, "may only record BLOCKED, NEEDS_VERIFICATION, INTERRUPTED, or ESCALATED") {
		return "checkpoint_unacked_stage"
	}
	if strings.Contains(message, "not found or already retired in project") || message == "target member not found" {
		return "member_not_found"
	}
	if strings.Contains(message, "is not READY (state=") {
		return "member_not_ready"
	}
	if strings.HasPrefix(message, "unsupported mail operation ") || strings.HasPrefix(message, "unsupported task operation ") || message == "unknown group operation" {
		return "unsupported_operation"
	}
	switch err.Error() {
	case "operation is restricted to host admin":
		return "host_only_operation"
	case "machine is not authorized for this project":
		return "machine_unauthorized"
	case "authentication failed: machine ownership mismatch", "authentication failed: remote request cannot impersonate local member":
		return "machine_ownership_mismatch"
	case "profile project and alias are required":
		return "profile_scope_required"
	case "profile scope does not match authenticated member":
		return "profile_scope_mismatch"
	case "profile target alias must be an exact personal alias":
		return "profile_invalid_alias"
	case "profile role exceeds 256 characters", "profile is too long":
		return "profile_role_too_long"
	case "profile role cannot be empty", "profile is too long or empty":
		return "profile_role_empty"
	case "scoped self profile update requires --self-only":
		return "profile_self_only_required"
	case "only the current project master may update another member's role":
		return "profile_master_only"
	case "target member is in handoff":
		return "member_in_handoff"
	case "superseded Sidecar instance", "superseded Sidecar attempt":
		return "sidecar_superseded"
	case agyBusyScheduleStop:
		return "schedule_inactive"
	case "project and member ID must match authenticated member":
		return "leave_identity_mismatch"
	case "member is not in handoff", "member is in handoff", "member is in handoff; new mail operations are blocked":
		if message == "member is not in handoff" {
			return "leave_not_started"
		}
		return "member_in_handoff"
	case "only a pending member can withdraw":
		return "withdraw_not_pending"
	case "event not found":
		return "event_not_found"
	case "event ID must be numeric":
		return "event_id_invalid"
	case "current main must transfer first", "cannot remove the current main; transfer main first", "cannot remove yourself or the current main":
		return "main_transfer_required"
	case "unsettled messages block exit":
		return "unsettled_messages"
	case "member is not READY", "session takeover requires a READY member", "session takeover preview requires a READY member", "session takeover authorization requires the active READY master", "mail requires an authenticated READY member":
		return "member_not_ready"
	case "not authorized to confirm member events":
		return "events_for_main_only"
	case "project not found":
		return "project_not_found"
	case "project name is ambiguous":
		return "project_name_ambiguous"
	case "target not found or not READY", "target takeover member is not an active READY member":
		return "target_not_ready"
	case "native target has no verified peer address", "member has no verified native peer":
		return "native_peer_unavailable"
	case "stale project version":
		return "stale_version"
	case "unauthorized main change", "unauthorized member removal", "not authorized to remove members", "unauthorized session takeover request", "unauthorized takeover approval", "unauthorized group management request", "unexpected administrator credential":
		return "unauthorized"
	case "stale project version or target member ID":
		return "stale_version"
	case "request ID was already used with different content":
		return "request_id_conflict"
	case "request ID is expired or has an invalid timestamp":
		return "request_id_expired"
	case "request ID must be Unix-seconds followed by a unique suffix":
		return "request_id_invalid"
	case "CLOSED_UNKNOWN cannot be consumed as a delivered message":
		return "closed_unknown_unconsumable"
	case "QUEUED AGY message cannot be acknowledged or consumed":
		return "agy_queued_unreadable"
	case "AGY message must be read by exact ID before acknowledgment":
		return "agy_read_required"
	case "AGY message must be acknowledged before consumption":
		return "agy_ack_required"
	case "AGY message must be claimed before it can be read":
		return "agy_claim_required"
	case "only the actual recipient may acknowledge or consume this message", "only the actual recipient may record a checkpoint for this message":
		return "recipient_only"
	case "CONSUMED message cannot accept new checkpoints":
		return "checkpoint_consumed"
	case "CLOSED_UNKNOWN message cannot accept new checkpoints":
		return "checkpoint_closed_unknown"
	case "self-send is not allowed":
		return "self_send"
	case "native identity is already registered":
		return "identity_already_registered"
	case "member is already READY":
		return "member_already_ready"
	case "member is not PENDING":
		return "member_not_pending"
	case "invalid or expired challenge":
		return "invalid_challenge"
	case "no current verification message":
		return "no_verification_message"
	case "target member is not active":
		return "member_not_active"
	case "a READY current main in the same project is required":
		return "main_required"
	case "only the original sender may close this notification":
		return "sender_only"
	case "only UNKNOWN notifications can be closed":
		return "close_unknown_invalid_state"
	default:
		return "request_rejected"
	}
}

func validTeamAuthorization(header, secret string) bool {
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	return hmac.Equal([]byte(strings.TrimPrefix(header, prefix)), []byte(secret))
}

func teamHTTPError(w http.ResponseWriter, status int, code string) {
	teamJSON(w, status, map[string]string{"error": code})
}
func teamJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
