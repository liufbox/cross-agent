# AgentLink AI 操作说明（便携包版）

本文件面向在 Windows x64 电脑上读取本便携包的 AI 助手（Codex / Claude Code / Antigravity）。用户可让你阅读本文件，协助完成纯本机启用、跨机中心机部署、跨机参与机接入、热备/迁移、覆盖升级或日常排查。

> 人类用户的图形界面与菜单完整说明见同目录 `使用手册.html`。所有 PowerShell 示例均兼容 **Windows PowerShell 5.1**（不要使用 `&&` 或 `||`）。

---

## 零、AI 一键自动安装、升级与入队速查（新机 / 老机升级首选）

若用户让你按本文件自动完成**新机安装**或**老机平滑升级**与入队（设 `$pkg` 为本文件所在的解压目录），请按以下 5 步执行：

1. **自动检测是「新机安装」还是「老机升级」**（优先复用既有安装目录，避免开始菜单/计划任务路径冲突）：
   ```powershell
   $pkgFull = [System.IO.Path]::GetFullPath($pkg).TrimEnd('\')
   $targetDir = ''
   # 1) 优先从运行中的 AgentLink Team 进程定位
   $procs = @(Get-CimInstance Win32_Process -Filter "Name='agentlink.exe'" -ErrorAction SilentlyContinue | Where-Object {
       $_.ExecutablePath -and ([string]$_.CommandLine -match '\bteam\s+(serve|dashboard|watch|channel)\b')
   })
   if ($procs.Count -gt 0) {
       $targetDir = Split-Path -Parent (Split-Path -Parent $procs[0].ExecutablePath)
   }
   # 2) 其次从开始菜单快捷方式定位
   if (-not $targetDir) {
       $lnk = Join-Path ([Environment]::GetFolderPath('Programs')) 'AgentLink.lnk'
       if (Test-Path -LiteralPath $lnk -PathType Leaf) {
           $sh = New-Object -ComObject WScript.Shell
           try { $wd = [string]$sh.CreateShortcut($lnk).WorkingDirectory } finally { [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($sh) }
           if ($wd -and (Test-Path -LiteralPath (Join-Path $wd 'bin\team\agentlink.exe') -PathType Leaf)) { $targetDir = $wd }
       }
   }
   # 3) 再次从用户 PATH 中的 agentlink 命令定位
   if (-not $targetDir) {
       $cmd = Get-Command agentlink -ErrorAction SilentlyContinue
       if ($cmd -and $cmd.Source -and ($cmd.Source -like '*\bin\team\agentlink.exe')) {
           $targetDir = Split-Path -Parent (Split-Path -Parent $cmd.Source)
       }
   }
   $isUpgrade = $false
   if ($targetDir) {
       $tFull = [System.IO.Path]::GetFullPath($targetDir).TrimEnd('\')
       if (-not $tFull.StartsWith($pkgFull + '\', [System.StringComparison]::OrdinalIgnoreCase)) {
           $targetDir = $tFull
           $isUpgrade = $true
       } else {
           $targetDir = ''
       }
   }
   if (-not $targetDir) {
       $targetDir = Join-Path $env:LOCALAPPDATA 'AgentLink'
   }
   Write-Output ("MODE=" + $(if ($isUpgrade) { 'UPGRADE' } else { 'FRESH_INSTALL' }) + " TARGET=$targetDir")
   ```
2. **先向用户确认 1 句**（严守第一节安全红线：**严禁在对话中读取、打印或回显任何 `agl1:` 项目邀请码**）：
   - 告知已识别为「新机安装到 `$targetDir`」或「平滑升级既有目录 `$targetDir`（保留 `%APPDATA%\AgentLink\team` 全部项目数据、机器身份与正在运行的 `team channel` 会话）」；
   - 仅检查 `(Test-Path -LiteralPath (Join-Path $pkg 'registry-server.txt') -PathType Leaf)` 是否为 `True`：该文件仅含无敏感信息的中心注册服务器地址，若存在，询问用户是否写入本机中心注册服务器配置（**0 入站端口、不修改防火墙、不自动加入任何具体项目**）；若不存在，按第一节第 3 条确认使用场景。
