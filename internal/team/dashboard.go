package team

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"time"
)

type DashboardProject struct {
	AGYSidecar           int64                   `json:"agy_sidecar"`
	Project              string                  `json:"project"`
	Name                 string                  `json:"name"`
	Version              int64                   `json:"version"`
	MainEpoch            int64                   `json:"main_epoch,omitempty"`
	Sent                 int64                   `json:"sent"`
	Consumed             int64                   `json:"consumed"`
	Center               int64                   `json:"center"`
	Native               int64                   `json:"native"`
	Queued               int64                   `json:"queued"`
	Unknown              int64                   `json:"unknown"`
	UnknownActive        int64                   `json:"unknown_active,omitempty"`
	UnknownHistorical    int64                   `json:"unknown_historical,omitempty"`
	Pending              int64                   `json:"pending"`
	Stalled              int64                   `json:"stalled"`
	Unconfirmed          int64                   `json:"unconfirmed"`
	AnomalyDetailLimited bool                    `json:"anomaly_detail_limited"`
	Members              []DashboardMember       `json:"members"`
	PendingEvents        int64                   `json:"pending_events"`
	Events               []MemberEvent           `json:"events,omitempty"`
	HasDepartures        bool                    `json:"has_departures"`
	LanEnabled           bool                    `json:"lan_enabled,omitempty"`
	LanEpoch             int64                   `json:"lan_epoch,omitempty"`
	LanRole              string                  `json:"lan_role,omitempty"`
	LanRetired           bool                    `json:"lan_retired,omitempty"`
	LanPeerCount         int64                   `json:"lan_peer_count,omitempty"`
	CenterMachineID      string                  `json:"center_machine_id,omitempty"`
	CenterMachineName    string                  `json:"center_machine_name,omitempty"`
	Communications       DashboardCommunications `json:"communications"`
	Tasks                []DashboardTask         `json:"tasks,omitempty"`
	TierMode             string                `json:"tier_mode,omitempty"`
	CrossGroupPolicy     string                `json:"cross_group_policy,omitempty"`
	Groups               []DashboardGroup           `json:"groups,omitempty"`
	GroupSyncNotices     []DashboardSyncNotice      `json:"group_sync_notices,omitempty"`
	PendingRotations     []DashboardPendingRotation `json:"pending_rotations,omitempty"`
}

// DashboardPendingRotation exposes metadata-only authorized session-rotate slots
// so participant machines can offer local one-click handoff using their own paths.
type DashboardPendingRotation struct {
	FromAlias       string `json:"from_alias"`
	FromPlatform    string `json:"from_platform,omitempty"`
	FromMachineName string `json:"from_machine_name,omitempty"`
	GroupID         string `json:"group_id,omitempty"`
	IsMaster        bool   `json:"is_master,omitempty"`
	AuthorizedUntil int64  `json:"authorized_until"`
	Mode            string `json:"mode,omitempty"`
}

