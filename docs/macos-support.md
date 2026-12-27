# macOS 支持说明

> [!NOTE]
> 本文档对应分支 `feat/macos-support`。核心 Go 平台适配、Codex/Claude 通道脚本、POSIX 父进程守护、卸载脚本及真实二进制回环 E2E 冒烟均已在 **GitHub Actions `macos-latest`（Apple Silicon 实机 runner）** 持续验证；**物理 Mac 桌面 GUI 交互与跨机联调仍待实机验收**。

## 1. 已实现内容（零 CGO，纯 Go）

- **Go 平台层**：
  - `cmd/agentlink/disk_space_unix.go`：基于 `golang.org/x/sys/unix.Statfs` 的磁盘可用空间探测。
  - `cmd/agentlink/team_start_unix.go`：`Setsid: true` 后台守护启动 `team serve`。
  - `cmd/agentlink/team_agy_parent_unix.go`：POSIX `kill(pid, 0)` + `ppid==1` 孤儿检测，用于 AGY Sidecar 随父进程退出。
  - `cmd/agentlink/team_approval_darwin.go` & `cmd/agentlink/team_lan_confirm_darwin.go`：基于 `osascript`（严格经 `on run argv` 传参，零字符串插值）实现主控切换、移出、接管、瘦身换班及中心迁移确认弹窗。
  - `cmd/agentlink/team_notify_darwin.go`：macOS 桌面通知（`display notification`）。
  - `cmd/agentlink/team_claude_control_darwin.go`：`Terminal.app` 启动 Claude、`unix.Kill` + `/bin/ps` 存活检测、`choose folder` 目录选择器、管理员移出确认。
  - `cmd/agentlink/team_dispatch.go`（`verifiedDarwinCodex`）：支持 macOS 上按优先级发现 `codex`（`/Applications/Codex.app/Contents/Resources/codex`、`~/Applications/Codex.app/Contents/Resources/codex`、`/opt/homebrew/bin/codex`、`/usr/local/bin/codex`、`~/.local/bin/codex`、`PATH`），校验 `codex queue --help` 能力并复用 `codex-path-cache.json`。
  - `cmd/agentlink/team_cli_invoke.go` & `dashboard.html` `cliInvoke()`：macOS/Linux 绝对路径自动生成 POSIX 单引号命令（含 `AGENTLINK_HOME='...'`），Windows 保持原 PowerShell `& '...'` 语法不变。
  - `cmd/agentlink/team.go` & `cmd/agentlink/team_claude_control.go`：在 macOS 上自动生成 `start-team-claude.sh` 恢复命令、并通过 `/bin/bash start-team-claude.sh` 在 `Terminal.app` 中新开/恢复 Claude 通道会话。
- **安装、启动与卸载脚本（兼容 macOS 自带 `/bin/bash` 3.2+，纯 LF）**：
  - `scripts/install-macos.sh`：默认安装至 `~/Applications/AgentLink`，数据保留在 `~/Library/Application Support/AgentLink/team`（不覆盖 `team.db`），自动清除 `com.apple.quarantine`，可选写入 `~/.local/bin/agentlink` 软链与 `~/Library/LaunchAgents/com.agentlink.team.serve.plist`；支持 `--uninstall`（卸除程序/LaunchAgent/匹配软链，保留 `team.db`）。
  - `scripts/start-agentlink.sh`：交互式启动菜单（`1` 创建项目、`2` 复制统一加入提示、`7` 启动/恢复 Claude 通道、`9` 打开项目看板、`18` 局域网跨机协作、`h` 健康检查），支持 `pbcopy` 复制；修复了菜单 `18.3` 的 `--directory` 参数名。
  - `scripts/start-team-claude.sh`：生成 `700` 权限会话目录及 `mcp.json` / `settings.json`，自动注入 `mcp__agentlink__*` 权限和标题 Hook，支持 `--session` 恢复与 `--dry-run`。
