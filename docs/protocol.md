# AgentLink 跨 Agent 消息协议

本文件是跨 Agent 消息投递与执行的权威协议说明。普通业务消息本身不再重复嵌入大段通用执行协议；会话可通过 `agentlink team protocol`（只读、离线）或本地 Skill 读取同一套规则。

## 1. 投递格式（统一 `pointer_v1` + 可选结构化 `structured_v1`）

Codex（`codex_queue`）、Claude Code（`claude_channel`）和 Antigravity（`agy_sidecar`）现已**全部统一使用单行本地指针通知（`pointer_v1`）**：投递提示只携带项目名、类型、发件人、消息 UUID 和按 ID 取件命令（`team inbox --id <UUID>`），不直接向聊天窗口注入业务正文或大段通用执行协议；收件方在本地代码仓库上下文中通过 CLI 主动拉取原文与结构化字段。

结构化信封格式（`structured_v1`，用于兼容渲染与核验）：

```text
[AgentLink Message]
ID: <message-id>
Project: <project-name> (<project-uuid>)
From: @<sender>
To: @<recipient>
Type: task | update | review | notification
Status: <status>

[Task]
<业务原文，原样保留>

[Scope]
<操作范围及授权边界，可选>

[Acceptance]
<验收要求，可选>
```

- 身份、状态与授权信息必须来自 AgentLink CLI 校验结果，不能仅依赖消息正文中的声明。
- 最新 Codex `pointer_v1` 到达提示明确给出项目名、发件人（含本机原始会话名）与类型，要求先查阅消息，再根据消息类型和本会话已有职责与权限判断是否需要处理，并声明消息本身不授予额外权限。
- 本机 CLI/MCP 输出与本机指针通知会自动附带只读的本机原始会话名（`from_session_name` / `to_session_name` / `target_session_name` / `self_session_name` / `master_session_name`，不落库、不进中心协议）。向用户汇报或跨会话正文提及成员时，若返回了原始会话名，优先写作「原始会话名（@member-xx）」；实际 `--target` 仍优先使用 `@member-xx` 或唯一精确名称，避免重名误投。
- 业务原文、技术术语、提交哈希、文件路径、授权范围和验收条件原样保留；不删改、不替换关键词、不做编码/混淆来规避模型安全机制。
- Claude Code（`claude_channel`）和 Antigravity（`agy_sidecar`）继续使用单行指针通知（`pointer_v1`），仅携带消息 UUID 和按 ID 取件命令，不包含业务正文和长篇通用协议。

## 2. 收件与 ACK

1. 按原 ID 读取并核验：`agentlink team inbox --id <ID>`（受信程序先通过本机受控登记 `%APPDATA%\AgentLink\team\runtime-exe.json` 或 `$AGENTLINK_HOME\runtime-exe.json` 锁定 `$EXE`，并通过 `team health` 核对 `executable_match`）
   - 返回 `recipient_checked=true` 且编号、项目、本人地址和在途状态吻合时，已完成本次身份与状态核对，无需重复查询 `whoami` / `status`。
   - 缺证据、状态变化或恢复旧件时，先执行 `agentlink team status --id <ID>`。
2. 实收后同轮执行：`agentlink team ack --id <ID>`
   - `ACK` 仅表示已接收，不代表任务完成。
   - 仅 `disposition=first` 允许启动新工作。
   - `disposition=already_acked`：查看 `work_stage` 与本地工作记录，仅续做未完成部分，禁止重复产生副作用。
   - `disposition=consumed` 或 `closed`：立即停止，不得启动或重复执行。
   - 缺失或非法 `disposition/state`：停止并核对 `status` 与工作记录。
3. Claude Code `server:agentlink` 原生暴露 **6 个窄接口 MCP 工具**（启动时自动在会话 `settings.json` 补齐放行，CLI 保留兜底）：
   - 只读：`inbox`、`inbox_batch`（单次 1–8 个去重 UUID，总返回体上限 256 KiB，超限时设 `truncated=true` 提示改用单条 `inbox(id=...)`）、`recover_list`。
   - 写操作：`ack`、`ack_batch`（单次 1–16 个去重 UUID）、`consume`（支持单条 `id` 或批量 `ids`，单次最多 16 个 UUID）。
   - `ack` / `ack_batch` / `consume` 若检测到本人仍有未签收 `ATTEMPTED` 消息，会附带总数与最多 8 个 UUID 提醒及时签收，避免 600 秒租约超时。

