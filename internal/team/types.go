package team

type Request struct {
	EventAt        int64  `json:"event_at,omitempty"`
	BusyNotify     bool   `json:"busy_notify,omitempty"`
	Window         string `json:"window,omitempty"`
	Attempt        string `json:"attempt,omitempty"`
	Op             string `json:"op,omitempty"`
	Project        string `json:"project,omitempty"`
	Platform       string `json:"platform,omitempty"`
	Native         string `json:"native,omitempty"`
	Secret         string `json:"secret,omitempty"`
	AdminSecret    string `json:"admin_secret,omitempty"`
	Alias          string `json:"alias,omitempty"`
	Role           string `json:"role,omitempty"`
	Peer           string `json:"peer,omitempty"`
	Target         string `json:"target,omitempty"`
	Text           string `json:"text,omitempty"`
	ID             string `json:"id,omitempty"`
	Ref            string `json:"ref,omitempty"`
	Query          string `json:"query,omitempty"`
	Route          string `json:"route,omitempty"`
	Digest         string `json:"digest,omitempty"`
	State          string `json:"state,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Challenge      string `json:"challenge,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	DeliveryMethod string `json:"delivery_method,omitempty"`
	DeliveryDigest string `json:"delivery_digest,omitempty"`
	DeliveryFormat string `json:"delivery_format,omitempty"`
	MsgType        string `json:"msg_type,omitempty"`
	Scope          string `json:"scope,omitempty"`
	Acceptance     string `json:"acceptance,omitempty"`
	WorkStage      string `json:"work_stage,omitempty"`
	AnomalyKind    string `json:"anomaly_kind,omitempty"`
	WorkNote       string `json:"work_note,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	WorkingDir     string `json:"working_dir,omitempty"`
	Worktree       string `json:"worktree,omitempty"`
	GitBranch      string `json:"git_branch,omitempty"`
	Summary        string `json:"summary,omitempty"`
	Remaining      string `json:"remaining,omitempty"`
	Verification   string `json:"verification,omitempty"`
	ExpectedEpoch  int64  `json:"expected_epoch,omitempty"`
	CallMS         *int64 `json:"call_ms,omitempty"`
	ResultAt       int64  `json:"result_at,omitempty"`
	SidecarID      string `json:"sidecar_id,omitempty"`
	SidecarStarted int64  `json:"sidecar_started,omitempty"`
}

type Member struct {
	Native        string `json:"-"`
	ID            string `json:"id,omitempty"`
	Project       string `json:"project,omitempty"`
	Platform      string `json:"platform,omitempty"`
	Alias         string `json:"alias,omitempty"`
	Role          string `json:"role,omitempty"`
	RoleSource    string `json:"role_source,omitempty"`
	RoleUpdatedAt int64  `json:"role_updated_at"`
	Peer          string `json:"peer,omitempty"`
	State         string `json:"state,omitempty"`
	Main          bool   `json:"main,omitempty"`
}

type Response struct {
	BusyNoticeID           string                  `json:"busy_notice_id,omitempty"`
	QueuedRemaining        int64                   `json:"queued_remaining,omitempty"`
	ExitPlatform           string                  `json:"-"`
	ExitNative             string                  `json:"-"`
	FromNative             string                  `json:"-"`
	Window            string           `json:"window,omitempty"`
	ExpiresAt         int64            `json:"expires_at,omitempty"`
	ChecksRemaining   int              `json:"checks_remaining,omitempty"`
	ScheduleExists    bool             `json:"schedule_exists,omitempty"`
	ScheduleCommand   string           `json:"schedule_command,omitempty"`
	UnknownID         string           `json:"unknown_id,omitempty"`
	LatestUnknownID   string           `json:"latest_unknown_id,omitempty"`
	UnknownCount      int64            `json:"unknown_count,omitempty"`
	RecipientPlatform string           `json:"recipient_platform,omitempty"`
	RecipientState    string           `json:"recipient_state,omitempty"`
	RecipientChecked  bool             `json:"recipient_checked,omitempty"`
	Attempt           string           `json:"attempt,omitempty"`
	Project           string           `json:"project,omitempty"`
	Name              string           `json:"name,omitempty"`
	ID                string           `json:"id,omitempty"`
	Route             string           `json:"route,omitempty"`
	State             string           `json:"state,omitempty"`
	Target            string           `json:"target,omitempty"`
	Peer              string           `json:"peer,omitempty"`
	Challenge         string           `json:"challenge,omitempty"`
	Cursor            string           `json:"cursor,omitempty"`
	Version           int64            `json:"version,omitempty"`
	MainEpoch         int64            `json:"main_epoch,omitempty"`
	PreviousMain      string           `json:"previous_main,omitempty"`
	MasterHint        string           `json:"master_hint,omitempty"`
	Warning           string           `json:"warning,omitempty"`
	NativeBody        bool             `json:"native_body,omitempty"`
	Disposition       string           `json:"disposition,omitempty"`
	WorkStage         string           `json:"work_stage,omitempty"`
	AnomalyKind       string           `json:"anomaly_kind,omitempty"`
	WorkNote          string           `json:"work_note,omitempty"`
	WorkState              *WorkState              `json:"work_state,omitempty"`
	TakeoverPreview        *TakeoverPreview        `json:"takeover_preview,omitempty"`
	Takeover               *TakeoverBundle         `json:"takeover,omitempty"`
	SessionTakeoverPreview *SessionTakeoverPreview `json:"session_takeover_preview,omitempty"`
	SessionTakeover        *SessionTakeoverBundle  `json:"session_takeover,omitempty"`
	MasterAlias       string           `json:"master_alias,omitempty"`
	RoleHint          string           `json:"role_hint,omitempty"`
	Self              Member           `json:"self,omitempty"`
	Members           []Member         `json:"members,omitempty"`
	Messages          []Message        `json:"messages,omitempty"`
	Counts            map[string]int64 `json:"counts,omitempty"`
	Presence          []Presence       `json:"presence,omitempty"`
	PendingEvents     int64            `json:"pending_events"`
	Events            []MemberEvent    `json:"events,omitempty"`
	Departures        []Departure      `json:"departures,omitempty"`
}

type Departure struct {
	MemberID          string             `json:"member_id"`
	Alias             string             `json:"alias"`
	Project           string             `json:"project"`
	Version           int64              `json:"version"`
	Kind              string             `json:"kind"`
	ActorID           string             `json:"actor_id,omitempty"`
	ActorAlias        string             `json:"actor_alias,omitempty"`
	StartedAt         int64              `json:"started_at"`
	EndedAt           int64              `json:"ended_at"`
	MainID            string             `json:"main_id"`
	MainAlias         string             `json:"main_alias"`
	Incoming          int64              `json:"incoming"`
	Outgoing          int64              `json:"outgoing"`
	Messages          []DepartureMessage `json:"messages"`
	MessagesTruncated bool               `json:"messages_truncated,omitempty"`
	MessageCursor     string             `json:"message_cursor,omitempty"`
}

type DepartureMessage struct {
	MessageID string `json:"message_id"`
	Direction string `json:"direction"`
	State     string `json:"state"`
	PeerID    string `json:"peer_id"`
	PeerAlias string `json:"peer_alias"`
}

type MemberEvent struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Alias   string `json:"alias"`
	At      int64  `json:"at"`
	Version int64  `json:"version"`
}

type Presence struct {
	AGYState    string `json:"agy_state,omitempty"`
	Project     string `json:"project"`
	Alias       string `json:"alias"`
	LastContact int64  `json:"last_contact"`
	LastChannel int64  `json:"last_channel"`
}

type Message struct {
	ID                 string `json:"id,omitempty"`
	Seq                int64  `json:"seq,omitempty"`
	From               string `json:"from,omitempty"`
	To                 string `json:"to,omitempty"`
	Route              string `json:"route,omitempty"`
	Text               string `json:"text,omitempty"`
	BodyAvailable      *bool  `json:"body_available,omitempty"`
	State              string `json:"state,omitempty"`
	Ref                string `json:"ref,omitempty"`
	CreatedAt          int64  `json:"created_at,omitempty"`
	UpdatedAt          int64  `json:"updated_at,omitempty"`
	DeliveryMethod     string      `json:"delivery_method,omitempty"`
	DeliveryFormat     string      `json:"delivery_format,omitempty"`
	BodyDigest         string      `json:"body_digest,omitempty"`
	DeliveryDigest     string      `json:"delivery_digest,omitempty"`
	MsgType            string      `json:"msg_type,omitempty"`
	Scope              string      `json:"scope,omitempty"`
	Acceptance         string      `json:"acceptance,omitempty"`
	WorkStage          string      `json:"work_stage,omitempty"`
	AnomalyKind        string      `json:"anomaly_kind,omitempty"`
	WorkNote           string      `json:"work_note,omitempty"`
	OwnerEpoch         int64       `json:"owner_epoch,omitempty"`
	WorkState          *WorkState  `json:"work_state,omitempty"`
	ClaimedAt          int64       `json:"claimed_at,omitempty"`
	CallMS             *int64      `json:"call_ms,omitempty"`
	ResultRetried      *bool       `json:"result_retried,omitempty"`
	ClaimUntil         int64       `json:"claim_until,omitempty"`
	AckedAt            int64       `json:"acked_at,omitempty"`
	ConsumedAt         int64       `json:"consumed_at,omitempty"`
	UnknownReason      string      `json:"unknown_reason,omitempty"`
	UnknownAt          int64       `json:"unknown_at,omitempty"`
	UnknownFrom        string      `json:"unknown_from,omitempty"`
	UnknownWaitSeconds *int64      `json:"unknown_wait_seconds,omitempty"`
	LateAckAt          int64       `json:"late_ack_at,omitempty"`
	Events             []MailEvent `json:"events,omitempty"`
}

// MailEvent records one sanitized lifecycle transition for a Team message.
// It never stores message body, scope, acceptance text, tokens, or credentials.
type MailEvent struct {
	ID             int64  `json:"id,omitempty"`
	MessageID      string `json:"message_id,omitempty"`
	Project        string `json:"project,omitempty"`
	From           string `json:"from,omitempty"`
	To             string `json:"to,omitempty"`
	Event          string `json:"event"`
	FromState      string `json:"from_state,omitempty"`
	ToState        string `json:"to_state,omitempty"`
	Disposition    string `json:"disposition,omitempty"`
	WorkStage      string `json:"work_stage,omitempty"`
	AnomalyKind    string `json:"anomaly_kind,omitempty"`
	Reason         string `json:"reason,omitempty"`
	DeliveryMethod string `json:"delivery_method,omitempty"`
	DeliveryFormat string `json:"delivery_format,omitempty"`
	BodyDigest     string `json:"body_digest,omitempty"`
	DeliveryDigest string `json:"delivery_digest,omitempty"`
	CallMS         *int64 `json:"call_ms,omitempty"`
	Note           string `json:"note,omitempty"`
	At             int64  `json:"at"`
}

// WorkState stores the durable execution context and recovery checkpoint for an
// active or interrupted message task so a successor session can resume safely.
type WorkState struct {
	MessageID         string `json:"message_id"`
	TaskID            string `json:"task_id,omitempty"`
	Project           string `json:"project,omitempty"`
	OwnerAlias        string `json:"owner_alias,omitempty"`
	OwnerPlatform     string `json:"owner_platform,omitempty"`
	OwnerSession      string `json:"owner_session,omitempty"`
	OwnerEpoch        int64  `json:"owner_epoch"`
	WorkingDir        string `json:"working_dir,omitempty"`
	Worktree          string `json:"worktree,omitempty"`
	GitBranch         string `json:"git_branch,omitempty"`
	WorkStage         string `json:"work_stage,omitempty"`
	TerminationReason string `json:"termination_reason,omitempty"`
	Summary           string `json:"summary,omitempty"`
	Remaining         string `json:"remaining,omitempty"`
	Verification      string `json:"verification,omitempty"`
	WorkNote          string `json:"work_note,omitempty"`
	AuthorizedToAlias string `json:"authorized_to_alias,omitempty"`
	AuthorizedUntil   int64  `json:"authorized_until,omitempty"`
	EscalatedAt       int64  `json:"escalated_at,omitempty"`
	UpdatedAt         int64  `json:"updated_at,omitempty"`
}

// OwnershipChange records one immutable ownership transfer between sessions.
type OwnershipChange struct {
	ID           int64  `json:"id,omitempty"`
	MessageID    string `json:"message_id,omitempty"`
	FromAlias    string `json:"from_alias"`
	FromPlatform string `json:"from_platform,omitempty"`
	ToAlias      string `json:"to_alias"`
	ToPlatform   string `json:"to_platform,omitempty"`
	OwnerEpoch   int64  `json:"owner_epoch"`
	AuthorizedBy string `json:"authorized_by,omitempty"`
	Reason       string `json:"reason,omitempty"`
	At           int64  `json:"at"`
}

// TakeoverPreview reports metadata-only eligibility for taking over a task.
type TakeoverPreview struct {
	MessageID         string `json:"message_id"`
	TaskID            string `json:"task_id,omitempty"`
	Project           string `json:"project"`
	ProjectName       string `json:"project_name,omitempty"`
	State             string `json:"state"`
	CanTakeover       bool   `json:"can_takeover"`
	BlockReason       string `json:"block_reason,omitempty"`
	OwnerAlias        string `json:"owner_alias,omitempty"`
	OwnerPlatform     string `json:"owner_platform,omitempty"`
	OwnerEpoch        int64  `json:"owner_epoch"`
	WorkStage         string `json:"work_stage,omitempty"`
	TerminationReason string `json:"termination_reason,omitempty"`
	WorkingDir        string `json:"working_dir,omitempty"`
	Worktree          string `json:"worktree,omitempty"`
	GitBranch         string `json:"git_branch,omitempty"`
	AuthorizedToAlias string `json:"authorized_to_alias,omitempty"`
	AuthorizedUntil   int64  `json:"authorized_until,omitempty"`
}

// TakeoverBundle delivers full task context to the newly authorized owner after
// an atomic ownership transfer.
type TakeoverBundle struct {
	MessageID             string            `json:"message_id"`
	TaskID                string            `json:"task_id,omitempty"`
	Project               string            `json:"project"`
	ProjectName           string            `json:"project_name,omitempty"`
	State                 string            `json:"state"`
	PreviousOwnerAlias    string            `json:"previous_owner_alias,omitempty"`
	PreviousOwnerPlatform string            `json:"previous_owner_platform,omitempty"`
	NewOwnerAlias         string            `json:"new_owner_alias"`
	NewOwnerPlatform      string            `json:"new_owner_platform"`
	OwnerEpoch            int64             `json:"owner_epoch"`
	AuthorizedBy          string            `json:"authorized_by"`
	OriginalFrom          string            `json:"original_from,omitempty"`
	MsgType               string            `json:"msg_type,omitempty"`
	Text                  string            `json:"text"`
	Scope                 string            `json:"scope,omitempty"`
	Acceptance            string            `json:"acceptance,omitempty"`
	BodyDigest            string            `json:"body_digest,omitempty"`
	WorkingDir            string            `json:"working_dir,omitempty"`
	Worktree              string            `json:"worktree,omitempty"`
	GitBranch             string            `json:"git_branch,omitempty"`
	WorkStage             string            `json:"work_stage,omitempty"`
	TerminationReason     string            `json:"termination_reason,omitempty"`
	AnomalyKind           string            `json:"anomaly_kind,omitempty"`
	Summary               string            `json:"summary,omitempty"`
	Remaining             string            `json:"remaining,omitempty"`
	Verification          string            `json:"verification,omitempty"`
	WorkNote              string            `json:"work_note,omitempty"`
	Warning               string            `json:"warning,omitempty"`
	RecentEvents          []MailEvent       `json:"recent_events,omitempty"`
	OwnershipHistory      []OwnershipChange `json:"ownership_history,omitempty"`
}

// SessionTakeoverTask carries metadata (and full task context only in a
// SessionTakeoverBundle) for one unsettled message moved during whole-session
// takeover.
type SessionTakeoverTask struct {
	MessageID         string `json:"message_id"`
	TaskID            string `json:"task_id,omitempty"`
	OriginalFrom      string `json:"original_from,omitempty"`
	MsgType           string `json:"msg_type,omitempty"`
	State             string `json:"state"`
	WorkStage         string `json:"work_stage,omitempty"`
	TerminationReason string `json:"termination_reason,omitempty"`
	AnomalyKind       string `json:"anomaly_kind,omitempty"`
	OwnerEpoch        int64  `json:"owner_epoch"`
	WorkingDir        string `json:"working_dir,omitempty"`
	Worktree          string `json:"worktree,omitempty"`
	GitBranch         string `json:"git_branch,omitempty"`
	BodyDigest        string `json:"body_digest,omitempty"`
	Text              string `json:"text,omitempty"`
	Scope             string `json:"scope,omitempty"`
	Acceptance        string `json:"acceptance,omitempty"`
	Summary           string `json:"summary,omitempty"`
	Remaining         string `json:"remaining,omitempty"`
	Verification      string `json:"verification,omitempty"`
	WorkNote          string `json:"work_note,omitempty"`
	Warning           string `json:"warning,omitempty"`
}

// SessionTakeoverPreview reports metadata-only eligibility for transferring an
// entire stopped session (all unsettled tasks, role, and context pointers).
type SessionTakeoverPreview struct {
	Project           string                `json:"project"`
	ProjectName       string                `json:"project_name,omitempty"`
	FromAlias         string                `json:"from_alias"`
	FromPlatform      string                `json:"from_platform,omitempty"`
	FromState         string                `json:"from_state,omitempty"`
	FromRole          string                `json:"from_role,omitempty"`
	FromIsMaster      bool                  `json:"from_is_master,omitempty"`
	CanTakeover       bool                  `json:"can_takeover"`
	BlockReason       string                `json:"block_reason,omitempty"`
	UnsettledCount    int                   `json:"unsettled_count"`
	AckedCount        int                   `json:"acked_count"`
	QueuedCount       int                   `json:"queued_count"`
	UnknownCount      int                   `json:"unknown_count"`
	ActiveLeaseCount  int                   `json:"active_lease_count"`
	WorkingDir        string                `json:"working_dir,omitempty"`
	Worktree          string                `json:"worktree,omitempty"`
	GitBranch         string                `json:"git_branch,omitempty"`
	AuthorizedToAlias string                `json:"authorized_to_alias,omitempty"`
	AuthorizedUntil   int64                 `json:"authorized_until,omitempty"`
	MasterAlias       string                `json:"master_alias,omitempty"`
	Tasks             []SessionTakeoverTask `json:"tasks,omitempty"`
}

// SessionTakeoverBundle delivers the transferred task set, inherited role, and
// read-only memory/transcript pointers to the successor session.
type SessionTakeoverBundle struct {
	Project                string                `json:"project"`
	ProjectName            string                `json:"project_name,omitempty"`
	PreviousOwnerAlias     string                `json:"previous_owner_alias"`
	PreviousOwnerPlatform  string                `json:"previous_owner_platform,omitempty"`
	PreviousOwnerRole      string                `json:"previous_owner_role,omitempty"`
	PreviousOwnerWasMaster bool                  `json:"previous_owner_was_master,omitempty"`
	PreviousOwnerRetired   bool                  `json:"previous_owner_retired,omitempty"`
	NewOwnerAlias          string                `json:"new_owner_alias"`
	NewOwnerPlatform       string                `json:"new_owner_platform,omitempty"`
	NewOwnerRole           string                `json:"new_owner_role,omitempty"`
	AdoptedRole            bool                  `json:"adopted_role,omitempty"`
	AuthorizedBy           string                `json:"authorized_by"`
	MasterAlias            string                `json:"master_alias,omitempty"`
	TransferredCount       int                   `json:"transferred_count"`
	SkippedCount           int                   `json:"skipped_count"`
	WorkingDir             string                `json:"working_dir,omitempty"`
	Worktree               string                `json:"worktree,omitempty"`
	GitBranch              string                `json:"git_branch,omitempty"`
	Warning                string                `json:"warning,omitempty"`
	Tasks                  []SessionTakeoverTask `json:"tasks,omitempty"`
	MemoryPaths            []string              `json:"memory_paths,omitempty"`
	PreviousSessionLog     string                `json:"previous_session_log,omitempty"`
}
