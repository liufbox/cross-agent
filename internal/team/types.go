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
	TaskID         string       `json:"task_id,omitempty"`
	Task           *TaskRequest `json:"task,omitempty"`
	WorkingDir     string       `json:"working_dir,omitempty"`
	Worktree       string `json:"worktree,omitempty"`
	GitBranch      string `json:"git_branch,omitempty"`
	Summary        string `json:"summary,omitempty"`
	Remaining      string `json:"remaining,omitempty"`
	Verification   string `json:"verification,omitempty"`
	ExpectedEpoch         int64  `json:"expected_epoch,omitempty"`
	ReleaseAttemptedLease bool   `json:"release_attempted_lease,omitempty"`
	Goal                  string `json:"goal,omitempty"`
	Decisions             string `json:"decisions,omitempty"`
	InFlight              string `json:"in_flight,omitempty"`
	PendingHuman          string `json:"pending_human,omitempty"`
	NextSteps             string `json:"next_steps,omitempty"`
	NoMigrateTasks        bool   `json:"no_migrate_tasks,omitempty"`
	ToAlias               string `json:"to_alias,omitempty"`
	CallMS         *int64 `json:"call_ms,omitempty"`
	ResultAt       int64  `json:"result_at,omitempty"`
	SidecarID       string `json:"sidecar_id,omitempty"`
	SidecarStarted  int64  `json:"sidecar_started,omitempty"`
	ChannelVersion      string `json:"channel_version,omitempty"`
	ChannelInstance     string `json:"channel_instance,omitempty"`
	MachineID           string `json:"machine_id,omitempty"`
	MachineName         string `json:"machine_name,omitempty"`
	GroupID             string `json:"group_id,omitempty"`
	GroupName           string `json:"group_name,omitempty"`
	GroupKind           string `json:"group_kind,omitempty"`
	GroupScope          string `json:"group_scope,omitempty"`
	MemberAliases       string `json:"member_aliases,omitempty"`
	TierMode            string `json:"tier_mode,omitempty"`
	CrossGroupPolicy    string `json:"cross_group_policy,omitempty"`
	BypassTier          bool   `json:"bypass_tier,omitempty"`
	Clear               bool   `json:"clear,omitempty"`
	ForceVacateLead     bool   `json:"force_vacate_lead,omitempty"`
	ExpectedLeadGroupID string `json:"expected_lead_group_id,omitempty"`
	BatchIDs            string `json:"batch_ids,omitempty"`
}

type Member struct {
	Native         string `json:"-"`
	ID             string `json:"id,omitempty"`
	Project        string `json:"project,omitempty"`
	Platform       string `json:"platform,omitempty"`
	Alias          string `json:"alias,omitempty"`
	Role           string `json:"role,omitempty"`
	RoleSource     string `json:"role_source,omitempty"`
	RoleUpdatedAt  int64  `json:"role_updated_at"`
	Peer           string `json:"peer,omitempty"`
	State          string `json:"state,omitempty"`
	Main           bool   `json:"main,omitempty"`
	TaskTracker    bool   `json:"task_tracker,omitempty"`
	MachineID      string `json:"machine_id,omitempty"`
	MachineName    string `json:"machine_name,omitempty"`
	GroupID        string `json:"group_id,omitempty"`
	GroupName      string `json:"group_name,omitempty"`
	GroupLead      bool   `json:"group_lead,omitempty"`
	LeadEpoch      int64  `json:"lead_epoch,omitempty"`
	GroupLeadAlias string `json:"group_lead_alias,omitempty"`
}

// GroupSummary exposes project-scoped tier-2 group metadata without internal IDs.
type GroupSummary struct {
	GroupID            string `json:"group_id"`
	Name               string `json:"name"`
	Kind               string `json:"kind,omitempty"`
	Scope              string `json:"scope,omitempty"`
	LeadAlias          string `json:"lead_alias,omitempty"`
	LeadEpoch          int64  `json:"lead_epoch"`
	Version            int64  `json:"version"`
	MemberCount        int64  `json:"member_count"`
	PendingVerifyCount int64  `json:"pending_verify_count,omitempty"`
	ReadyCount         int64  `json:"ready_count,omitempty"`
	CreatedAt          int64  `json:"created_at"`
	UpdatedAt          int64  `json:"updated_at"`
}