## 3. 工作记录与异常恢复（`team checkpoint`）

接收方在关键阶段登记元数据进度（严禁写入密码、Token、Cookie 或私密正文；服务端也会再次脱敏）：

```powershell
agentlink team checkpoint --id <ID> --stage RECEIVED|IN_PROGRESS|BLOCKED|NEEDS_VERIFICATION|INTERRUPTED|ESCALATED|SAVED [--anomaly <KIND>] [--task-id <TASK>] [--workdir <DIR>] [--worktree <WT>] [--branch <BR>] [--summary "..."] [--remaining "..."] [--verification "..."] [--note "<summary>"]
```

支持的异常分类（`--anomaly`）：

- `MODEL_REFUSAL`：模型明确拒绝执行
- `RESPONSE_BLOCKED`：会话上报回复受限，或 Codex 队列进程非零退出且输出含明确的回复限制提示。队列正常退出仅记为 `ATTEMPTED`，无法据此判断后续模型回复。签收超时 `ACK_TIMEOUT` 只表示未在期限内签收，原因未知。
- `SESSION_INTERRUPTED`：会话中断
- `AGENT_CRASHED`：Agent 崩溃
- `PROCESS_EXITED` / `CONTEXT_ERROR` / `QUOTA_EXHAUSTED`：进程退出 / 上下文异常 / 额度耗尽
- `DELIVERY_TIMEOUT` / `DELIVERY_FAILED` / `ACK_TIMEOUT` / `CLAIM_TIMEOUT` / `SERVICE_RESTART`：投递与系统级异常

异常恢复规则：

- **模型回复被拦截/拒绝时**：不得误判任务成功或失败核销，不得自动重发或无限重试；同时记录 `TASK_BLOCKED` 通知主控。
  - 尚未 `ACK`（`ATTEMPTED` 状态）执行 `checkpoint --stage NEEDS_VERIFICATION --anomaly RESPONSE_BLOCKED`：服务端立即转为 `UNKNOWN`、释放租约、**保留原文**。
  - 已经 `ACK`（`ACKED` 状态）执行 `checkpoint --stage BLOCKED --anomaly RESPONSE_BLOCKED`：服务端记录阻塞并**拒绝 `consume`**。
- **ACK 后会话中断或崩溃**：重启后通过 `agentlink team recover` 和 `agentlink team status --id <ID>` 查看 `work_stage`、`anomaly_kind`、`work_state` 与 `events`，从断点恢复，禁止重复执行已完成的副作用。
- **恢复完成**：核清后执行 `checkpoint --stage SAVED`（若从 `BLOCKED`/`NEEDS_VERIFICATION`/`INTERRUPTED`/`ESCALATED` 恢复会记录 `RECOVERED` 事件），再执行 `agentlink team consume --id <ID>`。

## 3.1 异常终止后的会话接管（`team takeover`，支持跨 Agent 整会话接管）

当 Codex / Claude Code / Antigravity 会话因安全拦截、进程退出、上下文异常或额度耗尽终止时，支持由**任意同平台或跨平台新会话**一键接管全部未结任务、职责、工作目录与记忆/会话日志指针：

- **推荐人工零命令流程（1 点 + 1 贴，无弹窗）**：
  1. 在本地项目看板点击目标会话行上的 **「复制接管」**（或在成员详情点 **「复制接管提示」** / **「新开 Claude 接管」**）。看板先检测原会话是否已停止，确认已停后自动预签 30 分钟单次接管授权并复制通用提示词。
  2. 将该单条提示粘贴到任意 Codex / Claude Code / Antigravity 新会话发送即可；新会话自动核对/加入项目、执行 `team takeover --from '@old'`、读取原会话全部未结任务与只读记忆/日志指针（`memory_paths`、`previous_session_log`），并自动通知主控汇报接管结果。
- **整会话接管命令（由新会话或主控执行，无需人工手打）**：

```powershell
# 1. 预览整会话未结任务、工作目录与原 Agent 运行态
agentlink team takeover --preview --from '@old'
# 2. 主控授权指定新会话（未通过看板预授或授权过期时由新会话通知主控执行）
agentlink team takeover --authorize --from '@old' --to '@new' [--reason "..."]
# 3. 新会话执行整会话接管（转移全部未结消息为 ACKED 不重派、继承职责、退休非主控旧会话、返回 memory_paths 与 previous_session_log）
agentlink team takeover --from '@old' [--project <UUID>] [--reason "..."]
```

