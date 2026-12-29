package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"agentlink/internal/team"
)

const (
	lanProtocolVersion   = 1
	lanProtocolHeader    = "X-AgentLink-LAN-Protocol"
	lanDataRevHeader     = "X-AgentLink-Data-Rev"
	teamLanLocalPath     = "/v1/team/lan"
	lanDefaultListenAddr = "0.0.0.0:46172"
	lanMaxSnapshotBytes  = 64 << 20
	lanMigrateTimeout    = 120 * time.Second
)

type lanLocalRequest struct {
	Op           string                `json:"op"`
	Project      string                `json:"project,omitempty"`
	Name         string                `json:"name,omitempty"`
	Code         string                `json:"code,omitempty"`
	DirectoryURL string                `json:"directory_url,omitempty"`
	MachineID    string                `json:"machine_id,omitempty"`
	MachineName  string                `json:"machine_name,omitempty"`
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
	DirectoryURL       string                  `json:"directory_url,omitempty"`
	PackageDirectoryURL string                 `json:"package_directory_url,omitempty"`
	LanProtocolVersion int                     `json:"lan_protocol_version,omitempty"`
	Registered         bool                    `json:"registered"`
	TeamConfig         *team.LanTeamConfig     `json:"team_config,omitempty"`
	ProjectConfig      *team.LanProjectConfig  `json:"project_config,omitempty"`
	SharedProjects     []team.LanProjectConfig `json:"shared_projects,omitempty"`
	TeamMachines       []team.LanMachine       `json:"team_machines,omitempty"`
	RemoteProjects     []team.RemoteProject    `json:"remote_projects,omitempty"`
	StagedOutbox       []team.OutboxItem       `json:"staged_outbox,omitempty"`
	StagedOutboxCount  int                     `json:"staged_outbox_count,omitempty"`
	Warning            string                  `json:"warning,omitempty"`
	Backups               []team.LanBackupState `json:"backups,omitempty"`
	Snapshot              *team.ProjectSnapshot `json:"snapshot,omitempty"`
	RemoteProjectSnapshot *team.DashboardProject `json:"remote_project_snapshot,omitempty"`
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
	Project     string   `json:"project"`
	TimeoutMS   int      `json:"timeout_ms,omitempty"`
	MachineName string   `json:"machine_name,omitempty"`
	KnownIDs    []string `json:"known_ids,omitempty"`
}

type lanPollDispatchReply struct {
	Pending  []team.PendingDispatch `json:"pending"`
	Version  int64                  `json:"version"`
	LanEpoch int64                  `json:"lan_epoch"`
}

type lanSnapshotRequest struct {
	Project     string `json:"project"`
	MachineName string `json:"machine_name,omitempty"`
}

type lanBackupPullRequest struct {
	Project       string `json:"project"`
	SinceVersion  int64  `json:"since_version"`
	SinceLanEpoch int64  `json:"since_lan_epoch"`
	SinceDataRev  string `json:"since_data_rev,omitempty"`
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

// teamLanFriendlyError maps common LAN errors to crisp, actionable Chinese
// messages without echoing secrets or join/team codes.
func teamLanFriendlyError(err error) string {
	if err == nil {
		return ""
	}
	var mismatch *lanProtocolMismatchError
	if errors.As(err, &mismatch) {
		return fmt.Sprintf("局域网协议版本不兼容（本机 v%d，远端 v%d），请将相关机器升级到同一版本后再试。", mismatch.LocalVersion, mismatch.RemoteVersion)
	}
	var httpErr *lanHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.StatusCode {
		case http.StatusUpgradeRequired:
			return "局域网协议版本不兼容，请将相关机器升级到同一版本后再试。"
		case http.StatusForbidden:
			return "本机无权访问该项目，或项目邀请码已失效/被作废。请向项目托管机索取最新 agl1: 项目邀请码。"
		case http.StatusUnauthorized:
			return "机器身份证书校验失败，请确认设备证书未损坏并重新粘贴项目邀请码。"
		case http.StatusRequestEntityTooLarge:
			return "项目快照体积超出上限（64 MiB），请清理历史消息或改用离线导出导入。"
		}
	}
	raw := strings.TrimSpace(err.Error())
	low := strings.ToLower(raw)
	switch {
	case strings.Contains(low, "agt1:") || strings.Contains(low, "agl1:") || strings.Contains(low, "agj1:"):
		return "局域网凭证或口令格式无效（出于安全原因不回显原始内容），请重新复制后重试。"
	case strings.Contains(low, "upgrade_required") || strings.Contains(low, "protocol version mismatch") || strings.Contains(low, "426"):
		return "局域网协议版本不兼容，请将相关机器升级到同一版本后再试。"
	case strings.Contains(low, "revoked"):
		return "该机器或邀请码已被移除/作废，请联系项目托管机重新发起邀请。"
	case strings.Contains(low, "retired"):
		return "该项目已迁移并在旧中心机退役，只读历史仍可查看，请连接到新中心机继续协作。"
	case strings.Contains(low, "cannot disable lan sharing"):
		return "仍有活跃的对端机器或远端成员，无法直接关闭共享；请先通知对方退出，或使用 --force 强制关闭。"
	case strings.Contains(low, "no rfc 1918"):
		return "未检测到可用的局域网私网 IPv4 地址（10.x / 172.16-31.x / 192.168.x），请检查网络连接。"
	case strings.Contains(low, "too_large") || strings.Contains(low, "exceeds size limit"):
		return "传输内容超出大小限制（64 MiB），请减少体积或检查文件内容。"
	case strings.Contains(low, "connection refused") || strings.Contains(low, "dial tcp"):
		return "无法连接到目标机器或注册服务器，请确认对方已启动 AgentLink、位于同一局域网且未被防火墙拦截。"
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded"):
		return "局域网请求超时，请检查网络连通性、对方是否在线后重试。"
	case strings.Contains(low, "eof"):
		return "连接被远端提前中断，请确认对方服务正在运行后重试。"
	case strings.Contains(low, "403") || strings.Contains(low, "not authorized") || strings.Contains(low, "forbidden"):
		return "访问被拒绝（403）：请确认本机已通过项目托管机邀请码接入且未被移除。"
	case strings.Contains(low, "operator denied") || strings.Contains(low, "cancelled") || strings.Contains(low, "canceled"):
		return "操作已在中心机取消或被拒绝，未发生状态变更。"
	default:
		return raw
	}
}
