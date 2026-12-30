# Cross Agent

[English](README.en.md) | 简体中文

AgentLink Team 让多个 **Codex 桌面线程**、**Claude Code 终端** 和 **Antigravity 桌面会话** 在同一个项目里分工协作——自带职责名册、轻量任务账本、项目看板和可选的局域网多机联调，默认纯本机零外联运行。

## 解决什么问题

- **告别“人肉传话筒”**：跨平台会话之间直接发消息、派任务、交交付物和同步变更，不再靠人来回复制粘贴。
- **告别任务撞车与自写自验**：内置轻量任务账本（前置依赖、负责人、独立验收强制禁止自验）和实时项目看板。
- **告别长会话变卡 / 崩溃丢现场**：日志偏大时一键「瘦身换班」（只带 ≤ 8 KiB 简报和未结任务过户给新窗口）；异常中断后一键「复制接管」跨端续做。
- **告别多机协作复杂配置**：需要跨电脑协作时，托管机点一次生成 `agl1:` 项目邀请码，参与机 0 入站端口、0 防火墙弹窗即可接入。

## 典型使用场景

| 场景 | 怎么配合 | 带来的价值 |
| --- | --- | --- |
| 单机多端分工 | Codex 主控拆需求 + Codex 写后端 + Claude 独立验收 + Antigravity 调前端 | 分工明确、消息直达、不串台 |
| 大项目二级分组 | 建后端组 / 测试验收组等二级组，组长管本组任务与汇报 | 会话多了也不乱，总控只盯里程碑 |
| 长会话换班 / 故障接管 | 日志变大做「瘦身换班」；限流或崩溃点「复制接管」 | 保持轻快，不丢未结任务与上下文 |
| 办公网双机 / 多机联调 | 电脑 A 共享项目发 `agl1:` 邀请码，电脑 B 接入后共用看板与账本 | 0 入站端口接入，断网自动暂存补交 |

## 界面预览（脱敏演示数据）

![AgentLink 项目看板全景（二级组树形视图）](docs/images/01-dashboard-overview.png)
*看板全景：左侧切换项目与角色角标，中间按二级组树形展示三端与远端机成员、在线证据及「建议瘦身换班」提醒。*

![AgentLink 轻量任务账本与独立验收](docs/images/02-tasks-and-detail.png)
*任务账本：展示前置依赖（自动计算可开工/等待前置）、负责人与独立验收人，强制禁止开发者自验。*

![跨机协作 3 标签页弹窗](docs/images/03-lan-modal-share.png)
*跨机协作弹窗：拆分为「邀请别人加入」「接入别人的项目」「本机与服务器」3 个标签页，分开展示权限与 2 分钟心跳在线状态。*

## 3 步快速上手