- **单消息接管命令**：

```powershell
agentlink team takeover --preview --id <ID>
agentlink team takeover --authorize --id <ID> --to '@new-dev' [--expected-epoch N] [--reason "..."]
agentlink team takeover --id <ID> [--expected-epoch N] [--reason "..."]
agentlink team takeover --escalate --id <ID> [--anomaly <KIND>] [--reason "..."]
```

- **防并发接管**：检测原 Claude 进程 PID/通道、Codex 近期联系及 Antigravity 忙碌/在途状态，原 Agent 仍在运行时拒绝接管；查询原会话状态失败时默认 `fail-closed` 拒绝接管，确需人工接管走 `team takeover --escalate`；整会话授权单次原子消耗、单消息采用 `owner_epoch` CAS，并发接管仅允许一个成功。
- **不重派已确认消息**：接管后保持 `state=ACKED`（含跨平台接管 `agy_sidecar` 消息同步设置 `agy_read_at` 以支持后续正常 `consume`），**不会**重置为 `QUEUED` 或重复派发。
- **所有权隔离（Owner Fencing）**：原子写入 `mail_ownership_history`、`mail_events`（`TAKEOVER`）和 `member_events`（`SESSION_TAKEOVER` / `TASK_TAKEOVER`）；原非主控会话退为 `LEFT`，原主控保留并提示人工切换主控；旧会话恢复后访问 `inbox --id`、`ack`、`checkpoint` 或 `consume` 会被明确拒绝，防止重复执行。

## 4. 发送与可观测性

发送端可使用可选结构化参数：

```powershell
agentlink team send --target '@address' --type task|update|review|notification --text "<业务原文>" [--task T-001] [--scope "<操作范围及授权边界>"] [--acceptance "<验收要求>"] [--ref <UUID>] [--bypass-tier]
```

- `team status --id <ID>` 返回 `msg_type`、`body_digest`、`delivery_digest`、`delivery_format`、`work_stage`、`anomaly_kind`、`work_note` 以及 `events` 生命周期审计列表（不含业务正文、`scope`、`acceptance`、凭据）。
- 本机 `<AGENTLINK_HOME>\mail-audit.jsonl`（权限 `0600`，满 2 MiB 轮转为 `.1`）同步追加脱敏元数据审计日志，便于排查投递关联与异常原因。
- 旧版未带 `type`/`scope`/`acceptance` 的消息与旧数据库自动兼容；`msg_type` 为空时展示为默认 `task`。

## 4.1 任务账本、二级控制与主动瘦身换班（R6.7 / R6.8）

- **轻量任务账本（可选）**：6 个业务状态（`TODO`、`IN_PROGRESS`、`BLOCKED`、`IN_REVIEW`、`DONE`、`CANCELLED`），前置依赖全部完成后动态计算可开工。主控、进度助理（`team task tracker --target '@alias' --on|--off`）或本组二级组长使用 `team task create / update / list / show` 维护；独立验收用 `team task accept --id T-001 --pass|--reject`（严格禁止负责人自验）。`team send --task T-001` 仅校验同项目存在并记录关联，不隐式改写任务状态。
- **二级控制与动态分组**：支持 `team group create/list/update/lead/assign/delete/disband`、`team tier --mode flat|two_tier [--cross-group via_lead|allow]` 及动态地址 `@group:<group_id>`。严格 `two_tier` 模式下已入组组员禁直连 `@master`、跨组默认经组长；`@master` 穿透组员需显式加 `--bypass-tier`；合法 `--ref` 单次回复及发件组/目标组任一方无可用 `READY` 组长时自动放行。
- **主动瘦身换班（区别于故障接管 `takeover`）**：长时运行会话通过 `team handoff-brief --goal "..."` 生成 ≤ 8 KiB 精简简报（含核心台账 `.md` 路径、未推送分支/`.worktrees` 以及原会话 `/loop`、`goal`、`/schedule` 提醒）并退出后，新会话执行 `team session-rotate --from @<别名>` 原子过户职务/分组/未结任务/未结消息并复用原人类显示名，故意不读百兆旧日志；接班后按当前平台机制向用户确认重建循环/定时任务/目标，避免双跑。

## 5. 外部约束说明

模型服务自身的安全审查属于外部约束。本协议与结构化投递仅用于减少无关协议噪声、提升业务语义清晰度与异常恢复可靠性，不用于也不会尝试绕过任何模型安全机制。
