package team

import (
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var errProjectRetired = errors.New("project has been retired after center migration; writes are blocked")

// LanProjectConfig captures a project's LAN sharing configuration on its center.
type LanProjectConfig struct {
	Project      string   `json:"project"`
	Name         string   `json:"name"`
	MainID       string   `json:"main_id"`
	Version      int64    `json:"version"`
	MainEpoch    int64    `json:"main_epoch"`
	Enabled      bool     `json:"enabled"`
	Epoch        int64    `json:"epoch"`
	Locator      string   `json:"locator"`
	TokenHash    string    `json:"token_hash,omitempty"`
	TokenVersion int64     `json:"token_version"`
	HasJoinToken bool      `json:"has_join_token"`
	Retired      bool      `json:"retired"`
	Allowlist    []string  `json:"allowlist,omitempty"`
	Peers        []LanPeer `json:"peers,omitempty"`
}

// LanPeer represents a remote machine authorized to attach to a LAN-shared project.
type LanPeer struct {
	Project     string `json:"project"`
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	PublicKey   []byte `json:"public_key,omitempty"`
	State       string `json:"state"`
	AttachedAt  int64  `json:"attached_at"`
	LastSeenAt  int64  `json:"last_seen_at"`
}

// RemoteProject represents a remote LAN-shared project attached on a participant machine.
type RemoteProject struct {
	Project         string   `json:"project"`
	Name            string   `json:"name"`
	Locator         string   `json:"locator,omitempty"`
	CenterPin       string   `json:"center_pin"`
	CenterAddrs     []string `json:"center_addrs,omitempty"`
	DirectoryURL    string   `json:"directory_url,omitempty"`
	LanEpoch        int64    `json:"lan_epoch"`
	JoinToken       string   `json:"join_token,omitempty"`
	State           string   `json:"state"`
	LastConnectedAt int64    `json:"last_connected_at"`
	LastError       string   `json:"last_error,omitempty"`
}

// OutboxItem represents a locally staged outbound message awaiting delivery to a remote center.
type OutboxItem struct {
	RequestID      string `json:"request_id"`
	Project        string `json:"project"`
	SenderPlatform string `json:"sender_platform"`
	SenderNative   string `json:"sender_native"`
	SenderSecret   string `json:"-"`
	Target         string `json:"target"`
	TargetID       string `json:"target_id,omitempty"`
	Text           string `json:"text"`
	Ref            string `json:"ref,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	MsgType        string `json:"msg_type"`
	Scope          string `json:"scope,omitempty"`
	Acceptance     string `json:"acceptance,omitempty"`
	BypassTier     bool   `json:"bypass_tier,omitempty"`
	State          string `json:"state"`
	MessageID      string `json:"message_id,omitempty"`
	LastError      string `json:"last_error,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

// PendingDispatch exposes pointer metadata only (no message body) for a queued
// cross-machine message waiting to be delivered to a target member on a machine.
type PendingDispatch struct {
	MessageID   string `json:"message_id"`
	Project     string `json:"project"`
	Seq         int64  `json:"seq"`
	TargetID    string `json:"target_id"`
	TargetAlias string `json:"target_alias"`
	Platform    string `json:"platform"`
	MachineID   string `json:"machine_id"`
	Route       string `json:"route"`
	CreatedAt   int64  `json:"created_at"`
}

// ProjectSnapshot is a logical, single-project export across all Team tables
// (including LAN peers and optional allowlist) for backup and planned center migration.
type ProjectSnapshot struct {
	Version               int                             `json:"version"`
	ProjectID             string                          `json:"project_id"`
	LanEpoch              int64                           `json:"lan_epoch"`
	ExportedAt            int64                           `json:"exported_at"`
	Retired               bool                            `json:"retired"`
	Project               SnapshotProject                 `json:"project"`
	Members               []SnapshotMember                `json:"members"`
	MemberExits           []SnapshotMemberExit            `json:"member_exits"`
	MemberEvents          []SnapshotMemberEvent           `json:"member_events"`
	MailMessages          []SnapshotMailMessage           `json:"mail_messages"`
	MailEvents            []SnapshotMailEvent             `json:"mail_events"`
	MailStats             *SnapshotMailStats              `json:"mail_stats,omitempty"`
	MemberMailStats       []SnapshotMemberMailStats       `json:"member_mail_stats"`
	MailLateAcks          []SnapshotMailLateAck           `json:"mail_late_acks"`
	MailWorkState         []SnapshotMailWorkState         `json:"mail_work_state"`
	MailOwnershipHistory  []SnapshotMailOwnershipChange   `json:"mail_ownership_history"`
	SessionTakeoverGrants []SnapshotSessionTakeoverGrant  `json:"session_takeover_grants"`
	Tasks                 []SnapshotTask                  `json:"tasks"`
	TaskEvents            []SnapshotTaskEvent             `json:"task_events"`
	LanPeers              []SnapshotLanPeer               `json:"lan_peers"`
	Allowlist             []string                        `json:"allowlist,omitempty"`
	Groups                []SnapshotGroup                 `json:"groups,omitempty"`
	SessionHandoffBriefs  []SnapshotHandoffBrief          `json:"session_handoff_briefs,omitempty"`
	CenterMachineID       string                          `json:"center_machine_id,omitempty"`
	CenterMachineName     string                          `json:"center_machine_name,omitempty"`
	CenterPublicKey       []byte                          `json:"center_public_key,omitempty"`
}

// LanTeamConfig stores the local machine's team LAN enrollment settings (row id=1).
type LanTeamConfig struct {
	TeamName     string `json:"team_name"`
	TeamKey      string `json:"team_key"`
	TeamSecret   string `json:"team_secret"`
	InviteToken  string `json:"invite_token,omitempty"`
	InviteEpoch  int64  `json:"invite_epoch,omitempty"`
	DirectoryURL string `json:"directory_url"`
	MachineName  string `json:"machine_name"`
	LanPort      int    `json:"lan_port"`
	RegisteredAt int64  `json:"registered_at"`
	LastIP       string `json:"last_ip"`
}

// LanMachine represents a machine registered in the team LAN machine registry.
type LanMachine struct {
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	PublicKey   []byte `json:"public_key,omitempty"`
	IP          string `json:"ip"`
	Port        int    `json:"port"`
	State       string `json:"state"`
	LastSeenAt  int64  `json:"last_seen_at"`
	UpdatedAt   int64  `json:"updated_at"`
	IssuedMS    int64  `json:"issued_ms,omitempty"`
}

// LanProjectSummary describes a LAN-shared project discoverable by a team machine.
type LanProjectSummary struct {
	Project      string `json:"project"`
	Name         string `json:"name"`
	LanEpoch     int64  `json:"lan_epoch"`
	Version      int64  `json:"version"`
	MainEpoch    int64  `json:"main_epoch"`
	MemberCount  int    `json:"member_count"`
	Locator      string `json:"locator"`
	HasAllowlist bool   `json:"has_allowlist"`
}

// LanBackupState tracks standby pull backup configuration and last result for a project.
type LanBackupState struct {
	Project        string `json:"project"`
	Enabled        bool   `json:"enabled"`
	LastSnapshotAt int64  `json:"last_snapshot_at"`
	LastVersion    int64  `json:"last_version"`
	LastLanEpoch   int64  `json:"last_lan_epoch"`
	SnapshotPath   string `json:"snapshot_path"`
	LastError      string `json:"last_error,omitempty"`
}

type SnapshotProject struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	MainID          string `json:"main_id"`
	Version         int64  `json:"version"`
	MainEpoch       int64  `json:"main_epoch"`
	LanEnabled      int64  `json:"lan_enabled"`
	LanEpoch        int64  `json:"lan_epoch"`
	LanLocator      string `json:"lan_locator"`
	LanTokenHash     string `json:"lan_token_hash"`
	LanTokenVersion  int64  `json:"lan_token_version"`
	LanRetired       int64  `json:"lan_retired"`
	TierMode         string `json:"tier_mode,omitempty"`
	CrossGroupPolicy string `json:"cross_group_policy,omitempty"`
}

type SnapshotMember struct {
	ID                string `json:"id"`
	Project           string `json:"project"`
	Platform          string `json:"platform"`
	Native            string `json:"native"`
	Alias             string `json:"alias"`
	Role              string `json:"role"`
	Peer              string `json:"peer"`
	Secret            string `json:"secret"`
	State             string `json:"state"`
	RoleUpdatedAt     int64  `json:"role_updated_at"`
	TaskTracker       int64  `json:"task_tracker"`
	MachineID         string `json:"machine_id"`
	MachineName       string `json:"machine_name"`
	GroupID           string `json:"group_id,omitempty"`
	RotatedToMemberID string `json:"rotated_to_member_id,omitempty"`
}

type SnapshotMemberExit struct {
	MemberID  string `json:"member_id"`
	Project   string `json:"project"`
	State     string `json:"state"`
	StartedAt int64  `json:"started_at"`
	EndedAt   int64  `json:"ended_at"`
	ExitKind  string `json:"exit_kind"`
	ActorID   string `json:"actor_id"`
	Version   int64  `json:"version"`
}

type SnapshotMemberEvent struct {
	ID          int64  `json:"id"`
	Project     string `json:"project"`
	MemberID    string `json:"member_id"`
	Kind        string `json:"kind"`
	Alias       string `json:"alias"`
	At          int64  `json:"at"`
	Version     int64  `json:"version"`
	ConfirmedAt int64  `json:"confirmed_at"`
	ConfirmedBy string `json:"confirmed_by"`
}

type SnapshotMailMessage struct {
	ID                 string `json:"id"`
	Project            string `json:"project"`
	Seq                int64  `json:"seq"`
	SenderID           string `json:"sender_id"`
	TargetID           string `json:"target_id"`
	RequestID          string `json:"request_id"`
	TargetAddress      string `json:"target_address"`
	Route              string `json:"route"`
	Digest             string `json:"digest"`
	Text               string `json:"text"`
	Ref                string `json:"ref"`
	State              string `json:"state"`
	CreatedAt          int64  `json:"created_at"`
	UpdatedAt          int64  `json:"updated_at"`
	ClaimUntil         int64  `json:"claim_until"`
	AckedAt            int64  `json:"acked_at"`
	UnknownReason      string `json:"unknown_reason"`
	UnknownAt          int64  `json:"unknown_at"`
	UnknownFrom        string `json:"unknown_from"`
	UnknownWaitSeconds int64  `json:"unknown_wait_seconds"`
	ConsumedAt         int64  `json:"consumed_at"`
	ExpiresAt          int64  `json:"expires_at"`
	DeliveryMethod     string `json:"delivery_method"`
	ClaimedAt          int64  `json:"claimed_at"`
	CallMS             int64  `json:"call_ms"`
	ResultRetried      int64  `json:"result_retried"`
	DuplicateAcks      int64  `json:"duplicate_acks"`
	AGYAttempt         string `json:"agy_attempt"`
	AGYReadAt          int64  `json:"agy_read_at"`
	MsgType            string `json:"msg_type"`
	Scope              string `json:"scope"`
	Acceptance         string `json:"acceptance"`
	WorkStage          string `json:"work_stage"`
	WorkNote           string `json:"work_note"`
	AnomalyKind        string `json:"anomaly_kind"`
	DeliveryDigest     string `json:"delivery_digest"`
	DeliveryFormat     string `json:"delivery_format"`
	TaskID             string `json:"task_id"`
}

type SnapshotMailEvent struct {
	ID             int64  `json:"id"`
	MessageID      string `json:"message_id"`
	Project        string `json:"project"`
	SenderAlias    string `json:"sender_alias"`
	TargetAlias    string `json:"target_alias"`
	Event          string `json:"event"`
	FromState      string `json:"from_state"`
	ToState        string `json:"to_state"`
	Disposition    string `json:"disposition"`
	WorkStage      string `json:"work_stage"`
	AnomalyKind    string `json:"anomaly_kind"`
	Reason         string `json:"reason"`
	DeliveryMethod string `json:"delivery_method"`
	DeliveryFormat string `json:"delivery_format"`
	BodyDigest     string `json:"body_digest"`
	DeliveryDigest string `json:"delivery_digest"`
	CallMS         int64  `json:"call_ms"`
	Note           string `json:"note"`
	CreatedAt      int64  `json:"created_at"`
}

type SnapshotMailStats struct {
	Project    string `json:"project"`
	Sent       int64  `json:"sent"`
	Consumed   int64  `json:"consumed"`
	Center     int64  `json:"center"`
	Native     int64  `json:"native"`
	AGYSidecar int64  `json:"agy_sidecar"`
}

type SnapshotMemberMailStats struct {
	Project    string `json:"project"`
	MemberID   string `json:"member_id"`
	Sent       int64  `json:"sent"`
	Consumed   int64  `json:"consumed"`
	Center     int64  `json:"center"`
	Native     int64  `json:"native"`
	AGYSidecar int64  `json:"agy_sidecar"`
}

type SnapshotMailLateAck struct {
	MessageID  string `json:"message_id"`
	Project    string `json:"project"`
	ReceiverID string `json:"receiver_id"`
	AckedAt    int64  `json:"acked_at"`
}

type SnapshotMailWorkState struct {
	MessageID         string `json:"message_id"`
	Project           string `json:"project"`
	TaskID            string `json:"task_id"`
	OwnerMemberID     string `json:"owner_member_id"`
	OwnerAlias        string `json:"owner_alias"`
	OwnerPlatform     string `json:"owner_platform"`
	OwnerNative       string `json:"owner_native"`
	OwnerEpoch        int64  `json:"owner_epoch"`
	WorkingDir        string `json:"working_dir"`
	Worktree          string `json:"worktree"`
	GitBranch         string `json:"git_branch"`
	WorkStage         string `json:"work_stage"`
	TerminationReason string `json:"termination_reason"`
	Summary           string `json:"summary"`
	Remaining         string `json:"remaining"`
	Verification      string `json:"verification"`
	WorkNote          string `json:"work_note"`
	AuthorizedTo      string `json:"authorized_to"`
	AuthorizedBy      string `json:"authorized_by"`
	AuthorizedEpoch   int64  `json:"authorized_epoch"`
	AuthorizedUntil   int64  `json:"authorized_until"`
	EscalatedAt       int64  `json:"escalated_at"`
	UpdatedAt         int64  `json:"updated_at"`
}

type SnapshotMailOwnershipChange struct {
	ID           int64  `json:"id"`
	MessageID    string `json:"message_id"`
	Project      string `json:"project"`
	FromMemberID string `json:"from_member_id"`
	FromAlias    string `json:"from_alias"`
	FromPlatform string `json:"from_platform"`
	ToMemberID   string `json:"to_member_id"`
	ToAlias      string `json:"to_alias"`
	ToPlatform   string `json:"to_platform"`
	OwnerEpoch   int64  `json:"owner_epoch"`
	AuthorizedBy string `json:"authorized_by"`
	Reason       string `json:"reason"`
	CreatedAt    int64  `json:"created_at"`
}

type SnapshotSessionTakeoverGrant struct {
	Project           string `json:"project"`
	FromMemberID      string `json:"from_member_id"`
	ToMemberID        string `json:"to_member_id"`
	AuthorizedBy      string `json:"authorized_by"`
	AuthorizedUntil   int64  `json:"authorized_until"`
	Reason            string `json:"reason"`
	CreatedAt         int64  `json:"created_at"`
	Mode              string `json:"mode,omitempty"`
	ExpectedMainEpoch int64  `json:"expected_main_epoch,omitempty"`
	ExpectedLeadEpoch int64  `json:"expected_lead_epoch,omitempty"`
}

type SnapshotTask struct {
	Project    string `json:"project"`
	TaskID     string `json:"task_id"`
	Title      string `json:"title"`
	State      string `json:"state"`
	OwnerID    string `json:"owner_id"`
	ReviewerID string `json:"reviewer_id"`
	DepsJSON   string `json:"deps_json"`
	SpecRef    string `json:"spec_ref"`
	Summary    string `json:"summary"`
	Version    int64  `json:"version"`
	UpdatedBy  string `json:"updated_by"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
	GroupID    string `json:"group_id,omitempty"`
}

type SnapshotGroup struct {
	Project      string `json:"project"`
	GroupID      string `json:"group_id"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Scope        string `json:"scope"`
	LeadMemberID string `json:"lead_member_id"`
	LeadEpoch    int64  `json:"lead_epoch"`
	Version      int64  `json:"version"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
}

type SnapshotHandoffBrief struct {
	Project      string `json:"project"`
	MemberID     string `json:"member_id"`
	Goal         string `json:"goal"`
	Decisions    string `json:"decisions"`
	InFlight     string `json:"in_flight"`
	PendingHuman string `json:"pending_human"`
	NextSteps    string `json:"next_steps"`
	UpdatedAt    int64  `json:"updated_at"`
}

type SnapshotTaskEvent struct {
	ID       int64  `json:"id"`
	Project  string `json:"project"`
	TaskID   string `json:"task_id"`
	ActorID  string `json:"actor_id"`
	Kind     string `json:"kind"`
	Detail   string `json:"detail"`
	Version  int64  `json:"version"`
	At       int64  `json:"at"`
}

type SnapshotLanPeer struct {
	Project     string `json:"project"`
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	PublicKey   []byte `json:"public_key,omitempty"`
	State       string `json:"state"`
	AttachedAt  int64  `json:"attached_at"`
	LastSeenAt  int64  `json:"last_seen_at"`
}

func normalizeMachineID(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

func normalizeMachineName(v string) string {
	cleaned, err := cleanField(v, 128, false)
	if err != nil {
		return strings.TrimSpace(v)
	}
	return cleaned
}

func checkMachineOwnership(memberMachineID, reqMachineID string) error {
	req := normalizeMachineID(reqMachineID)
	if req == "" {
		return nil
	}
	mem := normalizeMachineID(memberMachineID)
	if mem == "" {
		return errors.New("authentication failed: remote request cannot impersonate local member")
	}
	if !strings.EqualFold(mem, req) {
		return errors.New("authentication failed: machine ownership mismatch")
	}
	return nil
}

func isReadOnlyTeamOp(op string) bool {
	switch op {
	case "whoami", "members", "find", "status", "status-id", "status-unknown", "events", "recover", "task-list", "task-show", "group-list", "mail-inbox-batch":
		return true
	default:
		return false
	}
}

func (s *Store) ensureProjectNotRetired(project string) error {
	var retired int
	err := s.db.QueryRow(`SELECT lan_retired FROM projects WHERE id=?`, project).Scan(&retired)
	if err != nil {
		return err
	}
	if retired != 0 {
		return errProjectRetired
	}
	return nil
}

func ensureProjectNotRetiredTx(tx *sql.Tx, project string) error {
	var retired int
	err := tx.QueryRow(`SELECT lan_retired FROM projects WHERE id=?`, project).Scan(&retired)
	if err != nil {
		return err
	}
	if retired != 0 {
		return errProjectRetired
	}
	return nil
}

func ensureColumn(db *sql.DB, table, column, ddl string) error {
	var exists bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('`+table+`') WHERE name=?)`, column).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + ddl)
	return err
}