3. **校验压缩包完整性**：执行第二节第 1 条的 `SHA256SUMS.txt` 校验，确认 `SHA256 check failed count: 0`。
4. **执行新安装或平滑升级，并拉起新版后台服务**：
   - 若 `$isUpgrade` 为 `True`（平滑升级）：
     ```powershell
     # 仅停止目标目录下的旧 team serve 与 team dashboard；不要结束运行中的 team channel / watch / agy-sidecar
     $oldExe = Join-Path $targetDir 'bin\team\agentlink.exe'
     $toStop = @(Get-CimInstance Win32_Process -Filter "Name='agentlink.exe'" -ErrorAction SilentlyContinue | Where-Object {
         $_.ExecutablePath -and
         [string]::Equals([System.IO.Path]::GetFullPath($_.ExecutablePath), $oldExe, [System.StringComparison]::OrdinalIgnoreCase) -and
         ([string]$_.CommandLine -match '\bteam\s+(serve|dashboard)\b')
     })
     foreach ($p in $toStop) { Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue }
     Start-Sleep -Seconds 2
     # 备份现有 team.db（严禁删除 team.db / WAL / machine-id.{key,pem}）
     $dataDir = if ($env:AGENTLINK_HOME) { $env:AGENTLINK_HOME } else { Join-Path $env:APPDATA 'AgentLink\team' }
     $dbFile = Join-Path $dataDir 'team.db'
     if (Test-Path -LiteralPath $dbFile -PathType Leaf) {
         $bak = Join-Path $dataDir ('team.db.bak-' + (Get-Date -Format 'yyyyMMdd-HHmmss'))
         Copy-Item -LiteralPath $dbFile -Destination $bak -Force
     }
     ```
   - 运行无人值守安装 / 覆盖升级（锁定的旧 `agentlink.exe` 会自动重命名备份后写入新版，同时自动复制包内可选的 `registry-server.txt`、更新快捷方式/用户 `PATH`/登录计划任务）：
     ```powershell
     powershell -NoProfile -ExecutionPolicy Bypass -File (Join-Path $pkg 'scripts\Install-AgentLink.ps1') -NonInteractive -InstallDir $targetDir
     ```
   - 拉起新版后台服务：
     ```powershell
     $exe = Join-Path $targetDir 'bin\team\agentlink.exe'
     if (Get-ScheduledTask -TaskName 'AgentLink Team Service' -ErrorAction SilentlyContinue) {
         Start-ScheduledTask -TaskName 'AgentLink Team Service'
     } else {
         Start-Process -WindowStyle Hidden -FilePath $exe -ArgumentList 'team','serve','--existing'
     }
     Start-Sleep -Seconds 3
     ```
5. **检查跨机状态与平滑升级结果**：
   ```powershell
   $exe = Join-Path $targetDir 'bin\team\agentlink.exe'
   # 仅在用户确认需要配置包内中心注册服务器地址时执行（可选，纯地址簿，无团队码）：
   if (Test-Path -LiteralPath (Join-Path $targetDir 'registry-server.txt') -PathType Leaf) {
       & $exe team lan set-directory --from-package
   }
   & $exe team lan status
   & $exe team health
   ```
   向用户汇报：本次是新装还是升级、安装目录、`directory_url`、`listen_addr`（未共享项目时应为空，即 0 入站端口）、已共享/已挂载项目列表。老机覆盖升级会自动保留 `team.db` 与 `machine-id.{key,pem}`、自动继承旧版 `directory_url`，并将已加入项目的活跃远端机器补录进 `lan_peers`，现有会话无需重贴邀请码。

   > **提示词去本地化与 `runtime-exe.json` 受控登记**：看板/启动器生成的可转发提示词不再写死生成者本机路径或 PowerShell `&` 前缀，而是引导会话先只读读取本机受控登记 `%APPDATA%\AgentLink\team\runtime-exe.json`（自定义 `AGENTLINK_HOME` 读该目录下同名文件）锁定 `$EXE` 后再执行 `team health`（核对 `service_compatible` 与 `executable_match`）。`team serve`、看板、启动器和安装器会在服务确定不存在（或与存活服务同路径）时自动维护该文件，不依赖 `PATH`，也兼容未重启的旧会话与 Git Bash / PowerShell；若出现 `EXECUTABLE_MISMATCH`（`executable_match=false`），请先在安全点关闭旧服务并用同一安装目录重开。

---

## 一、AI 执行前必读

### 1. 路径与变量约定

本文件位于便携包根目录，先设好路径变量（将 `$pkg` 替换为本文件所在的实际解压目录）：

```powershell
$pkg = (Get-Location).Path
$exe = Join-Path $pkg 'bin\team\agentlink.exe'
```