- **测试、打包与 CI**：
  - `scripts/test-macos-scripts.sh`：Bash 语法检查、带空格路径安装、`--print-join-prompt`、`start-team-claude.sh --dry-run` JSON 与 `700` 权限校验、`--uninstall` 保留 `team.db` 校验。
  - `scripts/test-macos-e2e.sh`：真实 Mach-O 二进制回环 E2E 冒烟（`agentlink-registry` + 双节点 `team serve` + `team-init` + `register` + 互相发现 + 看板 `/snapshot` + `unregister` + `start-team-claude.sh --dry-run`）。
  - `scripts/Build-Portable-MacOS.ps1`：在 Windows 上一键交叉编译并打 `.tar.gz` 便携包（自动转 LF）及 `.sha256` 校验文件。
  - `.github/workflows/macos-ci.yml`：在 `macos-latest` 自动跑 `go vet`、全量 Go 测试、`test-macos-scripts.sh`、`test-macos-e2e.sh`，并构建上传 `agentlink-macos-packages`（含 `arm64` / `amd64` tar.gz 与 `SHA256SUMS.txt`）。

## 2. 验证状态

### 已在真实 Apple Silicon CI（`macos-latest`）验证
- `go vet ./cmd/... ./internal/...` 与全量 `go test`（含 macOS Codex 发现/缓存、POSIX 父进程守护、Darwin `osascript`/通知/目录选择/Claude 启动参数测试）。
- `scripts/test-macos-scripts.sh`（带空格路径安装、`start-team-claude.sh --dry-run`、`--uninstall` 数据保留）。
- `scripts/test-macos-e2e.sh`（真实 `agentlink` + `agentlink-registry` 双节点回环发现与看板 `/snapshot`）。
- `darwin/arm64` 与 `darwin/amd64` 零 CGO 打包及 `SHA256SUMS.txt` 校验。

### 待物理 Mac 实机验收
1. 桌面 TCC 弹窗权限、`osascript` 确认框、`choose folder` 目录选择与桌面通知实际展示。
2. `Terminal.app` 一键新开/恢复 Claude 会话窗口聚焦与 `/mcp` Channel 加载。
3. 真实 macOS 版 Codex Desktop / CLI、Claude Code 与 Antigravity 的端到端消息收发。
4. 物理 Mac ↔ Windows 局域网/跨机 mTLS 联调（`agt1:` 自动发现与 `agl1:` 直连、中心机 ↔ 参与机双向收发与任务账本）。
5. 视需要补充正式代码签名 / 公证（Notarization）或 Homebrew 分发。

## 3. 构建与安装

### 在 Windows 上交叉构建 macOS 包（需 Go 1.23+）

```powershell
# Apple Silicon (M1/M2/M3/M4)
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\Build-Portable-MacOS.ps1 -Arch arm64 -OutputPath .\.local\macos-verify\AgentLink-macos-arm64.tar.gz

# Intel Mac
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\Build-Portable-MacOS.ps1 -Arch amd64 -OutputPath .\.local\macos-verify\AgentLink-macos-amd64.tar.gz
```

也可直接从 GitHub Actions `macOS CI` 运行结果的 Artifacts 下载 `agentlink-macos-packages`（含 `SHA256SUMS.txt`）。

### 在 Mac 上安装、启动与卸载

```bash
# 安装
mkdir -p ~/Downloads/AgentLink-pkg
tar -xzf AgentLink-macos-arm64.tar.gz -C ~/Downloads/AgentLink-pkg
xattr -dr com.apple.quarantine ~/Downloads/AgentLink-pkg
bash ~/Downloads/AgentLink-pkg/scripts/install-macos.sh

# 启动菜单
~/Applications/AgentLink/scripts/start-agentlink.sh

# 卸载（默认保留 ~/Library/Application Support/AgentLink/team/team.db）
bash ~/Applications/AgentLink/scripts/install-macos.sh --uninstall
```