1. **安装一次**：从 [GitHub Releases](https://github.com/liufbox/cross-agent/releases/latest) 或 [Gitee 发行版](https://gitee.com/liufbox/cross-agent/releases) 下载 `AgentLink-Team-<版本>-windows-x64.zip`（无需安装 Go），完整解压后双击 [一键安装.cmd](一键安装.cmd)（免管理员，自动配置开始菜单、桌面看板与用户 `PATH`）。
2. **建项与加入**：菜单 `1` 的提示粘给主控建项目；菜单 `2` 的同一条提示分别粘给其他要加入的会话（每会话 1 次）。
3. **打开看板**：菜单 `9`（或桌面 **AgentLink 项目看板**）查看成员状态、任务账本、告警与跨机入口。

> 新手图文完整版见 [使用手册.html（00 快速看懂与场景）](使用手册.html#overview)；让 AI 助手协助安装/升级请看 [AI使用说明.md](AI使用说明.md)。

---

## 路由规则与版本能力

| 收发双方 | 正文走哪条路 |
| --- | --- |
| Codex → Codex | 同机同 Agent 直接使用原生通知（`send_message_to_thread`），不走 `agentlink team send` |
| Claude Code → Claude Code | 同机同 Agent 直接使用原生通知（`ListAgents` / `SendMessage`），不走 `agentlink team send` |
| Antigravity → Antigravity | 同机同 Agent 直接使用原生通知（`send_message`），不走 `agentlink team send` |
| 跨平台（Codex ↔ Claude Code ↔ Antigravity） | 经 AgentLink 本地 SQLite 持久化排队（`center` / `agy_sidecar`），由目标平台原生入口接收 |

[R6.7（阶段 1–3 已全部交付）](docs/r6.7-master-tasks.md)（参见[独立审核记录](docs/r6.7-review.md)）：`projects.main_epoch` 单调代次与 `team main` 交接摘要、授权弹窗后果说明、面向现任 `READY` 非退出主控的 `master_hint` 防失忆锚点、看板项目 `主控代次` 展示和成员详情**复制设为主控提示**，以及轻量 `team task` 任务账本、进度助理授权、禁止自验的独立验收与 `--task` 消息—任务联动。

[R6.8（阶段 1–3 已全部交付）](docs/r6.8-two-tier-control.md)（参见[独立审核记录](docs/r6.8-review.md)）：支持自由分组、动态建组/编组/无损解散、`@group:<id>` 动态寻址与严格二级控制（`two_tier` / `--bypass-tier`），看板三视图切换（**按二级组树形** / **按机器** / **按 Agent**）；主动瘦身换班（只读日志体积预警、`handoff-brief`、`session-rotate`、自动复用原人类显示名，并提醒记录与按当前平台机制确认重建 Claude `/loop`、Codex `goal`、Antigravity `/schedule` 或 `/goal`）；以及二级组长域内任务权限与 Claude Code `server:agentlink` 6 个窄接口 MCP 工具（`inbox`、`inbox_batch`、`recover_list`、`ack`、`ack_batch`、`consume`）。

**近期可靠性与体验改进**：提示词已去本地化，生成的可转发提示不再写死生成者本机路径或 PowerShell `&` 前缀，而是引导会话只读 `%APPDATA%\AgentLink\team\runtime-exe.json`（或 `$AGENTLINK_HOME\runtime-exe.json`）锁定本机受信 `$EXE` 后核对 `team health`（兼容纯便携解压包、未重启旧会话与 PowerShell / Git Bash），并新增 `executable` / `service_executable` / `executable_match` 与 `EXECUTABLE_MISMATCH` 多目录路径不一致诊断；[R7.1 平台边界收口（阶段 1–2 已交付）](docs/r7.1-platform-extensibility-spec.md) 新增静态 `PlatformSpec` 注册表，修复 `lan_outbox` 离线补交 AGY 路由、看板检测提示按机器归属判定、看板方向统计兼容新平台与接管保护 `fail-closed` 兜底；本机 CLI/MCP 回包、本机指针通知、看板全部弹窗/移出预览/在途租约释放确认/告警/任务账本与 Windows 确认弹窗统一展示 **`原始会话名 (@alias)`**（不落库、不进中心协议）；看板通过 `dashboard-endpoint.json` 持久化本机端口与令牌，重启后旧页签点「重试连接」即可恢复（带加载与结果反馈）；居中弹窗禁止误点背景遮罩关闭（需点取消/关闭或按 `Esc`）；Codex 指针通知明确消息本身不授予额外权限（`9ef10c7`）且 `team verify` 去掉命令式 `role_hint`（`6ed5ddd`）；只读尾部检测自动识别停在人工确认/提问（`AskUserQuestion` / `ExitPlanMode` / `request_user_input` / `ask_question`）的活跃会话并在看板「需要关注」高亮提示。

**跨 Agent 消息协议与生命周期改进**（[协议文档](docs/protocol.md) / [本地 Skill](skills/agentlink-team-protocol/SKILL.md)）：将通用执行协议下沉至 `agentlink team protocol` 与本地 Skill，Codex（`codex_queue`）、Claude Code（`claude_channel`）和 Antigravity（`agy_sidecar`）统一改为单行指针通知（`pointer_v1`，仅带项目/类型/发件人/UUID 与 `team inbox --id <UUID>`），同时保留结构化信封（`structured_v1`）渲染与业务原文/技术语义原样保留；新增 `RESPONSE_BLOCKED` 识别（含 OpenAI「可信访问 / 网络安全请求」拦截提示）、 `team send --type/--scope/--acceptance`、`team checkpoint`（持久化 `task_id`、`working_dir`、`worktree`、`git_branch`、`summary`/`remaining`/`verification`，`BLOCKED`/`NEEDS_VERIFICATION`/`INTERRUPTED`/`ESCALATED` 拦截误消费并保留原文）、`team takeover`（支持单消息 `--id` 与跨 Agent 整会话 `--from '@old'` 接管，并在看板提供「复制接管」与「新开 Claude 接管」零命令入口：点一次复制、粘贴给任意 Codex / Claude / AGY 新会话即可自动加入、接管全部未结任务、继承职责、读取原会话只读记忆/日志并通知主控；含原会话运行态检测、单次授权防并发、保留 `ACKED` 不重派、旧会话 fencing 及 `--escalate` 上报主控）、`MODEL_REFUSAL`/`RESPONSE_BLOCKED`/`SESSION_INTERRUPTED`/`AGENT_CRASHED`/`PROCESS_EXITED`/`CONTEXT_ERROR`/`QUOTA_EXHAUSTED` 异常分类、`mail_events`/`mail_ownership_history` 审计（经 `team status --id` 查询）及 `<AGENTLINK_HOME>\mail-audit.jsonl` 脱敏元数据审计日志。同期已交付的稳定性与体验更新包括：看板 24 小时单实例复用（`dashboard-session.json` + 受鉴权 `/ping`）、项目默认根目录规范化（防 `.worktrees`/`.claude`/`.local` 覆盖）与居中弹窗、Codex 轮询公平 + 10 秒超时退避、`team send`/`ack` 直达 `UNKNOWN` 提醒、AGY `180s` 冷却排空、`backgroundStop` 超期回落及 `UNKNOWN` 队头可见性。

[R6.6](docs/r6.6.md) 按收件成员显示未结异常，标明快照与接收信号的有效期。检测新通讯时在看板复制提示给发起会话，核对旧件时交给原收件人。后台只记录消息异常，不自动发探针。实际操作参见[使用手册](使用手册.html)。

[R6.5.2](docs/r6.5.2.md) 菜单 7 可按项目和会话编号选择 Claude 原会话，菜单 8 用文件夹对话框选工作区。完整解压包后重新打开菜单。

[R6.5.1 看板](docs/r6.5.1.md) 在 Claude 会话活动旁补充收信通道证据，便于定位排队超时的收件人。

[R6.5](docs/r6.5.md) 两条路由都在本机暂存新版消息正文。同平台仍由原生工具直达，异常时不改道。原收件人可按编号恢复正文，消费或核销后逻辑清空，保留短期回执。旧版原生摘要无法还原。文件引用功能要求 Go 1.24 及以上构建。

## 使用手册与验收

先看[完整使用手册](使用手册.html)。可在本机直接双击打开或从菜单 17 进入。覆盖安装、多个原生会话加入、分工与变更通知、验收收尾、恢复、监控和升级。使用方式发生变化时，手册随代码和发布包同步更新。

[七会话联合验收](docs/depotflow-report.md)和[Claude Code 原生终端实测](docs/claude-code-acceptance.md)区分四种实际收发方向。下一阶段的结构化职责协作及验收条件见[职责专项验收](docs/role-acceptance.md)。

## 查看项目和故障

**Windows x64 试用**　将便携 ZIP 完整解压到固定目录，推荐双击 **[一键安装.cmd](一键安装.cmd)**（免管理员，自动完成环境体检、可选安装目录 `%LOCALAPPDATA%\AgentLink` 与独立数据目录 `%APPDATA%\AgentLink\team` 分离、创建开始菜单/开始屏幕 **AgentLink** 与 **AgentLink 项目看板** 以及桌面 **AgentLink 项目看板** 快捷方式、**自动将 `<安装目录>\bin\team` 加入当前用户 `PATH`**（无需人工配置，新开终端及三端会话可直接执行 `agentlink`），并按需配置登录自启）。也支持绿色直用 [Start-AgentLink.cmd](Start-AgentLink.cmd)（Claude 启动器会自动注入子进程 `PATH` 且 MCP 握手常驻 `instructions` 告知受信 `agentlink.exe` 路径，防长会话压缩后丢失命令入口）或单独双击 [安装到开始菜单.cmd](安装到开始菜单.cmd)。若由 AI 助手协助部署与排查，可让其阅读便携包根目录的 **[AI使用说明.md](AI使用说明.md)**。选 1 把创建提示粘贴给主控，选 2 按项目编号生成其他成员共用的加入提示，选 9 看项目。客户端仍由本人登录和授权。操作详见[会话指南](docs/team.md)，实测范围见[单机专项验收](docs/session-acceptance.md)。

运行 `bin\team\agentlink.exe team dashboard` 打开本机项目看板（24 小时无访问自动退出，重复打开复用已有单实例并持久化端点 `dashboard-endpoint.json`），支持按二级组（树形）/ 按机器 / 按 Agent 三视图切换、成员搜索与快捷筛选、弹窗防误触关闭及一键恢复/新增 Claude 会话，并在弹窗、告警、任务账本与 Windows 确认框统一展示 `原始会话名 (@alias)`、名称来源、项目地址、主控代次（`main_epoch`）和职责，查看最近联系、收信通道、人工确认等待、待核实的投递和通讯量。名称仅供人识别，通讯按项目成员和已验证的平台会话身份寻址。运行 `bin\team\agentlink.exe team health` 检查服务、数据库、派发循环、监控心跳、队列、`CLAUDE_CHANNEL_SUSPECT`、`EXECUTABLE_MISMATCH`（`executable_match` 多目录冲突诊断）及 `codex_storage`。状态含义、Antigravity 接入及独立监控见[运行指南](docs/monitor.md)。

**R6 按名称联系、老会话补职责**　可以说“发给 PM”，会话按本项目完整原生名称查找，有重名时让人选。指定当前主控时直接说“发给主控”。打开看板，选成员，复制职责同步提示发给原窗口。业务分工由本人核对后登记，原有名片和地址保留。未填分工的主控自动显示协调职责。查看[更新步骤](docs/team.md)和[待分配提醒](docs/monitor.md)。升级需要新版客户端和本机服务同时生效。

## 开始协作

开发者可用 Go 在仓库根目录构建。已安装或运行旧服务时使用独立输出路径，避免覆盖正在使用的程序。打包脚本要求指定尚不存在的 ZIP 文件名。

```powershell
go build -trimpath -o bin/candidate/agentlink.exe ./cmd/agentlink
$exe = (Resolve-Path ./bin/candidate/agentlink.exe).Path
./scripts/Build-Portable.ps1 -Exe $exe -OutputPath ./bin/AgentLink-Team-windows-x64.zip
$exe
```

如需构建纯净公开 Release 安装包与 `.sha256` 校验文件（不附带任何私有注册服务器配置），可直接运行：

```powershell
./scripts/Build-Release.ps1 -Version v0.7.1 -OutputDir ./dist
```

推送形如 `v*` 的标签至 GitHub 时，`.github/workflows/release.yml` 会自动运行 Go 与 PowerShell 5.1 测试并发布 GitHub Release（配置 `GITEE_TOKEN` Secret 后可同步发布至 Gitee 发行版）。

打开[会话使用指南](docs/team.md)，把创建提示交给主控，把同一份加入提示交给其他成员。原生客户端内的命令示例如下。普通 PowerShell 没有会话身份，不能代替原生会话操作。

```powershell
# 在选定的 Codex 会话里执行
& $exe team create --project Stockflow --alias api --role 'HTTP 接口和集成'
# 在另一个原生会话里设置相同的 $exe 后执行
& $exe team join --project Stockflow --alias store --role '库存事务和并发'
```

先等待各自通道的挑战并完成验证，再查看 `team members`。Claude 验证和跨端自动通知依赖[研究预览中的 Channel](https://code.claude.com/docs/en/channels)，升级后先在隔离会话复验。Claude 需要加载该会话专属的接收通道，旧会话可在安全点从原目录通过 [Start-TeamClaude.ps1](scripts/Start-TeamClaude.ps1) 恢复。保留客户端登录及原生权限确认。

## 验证与边界

- [Stockflow 示例项目](examples/stockflow/README.md)包含库存、订单预占、发货、幂等和并发恢复测试。
- [DepotFlow 七会话示例](examples/depotflow/README.md)覆盖多仓调拨、在途库存、签收对账、接口变更及两套独立黑盒测试。
- [协作验收记录](docs/team-report.md)区分真实客户端、Go 存储压力测试和模拟时间的容量试验。
- [需求规格](docs/spec.md)与[技术方案](docs/design.md)列出正式版目标，交付边界以使用指南和实测记录为准。
- [第一阶段操作手册](docs/probe.md)和[历史测试结果](docs/probe-report.md)适用于原有独立项目。旧探针与 Team 通讯试验独立。后者使用协议 3 和 `agy_sidecar`，只限 Windows 原生 App 的新建隔离测试会话。看板观察席位没有消息收发或主控权限。

## R7 统一跨机局域网协作（可选）

在同一套 `cmd/agentlink`、`internal/team` 与看板之上扩展可选的办公网多机协作能力，详见 [R7 统一跨机规格](docs/r7-unified-spec.md) 和 [使用手册第 09 章](使用手册.html#lan-plan)。

- **默认纯本机运行与自动切换界面**：不开启项目共享也不接入远端项目时不外联、不生成设备身份文件、不开入站端口、无防火墙弹窗。看板按状态自动切换单机模式与集群模式（纯本机且未配置中心注册服务器时隐藏筛选条、角标、`按机器` 视图与机器名徽章）。
- **统一中心注册服务 + 托管机项目邀请码（已废除 `agt1:` 团队码与白名单）**：所有协作电脑按需配置同一个 `directory_url`（支持 `registry-server.txt` 一键读取 `--from-package`）；中心机通过「开启跨机共享并生成项目邀请码」/ `team lan share` 开放 `TCP 46172` 并调用既有 `POST /v1/publish` 上报地址，参与机全程 0 入站端口，仅凭托管机发来的 `agl1:` 项目邀请码（长期有效，可随时 `revoke-invite` 作废或 `--rotate-token` 重新生成）接入项目，直连失败时调用既有 `POST /v1/lookup` 自动追上新 IP（公网 `agentlink-registry` 无需升级）。看板跨机设置弹窗已拆分为 **「邀请别人加入」**（当前选中参与项目时显示为 **「当前项目设置」**）、**「接入别人的项目」**、**「本机与服务器」** 3 个标签页；托管机已接入机器表拆分显示「权限」与「连接状态（2 分钟空闲心跳，对端关机不丢权限）」。覆盖升级自动保留 `team.db` / `machine-id.{key,pem}`、继承 `directory_url` 并把已加入项目的活跃远端机器补录进 `lan_peers`，现有会话无需重贴邀请码。
- **三端统一加入与能力继承**：Codex / Claude Code / Antigravity 沿用菜单 2 同一条无凭证提示，完整继承 `team task`、`main_epoch`、R6.8 二级控制组与主动瘦身换班、`checkpoint`、跨机 `takeover` 与离线暂存（`STAGED_OFFLINE` + 自动幂等补交）；跨机会话交接采用 3 层分层交接（事务过户 + ≤ 8 KiB `handoff_brief` + Git 分支/相对路径引用，不跨机传大日志）。
- **简化容灾、防泄漏与升级**：支持 0 端口 Pull 热备（每 10 分钟仅变更拉取）、1 步在线 Pull 迁移（中心本地确认 + `lan_retired=1` + `lan_epoch+1` + 新旧中心成员归属修复与旧中心自动回连）、离线 `export/import` 兜底、长轮询 `known_ids` 去重与连接池复用防泄漏、`lan_protocol_version = 1` 协商及保留 `team.db` / `machine-id.{key,pem}` 的受控覆盖升级。
- **当前验收边界**：已完成单元测试、双进程 9 路由模拟与 PowerShell 5.1 脚本验证；真实两台物理办公电脑跨机实测、防火墙现场核验与生产服务器升级部署仍待现场验证。

## 分支维护约定

- **分支与 Worktree 开发规范**：所有功能开发、缺陷修复与受控改动必须基于最新 `master` 新建独立分支并在独立 `git worktree` 中完成；**未测试通过的改动禁止合入 `master`**。
- `master`：活跃主干分支，仅接收测试与本地验证通过后的合入，并快进推送至 `origin` 与 `github`。
- `release`：稳定发布分支，仅在人工显式确认后从 `master` 同步更新，禁止自动合入或自动推送。
- 仓库内全部项目成员与三端 Agent 的共享约定见 [AGENTS.md](AGENTS.md)（Claude Code 通过 [CLAUDE.md](CLAUDE.md) 自动导入同一份权威规范）。