### 2. 安全红线（必须严格遵守）

1. **严禁读取或回显邀请码**：不得使用 `Get-Content` / `cat` / `type` 读取并打印 `agl1:` 项目邀请码的内容到对话上下文或日志中；不得要求用户把 `agl1:` 明文粘贴到对话框。
2. **严禁命令行传码**：绝不使用 `--code` 传邀请码；只允许通过 `--file <路径>` 或 `--code-stdin` 传递。
3. **严禁入库**：不得把真实服务器地址、邀请码文件、快照导出文件、`%APPDATA%\AgentLink` 下的数据文件提交到任何 Git 仓库。
4. **保护本地数据**：覆盖升级时，严禁删除 `%APPDATA%\AgentLink`（必须保留 `team.db` 与 `machine-id.{key,pem}`）。
5. **先确认再变更**：执行配置注册服务器、开启共享、作废邀请码、移除机器、中心迁移或安装开始菜单前，必须先向用户确认角色与目标。

### 3. 先向用户确认 1 句角色

开始操作前，请先确认用户要在当前电脑上执行哪种场景：

- **场景 A：纯本机多 Agent 协调**（不连接任何远程注册服务器，默认模式）
- **场景 B：项目托管机 / 中心机（电脑 A）**（配置可选注册服务器，共享选定项目并生成 `agl1:` 邀请码）
- **场景 C：参与机 / 热备机（电脑 B）**（粘贴托管机发来的 `agl1:` 项目邀请码接入，**0 入站端口**）
- **场景 D：覆盖升级、热备迁移或日常排查**

---

## 二、通用检查与可选安装

### 1. 完整性校验（建议首次解压时执行）

```powershell
Test-Path -LiteralPath $exe -PathType Leaf
$sums = Get-Content -LiteralPath (Join-Path $pkg 'SHA256SUMS.txt') -Encoding UTF8
$failed = 0
foreach ($line in $sums) {
    if ([string]::IsNullOrWhiteSpace($line)) { continue }
    $parts = $line -split '  ', 2
    $target = Join-Path $pkg ($parts[1].Trim().Replace('/', '\'))
    if (-not (Test-Path -LiteralPath $target -PathType Leaf)) {
        Write-Output ("MISSING: " + $parts[1].Trim()); $failed++; continue
    }
    $actual = (Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $parts[0].Trim().ToLowerInvariant()) {
        Write-Output ("MISMATCH: " + $parts[1].Trim()); $failed++
    }
}
Write-Output ("SHA256 check failed count: " + $failed)
```

预期：`True` 且 `SHA256 check failed count: 0`。

### 2. 查看本机当前状态

```powershell
& $exe team lan status
```

说明：若提示 `team service is not running`，表示本地后台服务尚未启动；后续执行 `Start-AgentLink.cmd` 或 `team create` / `team lan set-directory` 会自动拉起服务。

### 3. 可选：新机一键安装或创建快捷方式（须经用户同意）

征得用户同意后，新机推荐让用户双击 `一键安装.cmd`（底层调用 `scripts\Install-AgentLink.ps1`，免管理员、自动体检 Windows x64 / PowerShell 5.1 / 原生客户端、支持 `-InstallDir` 选择安装目录并与数据目录 `%APPDATA%\AgentLink\team` 分离，创建开始菜单/开始屏幕 **AgentLink** 与 **AgentLink 项目看板**、桌面 **AgentLink 项目看板** 快捷方式，并自动将 `<安装目录>\bin\team` 加入当前用户 `PATH`，保留既有 `%...%` 变量）。若由 AI 助手在用户同意后执行无人值守安装，可运行：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File (Join-Path $pkg 'scripts\Install-AgentLink.ps1') -NonInteractive
```

说明：默认安装到 `%LOCALAPPDATA%\AgentLink`，完成后自动将 `bin\team` 加入当前用户 `PATH`（新开终端可直接运行 `agentlink`；当前终端可更新 `$exe = Join-Path $env:LOCALAPPDATA 'AgentLink\bin\team\agentlink.exe'`），且包内若含可选的 `registry-server.txt`，安装脚本会自动一并复制到安装目录。若只需为当前解压目录单独创建入口并配置用户 `PATH`，可双击 `安装到开始菜单.cmd`，或在 PowerShell 中运行：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File (Join-Path $pkg 'scripts\Install-TeamStartMenu.ps1') -Pin -Desktop
```

