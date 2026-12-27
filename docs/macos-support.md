# macOS 支持说明（Step 1 预览版）

> [!NOTE]
> 本文档对应分支 `feat/macos-support` 的 **Step 1 最小可用适配**。当前已在 Windows 上完成 `darwin/arm64` 与 `darwin/amd64` 交叉编译与 `go test -c` 测试编译校验，并配置了 GitHub Actions `macos-latest` CI；**尚未在真实 Mac 上完成实机桌面验收**。

## 1. Step 1 已实现内容

- **Go 平台层（零 CGO，纯 Go）**：
  - `cmd/agentlink/disk_space_unix.go`：基于 `golang.org/x/sys/unix.Statfs` 的磁盘可用空间探测。
  - `cmd/agentlink/team_start_unix.go`：`Setsid: true` 后台守护启动 `team serve`。
  - `cmd/agentlink/team_approval_darwin.go` & `cmd/agentlink/team_lan_confirm_darwin.go`：基于 `osascript`（严格经 `on run argv` 传参，零字符串插值）实现主控切换、移出、接管、瘦身换班及中心迁移确认弹窗。
  - `cmd/agentlink/team_notify_darwin.go`：macOS 桌面通知（`display notification`）。
  - `cmd/agentlink/team_claude_control_darwin.go`：`Terminal.app` 启动 Claude、`unix.Kill` + `/bin/ps` 存活检测、`choose folder` 目录选择器、管理员移出确认。
  - `cmd/agentlink/team_cli_invoke.go` & `dashboard.html` `cliInvoke()`：macOS/Linux 绝对路径自动生成 POSIX 单引号命令，Windows 保持原 `& '...'` 语法不变。
- **安装、启动与测试脚本**：
  - `scripts/install-macos.sh`：默认安装至 `~/Applications/AgentLink`，数据保留在 `~/Library/Application Support/AgentLink/team`（不覆盖 `team.db`），自动清除 `com.apple.quarantine`，可选写入 `~/.local/bin/agentlink` 软链与 `~/Library/LaunchAgents/com.agentlink.team.serve.plist`。
  - `scripts/start-agentlink.sh`：交互式启动菜单（菜单 `1` / `2` / `9` / `18` / `h`），支持 `pbcopy` 复制统一加入提示。
  - `scripts/test-macos-scripts.sh`：Shell 语法检查与隔离安装/提示词冒烟测试。
- **打包与 CI**：
  - `scripts/Build-Portable-MacOS.ps1`：在 Windows 上一键交叉编译并打 `.tar.gz` 便携包（自动确保 `.sh` 为 LF）。
  - `.github/workflows/macos-ci.yml`：在 `macos-latest` 自动跑 `go vet`、全量 Go 测试、`test-macos-scripts.sh` 及双架构构建校验。

## 2. 在 Windows 上构建 macOS 预览包

> **工具链要求**：macOS 15+ 要求 Mach-O 二进制包含 `LC_UUID`；请使用 **Go 1.23+**（CI 与当前 Windows 构建环境均使用 Go 1.25）。

```powershell
# Apple Silicon (M1/M2/M3/M4)
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\Build-Portable-MacOS.ps1 -Arch arm64 -OutputPath .\.local\macos-verify\AgentLink-macos-arm64.tar.gz

# Intel Mac
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\Build-Portable-MacOS.ps1 -Arch amd64 -OutputPath .\.local\macos-verify\AgentLink-macos-amd64.tar.gz
```

## 3. 在真实 Mac 上安装与运行（待实机验收）

```bash
mkdir -p ~/Downloads/AgentLink-pkg
tar -xzf AgentLink-macos-arm64.tar.gz -C ~/Downloads/AgentLink-pkg
xattr -dr com.apple.quarantine ~/Downloads/AgentLink-pkg
bash ~/Downloads/AgentLink-pkg/scripts/install-macos.sh
~/Applications/AgentLink/scripts/start-agentlink.sh
```

## 4. Step 2 真机验收清单（待完成）

1. 在 `macos-latest` CI 跑通全量 Go 测试与 `scripts/test-macos-scripts.sh`。
2. 在真实 Mac（Apple Silicon）核验：`team.db` WAL/锁稳定性、`osascript` 确认弹窗与通知权限、`choose folder` 目录选择、`Terminal.app` 一键新开 Claude 会话。
3. 核验 macOS 版 Codex / Claude Code / Antigravity 的实际数据目录、Hook 路径及 `team_agy_parent` 进程树识别。
4. 与 Windows 机器跨机 mTLS 联调（`agt1:` 自动发现与 `agl1:` 直连、中心机 ↔ 参与机双向收发与任务账本）。
5. 视需要补充正式代码签名 / 公证（Notarization）或 Homebrew 分发。
