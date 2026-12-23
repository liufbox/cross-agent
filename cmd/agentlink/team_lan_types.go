package main

import (
	"context"
	"time"

	"agentlink/internal/team"
)

const (
	lanProtocolVersion   = 1
	lanProtocolHeader    = "X-AgentLink-LAN-Protocol"
	teamLanLocalPath     = "/v1/team/lan"
	lanDefaultListenAddr = "0.0.0.0:46172"
)

type lanLocalRequest struct {
	Op           string                `json:"op"`
	Project      string                `json:"project,omitempty"`
	Name         string                `json:"name,omitempty"`
	Code         string                `json:"code,omitempty"`
	DirectoryURL string                `json:"directory_url,omitempty"`
	MachineID    string                `json:"machine_id,omitempty"`
	FilePath     string                `json:"file_path,omitempty"`
	AdminSecret  string                `json:"admin_secret,omitempty"`
	Machines     []string              `json:"machines,omitempty"`
	RotateToken  bool                  `json:"rotate_token,omitempty"`
	Force        bool                  `json:"force,omitempty"`
	Retire       bool                  `json:"retire,omitempty"`
	Activate     bool                  `json:"activate,omitempty"`
	BackupOn     bool                  `json:"backup_on,omitempty"`
	BackupNow    bool                  `json:"backup_now,omitempty"`
	FromPackage  bool                  `json:"from_package,omitempty"`
	Snapshot     *team.ProjectSnapshot `json:"snapshot,omitempty"`
}

type lanLocalResponse struct {
	OK                 bool                    `json:"ok"`
	Error              string                  `json:"error,omitempty"`
	MachineID          string                  `json:"machine_id,omitempty"`
	MachineName        string                  `json:"machine_name,omitempty"`
	ListenAddr         string                  `json:"listen_addr,omitempty"`
	TeamCode           string                  `json:"team_code,omitempty"`
	JoinCode           string                  `json:"join_code,omitempty"`
	BackupPath         string                  `json:"backup_path,omitempty"`
	LanProtocolVersion int                     `json:"lan_protocol_version,omitempty"`
	Registered         bool                    `json:"registered"`
	TeamConfig         *team.LanTeamConfig     `json:"team_config,omitempty"`
	ProjectConfig      *team.LanProjectConfig  `json:"project_config,omitempty"`
	SharedProjects     []team.LanProjectConfig `json:"shared_projects,omitempty"`
	TeamMachines       []team.LanMachine       `json:"team_machines,omitempty"`
	RemoteProjects     []team.RemoteProject    `json:"remote_projects,omitempty"`
	StagedOutbox       []team.OutboxItem       `json:"staged_outbox,omitempty"`
	Backups            []team.LanBackupState   `json:"backups,omitempty"`
	Snapshot           *team.ProjectSnapshot   `json:"snapshot,omitempty"`
}

type lanProjectsReply struct {
	Projects []team.LanProjectSummary `json:"projects"`
}

type lanAttachRequest struct {
	Project     string `json:"project"`
	JoinToken   string `json:"join_token"`
	MachineName string `json:"machine_name,omitempty"`
}

type lanAttachReply struct {
	ProjectConfig team.LanProjectConfig `json:"project_config"`
}

type lanPollDispatchRequest struct {
	Project   string `json:"project"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

type lanPollDispatchReply struct {
	Pending  []team.PendingDispatch `json:"pending"`
	Version  int64                  `json:"version"`
	LanEpoch int64                  `json:"lan_epoch"`
}

type lanSnapshotRequest struct {
	Project string `json:"project"`
}

type lanBackupPullRequest struct {
	Project       string `json:"project"`
	SinceVersion  int64  `json:"since_version"`
	SinceLanEpoch int64  `json:"since_lan_epoch"`
}

type lanMigratePullRequest struct {
	Project           string `json:"project"`
	TargetMachineName string `json:"target_machine_name,omitempty"`
}

type lanAGYBeginChallengeRequest struct {
	Project  string `json:"project"`
	MemberID string `json:"member_id"`
}

type lanAGYBeginChallengeReply struct {
	Pointer string `json:"pointer"`
}

type lanManagerCallbacks struct {
	localHandle       func(context.Context, team.Request) (team.Response, error)
	onRemotePending   func(project string, items []team.PendingDispatch)
	confirmMigrate    func(projectName, targetMachineName, targetMachineID string) error
	readLocalSnapshot func(ctx context.Context, project string) (*team.DashboardProject, error)
	now               func() time.Time
	onWakeLocal       func()
}