### 4. 检测包内预置的中心注册服务器地址（可选）

便携包根目录可能预置可选文件 `registry-server.txt`（仅包含中心注册服务器地址，例如 `http://<IP>:18670`，**不含**任何密钥或项目数据）：

```powershell
$regFile = Join-Path $pkg 'registry-server.txt'
$regUrl = if (Test-Path -LiteralPath $regFile -PathType Leaf) { (Get-Content -LiteralPath $regFile -Raw -Encoding UTF8).Trim() } else { '' }
```

- **场景 A（纯本机模式）**：必须继续保持零外联，忽略 `$regUrl`。
- **场景 B（托管机）或场景 C（参与机）**：若 `$regUrl` 非空且用户确认使用跨机协作，可执行 `& $exe team lan set-directory --from-package` 保存该地址；该地址仅用于中心机换 IP 后自动续连（`POST /v1/publish` 与 `POST /v1/lookup`），**不授予任何项目访问权限**。

---

## 三、场景 A：纯本机模式（零外联）

用户不打算跨机协作时，**不要**开启项目共享或接入远端项目。

- 直接运行 `Start-AgentLink.cmd` 使用菜单 `1`/`2`/`3`/`4`，或使用 `team create` / `team join` / `team dashboard`。
- 预期成功标志：
  - `shared_projects` 与 `remote_projects` 均为空；
  - `%APPDATA%\AgentLink\team\` 下**不会**生成 `machine-id.key` 与 `machine-id.pem`；
  - **0 个入站监听端口**、**0 个防火墙弹窗**、**0 次外联请求**。

---

## 四、场景 B：项目托管机 / 中心机（电脑 A）

先向用户确认以下信息（不要自行编造）：
1. **可选中心注册服务器地址**（格式 `http://<注册服务器IP>:18670`；若 `$pkg\registry-server.txt` 已存在，向用户确认后可直接用 `--from-package`；留空则仅靠邀请码局域网直连）；
2. **本机显示名**（可选，留空默认使用 OS 主机名）。

### 1. 配置可选中心注册服务器与本机显示名

> 对应看板跨机设置弹窗的 **「本机与服务器」** 标签页。

```powershell
& $exe team lan set-directory --directory-url "http://<用户提供的注册服务器IP>:18670"
# 若包内已带 registry-server.txt：
# & $exe team lan set-directory --from-package
# 如需清空中心注册服务器地址：
# & $exe team lan set-directory --directory-url ""
# 随时修改本机展示名称：
& $exe team lan rename --name "<本机显示名>"
```

### 2. 共享选定项目并生成项目邀请码（严禁回显 `agl1:` 明文）

> 对应看板跨机设置弹窗的 **「邀请别人加入」** 标签页；已接入机器列表拆分显示「权限」（已接入 / 已移除）与「连接状态」（2 分钟空闲心跳，在线 / 离线，对端关机不丢权限）。

1. 若还没有项目，让用户通过 `Start-AgentLink.cmd` 菜单 `1` 创建，或在已获授权的会话中执行 `team create --project "<项目名>"`，取得 `<项目UUID>`。
2. 共享该项目并把邀请码直接写入本地临时文件（绝不要把 `join_code` 打印到对话中）：

```powershell
$inviteFile = Join-Path $pkg 'project-invite.txt'
$res = (& $exe team lan share --project <项目UUID> | Out-String) | ConvertFrom-Json
if (-not $res.ok -or -not $res.join_code) { throw 'share failed' }
[System.IO.File]::WriteAllText($inviteFile, $res.join_code, (New-Object System.Text.UTF8Encoding($false)))
Write-Output ("ok={0} listen={1} saved_to={2}" -f $res.ok, $res.listen_addr, $inviteFile)
```

3. 邀请码**长期有效，可随时作废或重新生成**：
   - 重新生成（旧码立即作废，已接入机器不受影响）：`& $exe team lan share --project <项目UUID> --rotate-token`
   - 仅作废当前邀请码（已接入机器不受影响）：`& $exe team lan revoke-invite --project <项目UUID>`
   - 仅从此项目移除某台机器（不影响其他项目）：`& $exe team lan revoke-machine --project <项目UUID> --machine <machine_id>`
