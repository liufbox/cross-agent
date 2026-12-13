# Cross Agent

在同一台 Windows 电脑上用 Codex 桌面和 Claude Code 原生会话协作。每个会话拥有独立身份，由用户指定一个主控。项目保存绑定、消息和回执。当前版本适合小型协作验证。

## 首次创建项目

在仓库根目录使用 PowerShell，预先安装 Go 和相应原生客户端。

```powershell
go build -o bin/agentlink.exe ./cmd/agentlink
go build -o bin/labcheck.exe ./cmd/labcheck
$manifest = ./scripts/New-ProbeProject.ps1 -ProjectName '示例项目' -Addr 127.0.0.1:17862
./scripts/Resume-ProbeProject.ps1 -Manifest $manifest -EnableCodex -EnableLogon
$manifest
```

保留输出的项目清单路径。打开同目录的 `invitations.md`，给每个新会话或已运行的老会话粘贴对应平台的一个独立编号。按[操作指南](docs/probe.md)完成通道接入、身份挑战和主控指定。切勿在聊天中粘贴令牌、绑定文件或快照内容。

## 机器重新登录后

启用登录恢复的项目会启动中心服务和已配置的 Codex 适配器。直接打开原 Codex 线程。每个 Claude 会话从原工作目录用自己的编号启动，按原生提示确认 Channel。下例中的变量在新终端需要重新指定。

```powershell
$manifest = '此前保存的 public.json 完整路径'
& '仓库完整路径\scripts\Resume-ClaudeSession.ps1' -Manifest $manifest -Slot claude-1
```

回到原项目不需要新邀请。旧会话首次加入指定项目，或恢复时重新核实身份，均可使用该编号的 `connect` 命令。每个项目使用自己的清单，显示名相同也不会自动合并。

## 检查项目

在仓库目录执行以下命令。它只显示汇总数字，不输出会话标识、消息正文或凭据。

```powershell
$p = Get-Content -Raw -Encoding UTF8 -LiteralPath $manifest | ConvertFrom-Json
& $p.executable inspect --addr $p.addr --project $p.project_id --admin-file (Join-Path $p.directory 'admin.token') | ./bin/labcheck.exe
```

`ok` 为真表示恰有一位主控，没有 PENDING 成员和未确认消息。它不保证原生客户端实时在线，也不表示业务已验收。若投递结果为 UNKNOWN，应先核实原会话再决定是否需要补发。

详见[需求规格](docs/spec.md)、[技术方案](docs/design.md)和[实测记录](docs/probe-report.md)。Antigravity 已有适配器，其真实模型会话收发仍待验证。