type Response struct {
	BusyNoticeID           string                  `json:"busy_notice_id,omitempty"`
	QueuedRemaining        int64                   `json:"queued_remaining,omitempty"`
	ExitPlatform           string                  `json:"-"`
	ExitNative             string                  `json:"-"`
	FromNative             string                  `json:"-"`
	ContactMember          Member                  `json:"-"`
	Window            string           `json:"window,omitempty"`
	ExpiresAt         int64            `json:"expires_at,omitempty"`
	ChecksRemaining   int              `json:"checks_remaining,omitempty"`
	ScheduleExists    bool             `json:"schedule_exists,omitempty"`
	ScheduleCommand   string           `json:"schedule_command,omitempty"`
	UnknownID         string           `json:"unknown_id,omitempty"`
	LatestUnknownID   string           `json:"latest_unknown_id,omitempty"`
	UnknownCount      int64            `json:"unknown_count,omitempty"`
	AwaitingConsumption int64          `json:"awaiting_consumption,omitempty"`
	RecipientPlatform string           `json:"recipient_platform,omitempty"`
	RecipientState    string           `json:"recipient_state,omitempty"`
	RecipientChecked  bool             `json:"recipient_checked,omitempty"`
	Attempt           string           `json:"attempt,omitempty"`
	Project           string           `json:"project,omitempty"`
	Name              string           `json:"name,omitempty"`
	ID                string           `json:"id,omitempty"`
	Route             string           `json:"route,omitempty"`
	State             string           `json:"state,omitempty"`
	ServiceExecutable string           `json:"service_executable,omitempty"`
	Target            string           `json:"target,omitempty"`
	Peer              string           `json:"peer,omitempty"`
	Challenge         string           `json:"challenge,omitempty"`
	Cursor            string           `json:"cursor,omitempty"`
	Version           int64            `json:"version,omitempty"`
	MainEpoch         int64            `json:"main_epoch,omitempty"`
	PreviousMain       string         `json:"previous_main,omitempty"`
	MasterHint         string         `json:"master_hint,omitempty"`
	MasterGroupSummary string         `json:"master_group_summary,omitempty"`
	LeadHint           string         `json:"lead_hint,omitempty"`
	TierMode           string         `json:"tier_mode,omitempty"`
	CrossGroupPolicy   string         `json:"cross_group_policy,omitempty"`
	GroupID            string         `json:"group_id,omitempty"`
	Group              *GroupSummary  `json:"group,omitempty"`
	Groups             []GroupSummary `json:"groups,omitempty"`
	Warning            string         `json:"warning,omitempty"`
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
	HandoffBrief           *HandoffBrief           `json:"handoff_brief,omitempty"`
	SessionRotate          *SessionRotateBundle    `json:"session_rotate,omitempty"`
	UnackedAttemptedCount  int                     `json:"unacked_attempted_count,omitempty"`
	UnackedAttemptedIDs    []string                `json:"unacked_attempted_ids,omitempty"`
	BatchInbox             []BatchInboxItem        `json:"batch_inbox,omitempty"`
	BatchTruncated         bool                    `json:"batch_truncated,omitempty"`
	BatchAck               []BatchAckItem          `json:"batch_ack,omitempty"`
	MasterAlias       string           `json:"master_alias,omitempty"`
	RoleHint          string           `json:"role_hint,omitempty"`
	Self              Member           `json:"self,omitempty"`
	SelfSessionName   string           `json:"self_session_name,omitempty"`
	TargetSessionName string           `json:"target_session_name,omitempty"`
	MasterSessionName string           `json:"master_session_name,omitempty"`
	Members           []Member         `json:"members,omitempty"`
	Messages          []Message        `json:"messages,omitempty"`
	Counts            map[string]int64 `json:"counts,omitempty"`
	Presence          []Presence       `json:"presence,omitempty"`
	PendingEvents     int64            `json:"pending_events"`
	Events            []MemberEvent    `json:"events,omitempty"`
	Departures        []Departure      `json:"departures,omitempty"`
	Task              *Task            `json:"task,omitempty"`
	Tasks             []Task           `json:"tasks,omitempty"`
	TaskEvents        []TaskEvent      `json:"task_events,omitempty"`
	TaskMessages      []TaskMessageRef `json:"task_messages,omitempty"`
	TaskSummary       *TaskSummary     `json:"task_summary,omitempty"`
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
	LastContact         int64  `json:"last_contact"`
	LastChannel         int64  `json:"last_channel"`
	ChannelSuspect      bool   `json:"channel_suspect,omitempty"`
	ChannelSuspectCount int64  `json:"channel_suspect_count,omitempty"`
	ChannelVersion      string `json:"channel_version,omitempty"`
}