4. **防火墙提醒**：仅托管机首次共享时开放 `TCP 46172`。请提醒用户在 Windows 防火墙弹窗中仅勾选**专用网络 / 局域网**允许入站（不要勾选公用网络）。
5. **把邀请码交给电脑 B**：告诉用户将 `$inviteFile`（或通过看板/菜单 `18 → 3` 复制的 `agl1:` 邀请码）通过私密渠道传给对方，传递完成后删除临时文件。

---

## 五、场景 C：参与机 / 热备机（电脑 B，0 入站端口）

> 明确告知用户：参与机和热备机不监听任何入站端口，**无需修改 Windows 防火墙**。

### 1. 可选：配置同一个中心注册服务器地址

若包内附带 `registry-server.txt` 或用户提供了注册服务器地址，执行 `& $exe team lan set-directory --from-package`（或 `--directory-url "<URL>"`），用于中心机 DHCP 换 IP 后自动续连。

### 2. 凭项目邀请码接入项目（严禁读取/回显 `agl1:` 明文）

- **方式 1（托管机已发来临时文件）**：**不要**读取该文件内容，直接执行：
  ```powershell
  & $exe team lan attach --file '<agl1临时文件路径>'
  ```
  接入完成后提醒用户删除该临时文件。
- **方式 2（纯人工粘贴）**：请用户双击 `Start-AgentLink.cmd` → 进入菜单 `18 → 4`（或在看板右上角「启用跨机协作」/「跨机协作 · 机名」弹窗的「接入别人的项目」标签页中），自行粘贴 `agl1:` 项目邀请码完成接入。

### 3. 验证接入状态

```powershell
& $exe team lan status
```

预期成功标志：
- `listen_addr` 为空（确认参与机 **0 入站端口**）；
- `remote_projects` 中出现托管机共享的目标项目名称与 `<项目UUID>`。

### 4. 按需加入会话（三端统一，严格区分平台）

同一台电脑上的不同会话可分别加入不同项目，未加入的会话保持纯本机。

- **方式 1（推荐）**：请用户打开 `Start-AgentLink.cmd` → 进入菜单 `2`，选择自动发现的项目，将生成的同一条无凭证提示粘贴到需要加入的 Codex / Claude Code / Antigravity 会话（每个会话只需粘贴 1 次）。
- **方式 2（用户已明确授权当前 AI 会话加入 `<项目UUID>`）**：
  - **Codex / Claude Code**：执行 `& $exe team join --project <项目UUID>`；若返回 `PENDING`、`resume_command` 或 `resume_note`，原样交付给用户在原会话恢复并等待原生验证通知（不要展示或转交挑战值，READY 前不处理业务）。
  - **Antigravity**：在顶层 Antigravity 会话内（或显式带 `--platform antigravity`）执行 `& $exe team join --project <项目UUID> --verify-now`，按返回提示完成验证。收件时 `team pull` 返回 `pointer_v1` 消息 ID，随后依次执行 `team inbox --id <ID>`、`team ack --id <ID>`、`team consume --id <ID>`。

---

## 六、场景 D：日常协作、热备、迁移、升级与排障

### 1. 常用命令速查

| 用途 | 命令 |
|---|---|
| 查看跨机状态、远端项目、暂存数、热备 | `& $exe team lan status [--project <UUID>]` |
| 查看项目成员与所属机器 | `& $exe team members` |
| 查看二级分组与组长 | `& $exe team group list` |
| 主动瘦身换班（写简报 / 原子接班） | `& $exe team handoff-brief --goal "..."` / `& $exe team session-rotate --from @<别名>` |
| 任务板（创建/列表/更新/验收） | `& $exe team task create/list/update/accept` |
| 发送跨机消息 | `& $exe team send --target '@别名' --type task --text "..."` |
| Antigravity 拉取消息（返回指针 ID） | `& $exe team pull`（随后 `team inbox --id <ID>`） |
| 安全退出当前会话（两步） | `& $exe team leave`（按指引依次执行 `begin` → `finish`） |
| 查看离队记录（主控/中心） | `& $exe team departures` |
| 打开本机看板（不自动开浏览器加 `--no-open`） | `& $exe team dashboard` |
| 修改本机显示名 | `& $exe team lan rename --name "<名称>"` |
| 变更或清空中心注册服务器地址 | `& $exe team lan set-directory --directory-url "<URL>"`（或 `--from-package`） |
| 重新生成项目邀请码（旧码作废，已接入机器不受影响） | `& $exe team lan share --project <UUID> --rotate-token` |
| 作废当前项目邀请码（已接入机器不受影响） | `& $exe team lan revoke-invite --project <UUID>` |
| 取消共享项目（仅托管机） | `& $exe team lan unshare --project <UUID>` |
| 从单个项目移除某台机器（不指定 `--project` 为全局吊销） | `& $exe team lan revoke-machine --project <UUID> --machine <machine_id>` |

