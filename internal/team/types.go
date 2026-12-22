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
	BusyNoticeID      string           `json:"busy_notice_id,omitempty"`
	QueuedRemaining   int64            `json:"queued_remaining,omitempty"`
	ExitPlatform      string           `json:"-"`
	ExitNative        string           `json:"-"`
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
	DeliveryMethod     string `json:"delivery_method,omitempty"`
	ClaimedAt          int64  `json:"claimed_at,omitempty"`
	CallMS             *int64 `json:"call_ms,omitempty"`
	ResultRetried      *bool  `json:"result_retried,omitempty"`
	ClaimUntil         int64  `json:"claim_until,omitempty"`
	AckedAt            int64  `json:"acked_at,omitempty"`
	ConsumedAt         int64  `json:"consumed_at,omitempty"`
	UnknownReason      string `json:"unknown_reason,omitempty"`
	UnknownAt          int64  `json:"unknown_at,omitempty"`
	UnknownFrom        string `json:"unknown_from,omitempty"`
	UnknownWaitSeconds *int64 `json:"unknown_wait_seconds,omitempty"`
	LateAckAt          int64  `json:"late_ack_at,omitempty"`
}