type Message struct {
	ID                 string `json:"id,omitempty"`
	Seq                int64  `json:"seq,omitempty"`
	From               string `json:"from,omitempty"`
	FromSessionName    string `json:"from_session_name,omitempty"`
	To                 string `json:"to,omitempty"`
	ToSessionName      string `json:"to_session_name,omitempty"`
	Route              string `json:"route,omitempty"`
	Text               string `json:"text,omitempty"`
	BodyAvailable      *bool  `json:"body_available,omitempty"`
	State              string `json:"state,omitempty"`
	Ref                string `json:"ref,omitempty"`
	TaskID             string `json:"task_id,omitempty"`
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
	ActiveLeaseCount            int                   `json:"active_lease_count"`
	ActiveLeaseMaxUntil         int64                 `json:"active_lease_max_until,omitempty"`
	ActiveLeaseRemainingSeconds int64                 `json:"active_lease_remaining_seconds,omitempty"`
	ActiveClaimedLeaseCount     int                   `json:"active_claimed_lease_count,omitempty"`
	ActiveAttemptedLeaseCount   int                   `json:"active_attempted_lease_count,omitempty"`
	CanReleaseAttemptedLease    bool                  `json:"can_release_attempted_lease,omitempty"`
	WorkingDir        string                `json:"working_dir,omitempty"`
	Worktree          string                `json:"worktree,omitempty"`
	GitBranch         string                `json:"git_branch,omitempty"`
	AuthorizedToAlias     string                `json:"authorized_to_alias,omitempty"`
	AuthorizedUntil       int64                 `json:"authorized_until,omitempty"`
	AuthorizedMode        string                `json:"authorized_mode,omitempty"`
	FromGroupID           string                `json:"from_group_id,omitempty"`
	FromIsLead            bool                  `json:"from_is_lead,omitempty"`
	FromMainEpoch         int64                 `json:"from_main_epoch,omitempty"`
	FromLeadEpoch         int64                 `json:"from_lead_epoch,omitempty"`
	HasHandoffBrief       bool                  `json:"has_handoff_brief,omitempty"`
	HandoffBriefUpdatedAt int64                 `json:"handoff_brief_updated_at,omitempty"`
	UnsettledTaskCount    int                   `json:"unsettled_task_count,omitempty"`
	MasterAlias           string                `json:"master_alias,omitempty"`
	Tasks                 []SessionTakeoverTask `json:"tasks,omitempty"`
}

// HandoffBrief stores a compact (<= 8 KiB) sanitized handoff summary written by
// a session before proactive rotation (or synthesized automatically from groups,
// tasks, and unsettled message metadata when absent).
type HandoffBrief struct {
	Project      string `json:"project"`
	MemberAlias  string `json:"member_alias,omitempty"`
	Goal         string `json:"goal,omitempty"`
	Decisions    string `json:"decisions,omitempty"`
	InFlight     string `json:"in_flight,omitempty"`
	PendingHuman string `json:"pending_human,omitempty"`
	NextSteps    string `json:"next_steps,omitempty"`
	UpdatedAt    int64  `json:"updated_at"`
	Synthesized  bool   `json:"synthesized,omitempty"`
}