### 2. 离线暂存与重启恢复

- 中心机暂时离线时，参与机执行 `team send` 会自动写入本地 `lan_outbox` 并返回 `STAGED_OFFLINE` 与 `request_id`（可在 `team lan status` 的 `staged_outbox_count` 查看）。中心机恢复后按原编号自动幂等补发，**不要重复发件**。
- 机器重启或 DHCP 变更 IP 后，托管机自动调用 `/v1/publish` 更新地址，参与机直连失败后调用 `/v1/lookup` 自动追上新 IP，无需重新粘贴 `agl1:`。
- 若出现 `UNKNOWN` 投递结果，遵守原约定：**不自动重发、不换路**，先按原 ID 查询状态。

### 3. 热备 Pull（0 端口）与中心迁移

- **开启可选热备（每 10 分钟在中心有变更时拉取脱敏快照，0 入站端口）**：
  ```powershell
  & $exe team lan backup --project <UUID> --on
  & $exe team lan backup --project <UUID> --now
  & $exe team lan backup --project <UUID> --status
  # 关闭：--off
  ```
- **跨机会话交接**：不要跨机传输旧会话大日志或绝对路径。在中心机授权「瘦身换班」后，接班机应使用本机 `agentlink.exe` 执行 `team join` + `team session-rotate --from @<old>`，并依据返回的 `handoff_brief` 与 Git 分支引用接续工作。若原会话存在 Claude `/loop`、Codex `goal` 或 Antigravity `/schedule`、`/goal`，应写入 `handoff_brief` 并由接班会话向用户确认后按当前平台机制重建，避免在旧会话未停前双跑。
- **在线 1 步迁移（需中心机本机桌面弹窗人工点确认）**：
  ```powershell
  & $exe team lan migrate --project <UUID>
  ```
- **离线迁移兜底**：
  - 旧中心导出并退役：`& $exe team lan export --project <UUID> --out '<快照文件路径>' --retire`
  - 新中心导入并激活：`& $exe team lan import --in '<快照文件路径>' --activate`
  - 注意：快照含运行状态，仅管理员私密保管，迁移后清理，禁止入库。

### 4. 受控覆盖升级（保留数据与机器身份）

1. 先核对新便携包 `SHA256SUMS.txt`。
2. 在安全点停止旧的 AgentLink 后台服务。
3. 备份 `%APPDATA%\AgentLink` 目录。
4. 仅覆盖解压包内的程序与脚本文件，**保留 `team.db` 与 `machine-id.{key,pem}`**，无需重新注册入网。

### 5. 常见报错与处理

| 现象 / 报错 | 原因与处理 |
|---|---|
| 提示已取消 `agt1:` 团队码 | 新版已废除团队码，请向项目托管机索取 `agl1:` 项目邀请码并通过 `team lan attach` 接入。 |
| `EXECUTABLE_MISMATCH`（`executable_match=false`）或 `runtime-exe.json` 缺失/失效 | 当前 CLI 与正在运行的旧 `team serve` 不在同一安装目录，或本机受控定位文件尚未生成/已失效。路径不一致时请在安全点关闭旧服务（保留数据目录）后用同一安装目录重开；定位文件缺失/失效时请先在本机运行一次 `Start-AgentLink.cmd` / `一键安装.cmd` 或用本机程序启动 `team serve` / `team dashboard` 完成登记。 |
| 参与机一直连不上托管机 `46172` | 检查是否同一局域网、托管机网络配置文件是否为“专用”、托管机防火墙是否放行 `TCP 46172` 入站；确认 `team lan status` 中 `center_addrs` IP 是否最新。 |
| 提示协议版本不兼容 / HTTP 426 | 两台机器 `lan_protocol_version` 不一致（本版为 `1`），按上面的覆盖升级步骤统一升级。 |
| `project has been migrated and retired` | 该项目已迁出并在本机退役锁定（只读保护），请切换到新的托管机继续协作。 |
| `team lan share` 或 `set-directory` 返回 `warning` 称暂无法连注册服务器 | 本地配置已保存，局域网直连仍可用；检查网络或注册服务器地址/端口 `18670` 是否可达，后台会自动重试。 |