// DashboardSyncNotice exposes the latest dashboard-initiated group sync
// notification status per member within the recent window (no message body).
type DashboardSyncNotice struct {
	MessageID  string `json:"message_id"`
	Alias      string `json:"alias"`
	State      string `json:"state"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
	AckedAt    int64  `json:"acked_at,omitempty"`
	ConsumedAt int64  `json:"consumed_at,omitempty"`
}

// DashboardGroup exposes read-only tier-2 group summary metadata and counts.
type DashboardGroup struct {
	GroupID            string `json:"group_id"`
	Name               string `json:"name"`
	Kind               string `json:"kind,omitempty"`
	Scope              string `json:"scope,omitempty"`
	LeadAlias          string `json:"lead_alias,omitempty"`
	LeadEpoch          int64  `json:"lead_epoch"`
	Version            int64  `json:"version"`
	MemberCount        int64  `json:"member_count"`
	PendingVerifyCount int64  `json:"pending_verify_count,omitempty"`
	OnlineCount        int64  `json:"online_count"`
	UnsettledMailCount int64  `json:"unsettled_mail_count"`
	UnknownMailCount   int64  `json:"unknown_mail_count"`
	ActiveTaskCount    int64  `json:"active_task_count,omitempty"`
}

// DashboardTask exposes read-only task ledger metadata without internal member
// or native session IDs.
type DashboardTask struct {
	TaskID           string   `json:"task_id"`
	GroupID          string   `json:"group_id,omitempty"`
	Title            string   `json:"title"`
	State            string   `json:"state"`
	Ready            bool     `json:"ready,omitempty"`
	WaitingDeps      []string `json:"waiting_deps,omitempty"`
	OwnerAlias       string   `json:"owner_alias,omitempty"`
	OwnerDeparted    bool     `json:"owner_departed,omitempty"`
	ReviewerAlias    string   `json:"reviewer_alias,omitempty"`
	ReviewerDeparted bool     `json:"reviewer_departed,omitempty"`
	Deps             []string `json:"deps,omitempty"`
	SpecRef          string   `json:"spec_ref,omitempty"`
	Summary          string   `json:"summary,omitempty"`
	Version          int64    `json:"version"`
	UpdatedByAlias   string   `json:"updated_by_alias,omitempty"`
	CreatedAt        int64    `json:"created_at"`
	UpdatedAt        int64    `json:"updated_at"`
}

// DashboardCommunications contains aggregate delivery evidence for the last 24 hours.
type DashboardCommunications struct {
	Available              bool                 `json:"available"`
	DuplicateAcksAvailable bool                 `json:"duplicate_acks_available"`
	Sent                   int64                `json:"sent"`
	DuplicateAcks          int64                `json:"duplicate_acks"`
	Directions             []DashboardDirection `json:"directions"`
}

type DashboardDirection struct {
	Key                     string                    `json:"key"`
	From                    string                    `json:"from"`
	To                      string                    `json:"to"`
	Sent                    int64                     `json:"sent"`
	MatureAckSamples        int64                     `json:"mature_ack_samples"`
	TimelyAcks              int64                     `json:"timely_acks"`
	TimelyAckRate           float64                   `json:"timely_ack_rate"`
	DuplicateAcks           int64                     `json:"duplicate_acks"`
	Unknown                 int64                     `json:"unknown"`
	UnknownRate             float64                   `json:"unknown_rate"`
	OpenUnknown             int64                     `json:"open_unknown"`
	Recovered               int64                     `json:"recovered"`
	ResultRetried           int64                     `json:"result_retried"`
	ClaimWaitMs             DashboardAverage          `json:"claim_wait_ms"`
	CallMs                  DashboardAverage          `json:"call_ms"`
	CreatedToAckSeconds     DashboardAverage          `json:"created_to_ack_seconds"`
	UnknownToConfirmSeconds DashboardAverage          `json:"unknown_to_confirm_seconds"`
	Methods                 []DashboardDeliveryMethod `json:"methods"`
	claimWaitTotal          float64
	callTotal               float64
	createdToAckTotal       float64
	unknownToConfirmTotal   float64
}

type DashboardDeliveryMethod struct {
	Method                  string           `json:"method"`
	Sent                    int64            `json:"sent"`
	MatureAckSamples        int64            `json:"mature_ack_samples"`
	TimelyAcks              int64            `json:"timely_acks"`
	TimelyAckRate           float64          `json:"timely_ack_rate"`
	DuplicateAcks           int64            `json:"duplicate_acks"`
	Unknown                 int64            `json:"unknown"`
	UnknownRate             float64          `json:"unknown_rate"`
	OpenUnknown             int64            `json:"open_unknown"`
	Recovered               int64            `json:"recovered"`
	ResultRetried           int64            `json:"result_retried"`
	ClaimWaitMs             DashboardAverage `json:"claim_wait_ms"`
	CallMs                  DashboardAverage `json:"call_ms"`
	CreatedToAckSeconds     DashboardAverage `json:"created_to_ack_seconds"`
	UnknownToConfirmSeconds DashboardAverage `json:"unknown_to_confirm_seconds"`
}

type DashboardAverage struct {
	Mean    float64 `json:"mean"`
	Samples int64   `json:"samples"`
}

var dashboardDirections = []DashboardDirection{
	{Key: "codex_to_codex", From: "codex", To: "codex"},
	{Key: "claude_to_claude", From: "claude", To: "claude"},
	{Key: "codex_to_claude", From: "codex", To: "claude"},
	{Key: "claude_to_codex", From: "claude", To: "codex"},
}

func sqlStringList(items []string) string {
	quoted := make([]string, len(items))
	for i, item := range items {
		quoted[i] = "'" + strings.ReplaceAll(item, "'", "''") + "'"
	}
	return strings.Join(quoted, ",")
}

func buildDashboardCommunicationsSQL(duplicateExpression string) string {
	platforms := sqlStringList(RegisteredPlatformIDs())
	methods := sqlStringList(AllAllowedDeliveryMethods())
	q := strings.ReplaceAll(dashboardCommunicationsSQL, "{{duplicate_acks}}", duplicateExpression)
	q = strings.ReplaceAll(q, "{{platforms}}", platforms)
	q = strings.ReplaceAll(q, "{{delivery_methods}}", methods)
	return q
}

const dashboardCommunicationsSQL = `
SELECT a.platform,b.platform,CASE WHEN x.delivery_method IN ({{delivery_methods}}) THEN x.delivery_method ELSE 'unknown' END,
       COUNT(*),
       SUM(CASE WHEN x.unknown_at>0 OR x.state='UNKNOWN' THEN 1 ELSE 0 END),
       SUM(CASE WHEN x.state='UNKNOWN' AND x.consumed_at=0 THEN 1 ELSE 0 END),
       SUM(CASE WHEN x.state<>'CLOSED_UNKNOWN' AND x.unknown_at>0 AND
           ((x.acked_at>=x.unknown_at AND x.acked_at>0) OR (x.consumed_at>=x.unknown_at AND x.consumed_at>0)) THEN 1 ELSE 0 END),
       SUM(CASE WHEN x.result_retried>0 THEN 1 ELSE 0 END),
       AVG(CASE WHEN x.route IN ('center','agy_sidecar') AND x.claimed_at>=x.created_at AND x.claimed_at>0 THEN (x.claimed_at-x.created_at)*1000.0 END),
       SUM(CASE WHEN x.route IN ('center','agy_sidecar') AND x.claimed_at>=x.created_at AND x.claimed_at>0 THEN 1 ELSE 0 END),
       AVG(CASE WHEN x.call_ms>=0 THEN x.call_ms END),
       SUM(CASE WHEN x.call_ms>=0 THEN 1 ELSE 0 END),
       AVG(CASE WHEN x.acked_at>=x.created_at AND x.acked_at>0 THEN (x.acked_at-x.created_at)*1.0 END),
       SUM(CASE WHEN x.acked_at>=x.created_at AND x.acked_at>0 THEN 1 ELSE 0 END),
       AVG(CASE WHEN x.state<>'CLOSED_UNKNOWN' AND x.unknown_at>0 AND
           (CASE WHEN x.acked_at>=x.unknown_at AND x.acked_at>0 THEN x.acked_at
                 WHEN x.consumed_at>=x.unknown_at AND x.consumed_at>0 THEN x.consumed_at END) IS NOT NULL
           THEN (CASE WHEN x.acked_at>=x.unknown_at AND x.acked_at>0 THEN x.acked_at ELSE x.consumed_at END)-x.unknown_at END),
       SUM(CASE WHEN x.state<>'CLOSED_UNKNOWN' AND x.unknown_at>0 AND
           (CASE WHEN x.acked_at>=x.unknown_at AND x.acked_at>0 THEN x.acked_at
                 WHEN x.consumed_at>=x.unknown_at AND x.consumed_at>0 THEN x.consumed_at END) IS NOT NULL THEN 1 ELSE 0 END)
       ,SUM(CASE WHEN x.created_at<=? THEN 1 ELSE 0 END)
       ,SUM(CASE WHEN x.created_at<=? AND x.acked_at>=x.created_at AND x.acked_at<=x.created_at+300 AND x.acked_at>0 THEN 1 ELSE 0 END)
       ,SUM({{duplicate_acks}})
FROM mail_messages x INDEXED BY mail_project_created
JOIN members a ON a.id=x.sender_id AND a.project=x.project
JOIN members b ON b.id=x.target_id AND b.project=x.project
WHERE x.project=? AND x.created_at>=? AND x.created_at<=?
  AND a.platform IN ({{platforms}}) AND b.platform IN ({{platforms}})
GROUP BY a.platform,b.platform,CASE WHEN x.delivery_method IN ({{delivery_methods}}) THEN x.delivery_method ELSE 'unknown' END`

// AGYObservationFile matches the private observer record without publishing a native ID.
func AGYObservationFile(project, conversation string) string {
	digest := sha256.Sum256([]byte(strings.ToLower(project) + "\x00" + strings.ToLower(conversation)))
	return hex.EncodeToString(digest[:]) + ".json"
}

type DashboardMember struct {
	AGYObservationFile               string           `json:"-"`
	ID                               string           `json:"-"`
	Alias                            string           `json:"alias"`
	Platform                         string           `json:"platform"`
	MachineID                        string           `json:"machine_id,omitempty"`
	MachineName                      string           `json:"machine_name,omitempty"`
	SessionName                      string           `json:"session_name,omitempty"`
	NameSource                       string           `json:"name_source,omitempty"`
	Role                             string           `json:"role"`
	RoleSource                       string           `json:"role_source"`
	RoleUpdatedAt                    int64            `json:"role_updated_at"`
	RoleReminder                     bool             `json:"role_reminder"`
	State                            string           `json:"state"`
	Main                             bool             `json:"main"`
	TaskTracker                      bool             `json:"task_tracker,omitempty"`
	Handoff                          bool             `json:"handoff,omitempty"`
	GroupID                          string           `json:"group_id,omitempty"`
	GroupLead                        bool             `json:"group_lead,omitempty"`
	LeadEpoch                        int64            `json:"lead_epoch,omitempty"`
	HandoffBriefUpdatedAt            int64            `json:"handoff_brief_updated_at,omitempty"`
	Sent                             int64            `json:"sent"`
	Consumed                         int64            `json:"consumed"`
	Center                           int64            `json:"center"`
	Native                           int64            `json:"native"`
	Pending                          int64            `json:"pending"`
	OutgoingUnsettled                int64            `json:"outgoing_unsettled"`
	TransferBlocked                  int64            `json:"transfer_blocked"`
	Unknown                          int64            `json:"unknown"`
	Queued                           int64            `json:"queued"`
	Stalled                          int64            `json:"stalled"`
	Unconfirmed                      int64            `json:"unconfirmed"`
	AwaitingConsumption              int64            `json:"awaiting_consumption"`
	OldestAwaitingConsumptionSeconds *int64           `json:"oldest_awaiting_consumption_seconds"`
	OldestAwaitingConsumptionUnknown bool             `json:"oldest_awaiting_consumption_unknown"`
	OldestUnackedSeconds             *int64           `json:"oldest_unacked_seconds"`
	RecentAckTimeouts                int64            `json:"recent_ack_timeouts,omitempty"`
	Anomalies                        []AnomalySummary `json:"anomalies"`
	LastActivity                     int64            `json:"last_activity"`
	SessionStatus                    string           `json:"session_status"`
	LastContact                      int64            `json:"last_contact"`
	LastChannel                      int64            `json:"last_channel"`
	ChannelSuspect                   bool             `json:"channel_suspect,omitempty"`
	ChannelSuspectCount              int64            `json:"channel_suspect_count,omitempty"`
	ChannelVersion                   string           `json:"channel_version,omitempty"`
	nameTarget                       DashboardNameTarget
	hasNameTarget                    bool
}

const dashboardProjectActiveSQL = `
SELECT
  COALESCE(SUM(CASE WHEN state='QUEUED' AND route IN ('center','agy_sidecar') THEN 1 ELSE 0 END),0),
  COALESCE(SUM(CASE WHEN state='UNKNOWN' THEN 1 ELSE 0 END),0),
  COUNT(*),
  COALESCE(SUM(CASE WHEN state='QUEUED' AND route='center' AND created_at<? THEN 1 ELSE 0 END),0),
  COALESCE(SUM(CASE WHEN state IN ('CLAIMED','ATTEMPTED') AND claim_until>0 AND claim_until<=? THEN 1 ELSE 0 END),0)
FROM mail_messages INDEXED BY mail_status_active
WHERE project=? AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED'`

const dashboardMemberActiveSQL = `
SELECT target_id,
       COUNT(*) pending,
       SUM(CASE WHEN state='UNKNOWN' THEN 1 ELSE 0 END) unknown,
       SUM(CASE WHEN state='QUEUED' AND route IN ('center','agy_sidecar') THEN 1 ELSE 0 END) queued,
       SUM(CASE WHEN state='QUEUED' AND route='center' AND created_at<? THEN 1 ELSE 0 END) stalled,
       SUM(CASE WHEN state IN ('CLAIMED','ATTEMPTED') AND claim_until>0 AND claim_until<=? THEN 1 ELSE 0 END) unconfirmed,
       SUM(CASE WHEN state='ACKED' THEN 1 ELSE 0 END) awaiting_consumption,
       MIN(CASE WHEN state='ACKED' AND acked_at>0 THEN acked_at END) oldest_awaiting_ack,
       SUM(CASE WHEN state='ACKED' AND acked_at<=0 THEN 1 ELSE 0 END) awaiting_age_unknown,
       MIN(CASE WHEN state IN ('CLAIMED','ATTEMPTED') THEN created_at END) oldest_unacked_created_at,
       COALESCE(SUM({{recent_ack_timeouts}}),0) recent_ack_timeouts
FROM mail_messages INDEXED BY mail_status_active
WHERE project=? AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED'
GROUP BY target_id`

// Older databases can still be read without acked_at. They retain exact
// waiting counts, while the age of every ACKED row is explicitly unknown.
const dashboardMemberActiveLegacySQL = `
SELECT target_id,
       COUNT(*) pending,
       SUM(CASE WHEN state='UNKNOWN' THEN 1 ELSE 0 END) unknown,
       SUM(CASE WHEN state='QUEUED' AND route IN ('center','agy_sidecar') THEN 1 ELSE 0 END) queued,
       SUM(CASE WHEN state='QUEUED' AND route='center' AND created_at<? THEN 1 ELSE 0 END) stalled,
       SUM(CASE WHEN state IN ('CLAIMED','ATTEMPTED') AND claim_until>0 AND claim_until<=? THEN 1 ELSE 0 END) unconfirmed,
       SUM(CASE WHEN state='ACKED' THEN 1 ELSE 0 END) awaiting_consumption,
       NULL oldest_awaiting_ack,
       SUM(CASE WHEN state='ACKED' THEN 1 ELSE 0 END) awaiting_age_unknown,
       MIN(CASE WHEN state IN ('CLAIMED','ATTEMPTED') THEN created_at END) oldest_unacked_created_at,
       COALESCE(SUM({{recent_ack_timeouts}}),0) recent_ack_timeouts
FROM mail_messages INDEXED BY mail_status_active
WHERE project=? AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED'
GROUP BY target_id`

const dashboardMemberTransferSQL = `
WITH active_mail AS (
  SELECT sender_id,target_id,state,claim_until FROM mail_messages INDEXED BY mail_status_active
  WHERE project=? AND consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED'
)
SELECT member_id,
       SUM(CASE WHEN outgoing=1 THEN 1 ELSE 0 END),
       SUM(CASE WHEN state IN ('CLAIMED','ATTEMPTED') AND claim_until>? THEN 1 ELSE 0 END)
FROM (
  SELECT sender_id member_id,state,claim_until,1 outgoing FROM active_mail
  UNION ALL
  SELECT target_id,state,claim_until,0 FROM active_mail
) GROUP BY member_id`

const dashboardActivitySQL = `
SELECT project,member_id,MAX(activity_at) last_activity FROM (
  SELECT project,sender_id member_id,created_at activity_at
  FROM mail_messages INDEXED BY mail_status_active
  WHERE consumed_at=0 AND state<>'CLOSED_UNKNOWN' AND state<>'CONSUMED' AND created_at BETWEEN ? AND ?
  UNION ALL
  SELECT project,sender_id,created_at
  FROM mail_messages INDEXED BY mail_expiry
  WHERE expires_at>0 AND expires_at BETWEEN ? AND ? AND created_at BETWEEN ? AND ?
  UNION ALL
  SELECT project,target_id,updated_at
  FROM mail_messages INDEXED BY mail_status_active
  WHERE consumed_at=0 AND state='ACKED' AND state<>'CLOSED_UNKNOWN' AND updated_at BETWEEN ? AND ?
  UNION ALL
  SELECT project,target_id,updated_at
  FROM mail_messages INDEXED BY mail_expiry
  WHERE expires_at>0 AND expires_at BETWEEN ? AND ? AND consumed_at>0 AND updated_at BETWEEN ? AND ?
) GROUP BY project,member_id`

// ReadDashboard reads aggregate counters and member labels only. LastActivity
// is limited to evidence retained within the last two hours; incoming delivery
// alone does not count as member activity.
func ReadDashboard(ctx context.Context, path string) ([]DashboardProject, error) {
	return ReadDashboardWithNames(ctx, path, nil)
}

type DashboardNameTarget struct {
	Platform string
	Native   string
	Peer     string
	Project  string
	MemberID string
	Role     string
}

type DashboardSessionName struct {
	Name   string
	Source string
}

// ReadDashboardWithNames resolves display-only session names from the READY
// identities included in the dashboard snapshot.
func ReadDashboardWithNames(ctx context.Context, path string, resolve func([]DashboardNameTarget) map[DashboardNameTarget]DashboardSessionName) ([]DashboardProject, error) {
	if path == "" {
		return nil, errors.New("team database path is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dsn, err := healthReadOnlyDSN(path)
	if err != nil {
		return nil, err
	}
	// Keep driver calls non-cancellable to avoid modernc.org/sqlite v1.34.5
	// leaking prepared statements (and zombie WAL readers) on ctx expiry.
	bg := context.Background()
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	if _, err := conn.ExecContext(bg, `PRAGMA query_only=ON`); err != nil {
		return nil, err
	}
	exitSource, err := memberExitSource(ctx, conn)
	if err != nil {
		return nil, err
	}
	roleUpdatedAt, err := memberRoleUpdatedAtColumn(ctx, conn)
	if err != nil {
		return nil, err
	}
	mailCols, err := dashboardMailColumns(ctx, conn)
	if err != nil {
		return nil, err
	}
	ackedAtAvailable := mailCols["acked_at"]
	duplicateAcksAvailable := mailCols["duplicate_acks"]
	ackTimeoutColsAvailable := mailCols["unknown_reason"] && mailCols["unknown_at"]
	communicationsAvailable, err := dashboardHasCommunicationsIndex(ctx, conn, mailCols)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Directory version, event badges and recipient counts must be one snapshot.
	db, err := conn.BeginTx(bg, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer db.Rollback()
	unknownAt, err := anomalyUnknownAtExpression(ctx, db)
	if err != nil {
		return nil, err
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var hasSidecar bool
	if err := db.QueryRowContext(bg, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('mail_stats') WHERE name='agy_sidecar')").Scan(&hasSidecar); err != nil {
		return nil, err
	}
	sidecar := "0"
	if hasSidecar {
		sidecar = "COALESCE(s.agy_sidecar,0)"
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var hasTasksTable, hasTaskGroupID bool
	if err := db.QueryRowContext(bg, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='tasks')`).Scan(&hasTasksTable); err != nil {
		return nil, err
	}
	if hasTasksTable {
		_ = db.QueryRowContext(bg, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('tasks') WHERE name='group_id')`).Scan(&hasTaskGroupID)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var hasLanPeersTable, hasLanMachinesTable, hasLanTeamConfigTable, hasLanLocalProfileTable bool
	if err := db.QueryRowContext(bg, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='lan_peers')`).Scan(&hasLanPeersTable); err != nil {
		return nil, err
	}
	_ = db.QueryRowContext(bg, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='lan_machines')`).Scan(&hasLanMachinesTable)
	_ = db.QueryRowContext(bg, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='lan_team_config')`).Scan(&hasLanTeamConfigTable)
	_ = db.QueryRowContext(bg, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='lan_local_profile')`).Scan(&hasLanLocalProfileTable)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	localMachineName := ""
	if hasLanLocalProfileTable {
		var nm string
		if err := db.QueryRowContext(bg, `SELECT machine_name FROM lan_local_profile WHERE id=1`).Scan(&nm); err == nil {
			localMachineName = normalizeMachineName(nm)
		}
	}
	if localMachineName == "" && hasLanTeamConfigTable {
		var nm string
		if err := db.QueryRowContext(bg, `SELECT machine_name FROM lan_team_config WHERE id=1`).Scan(&nm); err == nil {
			localMachineName = normalizeMachineName(nm)
		}
	}
	if localMachineName == "" {
		if host, err := os.Hostname(); err == nil {
			localMachineName = normalizeMachineName(host)
		}
	}
	machineNames := make(map[string]string)
	if hasLanMachinesTable {
		if mRows, err := db.QueryContext(bg, `SELECT machine_id,machine_name FROM lan_machines WHERE machine_name<>''`); err == nil {
			for mRows.Next() {
				var mid, mname string
				if sErr := mRows.Scan(&mid, &mname); sErr == nil {
					if normID := normalizeMachineID(mid); normID != "" {
						if normName := normalizeMachineName(mname); normName != "" {
							machineNames[normID] = normName
						}
					}
				}
			}
			_ = mRows.Close()
		}
	}
	peerNames := make(map[string]map[string]string)
	if hasLanPeersTable {
		if pRows, err := db.QueryContext(bg, `SELECT project,machine_id,machine_name FROM lan_peers WHERE machine_name<>''`); err == nil {
			for pRows.Next() {
				var projID, mid, mname string
				if sErr := pRows.Scan(&projID, &mid, &mname); sErr == nil {
					normID := normalizeMachineID(mid)
					normName := normalizeMachineName(mname)
					if normID != "" && normName != "" {
						if peerNames[projID] == nil {
							peerNames[projID] = make(map[string]string)
						}
						peerNames[projID][normID] = normName
					}
				}
			}
			_ = pRows.Close()
		}
	}
	memberCols, err := dashboardTableColumnsTx(ctx, db, "members")
	if err != nil {
		return nil, err
	}
	hasTaskTracker := memberCols["task_tracker"]
	hasMemberMachineID := memberCols["machine_id"]
	hasMemberMachineName := memberCols["machine_name"]
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	projectCols, err := dashboardTableColumnsTx(ctx, db, "projects")
	if err != nil {
		return nil, err
	}
	mainEpochCol := "0"
	if projectCols["main_epoch"] {
		mainEpochCol = "p.main_epoch"
	}
	lanEnabledCol := "0"
	if projectCols["lan_enabled"] {
		lanEnabledCol = "p.lan_enabled"
	}
	lanEpochCol := "0"
	if projectCols["lan_epoch"] {
		lanEpochCol = "p.lan_epoch"
	}
	lanRetiredCol := "0"
	if projectCols["lan_retired"] {
		lanRetiredCol = "p.lan_retired"
	}
	var hasTierMode, hasCrossGroupPolicy, hasMemberGroupID, hasGroupsTable, hasBriefsTable, hasTakeoverGrantsTable, hasGrantMode bool
	_ = db.QueryRowContext(bg, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('projects') WHERE name='tier_mode')").Scan(&hasTierMode)
	_ = db.QueryRowContext(bg, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('projects') WHERE name='cross_group_policy')").Scan(&hasCrossGroupPolicy)
	_ = db.QueryRowContext(bg, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('members') WHERE name='group_id')").Scan(&hasMemberGroupID)
	_ = db.QueryRowContext(bg, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='groups')").Scan(&hasGroupsTable)
	_ = db.QueryRowContext(bg, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='session_handoff_briefs')").Scan(&hasBriefsTable)
	_ = db.QueryRowContext(bg, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='session_takeover_grants')").Scan(&hasTakeoverGrantsTable)
	if hasTakeoverGrantsTable {
		_ = db.QueryRowContext(bg, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('session_takeover_grants') WHERE name='mode')").Scan(&hasGrantMode)
	}
	tierModeCol := "'flat'"
	if hasTierMode {
		tierModeCol = "p.tier_mode"
	}
	crossPolicyCol := "'via_lead'"
	if hasCrossGroupPolicy {
		crossPolicyCol = "p.cross_group_policy"
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(bg, `
SELECT p.id,p.name,p.version,`+mainEpochCol+`,`+lanEnabledCol+`,`+lanEpochCol+`,`+lanRetiredCol+`,`+tierModeCol+`,`+crossPolicyCol+`,
       COALESCE(s.sent,0),COALESCE(s.consumed,0),COALESCE(s.center,0),COALESCE(s.native,0),`+sidecar+`,p.main_id
FROM projects p LEFT JOIN mail_stats s ON s.project=p.id
ORDER BY p.id`)
	if err != nil {
		return nil, err
	}
	projects := make([]DashboardProject, 0)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		var p DashboardProject
		var mainID string
		var lanEnabled, lanRetired int
		if err := rows.Scan(&p.Project, &p.Name, &p.Version, &p.MainEpoch, &lanEnabled, &p.LanEpoch, &lanRetired, &p.TierMode, &p.CrossGroupPolicy, &p.Sent, &p.Consumed, &p.Center, &p.Native, &p.AGYSidecar, &mainID); err != nil {
			rows.Close()
			return nil, err
		}
		p.LanEnabled = lanEnabled != 0
		p.LanRetired = lanRetired != 0
		if p.LanEnabled || p.LanRetired {
			p.LanRole = "center"
		} else {
			p.LanRole = "local"
		}
		if p.TierMode == "" {
			p.TierMode = "flat"
		}
		if p.CrossGroupPolicy == "" {
			p.CrossGroupPolicy = "via_lead"
		}
		p.Members = make([]DashboardMember, 0)
		projects = append(projects, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	cutoff := now - int64((2 * time.Hour).Seconds())
	receiptMin := cutoff + int64(mailRequestTTL.Seconds()) + 300
	receiptMax := now + int64(mailRequestTTL.Seconds()) + 300
	activity, err := dashboardActivity(ctx, db, cutoff, now, receiptMin, receiptMax)
	if err != nil {
		return nil, err
	}
	var targets []DashboardNameTarget
	var targetList *[]DashboardNameTarget
	if resolve != nil {
		targets = make([]DashboardNameTarget, 0)
		targetList = &targets
	}
	for i := range projects {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := &projects[i]
		p.Communications = DashboardCommunications{Available: communicationsAvailable, DuplicateAcksAvailable: duplicateAcksAvailable, Directions: emptyDashboardDirections()}
		if communicationsAvailable {
			if err := dashboardCommunications(ctx, db, p, now-int64((24*time.Hour).Seconds()), now, duplicateAcksAvailable); err != nil {
				return nil, err
			}
		}
		projectActiveSQL := dashboardProjectActiveSQL
		if exitSource == "member_exits" {
			projectActiveSQL += departedTargetExclusionSQL
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := db.QueryRowContext(bg, projectActiveSQL, now-120, now, p.Project).Scan(
			&p.Queued, &p.Unknown, &p.Pending, &p.Stalled, &p.Unconfirmed,
		); err != nil {
			return nil, err
		}
		anomalySummaries, err := readAnomalySummaries(ctx, db, p.Project, now, false, unknownAt, exitSource)
		if err != nil {
			return nil, err
		}
		anomaliesByMember := make(map[string][]AnomalySummary)
		var anomalyCount int64
		for _, item := range anomalySummaries {
			anomaliesByMember[item.memberID] = append(anomaliesByMember[item.memberID], item)
			anomalyCount += item.Recent + item.Historical + item.Undated
			if item.Stage == "UNKNOWN" {
				p.UnknownActive += item.Recent + item.Undated
				p.UnknownHistorical += item.Historical
			}
		}
		p.AnomalyDetailLimited = anomalyCount > 256
		if hasLanPeersTable {
			if err := db.QueryRowContext(bg, `SELECT COUNT(*) FROM lan_peers WHERE project=? AND state='ACTIVE'`, p.Project).Scan(&p.LanPeerCount); err != nil {
				return nil, err
			}
		}
		members, err := dashboardMembersWithOptions(ctx, db, p.Project, exitSource, roleUpdatedAt, now-120, now, activity, targetList, ackedAtAvailable, ackTimeoutColsAvailable, hasTaskTracker, hasMemberGroupID, hasMemberMachineID, hasMemberMachineName, anomaliesByMember)
		if err != nil {
			return nil, err
		}
		p.Members = members
		p.CenterMachineName = localMachineName
		for mi := range p.Members {
			if p.Members[mi].MachineID == "" {
				// Keep MachineID empty for local/center members so host-side
				// dashboard controls continue running local process probes.
				p.Members[mi].MachineName = localMachineName
				continue
			}
			normID := normalizeMachineID(p.Members[mi].MachineID)
			if nm := machineNames[normID]; nm != "" {
				p.Members[mi].MachineName = nm
			} else if pm := peerNames[p.Project]; pm != nil && pm[normID] != "" {
				p.Members[mi].MachineName = pm[normID]
			}
		}
		if hasBriefsTable && len(p.Members) > 0 {
			bRows, bErr := db.QueryContext(bg, `SELECT member_id,updated_at FROM session_handoff_briefs WHERE project=?`, p.Project)
			if bErr == nil {
				briefByMember := map[string]int64{}
				for bRows.Next() {
					var mid string
					var uat int64
					if sErr := bRows.Scan(&mid, &uat); sErr == nil {
						briefByMember[mid] = uat
					}
				}
				bRows.Close()
				for i := range p.Members {
					if uat := briefByMember[p.Members[i].ID]; uat > 0 {
						p.Members[i].HandoffBriefUpdatedAt = uat
					}
				}
			}
		}
		if hasGroupsTable {
			groups, err := dashboardGroups(ctx, db, p.Project, p.Members)
			if err != nil {
				return nil, err
			}
			if len(groups) > 0 {
				p.Groups = groups
			}
		}
		if notices, nErr := dashboardSyncNotices(ctx, db, p.Project, now-3600); nErr == nil && len(notices) > 0 {
			p.GroupSyncNotices = notices
		}
		if hasTakeoverGrantsTable && hasGrantMode {
			gRows, gErr := db.QueryContext(bg, `
SELECT m.alias, m.platform, COALESCE(m.machine_id,''), COALESCE(m.machine_name,''), COALESCE(m.group_id,''), (m.id=pr.main_id), g.authorized_until, g.mode
FROM session_takeover_grants g
JOIN members m ON m.id=g.from_member_id AND m.project=g.project
JOIN projects pr ON pr.id=g.project
WHERE g.project=? AND g.mode='rotate' AND g.authorized_until>=? AND m.native NOT LIKE 'retired:%'
ORDER BY g.authorized_until ASC`, p.Project, now)
			if gErr == nil {
				for gRows.Next() {
					var pr DashboardPendingRotation
					var mid, mname string
					var isMain bool
					if sErr := gRows.Scan(&pr.FromAlias, &pr.FromPlatform, &mid, &mname, &pr.GroupID, &isMain, &pr.AuthorizedUntil, &pr.Mode); sErr == nil {
						pr.IsMaster = isMain
						if mid == "" {
							pr.FromMachineName = localMachineName
						} else {
							normID := normalizeMachineID(mid)
							if nm := machineNames[normID]; nm != "" {
								pr.FromMachineName = nm
							} else if pm := peerNames[p.Project]; pm != nil && pm[normID] != "" {
								pr.FromMachineName = pm[normID]
							} else {
								pr.FromMachineName = mname
							}
						}
						p.PendingRotations = append(p.PendingRotations, pr)
					}
				}
				_ = gRows.Close()
			}
		}
		if hasTasksTable {
			tasks, err := dashboardTasks(ctx, db, p.Project, exitSource, hasTaskGroupID)
			if err != nil {
				return nil, err
			}
			if len(tasks) > 0 {
				p.Tasks = tasks
				if len(p.Groups) > 0 {
					activeByGroup := make(map[string]int64, len(p.Groups))
					for _, t := range tasks {
						if t.GroupID != "" && t.State != "DONE" && t.State != "CANCELLED" {
							activeByGroup[t.GroupID]++
						}
					}
					for gi := range p.Groups {
						p.Groups[gi].ActiveTaskCount = activeByGroup[p.Groups[gi].GroupID]
					}
				}
			}
		}
		if exitSource == "member_exits" {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := db.QueryRowContext(bg, `SELECT EXISTS(SELECT 1 FROM member_exits WHERE project=? AND state IN ('LEFT','WITHDRAWN'))`, p.Project).Scan(&p.HasDepartures); err != nil {
				return nil, err
			}
			if err := dashboardEvents(ctx, db, p); err != nil {
				return nil, err
			}
		}
	}
	if err := db.Commit(); err != nil {
		return nil, err
	}
	if resolve != nil {
		names := resolve(targets)
		for i := range projects {
			for j := range projects[i].Members {
				m := &projects[i].Members[j]
				if m.hasNameTarget {
					name := names[m.nameTarget]
					m.SessionName, m.NameSource = name.Name, name.Source
				}
				m.nameTarget, m.hasNameTarget = DashboardNameTarget{}, false
			}
		}
	}
	return projects, nil
}

func dashboardTableColumnsTx(ctx context.Context, db *sql.Tx, table string) (map[string]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	columns := map[string]bool{}
	rows, err := db.QueryContext(context.Background(), `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var cid, notnull, pk int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notnull, &defaultValue, &pk); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return columns, nil
}

func dashboardMailColumns(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	columns := map[string]bool{}
	rows, err := db.QueryContext(context.Background(), `PRAGMA table_info(mail_messages)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var cid, notnull, pk int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notnull, &defaultValue, &pk); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return columns, nil
}

func dashboardHasCommunicationsIndex(ctx context.Context, db *sql.DB, columns map[string]bool) (bool, error) {
	for _, name := range []string{"delivery_method", "claimed_at", "call_ms", "result_retried", "unknown_at", "acked_at"} {
		if !columns[name] {
			return false, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	indexes, err := db.QueryContext(context.Background(), `PRAGMA index_list(mail_messages)`)
	if err != nil {
		return false, err
	}
	defer indexes.Close()
	for indexes.Next() {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		var seq, unique, partial int
		var name, origin string
		if err := indexes.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			return false, err
		}
		if name == "mail_project_created" {
			return true, nil
		}
	}
	return false, indexes.Err()
}

func emptyDashboardDirections() []DashboardDirection {
	out := make([]DashboardDirection, len(dashboardDirections))
	for i, direction := range dashboardDirections {
		out[i] = direction
		out[i].Methods = []DashboardDeliveryMethod{}
	}
	return out
}

func dashboardCommunications(ctx context.Context, db *sql.Tx, p *DashboardProject, cutoff, now int64, duplicateAcksAvailable bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	duplicateExpression := "0"
	if duplicateAcksAvailable {
		duplicateExpression = "CASE WHEN x.duplicate_acks>0 THEN x.duplicate_acks ELSE 0 END"
	}
	query := buildDashboardCommunicationsSQL(duplicateExpression)
	rows, err := db.QueryContext(context.Background(), query, now-300, now-300, p.Project, cutoff, now)
	if err != nil {
		return err
	}
	defer rows.Close()
	index := make(map[string]int, len(p.Communications.Directions))
	for i := range p.Communications.Directions {
		index[p.Communications.Directions[i].From+"/"+p.Communications.Directions[i].To] = i
	}
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var from, to, method string
		var m DashboardDeliveryMethod
		var claimMean, callMean, ackMean, confirmMean sql.NullFloat64
		if err := rows.Scan(&from, &to, &method, &m.Sent, &m.Unknown, &m.OpenUnknown, &m.Recovered, &m.ResultRetried,
			&claimMean, &m.ClaimWaitMs.Samples, &callMean, &m.CallMs.Samples, &ackMean, &m.CreatedToAckSeconds.Samples,
			&confirmMean, &m.UnknownToConfirmSeconds.Samples, &m.MatureAckSamples, &m.TimelyAcks, &m.DuplicateAcks); err != nil {
			return err
		}
		direction, ok := index[from+"/"+to]
		if !ok {
			if !IsKnownPlatform(from) || !IsKnownPlatform(to) {
				continue
			}
			direction = len(p.Communications.Directions)
			index[from+"/"+to] = direction
			p.Communications.Directions = append(p.Communications.Directions, DashboardDirection{Key: from + "_to_" + to, From: from, To: to})
		}
		m.Method = method
		if m.MatureAckSamples > 0 {
			m.TimelyAckRate = float64(m.TimelyAcks) / float64(m.MatureAckSamples)
		}
		if m.Sent > 0 {
			m.UnknownRate = float64(m.Unknown) / float64(m.Sent)
		}
		if claimMean.Valid {
			m.ClaimWaitMs.Mean = claimMean.Float64
		}
		if callMean.Valid {
			m.CallMs.Mean = callMean.Float64
		}
		if ackMean.Valid {
			m.CreatedToAckSeconds.Mean = ackMean.Float64
		}
		if confirmMean.Valid {
			m.UnknownToConfirmSeconds.Mean = confirmMean.Float64
		}
		p.Communications.Directions[direction].Methods = append(p.Communications.Directions[direction].Methods, m)
		d := &p.Communications.Directions[direction]
		d.Sent += m.Sent
		d.MatureAckSamples += m.MatureAckSamples
		d.TimelyAcks += m.TimelyAcks
		d.DuplicateAcks += m.DuplicateAcks
		d.Unknown += m.Unknown
		d.OpenUnknown += m.OpenUnknown
		d.Recovered += m.Recovered
		d.ResultRetried += m.ResultRetried
		d.ClaimWaitMs.Samples += m.ClaimWaitMs.Samples
		d.claimWaitTotal += m.ClaimWaitMs.Mean * float64(m.ClaimWaitMs.Samples)
		d.CallMs.Samples += m.CallMs.Samples
		d.callTotal += m.CallMs.Mean * float64(m.CallMs.Samples)
		d.CreatedToAckSeconds.Samples += m.CreatedToAckSeconds.Samples
		d.createdToAckTotal += m.CreatedToAckSeconds.Mean * float64(m.CreatedToAckSeconds.Samples)
		d.UnknownToConfirmSeconds.Samples += m.UnknownToConfirmSeconds.Samples
		d.unknownToConfirmTotal += m.UnknownToConfirmSeconds.Mean * float64(m.UnknownToConfirmSeconds.Samples)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range p.Communications.Directions {
		d := &p.Communications.Directions[i]
		if d.Sent > 0 {
			d.UnknownRate = float64(d.Unknown) / float64(d.Sent)
		}
		if d.MatureAckSamples > 0 {
			d.TimelyAckRate = float64(d.TimelyAcks) / float64(d.MatureAckSamples)
		}
		p.Communications.DuplicateAcks += d.DuplicateAcks
		p.Communications.Sent += d.Sent
		if d.ClaimWaitMs.Samples > 0 {
			d.ClaimWaitMs.Mean = d.claimWaitTotal / float64(d.ClaimWaitMs.Samples)
		}
		if d.CallMs.Samples > 0 {
			d.CallMs.Mean = d.callTotal / float64(d.CallMs.Samples)
		}
		if d.CreatedToAckSeconds.Samples > 0 {
			d.CreatedToAckSeconds.Mean = d.createdToAckTotal / float64(d.CreatedToAckSeconds.Samples)
		}
		if d.UnknownToConfirmSeconds.Samples > 0 {
			d.UnknownToConfirmSeconds.Mean = d.unknownToConfirmTotal / float64(d.UnknownToConfirmSeconds.Samples)
		}
		d.claimWaitTotal, d.callTotal, d.createdToAckTotal, d.unknownToConfirmTotal = 0, 0, 0, 0
	}
	return nil
}

type dashboardMemberKey struct {
	project string
	member  string
}

type dashboardTransferCount struct {
	outgoing int64
	active   int64
}

func dashboardEvents(ctx context.Context, db *sql.Tx, p *DashboardProject) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM member_events WHERE project=? AND confirmed_at=0`, p.Project).Scan(&p.PendingEvents); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	rows, err := db.QueryContext(context.Background(), `SELECT id,kind,alias,at,version FROM member_events WHERE project=? ORDER BY id DESC LIMIT 12`, p.Project)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var ev MemberEvent
		if err := rows.Scan(&ev.ID, &ev.Kind, &ev.Alias, &ev.At, &ev.Version); err != nil {
			return err
		}
		p.Events = append(p.Events, ev)
	}
	return rows.Err()
}

func dashboardActivity(ctx context.Context, db *sql.Tx, cutoff, now, receiptMin, receiptMax int64) (map[dashboardMemberKey]int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(context.Background(), dashboardActivitySQL,
		cutoff, now,
		receiptMin, receiptMax, cutoff, now,
		cutoff, now,
		receiptMin, receiptMax, cutoff, now,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	activity := make(map[dashboardMemberKey]int64)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var key dashboardMemberKey
		var at int64
		if err := rows.Scan(&key.project, &key.member, &at); err != nil {
			return nil, err
		}
		activity[key] = at
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return activity, nil
}

func dashboardTasks(ctx context.Context, db *sql.Tx, project, exitSource string, hasTaskGroupID bool) ([]DashboardTask, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bg := context.Background()
	groupExpr := "''"
	if hasTaskGroupID {
		groupExpr = "group_id"
	}
	rows, err := db.QueryContext(bg, `SELECT task_id,project,`+groupExpr+`,title,state,owner_id,reviewer_id,deps_json,spec_ref,summary,version,updated_by,created_at,updated_at FROM tasks WHERE project=? ORDER BY task_id ASC`, project)
	if err != nil {
		return nil, err
	}
	var list []taskRow
	states := make(map[string]string)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		var r taskRow
		if err := rows.Scan(&r.taskID, &r.project, &r.groupID, &r.title, &r.state, &r.ownerID, &r.reviewerID, &r.depsJSON, &r.specRef, &r.summary, &r.version, &r.updatedBy, &r.createdAt, &r.updatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, r)
		states[r.taskID] = r.state
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := `SELECT id, alias, native, '' FROM members WHERE project=?`
	if exitSource == "member_exits" {
		query = `SELECT m.id, m.alias, m.native, COALESCE(x.state,'') FROM members m LEFT JOIN member_exits x ON x.member_id=m.id WHERE m.project=?`
	}
	mRows, err := db.QueryContext(bg, query, project)
	if err != nil {
		return nil, err
	}
	members := make(map[string]taskMemberInfo)
	for mRows.Next() {
		if err := ctx.Err(); err != nil {
			mRows.Close()
			return nil, err
		}
		var id, alias, native, exitState string
		if err := mRows.Scan(&id, &alias, &native, &exitState); err != nil {
			mRows.Close()
			return nil, err
		}
		departed := strings.HasPrefix(native, "retired:") || exitState == "LEFT" || exitState == "WITHDRAWN"
		members[id] = taskMemberInfo{alias: alias, departed: departed}
	}
	if err := mRows.Err(); err != nil {
		mRows.Close()
		return nil, err
	}
	if err := mRows.Close(); err != nil {
		return nil, err
	}
	out := make([]DashboardTask, 0, len(list))
	for _, row := range list {
		t := hydrateTask(row, states, members)
		out = append(out, DashboardTask{
			TaskID:           t.TaskID,
			GroupID:          t.GroupID,
			Title:            t.Title,
			State:            t.State,
			Ready:            t.Ready,
			WaitingDeps:      t.WaitingDeps,
			OwnerAlias:       t.OwnerAlias,
			OwnerDeparted:    t.OwnerDeparted,
			ReviewerAlias:    t.ReviewerAlias,
			ReviewerDeparted: t.ReviewerDeparted,
			Deps:             t.Deps,
			SpecRef:          t.SpecRef,
			Summary:          t.Summary,
			Version:          t.Version,
			UpdatedByAlias:   t.UpdatedByAlias,
			CreatedAt:        t.CreatedAt,
			UpdatedAt:        t.UpdatedAt,
		})
	}
	return out, nil
}

func dashboardGroups(ctx context.Context, db *sql.Tx, project string, members []DashboardMember) ([]DashboardGroup, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bg := context.Background()
	rows, err := db.QueryContext(bg, `SELECT g.group_id,g.name,g.kind,g.scope,g.lead_member_id,g.lead_epoch,g.version
		FROM groups g WHERE g.project=? ORDER BY g.created_at ASC, g.group_id ASC`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type groupRow struct {
		group  DashboardGroup
		leadID string
	}
	var list []groupRow
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var gr groupRow
		if err := rows.Scan(&gr.group.GroupID, &gr.group.Name, &gr.group.Kind, &gr.group.Scope, &gr.leadID, &gr.group.LeadEpoch, &gr.group.Version); err != nil {
			return nil, err
		}
		list = append(list, gr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	byID := make(map[string]int, len(list))
	for i := range list {
		byID[list[i].group.GroupID] = i
	}
	for i := range members {
		m := &members[i]
		if m.GroupID == "" {
			continue
		}
		idx, ok := byID[m.GroupID]
		if !ok {
			continue
		}
		g := &list[idx].group
		g.MemberCount++
		if m.State == "PENDING" {
			g.PendingVerifyCount++
		}
		g.UnsettledMailCount += m.Pending
		g.UnknownMailCount += m.Unknown
		if list[idx].leadID != "" && m.ID == list[idx].leadID && m.State == "READY" && !m.Handoff {
			g.LeadAlias = m.Alias
			m.GroupLead = true
			m.LeadEpoch = g.LeadEpoch
		}
	}
	out := make([]DashboardGroup, len(list))
	for i := range list {
		out[i] = list[i].group
	}
	return out, nil
}

func dashboardMembers(ctx context.Context, db *sql.Tx, project, exitSource, roleUpdatedAt string, stalledCutoff, now int64, activity map[dashboardMemberKey]int64, targets *[]DashboardNameTarget, ackedAtAvailable, ackTimeoutColsAvailable, taskTrackerAvailable, groupIDAvailable bool, anomaliesByMember map[string][]AnomalySummary) ([]DashboardMember, error) {
	return dashboardMembersWithOptions(ctx, db, project, exitSource, roleUpdatedAt, stalledCutoff, now, activity, targets, ackedAtAvailable, ackTimeoutColsAvailable, taskTrackerAvailable, groupIDAvailable, false, false, anomaliesByMember)
}

func dashboardMembersWithMachine(ctx context.Context, db *sql.Tx, project, exitSource, roleUpdatedAt string, stalledCutoff, now int64, activity map[dashboardMemberKey]int64, targets *[]DashboardNameTarget, ackedAtAvailable, ackTimeoutColsAvailable, taskTrackerAvailable, machineIDAvailable, machineNameAvailable bool, anomaliesByMember map[string][]AnomalySummary) ([]DashboardMember, error) {
	return dashboardMembersWithOptions(ctx, db, project, exitSource, roleUpdatedAt, stalledCutoff, now, activity, targets, ackedAtAvailable, ackTimeoutColsAvailable, taskTrackerAvailable, false, machineIDAvailable, machineNameAvailable, anomaliesByMember)
}

func dashboardMembersWithOptions(ctx context.Context, db *sql.Tx, project, exitSource, roleUpdatedAt string, stalledCutoff, now int64, activity map[dashboardMemberKey]int64, targets *[]DashboardNameTarget, ackedAtAvailable, ackTimeoutColsAvailable, taskTrackerAvailable, groupIDAvailable, machineIDAvailable, machineNameAvailable bool, anomaliesByMember map[string][]AnomalySummary) ([]DashboardMember, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	activeSQL := dashboardMemberActiveSQL
	if !ackedAtAvailable {
		activeSQL = dashboardMemberActiveLegacySQL
	}
	recentAckTimeoutExpr := "0"
	memberArgs := []any{stalledCutoff, now}
	if ackTimeoutColsAvailable {
		recentAckTimeoutExpr = "CASE WHEN state='UNKNOWN' AND unknown_reason='ACK_TIMEOUT' AND unknown_at>0 AND unknown_at>=? THEN 1 ELSE 0 END"
		memberArgs = append(memberArgs, now-int64((24*time.Hour).Seconds()))
	}
	activeSQL = strings.ReplaceAll(activeSQL, "{{recent_ack_timeouts}}", recentAckTimeoutExpr)
	memberArgs = append(memberArgs, project, project)
	transferCounts := make(map[string]dashboardTransferCount)
	transferRows, err := db.QueryContext(context.Background(), dashboardMemberTransferSQL, project, now)
	if err != nil {
		return nil, err
	}
	for transferRows.Next() {
		if err := ctx.Err(); err != nil {
			transferRows.Close()
			return nil, err
		}
		var memberID string
		var count dashboardTransferCount
		if err := transferRows.Scan(&memberID, &count.outgoing, &count.active); err != nil {
			transferRows.Close()
			return nil, err
		}
		transferCounts[memberID] = count
	}
	if err := transferRows.Err(); err != nil {
		transferRows.Close()
		return nil, err
	}
	if err := transferRows.Close(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	taskTrackerExpr := "0"
	if taskTrackerAvailable {
		taskTrackerExpr = "m.task_tracker"
	}
	groupIDExpr := "''"
	if groupIDAvailable {
		groupIDExpr = "m.group_id"
	}
	machineIDExpr := "''"
	if machineIDAvailable {
		machineIDExpr = "m.machine_id"
	}
	machineNameExpr := "''"
	if machineNameAvailable {
		machineNameExpr = "m.machine_name"
	}
	rows, err := db.QueryContext(context.Background(), `
SELECT m.id,m.alias,m.platform,`+machineIDExpr+`,`+machineNameExpr+`,m.role,`+roleUpdatedAt+`,m.state,(m.id=p.main_id),`+taskTrackerExpr+`,`+groupIDExpr+`,(x.state IS NOT NULL),m.native,m.peer,
       COALESCE(st.sent,0),COALESCE(st.consumed,0),COALESCE(st.center,0),COALESCE(st.native,0),
       COALESCE(a.pending,0),COALESCE(a.unknown,0),COALESCE(a.queued,0),COALESCE(a.stalled,0),COALESCE(a.unconfirmed,0),
       COALESCE(a.awaiting_consumption,0),a.oldest_awaiting_ack,COALESCE(a.awaiting_age_unknown,0),a.oldest_unacked_created_at,COALESCE(a.recent_ack_timeouts,0)
FROM members m
JOIN projects p ON p.id=m.project
LEFT JOIN `+exitSource+` x ON x.member_id=m.id
LEFT JOIN member_mail_stats st ON st.project=m.project AND st.member_id=m.id
LEFT JOIN (`+activeSQL+`) a ON a.target_id=m.id
WHERE m.project=? AND (x.state IS NULL OR x.state='HANDOFF')
ORDER BY m.alias,m.id`,
		memberArgs...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := make([]DashboardMember, 0)
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var m DashboardMember
		var memberID string
		var native, peer string
		var rawRole string
		var main bool
		var oldestAwaiting, oldestUnacked sql.NullInt64
		var awaitingAgeUnknown int64
		if err := rows.Scan(&memberID, &m.Alias, &m.Platform, &m.MachineID, &m.MachineName, &rawRole, &m.RoleUpdatedAt, &m.State, &main, &m.TaskTracker, &m.GroupID, &m.Handoff, &native, &peer,
			&m.Sent, &m.Consumed, &m.Center, &m.Native, &m.Pending, &m.Unknown, &m.Queued, &m.Stalled, &m.Unconfirmed,
			&m.AwaitingConsumption, &oldestAwaiting, &awaitingAgeUnknown, &oldestUnacked, &m.RecentAckTimeouts); err != nil {
			return nil, err
		}
		m.ID = memberID
		transfer := transferCounts[memberID]
		m.OutgoingUnsettled, m.TransferBlocked = transfer.outgoing, transfer.active
		m.OldestAwaitingConsumptionUnknown = m.AwaitingConsumption > 0 && awaitingAgeUnknown > 0
		if m.AwaitingConsumption > 0 && !m.OldestAwaitingConsumptionUnknown && oldestAwaiting.Valid {
			age := now - oldestAwaiting.Int64
			if age < 0 {
				age = 0
			}
			m.OldestAwaitingConsumptionSeconds = &age
		}
		if oldestUnacked.Valid {
			age := now - oldestUnacked.Int64
			if age < 0 {
				age = 0
			}
			m.OldestUnackedSeconds = &age
		}
		m.Main = main
		m.Role, m.RoleSource = projectRole(rawRole, main)
		m.RoleReminder = m.State == "READY" && !m.Handoff && roleNeedsAttention(rawRole, main, m.RoleUpdatedAt, now)
		if m.RoleSource == "main_default" {
			m.RoleUpdatedAt = 0
		}
		m.LastActivity = activity[dashboardMemberKey{project: project, member: memberID}]
		m.Anomalies = anomaliesByMember[memberID]
		if m.Anomalies == nil {
			m.Anomalies = []AnomalySummary{}
		}
		if m.Platform == "antigravity" && uuidNative.MatchString(native) {
			m.AGYObservationFile = AGYObservationFile(project, native)
		}
		if targets != nil && m.State == "READY" && uuidNative.MatchString(native) {
			target := DashboardNameTarget{Platform: m.Platform, Native: native, Peer: peer}
			if m.Platform == "antigravity" {
				target.Project, target.MemberID = project, memberID
				if m.RoleSource == "explicit" {
					target.Role = rawRole
				}
			}
			m.nameTarget, m.hasNameTarget = target, true
			*targets = append(*targets, target)
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return members, nil
}

func dashboardSyncNotices(ctx context.Context, db *sql.Tx, project string, since int64) ([]DashboardSyncNotice, error) {
	rows, err := db.QueryContext(ctx, `SELECT x.id,b.alias,CASE WHEN x.consumed_at>0 THEN 'CONSUMED' ELSE x.state END,x.created_at,x.updated_at,x.acked_at,x.consumed_at
		FROM mail_messages x
		JOIN members b ON b.id=x.target_id AND b.project=x.project
		WHERE x.project=? AND x.sender_id=? AND x.created_at>=?
		ORDER BY x.seq DESC`, project, SystemDashboardSenderID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := make(map[string]bool)
	var out []DashboardSyncNotice
	for rows.Next() {
		var n DashboardSyncNotice
		if err := rows.Scan(&n.MessageID, &n.Alias, &n.State, &n.CreatedAt, &n.UpdatedAt, &n.AckedAt, &n.ConsumedAt); err != nil {
			return nil, err
		}
		if seen[n.Alias] {
			continue
		}
		seen[n.Alias] = true
		out = append(out, n)
	}
	return out, rows.Err()
}