// SessionRotateBundle delivers the compact handoff context and transferred
// ownership/leadership state to the successor session. It intentionally omits
// previous session log paths so the fresh session starts lean.
type SessionRotateBundle struct {
	Project                string                `json:"project"`
	ProjectName            string                `json:"project_name,omitempty"`
	PreviousOwnerAlias     string                `json:"previous_owner_alias"`
	PreviousOwnerPlatform  string                `json:"previous_owner_platform,omitempty"`
	PreviousOwnerRole      string                `json:"previous_owner_role,omitempty"`
	PreviousMachineName    string                `json:"previous_machine_name,omitempty"`
	PreviousOwnerWasMaster bool                  `json:"previous_owner_was_master,omitempty"`
	PreviousOwnerWasLead   bool                  `json:"previous_owner_was_lead,omitempty"`
	PreviousGroupID        string                `json:"previous_group_id,omitempty"`
	PreviousOwnerRetired   bool                  `json:"previous_owner_retired,omitempty"`
	NewOwnerAlias          string                `json:"new_owner_alias"`
	NewOwnerPlatform       string                `json:"new_owner_platform,omitempty"`
	NewOwnerRole           string                `json:"new_owner_role,omitempty"`
	NewMachineName         string                `json:"new_machine_name,omitempty"`
	CrossMachine           bool                  `json:"cross_machine,omitempty"`
	AdoptedRole            bool                  `json:"adopted_role,omitempty"`
	InheritedGroupID       string                `json:"inherited_group_id,omitempty"`
	InheritedTaskTracker   bool                  `json:"inherited_task_tracker,omitempty"`
	NewMainEpoch           int64                 `json:"new_main_epoch,omitempty"`
	NewLeadEpoch           int64                 `json:"new_lead_epoch,omitempty"`
	AuthorizedBy           string                `json:"authorized_by,omitempty"`
	MasterAlias            string                `json:"master_alias,omitempty"`
	HandoffBrief           *HandoffBrief         `json:"handoff_brief,omitempty"`
	TransferredCount       int                   `json:"transferred_count"`
	SkippedCount           int                   `json:"skipped_count,omitempty"`
	MigratedTaskIDs        []string              `json:"migrated_task_ids,omitempty"`
	Tasks                  []SessionTakeoverTask `json:"tasks,omitempty"`
	Warning                string                `json:"warning,omitempty"`
}

// SessionTakeoverBundle delivers the transferred task set, inherited role, and
// read-only memory/transcript pointers to the successor session.
type SessionTakeoverBundle struct {
	Project                string                `json:"project"`
	ProjectName            string                `json:"project_name,omitempty"`
	PreviousOwnerAlias     string                `json:"previous_owner_alias"`
	PreviousOwnerPlatform  string                `json:"previous_owner_platform,omitempty"`
	PreviousOwnerRole      string                `json:"previous_owner_role,omitempty"`
	PreviousMachineName    string                `json:"previous_machine_name,omitempty"`
	PreviousOwnerWasMaster bool                  `json:"previous_owner_was_master,omitempty"`
	PreviousOwnerRetired   bool                  `json:"previous_owner_retired,omitempty"`
	NewOwnerAlias          string                `json:"new_owner_alias"`
	NewOwnerPlatform       string                `json:"new_owner_platform,omitempty"`
	NewOwnerRole           string                `json:"new_owner_role,omitempty"`
	NewMachineName         string                `json:"new_machine_name,omitempty"`
	CrossMachine           bool                  `json:"cross_machine,omitempty"`
	HandoffBrief           *HandoffBrief         `json:"handoff_brief,omitempty"`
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
	UnsettledTaskIDs       []string              `json:"unsettled_task_ids,omitempty"`
	MemoryPaths            []string              `json:"memory_paths,omitempty"`
	PreviousSessionLog     string                `json:"previous_session_log,omitempty"`
}