func initLanSchema(db *sql.DB) error {
	for _, col := range []struct {
		table  string
		column string
		ddl    string
	}{
		{"projects", "lan_enabled", "lan_enabled INTEGER NOT NULL DEFAULT 0"},
		{"projects", "lan_epoch", "lan_epoch INTEGER NOT NULL DEFAULT 1"},
		{"projects", "lan_locator", "lan_locator TEXT NOT NULL DEFAULT ''"},
		{"projects", "lan_token_hash", "lan_token_hash TEXT NOT NULL DEFAULT ''"},
		{"projects", "lan_token_version", "lan_token_version INTEGER NOT NULL DEFAULT 1"},
		{"projects", "lan_retired", "lan_retired INTEGER NOT NULL DEFAULT 0"},
		{"members", "machine_id", "machine_id TEXT NOT NULL DEFAULT ''"},
		{"members", "machine_name", "machine_name TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumn(db, col.table, col.column, col.ddl); err != nil {
			return err
		}
	}
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS lan_peers (
	project TEXT NOT NULL REFERENCES projects(id),
	machine_id TEXT NOT NULL,
	machine_name TEXT NOT NULL DEFAULT '',
	public_key BLOB NOT NULL DEFAULT x'',
	state TEXT NOT NULL CHECK(state IN ('ACTIVE','REVOKED')),
	attached_at INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL,
	PRIMARY KEY(project, machine_id)
);
CREATE TABLE IF NOT EXISTS lan_remote_projects (
	project TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	locator TEXT NOT NULL DEFAULT '',
	center_pin TEXT NOT NULL,
	center_addrs_json TEXT NOT NULL DEFAULT '[]',
	directory_url TEXT NOT NULL DEFAULT '',
	lan_epoch INTEGER NOT NULL DEFAULT 1,
	join_token TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'ATTACHED',
	last_connected_at INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS lan_outbox (
	request_id TEXT PRIMARY KEY,
	project TEXT NOT NULL,
	sender_platform TEXT NOT NULL,
	sender_native TEXT NOT NULL,
	sender_secret TEXT NOT NULL,
	target TEXT NOT NULL,
	target_id TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL,
	ref TEXT NOT NULL DEFAULT '',
	task_id TEXT NOT NULL DEFAULT '',
	msg_type TEXT NOT NULL DEFAULT 'task',
	scope TEXT NOT NULL DEFAULT '',
	acceptance TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL CHECK(state IN ('STAGED','SUBMITTED','FAILED')),
	message_id TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS lan_team_config (
	id INTEGER PRIMARY KEY CHECK(id=1),
	team_name TEXT NOT NULL DEFAULT '',
	team_key TEXT NOT NULL DEFAULT '',
	team_secret TEXT NOT NULL DEFAULT '',
	directory_url TEXT NOT NULL DEFAULT '',
	machine_name TEXT NOT NULL DEFAULT '',
	lan_port INTEGER NOT NULL DEFAULT 46172,
	registered_at INTEGER NOT NULL DEFAULT 0,
	last_ip TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS lan_local_profile (
	id INTEGER PRIMARY KEY CHECK(id=1),
	machine_name TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS lan_machines (
	machine_id TEXT PRIMARY KEY,
	machine_name TEXT NOT NULL DEFAULT '',
	public_key BLOB NOT NULL DEFAULT x'',
	ip TEXT NOT NULL DEFAULT '',
	port INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL CHECK(state IN ('ACTIVE','REVOKED')),
	last_seen_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0,
	issued_ms INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS lan_project_allowlist (
	project TEXT NOT NULL REFERENCES projects(id),
	machine_id TEXT NOT NULL,
	PRIMARY KEY(project, machine_id)
);
CREATE TABLE IF NOT EXISTS lan_backups (
	project TEXT PRIMARY KEY,
	enabled INTEGER NOT NULL DEFAULT 0,
	last_snapshot_at INTEGER NOT NULL DEFAULT 0,
	last_version INTEGER NOT NULL DEFAULT 0,
	last_lan_epoch INTEGER NOT NULL DEFAULT 0,
	snapshot_path TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT ''
);`)
	if err != nil {
		return err
	}
	if err := ensureColumn(db, "lan_machines", "issued_ms", "issued_ms INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := ensureColumn(db, "lan_team_config", "invite_token", "invite_token TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumn(db, "lan_team_config", "invite_epoch", "invite_epoch INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := ensureColumn(db, "lan_local_profile", "directory_url", "directory_url TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := ensureColumn(db, "lan_outbox", "bypass_tier", "bypass_tier INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// Smooth upgrade migration: carry legacy lan_team_config.directory_url and machine_name
	// into lan_local_profile (idempotent, never drops legacy tables).
	if _, err := db.Exec(`
INSERT OR IGNORE INTO lan_local_profile(id,machine_name,directory_url,updated_at)
SELECT 1,machine_name,directory_url,registered_at FROM lan_team_config WHERE id=1;
UPDATE lan_local_profile
SET directory_url=(SELECT directory_url FROM lan_team_config WHERE id=1)
WHERE id=1 AND trim(directory_url)='' AND EXISTS (SELECT 1 FROM lan_team_config WHERE id=1 AND trim(directory_url)<>'');
UPDATE lan_local_profile
SET machine_name=(SELECT machine_name FROM lan_team_config WHERE id=1)
WHERE id=1 AND trim(machine_name)='' AND EXISTS (SELECT 1 FROM lan_team_config WHERE id=1 AND trim(machine_name)<>'');
INSERT OR IGNORE INTO lan_peers(project,machine_id,machine_name,public_key,state,attached_at,last_seen_at)
SELECT DISTINCT
	m.project,
	lower(trim(m.machine_id)),
	COALESCE(NULLIF(trim(m.machine_name),''), COALESCE(lm.machine_name,'')),
	COALESCE(lm.public_key, x''),
	'ACTIVE',
	COALESCE(NULLIF(lm.last_seen_at,0), strftime('%s','now')),
	COALESCE(lm.last_seen_at, 0)
FROM members m
JOIN projects p ON p.id=m.project
LEFT JOIN lan_machines lm ON lower(lm.machine_id)=lower(trim(m.machine_id))
WHERE p.lan_enabled=1 AND p.lan_retired=0
	AND trim(m.machine_id)<>''
	AND m.native NOT LIKE 'retired:%'
	AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('LEFT','WITHDRAWN'))
	AND COALESCE(lm.state,'')<>'REVOKED'
	AND (
		NOT EXISTS (SELECT 1 FROM lan_project_allowlist al WHERE al.project=m.project)
		OR EXISTS (SELECT 1 FROM lan_project_allowlist al WHERE al.project=m.project AND lower(al.machine_id)=lower(trim(m.machine_id)))
	);`); err != nil {
		return err
	}
	return nil
}

func scanLanProjectConfig(scanner interface{ Scan(...any) error }) (LanProjectConfig, error) {
	var cfg LanProjectConfig
	var enabled, retired int
	if err := scanner.Scan(
		&cfg.Project, &cfg.Name, &cfg.MainID, &cfg.Version, &cfg.MainEpoch,
		&enabled, &cfg.Epoch, &cfg.Locator, &cfg.TokenHash, &cfg.TokenVersion, &retired,
	); err != nil {
		return LanProjectConfig{}, err
	}
	cfg.Enabled = enabled != 0
	cfg.Retired = retired != 0
	cfg.HasJoinToken = cfg.TokenHash != ""
	return cfg, nil
}

const lanProjectSelectCols = `id,name,main_id,version,main_epoch,lan_enabled,lan_epoch,lan_locator,lan_token_hash,lan_token_version,lan_retired`

func getLanProjectTx(tx *sql.Tx, project string) (LanProjectConfig, error) {
	row := tx.QueryRow(`SELECT `+lanProjectSelectCols+` FROM projects WHERE id=?`, project)
	cfg, err := scanLanProjectConfig(row)
	if errors.Is(err, sql.ErrNoRows) {
		return LanProjectConfig{}, errors.New("project not found")
	}
	return cfg, err
}

// EnableLanSharing enables LAN sharing on an existing local project without
// modifying any members, tasks, or messages. Calling it again on an already
// enabled project is idempotent.
func (s *Store) EnableLanSharing(project, locator, tokenHash string) (LanProjectConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	locator = strings.TrimSpace(locator)
	tokenHash = strings.TrimSpace(tokenHash)
	if project == "" {
		return LanProjectConfig{}, errors.New("project is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return LanProjectConfig{}, err
	}
	defer tx.Rollback()
	cfg, err := getLanProjectTx(tx, project)
	if err != nil {
		return LanProjectConfig{}, err
	}
	if cfg.Retired {
		return LanProjectConfig{}, errProjectRetired
	}
	if !cfg.Enabled && tokenHash == "" {
		return LanProjectConfig{}, errors.New("token hash is required to enable LAN sharing")
	}
	nextLocator := cfg.Locator
	if nextLocator == "" && locator != "" {
		nextLocator = locator
	}
	nextHash := cfg.TokenHash
	if tokenHash != "" {
		nextHash = tokenHash
	}
	if _, err := tx.Exec(`UPDATE projects SET lan_enabled=1, lan_locator=?, lan_token_hash=? WHERE id=?`, nextLocator, nextHash, project); err != nil {
		return LanProjectConfig{}, err
	}
	updated, err := getLanProjectTx(tx, project)
	if err != nil {
		return LanProjectConfig{}, err
	}
	if err := tx.Commit(); err != nil {
		return LanProjectConfig{}, err
	}
	return updated, nil
}

// RotateLanToken replaces the project's LAN join token hash and increments its version.
func (s *Store) RotateLanToken(project, newTokenHash string) (LanProjectConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	newTokenHash = strings.TrimSpace(newTokenHash)
	if project == "" || newTokenHash == "" {
		return LanProjectConfig{}, errors.New("project and new token hash are required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return LanProjectConfig{}, err
	}
	defer tx.Rollback()
	cfg, err := getLanProjectTx(tx, project)
	if err != nil {
		return LanProjectConfig{}, err
	}
	if cfg.Retired {
		return LanProjectConfig{}, errProjectRetired
	}
	if _, err := tx.Exec(`UPDATE projects SET lan_token_hash=?, lan_token_version=lan_token_version+1 WHERE id=?`, newTokenHash, project); err != nil {
		return LanProjectConfig{}, err
	}
	updated, err := getLanProjectTx(tx, project)
	if err != nil {
		return LanProjectConfig{}, err
	}
	if err := tx.Commit(); err != nil {
		return LanProjectConfig{}, err
	}
	return updated, nil
}

// ClearLanToken revokes the project's active LAN join token without affecting
// already-attached peers. New machines cannot attach until a new token is generated.
func (s *Store) ClearLanToken(project string) (LanProjectConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	if project == "" {
		return LanProjectConfig{}, errors.New("project is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return LanProjectConfig{}, err
	}
	defer tx.Rollback()
	cfg, err := getLanProjectTx(tx, project)
	if err != nil {
		return LanProjectConfig{}, err
	}
	if cfg.Retired {
		return LanProjectConfig{}, errProjectRetired
	}
	if !cfg.Enabled {
		return LanProjectConfig{}, errors.New("LAN sharing is not enabled for this project")
	}
	if _, err := tx.Exec(`UPDATE projects SET lan_token_hash='', lan_token_version=lan_token_version+1 WHERE id=?`, project); err != nil {
		return LanProjectConfig{}, err
	}
	updated, err := getLanProjectTx(tx, project)
	if err != nil {
		return LanProjectConfig{}, err
	}
	if err := tx.Commit(); err != nil {
		return LanProjectConfig{}, err
	}
	return updated, nil
}

// DisableLanSharing turns off LAN sharing for a project. Without force, it
// refuses if active peers or active remote members exist.
func (s *Store) DisableLanSharing(project string, force bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	if project == "" {
		return errors.New("project is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cfg, err := getLanProjectTx(tx, project)
	if err != nil {
		return err
	}
	if !force {
		var activePeers int64
		if err := tx.QueryRow(`SELECT COUNT(*) FROM lan_peers WHERE project=? AND state='ACTIVE'`, project).Scan(&activePeers); err != nil {
			return err
		}
		var activeRemoteMembers int64
		if err := tx.QueryRow(`SELECT COUNT(*) FROM members m WHERE m.project=? AND m.machine_id<>'' AND m.native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('LEFT','WITHDRAWN'))`, project).Scan(&activeRemoteMembers); err != nil {
			return err
		}
		if activePeers > 0 || activeRemoteMembers > 0 {
			return fmt.Errorf("cannot disable LAN sharing: %d active peer(s) and %d active remote member(s) exist (use force to override)", activePeers, activeRemoteMembers)
		}
	}
	if cfg.Enabled {
		if _, err := tx.Exec(`UPDATE projects SET lan_enabled=0 WHERE id=?`, project); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetLanProject returns the LAN sharing configuration for a single project.
func (s *Store) GetLanProject(project string) (LanProjectConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRow(`SELECT `+lanProjectSelectCols+` FROM projects WHERE id=?`, strings.TrimSpace(project))
	cfg, err := scanLanProjectConfig(row)
	if errors.Is(err, sql.ErrNoRows) {
		return LanProjectConfig{}, errors.New("project not found")
	}
	return cfg, err
}

// ListLanSharedProjects returns all projects with LAN sharing enabled.
func (s *Store) ListLanSharedProjects() ([]LanProjectConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT ` + lanProjectSelectCols + ` FROM projects WHERE lan_enabled=1 AND lan_retired=0 ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LanProjectConfig, 0)
	for rows.Next() {
		cfg, err := scanLanProjectConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cfg)
	}
	return out, rows.Err()
}

// AttachLanPeer authenticates a join token hash in constant time and upserts an ACTIVE peer.
func (s *Store) AttachLanPeer(project, machineID, machineName string, pubKey []byte, tokenHash string) (LanPeer, LanProjectConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	machineID = normalizeMachineID(machineID)
	machineName = normalizeMachineName(machineName)
	tokenHash = strings.TrimSpace(tokenHash)
	if project == "" || machineID == "" {
		return LanPeer{}, LanProjectConfig{}, errors.New("project and machine_id are required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return LanPeer{}, LanProjectConfig{}, err
	}
	defer tx.Rollback()
	cfg, err := getLanProjectTx(tx, project)
	if err != nil {
		return LanPeer{}, LanProjectConfig{}, err
	}
	if cfg.Retired {
		return LanPeer{}, LanProjectConfig{}, errProjectRetired
	}
	if !cfg.Enabled {
		return LanPeer{}, LanProjectConfig{}, errors.New("LAN sharing is not enabled for this project")
	}
	if cfg.TokenHash == "" || tokenHash == "" || subtle.ConstantTimeCompare([]byte(cfg.TokenHash), []byte(tokenHash)) != 1 {
		return LanPeer{}, LanProjectConfig{}, errors.New("invalid LAN join token")
	}
	var existingPeerState string
	err = tx.QueryRow(`SELECT state FROM lan_peers WHERE project=? AND machine_id=?`, project, machineID).Scan(&existingPeerState)
	if err == nil && existingPeerState == "REVOKED" {
		return LanPeer{}, LanProjectConfig{}, errors.New("machine has been revoked and cannot re-attach")
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return LanPeer{}, LanProjectConfig{}, err
	}
	var machineState string
	err = tx.QueryRow(`SELECT state FROM lan_machines WHERE machine_id=?`, machineID).Scan(&machineState)
	if err == nil && machineState == "REVOKED" {
		return LanPeer{}, LanProjectConfig{}, errors.New("machine has been revoked and cannot re-attach")
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return LanPeer{}, LanProjectConfig{}, err
	}
	now := time.Now().Unix()
	keyCopy := make([]byte, len(pubKey))
	copy(keyCopy, pubKey)
	if _, err := tx.Exec(`
INSERT INTO lan_peers(project,machine_id,machine_name,public_key,state,attached_at,last_seen_at)
VALUES(?,?,?,?,'ACTIVE',?,?)
ON CONFLICT(project,machine_id) DO UPDATE SET
	machine_name=CASE WHEN excluded.machine_name<>'' THEN excluded.machine_name ELSE lan_peers.machine_name END,
	public_key=CASE WHEN length(excluded.public_key)>0 THEN excluded.public_key ELSE lan_peers.public_key END,
	state='ACTIVE',
	last_seen_at=excluded.last_seen_at`,
		project, machineID, machineName, keyCopy, now, now,
	); err != nil {
		return LanPeer{}, LanProjectConfig{}, err
	}
	if machineName != "" {
		if _, err := tx.Exec(`UPDATE members SET machine_name=? WHERE project=? AND lower(machine_id)=?`, machineName, project, machineID); err != nil {
			return LanPeer{}, LanProjectConfig{}, err
		}
	}
	var peer LanPeer
	if err := tx.QueryRow(`SELECT project,machine_id,machine_name,public_key,state,attached_at,last_seen_at FROM lan_peers WHERE project=? AND machine_id=?`, project, machineID).
		Scan(&peer.Project, &peer.MachineID, &peer.MachineName, &peer.PublicKey, &peer.State, &peer.AttachedAt, &peer.LastSeenAt); err != nil {
		return LanPeer{}, LanProjectConfig{}, err
	}
	if err := tx.Commit(); err != nil {
		return LanPeer{}, LanProjectConfig{}, err
	}
	return peer, cfg, nil
}

// VerifyLanPeer confirms a peer is ACTIVE and updates its last_seen_at timestamp.
func (s *Store) VerifyLanPeer(project, machineID string) (LanPeer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	machineID = normalizeMachineID(machineID)
	if project == "" || machineID == "" {
		return LanPeer{}, errors.New("project and machine_id are required")
	}
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return LanPeer{}, err
	}
	defer tx.Rollback()
	var peer LanPeer
	err = tx.QueryRow(`SELECT project,machine_id,machine_name,public_key,state,attached_at,last_seen_at FROM lan_peers WHERE project=? AND machine_id=?`, project, machineID).
		Scan(&peer.Project, &peer.MachineID, &peer.MachineName, &peer.PublicKey, &peer.State, &peer.AttachedAt, &peer.LastSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return LanPeer{}, errors.New("LAN peer not found")
	}
	if err != nil {
		return LanPeer{}, err
	}
	if peer.State != "ACTIVE" {
		return LanPeer{}, errors.New("LAN peer is revoked")
	}
	if _, err := tx.Exec(`UPDATE lan_peers SET last_seen_at=? WHERE project=? AND machine_id=?`, now, project, machineID); err != nil {
		return LanPeer{}, err
	}
	peer.LastSeenAt = now
	if err := tx.Commit(); err != nil {
		return LanPeer{}, err
	}
	return peer, nil
}

// RevokeLanPeer marks a peer as REVOKED.
func (s *Store) RevokeLanPeer(project, machineID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	machineID = normalizeMachineID(machineID)
	if project == "" || machineID == "" {
		return errors.New("project and machine_id are required")
	}
	res, err := s.db.Exec(`UPDATE lan_peers SET state='REVOKED', last_seen_at=? WHERE project=? AND machine_id=?`, time.Now().Unix(), project, machineID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("LAN peer not found")
	}
	return nil
}

// RevokeLanPeerOrTombstone revokes an existing lan_peers row if present,
// returning (true, nil) if found and (false, nil) otherwise.
func (s *Store) RevokeLanPeerOrTombstone(project, machineID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	machineID = normalizeMachineID(machineID)
	if project == "" || machineID == "" {
		return false, errors.New("project and machine_id are required")
	}
	res, err := s.db.Exec(`UPDATE lan_peers SET state='REVOKED', last_seen_at=? WHERE project=? AND machine_id=?`, time.Now().Unix(), project, machineID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ListLanPeers returns all registered peers for a project.
func (s *Store) ListLanPeers(project string) ([]LanPeer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT project,machine_id,machine_name,public_key,state,attached_at,last_seen_at FROM lan_peers WHERE project=? ORDER BY machine_id ASC`, strings.TrimSpace(project))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LanPeer, 0)
	for rows.Next() {
		var p LanPeer
		if err := rows.Scan(&p.Project, &p.MachineID, &p.MachineName, &p.PublicKey, &p.State, &p.AttachedAt, &p.LastSeenAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListPendingDispatchesForMachine returns pointer metadata only (no message body)
// for QUEUED center/agy_sidecar messages targeting READY members on machineID.
func (s *Store) ListPendingDispatchesForMachine(project, machineID string, limit int) ([]PendingDispatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	machineID = normalizeMachineID(machineID)
	if project == "" || machineID == "" {
		return nil, errors.New("project and machine_id are required")
	}
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}
	rows, err := s.db.Query(`
SELECT x.id, x.project, x.seq, x.target_id, m.alias, m.platform, m.machine_id, x.route, x.created_at
FROM mail_messages x
JOIN members m ON m.id=x.target_id AND m.project=x.project
JOIN projects p ON p.id=m.project
WHERE x.project=?
  AND p.lan_enabled=1
  AND p.lan_retired=0
  AND lower(m.machine_id)=?
  AND m.state='READY'
  AND m.native NOT LIKE 'retired:%'
  AND NOT EXISTS (SELECT 1 FROM member_exits e WHERE e.member_id=m.id AND e.state IN ('LEFT','WITHDRAWN'))
  AND x.route IN ('center','agy_sidecar')
  AND x.state='QUEUED'
  AND x.consumed_at=0
ORDER BY x.seq ASC
LIMIT ?`, project, machineID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PendingDispatch, 0)
	for rows.Next() {
		var d PendingDispatch
		if err := rows.Scan(&d.MessageID, &d.Project, &d.Seq, &d.TargetID, &d.TargetAlias, &d.Platform, &d.MachineID, &d.Route, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// SaveRemoteProject inserts or updates a remote project attachment record on a participant.
func (s *Store) SaveRemoteProject(rp RemoteProject) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rp.Project = strings.TrimSpace(rp.Project)
	rp.Name = strings.TrimSpace(rp.Name)
	rp.CenterPin = strings.TrimSpace(rp.CenterPin)
	if rp.Project == "" || rp.Name == "" || rp.CenterPin == "" {
		return errors.New("remote project requires project, name, and center_pin")
	}
	if rp.LanEpoch <= 0 {
		rp.LanEpoch = 1
	}
	if rp.State == "" {
		rp.State = "ATTACHED"
	}
	addrs := rp.CenterAddrs
	if addrs == nil {
		addrs = []string{}
	}
	addrsJSON, err := json.Marshal(addrs)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
INSERT INTO lan_remote_projects(project,name,locator,center_pin,center_addrs_json,directory_url,lan_epoch,join_token,state,last_connected_at,last_error)
VALUES(?,?,?,?,?,?,?,'',?,?,?)
ON CONFLICT(project) DO UPDATE SET
	name=excluded.name,
	locator=excluded.locator,
	center_pin=excluded.center_pin,
	center_addrs_json=excluded.center_addrs_json,
	directory_url=excluded.directory_url,
	lan_epoch=excluded.lan_epoch,
	join_token='',
	state=excluded.state,
	last_connected_at=excluded.last_connected_at,
	last_error=excluded.last_error`,
		rp.Project, rp.Name, rp.Locator, rp.CenterPin, string(addrsJSON), rp.DirectoryURL, rp.LanEpoch, rp.State, rp.LastConnectedAt, rp.LastError,
	)
	return err
}

func scanRemoteProject(scanner interface{ Scan(...any) error }) (RemoteProject, error) {
	var rp RemoteProject
	var addrsJSON string
	if err := scanner.Scan(&rp.Project, &rp.Name, &rp.Locator, &rp.CenterPin, &addrsJSON, &rp.DirectoryURL, &rp.LanEpoch, &rp.JoinToken, &rp.State, &rp.LastConnectedAt, &rp.LastError); err != nil {
		return RemoteProject{}, err
	}
	if addrsJSON != "" {
		if err := json.Unmarshal([]byte(addrsJSON), &rp.CenterAddrs); err != nil {
			return RemoteProject{}, err
		}
	}
	return rp, nil
}

const remoteProjectSelectCols = `project,name,locator,center_pin,center_addrs_json,directory_url,lan_epoch,join_token,state,last_connected_at,last_error`

// GetRemoteProject fetches a remote project attachment by exact project ID.
func (s *Store) GetRemoteProject(project string) (RemoteProject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRow(`SELECT `+remoteProjectSelectCols+` FROM lan_remote_projects WHERE project=?`, strings.TrimSpace(project))
	rp, err := scanRemoteProject(row)
	if errors.Is(err, sql.ErrNoRows) {
		return RemoteProject{}, errors.New("remote project not found")
	}
	return rp, err
}

// FindRemoteProjectByNameOrID finds a remote project by exact ID or case-insensitive name.
func (s *Store) FindRemoteProjectByNameOrID(query string) (RemoteProject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	query = strings.TrimSpace(query)
	if query == "" {
		return RemoteProject{}, errors.New("remote project not found")
	}
	row := s.db.QueryRow(`SELECT `+remoteProjectSelectCols+` FROM lan_remote_projects WHERE project=?`, query)
	rp, err := scanRemoteProject(row)
	if err == nil {
		return rp, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return RemoteProject{}, err
	}
	rows, err := s.db.Query(`SELECT `+remoteProjectSelectCols+` FROM lan_remote_projects WHERE name=? COLLATE NOCASE ORDER BY project LIMIT 2`, query)
	if err != nil {
		return RemoteProject{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return RemoteProject{}, err
		}
		return RemoteProject{}, errors.New("remote project not found")
	}
	rp, err = scanRemoteProject(rows)
	if err != nil {
		return RemoteProject{}, err
	}
	if rows.Next() {
		return RemoteProject{}, errors.New("remote project name is ambiguous")
	}
	if err := rows.Err(); err != nil {
		return RemoteProject{}, err
	}
	return rp, nil
}

// ListRemoteProjects returns all attached remote projects ordered by project ID.
func (s *Store) ListRemoteProjects() ([]RemoteProject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT ` + remoteProjectSelectCols + ` FROM lan_remote_projects ORDER BY project ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RemoteProject, 0)
	for rows.Next() {
		rp, err := scanRemoteProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rp)
	}
	return out, rows.Err()
}

// DeleteRemoteProject removes a remote project attachment record.
func (s *Store) DeleteRemoteProject(project string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM lan_remote_projects WHERE project=?`, strings.TrimSpace(project))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("remote project not found")
	}
	return nil
}

// UpdateRemoteProjectStatus updates cached endpoints, epoch, last connected time, and last error.
func (s *Store) UpdateRemoteProjectStatus(project string, addrs []string, epoch int64, connectedAt int64, lastErr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	if project == "" {
		return errors.New("project is required")
	}
	var addrsJSON string
	updateAddrs := 0
	if addrs != nil {
		b, err := json.Marshal(addrs)
		if err != nil {
			return err
		}
		addrsJSON = string(b)
		updateAddrs = 1
	}
	res, err := s.db.Exec(`
UPDATE lan_remote_projects
SET center_addrs_json=CASE WHEN ?=1 THEN ? ELSE center_addrs_json END,
    lan_epoch=CASE WHEN ?>0 THEN ? ELSE lan_epoch END,
    last_connected_at=CASE WHEN ?>0 THEN ? ELSE last_connected_at END,
    last_error=?
WHERE project=?`, updateAddrs, addrsJSON, epoch, epoch, connectedAt, connectedAt, lastErr, project)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("remote project not found")
	}
	return nil
}

const outboxSelectCols = `request_id,project,sender_platform,sender_native,sender_secret,target,target_id,text,ref,task_id,msg_type,scope,acceptance,bypass_tier,state,message_id,last_error,created_at,updated_at`

func scanOutboxItem(scanner interface{ Scan(...any) error }) (OutboxItem, error) {
	var item OutboxItem
	var bypassTier int
	if err := scanner.Scan(
		&item.RequestID, &item.Project, &item.SenderPlatform, &item.SenderNative, &item.SenderSecret,
		&item.Target, &item.TargetID, &item.Text, &item.Ref, &item.TaskID, &item.MsgType,
		&item.Scope, &item.Acceptance, &bypassTier, &item.State, &item.MessageID, &item.LastError,
		&item.CreatedAt, &item.UpdatedAt,
	); err != nil {
		return OutboxItem{}, err
	}
	item.BypassTier = bypassTier != 0
	return item, nil
}

// StageOutbox idempotently stages an outbound message in lan_outbox keyed by request_id.
func (s *Store) StageOutbox(item OutboxItem) (OutboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item.RequestID = strings.TrimSpace(item.RequestID)
	item.Project = strings.TrimSpace(item.Project)
	item.SenderPlatform = strings.ToLower(strings.TrimSpace(item.SenderPlatform))
	item.SenderNative = strings.TrimSpace(item.SenderNative)
	item.Target = strings.TrimSpace(item.Target)
	item.TargetID = strings.TrimSpace(item.TargetID)
	if item.RequestID == "" || item.Project == "" || item.SenderPlatform == "" || item.SenderNative == "" || item.SenderSecret == "" || item.Target == "" || item.Text == "" {
		return OutboxItem{}, errors.New("outbox item requires request_id, project, sender credentials, target, and text")
	}
	if item.MsgType == "" {
		item.MsgType = "task"
	}
	now := time.Now().Unix()
	if item.CreatedAt == 0 {
		item.CreatedAt = now
	}
	if item.UpdatedAt == 0 {
		item.UpdatedAt = item.CreatedAt
	}
	item.State = "STAGED"
	tx, err := s.db.Begin()
	if err != nil {
		return OutboxItem{}, err
	}
	defer tx.Rollback()
	existing, err := scanOutboxItem(tx.QueryRow(`SELECT `+outboxSelectCols+` FROM lan_outbox WHERE request_id=?`, item.RequestID))
	if err == nil {
		if existing.Project != item.Project || existing.SenderPlatform != item.SenderPlatform ||
			existing.SenderNative != item.SenderNative ||
			subtle.ConstantTimeCompare([]byte(existing.SenderSecret), []byte(item.SenderSecret)) != 1 ||
			existing.Target != item.Target || existing.TargetID != item.TargetID ||
			existing.Text != item.Text || existing.Ref != item.Ref || existing.TaskID != item.TaskID ||
			existing.MsgType != item.MsgType || existing.Scope != item.Scope || existing.Acceptance != item.Acceptance ||
			existing.BypassTier != item.BypassTier {
			return OutboxItem{}, errors.New("outbox request_id was already used with different content")
		}
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return OutboxItem{}, err
	}
	if _, err := tx.Exec(`
INSERT INTO lan_outbox(request_id,project,sender_platform,sender_native,sender_secret,target,target_id,text,ref,task_id,msg_type,scope,acceptance,bypass_tier,state,message_id,last_error,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,'STAGED','','',?,?)`,
		item.RequestID, item.Project, item.SenderPlatform, item.SenderNative, item.SenderSecret,
		item.Target, item.TargetID, item.Text, item.Ref, item.TaskID, item.MsgType,
		item.Scope, item.Acceptance, boolInt(item.BypassTier), item.CreatedAt, item.UpdatedAt,
	); err != nil {
		return OutboxItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return OutboxItem{}, err
	}
	item.MessageID = ""
	item.LastError = ""
	return item, nil
}

// ListStagedOutbox returns STAGED outbox items (all projects if project == "").
func (s *Store) ListStagedOutbox(project string) ([]OutboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	var rows *sql.Rows
	var err error
	if project == "" {
		rows, err = s.db.Query(`SELECT ` + outboxSelectCols + ` FROM lan_outbox WHERE state='STAGED' ORDER BY created_at ASC, request_id ASC`)
	} else {
		rows, err = s.db.Query(`SELECT `+outboxSelectCols+` FROM lan_outbox WHERE project=? AND state='STAGED' ORDER BY created_at ASC, request_id ASC`, project)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]OutboxItem, 0)
	for rows.Next() {
		item, err := scanOutboxItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// MarkOutboxSubmitted marks a staged outbox item as SUBMITTED with the center message ID.
func (s *Store) MarkOutboxSubmitted(requestID, messageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE lan_outbox SET state='SUBMITTED', message_id=?, last_error='', updated_at=? WHERE request_id=?`, strings.TrimSpace(messageID), time.Now().Unix(), strings.TrimSpace(requestID))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("outbox item not found")
	}
	return nil
}

// MarkOutboxFailed marks a staged outbox item as FAILED with an error message.
func (s *Store) MarkOutboxFailed(requestID, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE lan_outbox SET state='FAILED', last_error=?, updated_at=? WHERE request_id=?`, errMsg, time.Now().Unix(), strings.TrimSpace(requestID))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("outbox item not found")
	}
	return nil
}

// ProjectDataRevision returns a deterministic hex revision token computed from
// project version/epoch, event high-water marks, row counts, and update times so
// any message, task, state, peer, or allowlist change yields a new revision.
func (s *Store) ProjectDataRevision(project string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	if project == "" {
		return "", errors.New("project is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var projVersion, lanEpoch int64
	var tierMode, crossGroupPolicy string
	if err := tx.QueryRow(`SELECT version, lan_epoch, COALESCE(tier_mode,'flat'), COALESCE(cross_group_policy,'via_lead') FROM projects WHERE id=?`, project).Scan(&projVersion, &lanEpoch, &tierMode, &crossGroupPolicy); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("project not found")
		}
		return "", err
	}
	var mailEventsMaxID, taskEventsMaxID, memberEventsMaxID int64
	var mailCount, taskCount, peerCount, allowCount int64
	var mailMaxUpdated, taskMaxUpdated int64
	var groupCount, groupMaxUpdated, groupVerSum int64
	var briefCount, briefMaxUpdated int64
	var peerStates string
	var allowList string
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id),0) FROM mail_events WHERE project=?`, project).Scan(&mailEventsMaxID); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id),0) FROM task_events WHERE project=?`, project).Scan(&taskEventsMaxID); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id),0) FROM member_events WHERE project=?`, project).Scan(&memberEventsMaxID); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(MAX(updated_at),0) FROM mail_messages WHERE project=?`, project).Scan(&mailCount, &mailMaxUpdated); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(MAX(updated_at),0) FROM tasks WHERE project=?`, project).Scan(&taskCount, &taskMaxUpdated); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(MAX(updated_at),0), COALESCE(SUM(version),0) FROM groups WHERE project=?`, project).Scan(&groupCount, &groupMaxUpdated, &groupVerSum); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(MAX(updated_at),0) FROM session_handoff_briefs WHERE project=?`, project).Scan(&briefCount, &briefMaxUpdated); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM lan_peers WHERE project=?`, project).Scan(&peerCount); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`SELECT COALESCE(GROUP_CONCAT(machine_id || ':' || state, ','), '') FROM (SELECT machine_id, state FROM lan_peers WHERE project=? ORDER BY machine_id ASC)`, project).Scan(&peerStates); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM lan_project_allowlist WHERE project=?`, project).Scan(&allowCount); err != nil {
		return "", err
	}
	if err := tx.QueryRow(`SELECT COALESCE(GROUP_CONCAT(machine_id, ','), '') FROM (SELECT machine_id FROM lan_project_allowlist WHERE project=? ORDER BY machine_id ASC)`, project).Scan(&allowList); err != nil {
		return "", err
	}
	payload := fmt.Sprintf("v2:%s:%d:%d:%s:%s:%d:%d:%d:%d:%d:%d:%d:%d:%d:%d:%d:%d:%d:%d:%s:%s",
		project, projVersion, lanEpoch, tierMode, crossGroupPolicy,
		mailEventsMaxID, taskEventsMaxID, memberEventsMaxID,
		mailCount, taskCount, peerCount, allowCount,
		mailMaxUpdated, taskMaxUpdated,
		groupCount, groupMaxUpdated, groupVerSum,
		briefCount, briefMaxUpdated,
		peerStates, allowList,
	)
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:]), nil
}

// ExportProjectSnapshot exports all rows belonging to project across all 16 Team
// tables inside a single transaction. When retire is true, it refuses if any
// message for project is CLAIMED or ATTEMPTED, then atomically retires the project.
func (s *Store) ExportProjectSnapshot(project string, retire bool) (ProjectSnapshot, error) {
	return s.ExportProjectSnapshotForMachine(project, retire, "", "")
}

// ExportProjectSnapshotForMachine exports all rows belonging to project across
// all 16 Team tables inside a single transaction. When centerMachineID is
// non-empty, exported SnapshotMember rows with empty machine_id are backfilled
// with centerMachineID (and centerMachineName when their machine_name is empty).
func (s *Store) ExportProjectSnapshotForMachine(project string, retire bool, centerMachineID, centerMachineName string) (ProjectSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	centerMachineID = normalizeMachineID(centerMachineID)
	centerMachineName = normalizeMachineName(centerMachineName)
	if project == "" {
		return ProjectSnapshot{}, errors.New("project is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return ProjectSnapshot{}, err
	}
	defer tx.Rollback()

	var p SnapshotProject
	err = tx.QueryRow(`SELECT id,name,main_id,version,main_epoch,lan_enabled,lan_epoch,lan_locator,lan_token_hash,lan_token_version,lan_retired,COALESCE(tier_mode,'flat'),COALESCE(cross_group_policy,'via_lead') FROM projects WHERE id=?`, project).
		Scan(&p.ID, &p.Name, &p.MainID, &p.Version, &p.MainEpoch, &p.LanEnabled, &p.LanEpoch, &p.LanLocator, &p.LanTokenHash, &p.LanTokenVersion, &p.LanRetired, &p.TierMode, &p.CrossGroupPolicy)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectSnapshot{}, errors.New("project not found")
	}
	if err != nil {
		return ProjectSnapshot{}, err
	}

	if retire {
		var inFlight int64
		if err := tx.QueryRow(`SELECT COUNT(*) FROM mail_messages WHERE project=? AND state IN ('CLAIMED','ATTEMPTED')`, project).Scan(&inFlight); err != nil {
			return ProjectSnapshot{}, err
		}
		if inFlight > 0 {
			return ProjectSnapshot{}, fmt.Errorf("cannot retire project while %d message(s) are in CLAIMED or ATTEMPTED state", inFlight)
		}
	}

	snap := ProjectSnapshot{
		Version:               1,
		ProjectID:             p.ID,
		LanEpoch:              p.LanEpoch,
		ExportedAt:            time.Now().Unix(),
		Project:               p,
		Members:               make([]SnapshotMember, 0),
		MemberExits:           make([]SnapshotMemberExit, 0),
		MemberEvents:          make([]SnapshotMemberEvent, 0),
		MailMessages:          make([]SnapshotMailMessage, 0),
		MailEvents:            make([]SnapshotMailEvent, 0),
		MemberMailStats:       make([]SnapshotMemberMailStats, 0),
		MailLateAcks:          make([]SnapshotMailLateAck, 0),
		MailWorkState:         make([]SnapshotMailWorkState, 0),
		MailOwnershipHistory:  make([]SnapshotMailOwnershipChange, 0),
		SessionTakeoverGrants: make([]SnapshotSessionTakeoverGrant, 0),
		Tasks:                 make([]SnapshotTask, 0),
		TaskEvents:            make([]SnapshotTaskEvent, 0),
		LanPeers:              make([]SnapshotLanPeer, 0),
		CenterMachineID:       centerMachineID,
		CenterMachineName:     centerMachineName,
	}

	// 2. members
	if rows, err := tx.Query(`SELECT id,project,platform,native,alias,role,peer,secret,state,role_updated_at,task_tracker,machine_id,machine_name,COALESCE(group_id,''),COALESCE(rotated_to_member_id,'') FROM members WHERE project=? ORDER BY id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotMember
			if err := rows.Scan(&r.ID, &r.Project, &r.Platform, &r.Native, &r.Alias, &r.Role, &r.Peer, &r.Secret, &r.State, &r.RoleUpdatedAt, &r.TaskTracker, &r.MachineID, &r.MachineName, &r.GroupID, &r.RotatedToMemberID); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			if centerMachineID != "" && r.MachineID == "" {
				r.MachineID = centerMachineID
				if r.MachineName == "" {
					r.MachineName = centerMachineName
				}
			}
			snap.Members = append(snap.Members, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 3. member_exits
	if rows, err := tx.Query(`SELECT member_id,project,state,started_at,ended_at,exit_kind,actor_id,version FROM member_exits WHERE project=? ORDER BY member_id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotMemberExit
			if err := rows.Scan(&r.MemberID, &r.Project, &r.State, &r.StartedAt, &r.EndedAt, &r.ExitKind, &r.ActorID, &r.Version); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.MemberExits = append(snap.MemberExits, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 4. member_events
	if rows, err := tx.Query(`SELECT id,project,member_id,kind,alias,at,version,confirmed_at,confirmed_by FROM member_events WHERE project=? ORDER BY id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotMemberEvent
			if err := rows.Scan(&r.ID, &r.Project, &r.MemberID, &r.Kind, &r.Alias, &r.At, &r.Version, &r.ConfirmedAt, &r.ConfirmedBy); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.MemberEvents = append(snap.MemberEvents, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 5. mail_messages
	if rows, err := tx.Query(`SELECT id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at,claim_until,acked_at,unknown_reason,unknown_at,unknown_from,unknown_wait_seconds,consumed_at,expires_at,delivery_method,claimed_at,call_ms,result_retried,duplicate_acks,agy_attempt,agy_read_at,msg_type,scope,acceptance,work_stage,work_note,anomaly_kind,delivery_digest,delivery_format,task_id FROM mail_messages WHERE project=? ORDER BY seq ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotMailMessage
			if err := rows.Scan(&r.ID, &r.Project, &r.Seq, &r.SenderID, &r.TargetID, &r.RequestID, &r.TargetAddress, &r.Route, &r.Digest, &r.Text, &r.Ref, &r.State, &r.CreatedAt, &r.UpdatedAt, &r.ClaimUntil, &r.AckedAt, &r.UnknownReason, &r.UnknownAt, &r.UnknownFrom, &r.UnknownWaitSeconds, &r.ConsumedAt, &r.ExpiresAt, &r.DeliveryMethod, &r.ClaimedAt, &r.CallMS, &r.ResultRetried, &r.DuplicateAcks, &r.AGYAttempt, &r.AGYReadAt, &r.MsgType, &r.Scope, &r.Acceptance, &r.WorkStage, &r.WorkNote, &r.AnomalyKind, &r.DeliveryDigest, &r.DeliveryFormat, &r.TaskID); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.MailMessages = append(snap.MailMessages, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 6. mail_events
	if rows, err := tx.Query(`SELECT id,message_id,project,sender_alias,target_alias,event,from_state,to_state,disposition,work_stage,anomaly_kind,reason,delivery_method,delivery_format,body_digest,delivery_digest,call_ms,note,created_at FROM mail_events WHERE project=? ORDER BY id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotMailEvent
			if err := rows.Scan(&r.ID, &r.MessageID, &r.Project, &r.SenderAlias, &r.TargetAlias, &r.Event, &r.FromState, &r.ToState, &r.Disposition, &r.WorkStage, &r.AnomalyKind, &r.Reason, &r.DeliveryMethod, &r.DeliveryFormat, &r.BodyDigest, &r.DeliveryDigest, &r.CallMS, &r.Note, &r.CreatedAt); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.MailEvents = append(snap.MailEvents, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 7. mail_stats
	var ms SnapshotMailStats
	err = tx.QueryRow(`SELECT project,sent,consumed,center,native,agy_sidecar FROM mail_stats WHERE project=?`, project).
		Scan(&ms.Project, &ms.Sent, &ms.Consumed, &ms.Center, &ms.Native, &ms.AGYSidecar)
	if err == nil {
		snap.MailStats = &ms
	} else if !errors.Is(err, sql.ErrNoRows) {
		return ProjectSnapshot{}, err
	}

	// 8. member_mail_stats
	if rows, err := tx.Query(`SELECT project,member_id,sent,consumed,center,native,agy_sidecar FROM member_mail_stats WHERE project=? ORDER BY member_id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotMemberMailStats
			if err := rows.Scan(&r.Project, &r.MemberID, &r.Sent, &r.Consumed, &r.Center, &r.Native, &r.AGYSidecar); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.MemberMailStats = append(snap.MemberMailStats, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 9. mail_late_acks
	if rows, err := tx.Query(`SELECT message_id,project,receiver_id,acked_at FROM mail_late_acks WHERE project=? ORDER BY message_id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotMailLateAck
			if err := rows.Scan(&r.MessageID, &r.Project, &r.ReceiverID, &r.AckedAt); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.MailLateAcks = append(snap.MailLateAcks, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 10. mail_work_state
	if rows, err := tx.Query(`SELECT message_id,project,task_id,owner_member_id,owner_alias,owner_platform,owner_native,owner_epoch,working_dir,worktree,git_branch,work_stage,termination_reason,summary,remaining,verification,work_note,authorized_to,authorized_by,authorized_epoch,authorized_until,escalated_at,updated_at FROM mail_work_state WHERE project=? ORDER BY message_id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotMailWorkState
			if err := rows.Scan(&r.MessageID, &r.Project, &r.TaskID, &r.OwnerMemberID, &r.OwnerAlias, &r.OwnerPlatform, &r.OwnerNative, &r.OwnerEpoch, &r.WorkingDir, &r.Worktree, &r.GitBranch, &r.WorkStage, &r.TerminationReason, &r.Summary, &r.Remaining, &r.Verification, &r.WorkNote, &r.AuthorizedTo, &r.AuthorizedBy, &r.AuthorizedEpoch, &r.AuthorizedUntil, &r.EscalatedAt, &r.UpdatedAt); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.MailWorkState = append(snap.MailWorkState, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 11. mail_ownership_history
	if rows, err := tx.Query(`SELECT id,message_id,project,from_member_id,from_alias,from_platform,to_member_id,to_alias,to_platform,owner_epoch,authorized_by,reason,created_at FROM mail_ownership_history WHERE project=? ORDER BY id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotMailOwnershipChange
			if err := rows.Scan(&r.ID, &r.MessageID, &r.Project, &r.FromMemberID, &r.FromAlias, &r.FromPlatform, &r.ToMemberID, &r.ToAlias, &r.ToPlatform, &r.OwnerEpoch, &r.AuthorizedBy, &r.Reason, &r.CreatedAt); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.MailOwnershipHistory = append(snap.MailOwnershipHistory, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 12. session_takeover_grants
	if rows, err := tx.Query(`SELECT project,from_member_id,to_member_id,authorized_by,authorized_until,reason,created_at,COALESCE(mode,'takeover'),COALESCE(expected_main_epoch,0),COALESCE(expected_lead_epoch,0) FROM session_takeover_grants WHERE project=? ORDER BY from_member_id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotSessionTakeoverGrant
			if err := rows.Scan(&r.Project, &r.FromMemberID, &r.ToMemberID, &r.AuthorizedBy, &r.AuthorizedUntil, &r.Reason, &r.CreatedAt, &r.Mode, &r.ExpectedMainEpoch, &r.ExpectedLeadEpoch); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.SessionTakeoverGrants = append(snap.SessionTakeoverGrants, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 13. tasks
	if rows, err := tx.Query(`SELECT project,task_id,title,state,owner_id,reviewer_id,deps_json,spec_ref,summary,version,updated_by,created_at,updated_at,COALESCE(group_id,'') FROM tasks WHERE project=? ORDER BY task_id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotTask
			if err := rows.Scan(&r.Project, &r.TaskID, &r.Title, &r.State, &r.OwnerID, &r.ReviewerID, &r.DepsJSON, &r.SpecRef, &r.Summary, &r.Version, &r.UpdatedBy, &r.CreatedAt, &r.UpdatedAt, &r.GroupID); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.Tasks = append(snap.Tasks, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 14. task_events
	if rows, err := tx.Query(`SELECT id,project,task_id,actor_id,kind,detail,version,at FROM task_events WHERE project=? ORDER BY id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotTaskEvent
			if err := rows.Scan(&r.ID, &r.Project, &r.TaskID, &r.ActorID, &r.Kind, &r.Detail, &r.Version, &r.At); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.TaskEvents = append(snap.TaskEvents, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 15. lan_peers
	if rows, err := tx.Query(`SELECT project,machine_id,machine_name,public_key,state,attached_at,last_seen_at FROM lan_peers WHERE project=? ORDER BY machine_id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotLanPeer
			if err := rows.Scan(&r.Project, &r.MachineID, &r.MachineName, &r.PublicKey, &r.State, &r.AttachedAt, &r.LastSeenAt); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.LanPeers = append(snap.LanPeers, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 16. lan_project_allowlist
	if rows, err := tx.Query(`SELECT machine_id FROM lan_project_allowlist WHERE project=? ORDER BY machine_id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var machineID string
			if err := rows.Scan(&machineID); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			if norm := normalizeMachineID(machineID); norm != "" {
				snap.Allowlist = append(snap.Allowlist, norm)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 17. groups (R6.8)
	if rows, err := tx.Query(`SELECT project,group_id,name,kind,scope,lead_member_id,lead_epoch,version,created_at,updated_at FROM groups WHERE project=? ORDER BY group_id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotGroup
			if err := rows.Scan(&r.Project, &r.GroupID, &r.Name, &r.Kind, &r.Scope, &r.LeadMemberID, &r.LeadEpoch, &r.Version, &r.CreatedAt, &r.UpdatedAt); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.Groups = append(snap.Groups, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	// 18. session_handoff_briefs (R6.8)
	if rows, err := tx.Query(`SELECT project,member_id,goal,decisions,in_flight,pending_human,next_steps,updated_at FROM session_handoff_briefs WHERE project=? ORDER BY member_id ASC`, project); err != nil {
		return ProjectSnapshot{}, err
	} else {
		for rows.Next() {
			var r SnapshotHandoffBrief
			if err := rows.Scan(&r.Project, &r.MemberID, &r.Goal, &r.Decisions, &r.InFlight, &r.PendingHuman, &r.NextSteps, &r.UpdatedAt); err != nil {
				rows.Close()
				return ProjectSnapshot{}, err
			}
			snap.SessionHandoffBriefs = append(snap.SessionHandoffBriefs, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return ProjectSnapshot{}, err
		}
		rows.Close()
	}

	if retire {
		if _, err := tx.Exec(`UPDATE projects SET lan_retired=1, lan_enabled=0 WHERE id=?`, project); err != nil {
			return ProjectSnapshot{}, err
		}
		snap.Retired = true
		snap.Project.LanRetired = 1
		snap.Project.LanEnabled = 0
	}

	if err := tx.Commit(); err != nil {
		return ProjectSnapshot{}, err
	}
	return snap, nil
}

// ImportProjectSnapshot validates and atomically inserts all 16 tables from a
// ProjectSnapshot into this Store. It rejects if the project already exists.
// When activateCenter is true, it sets lan_enabled=1, lan_retired=0, and
// lan_epoch=snap.LanEpoch+1.
func (s *Store) ImportProjectSnapshot(snap ProjectSnapshot, activateCenter bool) error {
	return s.ImportProjectSnapshotForMachine(snap, activateCenter, "", "")
}

// ImportProjectSnapshotForMachine imports a single-project snapshot and, when
// activating a migrated center on localMachineID, normalizes that machine's
// own members back to local (machine_id="") and enrolls the retiring old center
// as an ACTIVE peer so surviving sessions can seamlessly reconnect.
func (s *Store) ImportProjectSnapshotForMachine(snap ProjectSnapshot, activateCenter bool, localMachineID, localMachineName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if snap.Version != 1 {
		return fmt.Errorf("unsupported snapshot version %d", snap.Version)
	}
	if strings.TrimSpace(snap.ProjectID) == "" || snap.Project.ID != snap.ProjectID {
		return errors.New("invalid snapshot project identifier")
	}
	localID := normalizeMachineID(localMachineID)
	localName := normalizeMachineName(localMachineName)
	baseEpoch := snap.LanEpoch
	if baseEpoch <= 0 {
		baseEpoch = snap.Project.LanEpoch
	}
	if baseEpoch <= 0 {
		baseEpoch = 1
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM projects WHERE id=?)`, snap.ProjectID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return errors.New("project already exists in target database")
	}

	p := snap.Project
	if activateCenter {
		if strings.TrimSpace(p.LanLocator) == "" || strings.TrimSpace(p.LanTokenHash) == "" {
			return errors.New("activating migrated center requires non-empty lan_locator and lan_token_hash")
		}
		p.LanEnabled = 1
		p.LanRetired = 0
		p.LanEpoch = baseEpoch + 1
	}

	// 1. projects
	tierMode := strings.TrimSpace(p.TierMode)
	if tierMode == "" {
		tierMode = "flat"
	}
	crossPolicy := strings.TrimSpace(p.CrossGroupPolicy)
	if crossPolicy == "" {
		crossPolicy = "via_lead"
	}
	if _, err := tx.Exec(`INSERT INTO projects(id,name,main_id,version,main_epoch,lan_enabled,lan_epoch,lan_locator,lan_token_hash,lan_token_version,lan_retired,tier_mode,cross_group_policy) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.ID, p.Name, p.MainID, p.Version, p.MainEpoch, p.LanEnabled, p.LanEpoch, p.LanLocator, p.LanTokenHash, p.LanTokenVersion, p.LanRetired, tierMode, crossPolicy,
	); err != nil {
		return err
	}

	// 2. members
	for _, r := range snap.Members {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot member project mismatch")
		}
		var conflictProject, conflictAlias string
		err := tx.QueryRow(`SELECT project, alias FROM members WHERE platform=? AND native=? AND project<>?`, r.Platform, r.Native, snap.ProjectID).Scan(&conflictProject, &conflictAlias)
		if err == nil {
			return fmt.Errorf("snapshot member @%s (%s) conflicts with existing member @%s in project %s (same platform and native session)", r.Alias, r.Platform, conflictAlias, conflictProject)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if r.Peer != "" {
			err = tx.QueryRow(`SELECT project, alias FROM members WHERE platform=? AND peer=? AND project<>?`, r.Platform, r.Peer, snap.ProjectID).Scan(&conflictProject, &conflictAlias)
			if err == nil {
				return fmt.Errorf("snapshot member @%s (%s) conflicts with existing member @%s in project %s (same platform and peer)", r.Alias, r.Platform, conflictAlias, conflictProject)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		memberMachineID := normalizeMachineID(r.MachineID)
		memberMachineName := r.MachineName
		if activateCenter && localID != "" && memberMachineID == localID {
			memberMachineID = ""
			if localName != "" {
				memberMachineName = localName
			}
		} else {
			memberMachineID = r.MachineID
		}
		if _, err := tx.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state,role_updated_at,task_tracker,machine_id,machine_name,group_id,rotated_to_member_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.ID, r.Project, r.Platform, r.Native, r.Alias, r.Role, r.Peer, r.Secret, r.State, r.RoleUpdatedAt, r.TaskTracker, memberMachineID, memberMachineName, r.GroupID, r.RotatedToMemberID,
		); err != nil {
			return err
		}
	}

	// 3. member_exits
	for _, r := range snap.MemberExits {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot member_exits project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO member_exits(member_id,project,state,started_at,ended_at,exit_kind,actor_id,version) VALUES(?,?,?,?,?,?,?,?)`,
			r.MemberID, r.Project, r.State, r.StartedAt, r.EndedAt, r.ExitKind, r.ActorID, r.Version,
		); err != nil {
			return err
		}
	}

	// 4. member_events (omit autoincrement id to stay conflict-free on multi-project targets)
	for _, r := range snap.MemberEvents {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot member_events project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version,confirmed_at,confirmed_by) VALUES(?,?,?,?,?,?,?,?)`,
			r.Project, r.MemberID, r.Kind, r.Alias, r.At, r.Version, r.ConfirmedAt, r.ConfirmedBy,
		); err != nil {
			return err
		}
	}

	// 5. mail_messages
	for _, r := range snap.MailMessages {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot mail_messages project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,ref,state,created_at,updated_at,claim_until,acked_at,unknown_reason,unknown_at,unknown_from,unknown_wait_seconds,consumed_at,expires_at,delivery_method,claimed_at,call_ms,result_retried,duplicate_acks,agy_attempt,agy_read_at,msg_type,scope,acceptance,work_stage,work_note,anomaly_kind,delivery_digest,delivery_format,task_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.ID, r.Project, r.Seq, r.SenderID, r.TargetID, r.RequestID, r.TargetAddress, r.Route, r.Digest, r.Text, r.Ref, r.State, r.CreatedAt, r.UpdatedAt, r.ClaimUntil, r.AckedAt, r.UnknownReason, r.UnknownAt, r.UnknownFrom, r.UnknownWaitSeconds, r.ConsumedAt, r.ExpiresAt, r.DeliveryMethod, r.ClaimedAt, r.CallMS, r.ResultRetried, r.DuplicateAcks, r.AGYAttempt, r.AGYReadAt, r.MsgType, r.Scope, r.Acceptance, r.WorkStage, r.WorkNote, r.AnomalyKind, r.DeliveryDigest, r.DeliveryFormat, r.TaskID,
		); err != nil {
			return err
		}
	}

	// 6. mail_events (omit autoincrement id to stay conflict-free on multi-project targets)
	for _, r := range snap.MailEvents {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot mail_events project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO mail_events(message_id,project,sender_alias,target_alias,event,from_state,to_state,disposition,work_stage,anomaly_kind,reason,delivery_method,delivery_format,body_digest,delivery_digest,call_ms,note,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.MessageID, r.Project, r.SenderAlias, r.TargetAlias, r.Event, r.FromState, r.ToState, r.Disposition, r.WorkStage, r.AnomalyKind, r.Reason, r.DeliveryMethod, r.DeliveryFormat, r.BodyDigest, r.DeliveryDigest, r.CallMS, r.Note, r.CreatedAt,
		); err != nil {
			return err
		}
	}

	// 7. mail_stats
	if snap.MailStats != nil {
		ms := snap.MailStats
		if ms.Project != snap.ProjectID {
			return errors.New("snapshot mail_stats project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO mail_stats(project,sent,consumed,center,native,agy_sidecar) VALUES(?,?,?,?,?,?)`,
			ms.Project, ms.Sent, ms.Consumed, ms.Center, ms.Native, ms.AGYSidecar,
		); err != nil {
			return err
		}
	}

	// 8. member_mail_stats
	for _, r := range snap.MemberMailStats {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot member_mail_stats project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO member_mail_stats(project,member_id,sent,consumed,center,native,agy_sidecar) VALUES(?,?,?,?,?,?,?)`,
			r.Project, r.MemberID, r.Sent, r.Consumed, r.Center, r.Native, r.AGYSidecar,
		); err != nil {
			return err
		}
	}

	// 9. mail_late_acks
	for _, r := range snap.MailLateAcks {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot mail_late_acks project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO mail_late_acks(message_id,project,receiver_id,acked_at) VALUES(?,?,?,?)`,
			r.MessageID, r.Project, r.ReceiverID, r.AckedAt,
		); err != nil {
			return err
		}
	}

	// 10. mail_work_state
	for _, r := range snap.MailWorkState {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot mail_work_state project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO mail_work_state(message_id,project,task_id,owner_member_id,owner_alias,owner_platform,owner_native,owner_epoch,working_dir,worktree,git_branch,work_stage,termination_reason,summary,remaining,verification,work_note,authorized_to,authorized_by,authorized_epoch,authorized_until,escalated_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.MessageID, r.Project, r.TaskID, r.OwnerMemberID, r.OwnerAlias, r.OwnerPlatform, r.OwnerNative, r.OwnerEpoch, r.WorkingDir, r.Worktree, r.GitBranch, r.WorkStage, r.TerminationReason, r.Summary, r.Remaining, r.Verification, r.WorkNote, r.AuthorizedTo, r.AuthorizedBy, r.AuthorizedEpoch, r.AuthorizedUntil, r.EscalatedAt, r.UpdatedAt,
		); err != nil {
			return err
		}
	}

	// 11. mail_ownership_history (omit autoincrement id to stay conflict-free on multi-project targets)
	for _, r := range snap.MailOwnershipHistory {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot mail_ownership_history project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO mail_ownership_history(message_id,project,from_member_id,from_alias,from_platform,to_member_id,to_alias,to_platform,owner_epoch,authorized_by,reason,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.MessageID, r.Project, r.FromMemberID, r.FromAlias, r.FromPlatform, r.ToMemberID, r.ToAlias, r.ToPlatform, r.OwnerEpoch, r.AuthorizedBy, r.Reason, r.CreatedAt,
		); err != nil {
			return err
		}
	}

	// 12. session_takeover_grants
	for _, r := range snap.SessionTakeoverGrants {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot session_takeover_grants project mismatch")
		}
		mode := strings.TrimSpace(r.Mode)
		if mode == "" {
			mode = "takeover"
		}
		if _, err := tx.Exec(`INSERT INTO session_takeover_grants(project,from_member_id,to_member_id,authorized_by,authorized_until,reason,created_at,mode,expected_main_epoch,expected_lead_epoch) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			r.Project, r.FromMemberID, r.ToMemberID, r.AuthorizedBy, r.AuthorizedUntil, r.Reason, r.CreatedAt, mode, r.ExpectedMainEpoch, r.ExpectedLeadEpoch,
		); err != nil {
			return err
		}
	}

	// 13. tasks
	for _, r := range snap.Tasks {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot tasks project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO tasks(project,task_id,title,state,owner_id,reviewer_id,deps_json,spec_ref,summary,version,updated_by,created_at,updated_at,group_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.Project, r.TaskID, r.Title, r.State, r.OwnerID, r.ReviewerID, r.DepsJSON, r.SpecRef, r.Summary, r.Version, r.UpdatedBy, r.CreatedAt, r.UpdatedAt, r.GroupID,
		); err != nil {
			return err
		}
	}

	// 14. task_events (omit autoincrement id to stay conflict-free on multi-project targets)
	for _, r := range snap.TaskEvents {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot task_events project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO task_events(project,task_id,actor_id,kind,detail,version,at) VALUES(?,?,?,?,?,?,?)`,
			r.Project, r.TaskID, r.ActorID, r.Kind, r.Detail, r.Version, r.At,
		); err != nil {
			return err
		}
	}

	// 15. lan_peers
	for _, r := range snap.LanPeers {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot lan_peers project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO lan_peers(project,machine_id,machine_name,public_key,state,attached_at,last_seen_at) VALUES(?,?,?,?,?,?,?)`,
			r.Project, r.MachineID, r.MachineName, r.PublicKey, r.State, r.AttachedAt, r.LastSeenAt,
		); err != nil {
			return err
		}
	}

	// 16. lan_project_allowlist
	seenAllowlist := make(map[string]struct{}, len(snap.Allowlist))
	for _, rawID := range snap.Allowlist {
		machineID := normalizeMachineID(rawID)
		if machineID == "" {
			continue
		}
		if _, dup := seenAllowlist[machineID]; dup {
			continue
		}
		seenAllowlist[machineID] = struct{}{}
		if _, err := tx.Exec(`INSERT INTO lan_project_allowlist(project,machine_id) VALUES(?,?)`,
			snap.ProjectID, machineID,
		); err != nil {
			return err
		}
	}

	// 17. groups (R6.8)
	for _, r := range snap.Groups {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot groups project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO groups(project,group_id,name,kind,scope,lead_member_id,lead_epoch,version,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			r.Project, r.GroupID, r.Name, r.Kind, r.Scope, r.LeadMemberID, r.LeadEpoch, r.Version, r.CreatedAt, r.UpdatedAt,
		); err != nil {
			return err
		}
	}

	// 18. session_handoff_briefs (R6.8)
	for _, r := range snap.SessionHandoffBriefs {
		if r.Project != snap.ProjectID {
			return errors.New("snapshot session_handoff_briefs project mismatch")
		}
		if _, err := tx.Exec(`INSERT INTO session_handoff_briefs(project,member_id,goal,decisions,in_flight,pending_human,next_steps,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			r.Project, r.MemberID, r.Goal, r.Decisions, r.InFlight, r.PendingHuman, r.NextSteps, r.UpdatedAt,
		); err != nil {
			return err
		}
	}

	// Ensure the retiring old center remains authorized to reconnect as an ACTIVE peer
	// on the newly activated center (never reviving an explicitly REVOKED machine).
	if activateCenter {
		oldCenterID := normalizeMachineID(snap.CenterMachineID)
		if oldCenterID != "" && oldCenterID != localID {
			now := time.Now().Unix()
			oldCenterName := normalizeMachineName(snap.CenterMachineName)
			pubCopy := make([]byte, len(snap.CenterPublicKey))
			copy(pubCopy, snap.CenterPublicKey)
			if _, err := tx.Exec(`
INSERT INTO lan_peers(project,machine_id,machine_name,public_key,state,attached_at,last_seen_at)
VALUES(?,?,?,?,'ACTIVE',?,?)
ON CONFLICT(project,machine_id) DO UPDATE SET
	machine_name=CASE WHEN excluded.machine_name<>'' THEN excluded.machine_name ELSE lan_peers.machine_name END,
	public_key=CASE WHEN length(excluded.public_key)>0 THEN excluded.public_key ELSE lan_peers.public_key END,
	last_seen_at=excluded.last_seen_at
WHERE lan_peers.state<>'REVOKED'`,
				snap.ProjectID, oldCenterID, oldCenterName, pubCopy, now, now,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(`
INSERT INTO lan_machines(machine_id,machine_name,public_key,ip,port,state,last_seen_at,updated_at,issued_ms)
VALUES(?,?,?,'',0,'ACTIVE',?,?,0)
ON CONFLICT(machine_id) DO UPDATE SET
	machine_name=CASE WHEN lan_machines.machine_name='' AND excluded.machine_name<>'' THEN excluded.machine_name ELSE lan_machines.machine_name END,
	public_key=CASE WHEN length(lan_machines.public_key)=0 AND length(excluded.public_key)>0 THEN excluded.public_key ELSE lan_machines.public_key END`,
				oldCenterID, oldCenterName, pubCopy, now, now,
			); err != nil {
				return err
			}
			if len(seenAllowlist) > 0 {
				oldHasMember := false
				for _, m := range snap.Members {
					if normalizeMachineID(m.MachineID) == oldCenterID && !strings.HasPrefix(m.Native, "retired:") {
						oldHasMember = true
						break
					}
				}
				if oldHasMember {
					if _, dup := seenAllowlist[oldCenterID]; !dup {
						if _, err := tx.Exec(`INSERT OR IGNORE INTO lan_project_allowlist(project,machine_id) VALUES(?,?)`, snap.ProjectID, oldCenterID); err != nil {
							return err
						}
					}
				}
			}
		}
	}

	return tx.Commit()
}

// RetiredMemberProject reports whether (platform, native) belongs to a retired
// (migrated-out) local project so requests from surviving old-center sessions
// can route transparently to the new center once discovered.
func (s *Store) RetiredMemberProject(platform, native string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	platform = strings.ToLower(strings.TrimSpace(platform))
	native = strings.TrimSpace(native)
	if platform == "" || native == "" {
		return "", false, nil
	}
	var proj string
	err := s.db.QueryRow(`SELECT m.project FROM members m JOIN projects p ON p.id=m.project WHERE m.platform=? AND m.native=? AND p.lan_retired=1 LIMIT 1`, platform, native).Scan(&proj)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return proj, true, nil
}

// SaveLanTeamConfig upserts row id=1 in lan_team_config.
func (s *Store) SaveLanTeamConfig(cfg LanTeamConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg.TeamName = strings.TrimSpace(cfg.TeamName)
	cfg.TeamKey = strings.TrimSpace(cfg.TeamKey)
	cfg.TeamSecret = strings.TrimSpace(cfg.TeamSecret)
	cfg.DirectoryURL = strings.TrimSpace(cfg.DirectoryURL)
	cfg.MachineName = normalizeMachineName(cfg.MachineName)
	cfg.LastIP = strings.TrimSpace(cfg.LastIP)
	if cfg.TeamKey == "" || cfg.TeamSecret == "" {
		return errors.New("team_key and team_secret are required")
	}
	if cfg.LanPort <= 0 {
		cfg.LanPort = 46172
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
INSERT INTO lan_team_config(id,team_name,team_key,team_secret,invite_token,invite_epoch,directory_url,machine_name,lan_port,registered_at,last_ip)
VALUES(1,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
	team_name=excluded.team_name,
	team_key=excluded.team_key,
	team_secret=excluded.team_secret,
	invite_token=excluded.invite_token,
	invite_epoch=excluded.invite_epoch,
	directory_url=excluded.directory_url,
	machine_name=excluded.machine_name,
	lan_port=excluded.lan_port,
	registered_at=excluded.registered_at,
	last_ip=excluded.last_ip`,
		cfg.TeamName, cfg.TeamKey, cfg.TeamSecret, strings.TrimSpace(cfg.InviteToken), cfg.InviteEpoch, cfg.DirectoryURL, cfg.MachineName, cfg.LanPort, cfg.RegisteredAt, cfg.LastIP,
	); err != nil {
		return err
	}
	if cfg.MachineName != "" {
		now := time.Now().Unix()
		if _, err := tx.Exec(`
INSERT INTO lan_local_profile(id,machine_name,updated_at)
VALUES(1,?,?)
ON CONFLICT(id) DO UPDATE SET
	machine_name=excluded.machine_name,
	updated_at=excluded.updated_at`, cfg.MachineName, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetLocalMachineName returns the operator-configured local machine display name,
// checking lan_local_profile first and falling back to lan_team_config.
func (s *Store) GetLocalMachineName() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var name string
	err := s.db.QueryRow(`SELECT machine_name FROM lan_local_profile WHERE id=1`).Scan(&name)
	if err == nil {
		if cleaned := normalizeMachineName(name); cleaned != "" {
			return cleaned, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	err = s.db.QueryRow(`SELECT machine_name FROM lan_team_config WHERE id=1`).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return normalizeMachineName(name), nil
}

// GetLocalDirectoryURL returns the configured central registry server URL,
// checking lan_local_profile first and falling back to legacy lan_team_config.
func (s *Store) GetLocalDirectoryURL() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var dirURL string
	err := s.db.QueryRow(`SELECT directory_url FROM lan_local_profile WHERE id=1`).Scan(&dirURL)
	if err == nil {
		if cleaned := strings.TrimSpace(dirURL); cleaned != "" {
			return cleaned, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	err = s.db.QueryRow(`SELECT directory_url FROM lan_team_config WHERE id=1`).Scan(&dirURL)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(dirURL), nil
}

// SaveLocalDirectoryURL persists the central registry server URL in lan_local_profile.
// Passing an empty string clears directory_url and also removes any legacy lan_team_config row.
func (s *Store) SaveLocalDirectoryURL(dirURL string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleaned := strings.TrimSpace(dirURL)
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
INSERT INTO lan_local_profile(id,machine_name,directory_url,updated_at)
VALUES(1,'',?,?)
ON CONFLICT(id) DO UPDATE SET
	directory_url=excluded.directory_url,
	updated_at=excluded.updated_at`, cleaned, now); err != nil {
		return "", err
	}
	if cleaned == "" {
		if _, err := tx.Exec(`DELETE FROM lan_team_config WHERE id=1`); err != nil {
			return "", err
		}
	} else {
		if _, err := tx.Exec(`UPDATE lan_team_config SET directory_url=? WHERE id=1`, cleaned); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return cleaned, nil
}

// SaveLocalMachineName persists a customized human-readable display name for this
// machine across lan_local_profile, lan_team_config, local members, and lan_machines.
func (s *Store) SaveLocalMachineName(name, localMachineID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleaned := normalizeMachineName(name)
	if cleaned == "" {
		return "", errors.New("machine_name is required")
	}
	localID := normalizeMachineID(localMachineID)
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
INSERT INTO lan_local_profile(id,machine_name,updated_at)
VALUES(1,?,?)
ON CONFLICT(id) DO UPDATE SET
	machine_name=excluded.machine_name,
	updated_at=excluded.updated_at`, cleaned, now); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE lan_team_config SET machine_name=? WHERE id=1`, cleaned); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE members SET machine_name=? WHERE machine_id='' OR (?<>'' AND lower(machine_id)=?)`, cleaned, localID, localID); err != nil {
		return "", err
	}
	if localID != "" {
		if _, err := tx.Exec(`UPDATE lan_machines SET machine_name=?, updated_at=? WHERE lower(machine_id)=?`, cleaned, now, localID); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return cleaned, nil
}

// UpdateLanTeamDirectoryURL updates directory_url on row id=1 and returns the updated config.
func (s *Store) UpdateLanTeamDirectoryURL(directoryURL string) (LanTeamConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	directoryURL = strings.TrimSpace(directoryURL)
	tx, err := s.db.Begin()
	if err != nil {
		return LanTeamConfig{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE lan_team_config SET directory_url=? WHERE id=1`, directoryURL)
	if err != nil {
		return LanTeamConfig{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return LanTeamConfig{}, err
	}
	if n == 0 {
		return LanTeamConfig{}, errors.New("LAN team config not found")
	}
	var cfg LanTeamConfig
	if err := tx.QueryRow(`SELECT team_name,team_key,team_secret,invite_token,invite_epoch,directory_url,machine_name,lan_port,registered_at,last_ip FROM lan_team_config WHERE id=1`).
		Scan(&cfg.TeamName, &cfg.TeamKey, &cfg.TeamSecret, &cfg.InviteToken, &cfg.InviteEpoch, &cfg.DirectoryURL, &cfg.MachineName, &cfg.LanPort, &cfg.RegisteredAt, &cfg.LastIP); err != nil {
		return LanTeamConfig{}, err
	}
	if err := tx.Commit(); err != nil {
		return LanTeamConfig{}, err
	}
	return cfg, nil
}

// UpdateLanTeamInvite updates invite_token and invite_epoch on row id=1 and
// returns the updated config.
func (s *Store) UpdateLanTeamInvite(inviteToken string, inviteEpoch int64) (LanTeamConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inviteToken = strings.TrimSpace(inviteToken)
	tx, err := s.db.Begin()
	if err != nil {
		return LanTeamConfig{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE lan_team_config SET invite_token=?, invite_epoch=? WHERE id=1`, inviteToken, inviteEpoch)
	if err != nil {
		return LanTeamConfig{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return LanTeamConfig{}, err
	}
	if n == 0 {
		return LanTeamConfig{}, errors.New("LAN team config not found")
	}
	var cfg LanTeamConfig
	if err := tx.QueryRow(`SELECT team_name,team_key,team_secret,invite_token,invite_epoch,directory_url,machine_name,lan_port,registered_at,last_ip FROM lan_team_config WHERE id=1`).
		Scan(&cfg.TeamName, &cfg.TeamKey, &cfg.TeamSecret, &cfg.InviteToken, &cfg.InviteEpoch, &cfg.DirectoryURL, &cfg.MachineName, &cfg.LanPort, &cfg.RegisteredAt, &cfg.LastIP); err != nil {
		return LanTeamConfig{}, err
	}
	if err := tx.Commit(); err != nil {
		return LanTeamConfig{}, err
	}
	return cfg, nil
}

// UpdateLanPeerMachineName propagates a peer's updated human-readable machine name
// into lan_peers, members, and lan_machines and refreshes last_seen_at with a 90s
// throttle to avoid redundant SQLite writes during steady-state 2-minute polling.
// When machineName is empty, only lan_peers.last_seen_at is refreshed.
func (s *Store) UpdateLanPeerMachineName(project, machineID, machineName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	machineID = normalizeMachineID(machineID)
	machineName = normalizeMachineName(machineName)
	if machineID == "" {
		return nil
	}
	now := time.Now().Unix()
	const seenThrottleSec = int64(90)
	if project != "" {
		var curName string
		var curSeen int64
		if err := s.db.QueryRow(`SELECT machine_name, last_seen_at FROM lan_peers WHERE project=? AND lower(machine_id)=?`, project, machineID).Scan(&curName, &curSeen); err == nil {
			if (machineName == "" || curName == machineName) && now-curSeen < seenThrottleSec {
				return nil
			}
		}
	}
	if machineName == "" {
		if project != "" {
			_, err := s.db.Exec(`UPDATE lan_peers SET last_seen_at=? WHERE project=? AND lower(machine_id)=? AND last_seen_at<?`, now, project, machineID, now-(seenThrottleSec-1))
			return err
		}
		_, err := s.db.Exec(`UPDATE lan_peers SET last_seen_at=? WHERE lower(machine_id)=? AND last_seen_at<?`, now, machineID, now-(seenThrottleSec-1))
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if project != "" {
		if _, err := tx.Exec(`UPDATE lan_peers SET machine_name=?, last_seen_at=? WHERE project=? AND lower(machine_id)=? AND (machine_name<>? OR last_seen_at<?)`, machineName, now, project, machineID, machineName, now-(seenThrottleSec-1)); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE members SET machine_name=? WHERE project=? AND lower(machine_id)=? AND machine_name<>?`, machineName, project, machineID, machineName); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(`UPDATE lan_peers SET machine_name=?, last_seen_at=? WHERE lower(machine_id)=? AND (machine_name<>? OR last_seen_at<?)`, machineName, now, machineID, machineName, now-(seenThrottleSec-1)); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE members SET machine_name=? WHERE lower(machine_id)=? AND machine_name<>?`, machineName, machineID, machineName); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE lan_machines SET machine_name=?, updated_at=? WHERE lower(machine_id)=? AND machine_name<>?`, machineName, now, machineID, machineName); err != nil {
		return err
	}
	return tx.Commit()
}

// GetLanTeamConfig reads row id=1 from lan_team_config.
func (s *Store) GetLanTeamConfig() (LanTeamConfig, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var cfg LanTeamConfig
	err := s.db.QueryRow(`SELECT team_name,team_key,team_secret,invite_token,invite_epoch,directory_url,machine_name,lan_port,registered_at,last_ip FROM lan_team_config WHERE id=1`).
		Scan(&cfg.TeamName, &cfg.TeamKey, &cfg.TeamSecret, &cfg.InviteToken, &cfg.InviteEpoch, &cfg.DirectoryURL, &cfg.MachineName, &cfg.LanPort, &cfg.RegisteredAt, &cfg.LastIP)
	if errors.Is(err, sql.ErrNoRows) {
		return LanTeamConfig{}, false, nil
	}
	if err != nil {
		return LanTeamConfig{}, false, err
	}
	return cfg, true, nil
}

// UpdateLanTeamRegistration updates last_ip and registered_at on row id=1.
func (s *Store) UpdateLanTeamRegistration(lastIP string, registeredAt int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	lastIP = strings.TrimSpace(lastIP)
	if registeredAt <= 0 {
		registeredAt = time.Now().Unix()
	}
	res, err := s.db.Exec(`UPDATE lan_team_config SET last_ip=?, registered_at=? WHERE id=1`, lastIP, registeredAt)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("LAN team config not found")
	}
	return nil
}

// ClearLanTeamConfig removes row id=1 from lan_team_config.
func (s *Store) ClearLanTeamConfig() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM lan_team_config WHERE id=1`)
	return err
}

// UpsertLanMachine inserts or updates a team machine record.
// A machine already in REVOKED state is never reverted back to ACTIVE.
// When both existing and incoming IssuedMS are positive and incoming IssuedMS is
// strictly older, existing ip/port/machine_name/public_key are preserved (anti-replay).
// When incoming IssuedMS is equal/newer (or zero), ip and port are updated directly
// so a former center reporting port=0 and empty ip clears its stale endpoint.
func (s *Store) UpsertLanMachine(m LanMachine) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m.MachineID = normalizeMachineID(m.MachineID)
	m.MachineName = normalizeMachineName(m.MachineName)
	m.IP = strings.TrimSpace(m.IP)
	if m.MachineID == "" {
		return errors.New("machine_id is required")
	}
	state := strings.ToUpper(strings.TrimSpace(m.State))
	if state == "" {
		state = "ACTIVE"
	}
	if state != "ACTIVE" && state != "REVOKED" {
		return fmt.Errorf("invalid machine state %q", m.State)
	}
	now := time.Now().Unix()
	if m.UpdatedAt <= 0 {
		m.UpdatedAt = now
	}
	keyCopy := make([]byte, len(m.PublicKey))
	copy(keyCopy, m.PublicKey)

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var existingIssuedMS int64
	var existingState string
	err = tx.QueryRow(`SELECT issued_ms, state FROM lan_machines WHERE machine_id=?`, m.MachineID).Scan(&existingIssuedMS, &existingState)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := tx.Exec(`
INSERT INTO lan_machines(machine_id,machine_name,public_key,ip,port,state,last_seen_at,updated_at,issued_ms)
VALUES(?,?,?,?,?,?,?,?,?)`,
			m.MachineID, m.MachineName, keyCopy, m.IP, m.Port, state, m.LastSeenAt, m.UpdatedAt, m.IssuedMS,
		); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err != nil {
		return err
	}

	nextState := state
	if existingState == "REVOKED" {
		nextState = "REVOKED"
	}
	if existingIssuedMS > 0 && m.IssuedMS > 0 && m.IssuedMS < existingIssuedMS {
		// Stale announcement: preserve existing metadata and only ensure REVOKED is never cleared.
		if nextState != existingState {
			if _, err := tx.Exec(`UPDATE lan_machines SET state=?, updated_at=? WHERE machine_id=?`, nextState, m.UpdatedAt, m.MachineID); err != nil {
				return err
			}
		}
		return tx.Commit()
	}

	nextIssuedMS := existingIssuedMS
	if m.IssuedMS > nextIssuedMS {
		nextIssuedMS = m.IssuedMS
	}
	if _, err := tx.Exec(`
UPDATE lan_machines SET
	machine_name=CASE WHEN ?<>'' THEN ? ELSE machine_name END,
	public_key=CASE WHEN length(?)>0 THEN ? ELSE public_key END,
	ip=?,
	port=?,
	state=?,
	last_seen_at=CASE WHEN ?>last_seen_at THEN ? ELSE last_seen_at END,
	updated_at=?,
	issued_ms=?
WHERE machine_id=?`,
		m.MachineName, m.MachineName,
		keyCopy, keyCopy,
		m.IP,
		m.Port,
		nextState,
		m.LastSeenAt, m.LastSeenAt,
		m.UpdatedAt,
		nextIssuedMS,
		m.MachineID,
	); err != nil {
		return err
	}
	if m.MachineName != "" {
		if _, err := tx.Exec(`UPDATE lan_peers SET machine_name=? WHERE lower(machine_id)=?`, m.MachineName, m.MachineID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE members SET machine_name=? WHERE lower(machine_id)=?`, m.MachineName, m.MachineID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListLanMachines returns all machines in lan_machines ordered by machine_id.
func (s *Store) ListLanMachines() ([]LanMachine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT machine_id,machine_name,public_key,ip,port,state,last_seen_at,updated_at,issued_ms FROM lan_machines ORDER BY machine_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LanMachine, 0)
	for rows.Next() {
		var m LanMachine
		if err := rows.Scan(&m.MachineID, &m.MachineName, &m.PublicKey, &m.IP, &m.Port, &m.State, &m.LastSeenAt, &m.UpdatedAt, &m.IssuedMS); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetLanMachine fetches a single machine record by normalized machine_id.
func (s *Store) GetLanMachine(machineID string) (LanMachine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	machineID = normalizeMachineID(machineID)
	if machineID == "" {
		return LanMachine{}, errors.New("machine_id is required")
	}
	var m LanMachine
	err := s.db.QueryRow(`SELECT machine_id,machine_name,public_key,ip,port,state,last_seen_at,updated_at,issued_ms FROM lan_machines WHERE machine_id=?`, machineID).
		Scan(&m.MachineID, &m.MachineName, &m.PublicKey, &m.IP, &m.Port, &m.State, &m.LastSeenAt, &m.UpdatedAt, &m.IssuedMS)
	if errors.Is(err, sql.ErrNoRows) {
		return LanMachine{}, errors.New("LAN machine not found")
	}
	if err != nil {
		return LanMachine{}, err
	}
	return m, nil
}

// RevokeLanMachine marks a machine as REVOKED in lan_machines.
func (s *Store) RevokeLanMachine(machineID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	machineID = normalizeMachineID(machineID)
	if machineID == "" {
		return errors.New("machine_id is required")
	}
	res, err := s.db.Exec(`UPDATE lan_machines SET state='REVOKED', updated_at=? WHERE machine_id=?`, time.Now().Unix(), machineID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("LAN machine not found")
	}
	return nil
}

// RevokeLanMachineOrTombstone marks machineID as REVOKED in lan_machines if it
// exists, or inserts a REVOKED tombstone row so an agl1:-only revoked machine
// stays permanently blocked.
func (s *Store) RevokeLanMachineOrTombstone(machineID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	machineID = normalizeMachineID(machineID)
	if machineID == "" {
		return errors.New("machine_id is required")
	}
	now := time.Now().Unix()
	_, err := s.db.Exec(`
INSERT INTO lan_machines(machine_id,machine_name,public_key,ip,port,state,last_seen_at,updated_at,issued_ms)
VALUES(?,'',x'','',0,'REVOKED',0,?,0)
ON CONFLICT(machine_id) DO UPDATE SET state='REVOKED', updated_at=excluded.updated_at`,
		machineID, now,
	)
	return err
}

// ListLanMachineRevocations returns sorted lowercase machine_ids in REVOKED state.
func (s *Store) ListLanMachineRevocations() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT machine_id FROM lan_machines WHERE state='REVOKED' ORDER BY machine_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, normalizeMachineID(id))
	}
	return out, rows.Err()
}

// SetProjectAllowlist atomically replaces a project's machine allowlist.
// An empty slice opens the project to all active team machines.
func (s *Store) SetProjectAllowlist(project string, machineIDs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	if project == "" {
		return errors.New("project is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM projects WHERE id=?)`, project).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return errors.New("project not found")
	}
	if err := ensureProjectNotRetiredTx(tx, project); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM lan_project_allowlist WHERE project=?`, project); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(machineIDs))
	for _, rawID := range machineIDs {
		id := normalizeMachineID(rawID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if _, err := tx.Exec(`INSERT INTO lan_project_allowlist(project,machine_id) VALUES(?,?)`, project, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetProjectAllowlist returns the sorted lowercase machine_ids allowlisted for project.
func (s *Store) GetProjectAllowlist(project string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT machine_id FROM lan_project_allowlist WHERE project=? ORDER BY machine_id ASC`, strings.TrimSpace(project))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, normalizeMachineID(id))
	}
	return out, rows.Err()
}

type sqlQueryRower interface {
	QueryRow(query string, args ...any) *sql.Row
}

func canMachineAccessProjectQuery(q sqlQueryRower, project, machineID string) (bool, error) {
	project = strings.TrimSpace(project)
	machineID = normalizeMachineID(machineID)
	if project == "" || machineID == "" {
		return false, nil
	}
	var enabled, retired int
	err := q.QueryRow(`SELECT lan_enabled, lan_retired FROM projects WHERE id=?`, project).Scan(&enabled, &retired)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if enabled != 1 || retired != 0 {
		return false, nil
	}

	var peerState string
	peerErr := q.QueryRow(`SELECT state FROM lan_peers WHERE project=? AND machine_id=?`, project, machineID).Scan(&peerState)
	if peerErr != nil && !errors.Is(peerErr, sql.ErrNoRows) {
		return false, peerErr
	}
	hasPeer := peerErr == nil
	if hasPeer && peerState == "REVOKED" {
		return false, nil
	}

	var machineState string
	machineErr := q.QueryRow(`SELECT state FROM lan_machines WHERE machine_id=?`, machineID).Scan(&machineState)
	if machineErr != nil && !errors.Is(machineErr, sql.ErrNoRows) {
		return false, machineErr
	}
	if machineErr == nil && machineState == "REVOKED" {
		return false, nil
	}

	return hasPeer && peerState == "ACTIVE", nil
}

// CanMachineAccessProject evaluates whether machineID may access a LAN-shared project.
func (s *Store) CanMachineAccessProject(project, machineID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return canMachineAccessProjectQuery(s.db, project, machineID)
}

// ListDiscoverableLanProjects returns LAN-shared non-retired projects accessible to machineID.
func (s *Store) ListDiscoverableLanProjects(machineID string) ([]LanProjectSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	machineID = normalizeMachineID(machineID)
	out := make([]LanProjectSummary, 0)
	if machineID == "" {
		return out, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.Query(`SELECT id,name,lan_epoch,version,main_epoch,lan_locator FROM projects WHERE lan_enabled=1 AND lan_retired=0 ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	candidates := make([]LanProjectSummary, 0)
	for rows.Next() {
		var sum LanProjectSummary
		if err := rows.Scan(&sum.Project, &sum.Name, &sum.LanEpoch, &sum.Version, &sum.MainEpoch, &sum.Locator); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, sum)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	for _, sum := range candidates {
		ok, err := canMachineAccessProjectQuery(tx, sum.Project, machineID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if err := tx.QueryRow(`SELECT COUNT(*) FROM members m WHERE m.project=? AND m.native NOT LIKE 'retired:%' AND NOT EXISTS (SELECT 1 FROM member_exits x WHERE x.member_id=m.id AND x.state IN ('LEFT','WITHDRAWN'))`, sum.Project).Scan(&sum.MemberCount); err != nil {
			return nil, err
		}
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM lan_project_allowlist WHERE project=?)`, sum.Project).Scan(&sum.HasAllowlist); err != nil {
			return nil, err
		}
		out = append(out, sum)
	}
	return out, nil
}

// SetBackupEnabled enables or disables standby pull backups for a project.
func (s *Store) SetBackupEnabled(project string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	if project == "" {
		return errors.New("project is required")
	}
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	_, err := s.db.Exec(`
INSERT INTO lan_backups(project,enabled)
VALUES(?,?)
ON CONFLICT(project) DO UPDATE SET enabled=excluded.enabled`,
		project, enabledInt,
	)
	return err
}

func scanLanBackupState(scanner interface{ Scan(...any) error }) (LanBackupState, error) {
	var st LanBackupState
	var enabled int
	if err := scanner.Scan(&st.Project, &enabled, &st.LastSnapshotAt, &st.LastVersion, &st.LastLanEpoch, &st.SnapshotPath, &st.LastError); err != nil {
		return LanBackupState{}, err
	}
	st.Enabled = enabled != 0
	return st, nil
}

// GetBackupState returns the standby backup state for a project.
func (s *Store) GetBackupState(project string) (LanBackupState, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRow(`SELECT project,enabled,last_snapshot_at,last_version,last_lan_epoch,snapshot_path,last_error FROM lan_backups WHERE project=?`, strings.TrimSpace(project))
	st, err := scanLanBackupState(row)
	if errors.Is(err, sql.ErrNoRows) {
		return LanBackupState{}, false, nil
	}
	if err != nil {
		return LanBackupState{}, false, err
	}
	return st, true, nil
}

// ListEnabledBackups returns all projects with standby pull backup enabled.
func (s *Store) ListEnabledBackups() ([]LanBackupState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT project,enabled,last_snapshot_at,last_version,last_lan_epoch,snapshot_path,last_error FROM lan_backups WHERE enabled=1 ORDER BY project ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LanBackupState, 0)
	for rows.Next() {
		st, err := scanLanBackupState(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ListAllBackups returns all rows from lan_backups (both enabled and disabled/one-shot).
func (s *Store) ListAllBackups() ([]LanBackupState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT project,enabled,last_snapshot_at,last_version,last_lan_epoch,snapshot_path,last_error FROM lan_backups ORDER BY project ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LanBackupState, 0)
	for rows.Next() {
		st, err := scanLanBackupState(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// RecordBackupResult updates the last standby pull backup outcome for a project.
func (s *Store) RecordBackupResult(project string, version, lanEpoch, snapshotAt int64, path, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	project = strings.TrimSpace(project)
	if project == "" {
		return errors.New("project is required")
	}
	path = strings.TrimSpace(path)
	_, err := s.db.Exec(`
INSERT INTO lan_backups(project,enabled,last_snapshot_at,last_version,last_lan_epoch,snapshot_path,last_error)
VALUES(?,0,?,?,?,?,?)
ON CONFLICT(project) DO UPDATE SET
	last_snapshot_at=CASE WHEN excluded.last_snapshot_at>0 THEN excluded.last_snapshot_at ELSE lan_backups.last_snapshot_at END,
	last_version=CASE WHEN excluded.last_version>0 THEN excluded.last_version ELSE lan_backups.last_version END,
	last_lan_epoch=CASE WHEN excluded.last_lan_epoch>0 THEN excluded.last_lan_epoch ELSE lan_backups.last_lan_epoch END,
	snapshot_path=CASE WHEN excluded.snapshot_path<>'' THEN excluded.snapshot_path ELSE lan_backups.snapshot_path END,
	last_error=excluded.last_error`,
		project, snapshotAt, version, lanEpoch, path, errMsg,
	)
	return err
}