// TaskRequest carries scalar-only fields for `team task` operations so
// team.Request remains Go-comparable.
type TaskRequest struct {
	ID          string `json:"id,omitempty"`
	Title       string `json:"title,omitempty"`
	TitleSet    bool   `json:"title_set,omitempty"`
	State       string `json:"state,omitempty"`
	StateSet    bool   `json:"state_set,omitempty"`
	Owner       string `json:"owner,omitempty"`
	OwnerSet    bool   `json:"owner_set,omitempty"`
	Reviewer    string `json:"reviewer,omitempty"`
	ReviewerSet bool   `json:"reviewer_set,omitempty"`
	Deps        string `json:"deps,omitempty"`
	DepsSet     bool   `json:"deps_set,omitempty"`
	SpecRef     string `json:"spec_ref,omitempty"`
	SpecRefSet  bool   `json:"spec_ref_set,omitempty"`
	Summary     string `json:"summary,omitempty"`
	SummarySet  bool   `json:"summary_set,omitempty"`
	GroupID     string `json:"group_id,omitempty"`
	GroupIDSet  bool   `json:"group_id_set,omitempty"`
	Note        string `json:"note,omitempty"`
	Version     int64  `json:"version,omitempty"`
	Decision    string `json:"decision,omitempty"`
	ReadyOnly   bool   `json:"ready_only,omitempty"`
	Enabled     bool   `json:"enabled,omitempty"`
}

// BatchInboxItem holds the result of reading one message ID in a batch inbox call.
type BatchInboxItem struct {
	ID               string   `json:"id"`
	OK               bool     `json:"ok"`
	RecipientChecked bool     `json:"recipient_checked,omitempty"`
	Message          *Message `json:"message,omitempty"`
	Error            string   `json:"error,omitempty"`
}

// BatchAckItem holds the result of acknowledging one message ID in a batch ack call.
type BatchAckItem struct {
	ID          string `json:"id"`
	OK          bool   `json:"ok"`
	State       string `json:"state,omitempty"`
	Disposition string `json:"disposition,omitempty"`
	WorkStage   string `json:"work_stage,omitempty"`
	AnomalyKind string `json:"anomaly_kind,omitempty"`
	WorkNote    string `json:"work_note,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Task represents one project-scoped ledger item. Member aliases are exposed
// instead of internal member or native session IDs.
type Task struct {
	TaskID           string   `json:"task_id"`
	Project          string   `json:"project"`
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

// TaskEvent is one append-only audit entry for a task ledger mutation.
type TaskEvent struct {
	ID         int64  `json:"id"`
	TaskID     string `json:"task_id"`
	ActorAlias string `json:"actor_alias,omitempty"`
	Kind       string `json:"kind"`
	Detail     string `json:"detail,omitempty"`
	Version    int64  `json:"version"`
	At         int64  `json:"at"`
}

// TaskMessageRef exposes metadata-only references to messages linked with a task.
// Message bodies, scopes, and acceptance criteria are never included.
type TaskMessageRef struct {
	MessageID      string `json:"message_id"`
	Seq            int64  `json:"seq"`
	From           string `json:"from,omitempty"`
	To             string `json:"to,omitempty"`
	State          string `json:"state"`
	DeliveryMethod string `json:"delivery_method,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

// TaskSummary provides compact read-only counts attached to active whoami and
// status responses for master, tracker, and active reviewers.
type TaskSummary struct {
	Total         int64 `json:"total"`
	Todo          int64 `json:"todo,omitempty"`
	Ready         int64 `json:"ready,omitempty"`
	InProgress    int64 `json:"in_progress,omitempty"`
	Blocked       int64 `json:"blocked,omitempty"`
	InReview      int64 `json:"in_review,omitempty"`
	Done          int64 `json:"done,omitempty"`
	Cancelled     int64 `json:"cancelled,omitempty"`
	MyReviewCount int64 `json:"my_review_count,omitempty"`
}
