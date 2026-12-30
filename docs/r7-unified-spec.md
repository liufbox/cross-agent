# R7 统一跨机局域网规格（单引擎方案）

> **状态**：已合入 `master`（核心实现、单元测试、双进程模拟、单机/集群自动切换看板 UI 与 PS5.1 脚本验证已交付，并与 [使用手册.html](../使用手册.html#lan-plan) 对齐）。**当前权威跨机模型见第 12 节**（已废除旧第 1–11 节中的 `agt1:` 团队码、`lan-team.txt`、自动发现与白名单，改为统一中心注册服务器纯地址簿 + 托管机 `agl1:` 项目邀请码）。**真实两台物理办公电脑跨机实测、防火墙现场核验与生产注册服务器升级部署**仍列为待现场验证项。  
> **基线**：`master`（在 R6.7 / R6.8 单机正式版之上直接扩展，保留 `teamProtocolVersion = 3`、`lan_protocol_version = 1` 与菜单 2 统一加入流程）。  
> **上位约束**：[AGENTS.md](../AGENTS.md)、[项目定位与设计取舍](spec.md#项目定位与设计取舍)、[R6.7 主控防失忆、安全交接与轻量任务账本](r6.7-master-tasks.md)、[R6.8 自由分组二级控制与主动瘦身换会话](r6.8-two-tier-control.md)。

---

## 1. 定位与设计取舍

R7 统一方案在既有 R6.7 单机正式版之上直接扩展同网段/跨办公网多机协作能力，面向同一团队、可信办公网内的少量开发机，兼顾极简人工操作、最小网络暴露面与可控容灾。

### 1.1 核心架构选择

- **单引擎**：直接复用 `cmd/agentlink` 与 `internal/team`（R6.7），**废除独立 `cmd/lanlab` 双引擎**。
- **机器级一次登记、项目按需发现**：
  - 每台 PC 拥有独立于项目的持久设备身份 `machine-id.{key,pem}`，`machine_id = sha256(SPKI DER)`（小写 64 位十六进制）在**重启、DHCP 换 IP 与覆盖升级前后保持不变**。
  - 每台 PC 通过一次性 `agt1:` 团队入网码登记 **1 次**（若使用预置 `lan-team.txt` 的团队便携包则为 **0 次粘贴**）；默认显示名自动取 OS 主机名/用户名（**0 建档表单**）。
  - 公网 Linux 注册服务（`TCP 18670`，`cmd/agentlink-registry`）仅保存签名的 `MachineAnnouncement` 记录（并兼容旧版 `/v1/publish`、`/v1/lookup`），**不保存任何项目名、任务、消息或会话凭据**。
- **纯本地隔离与选择性加入**：
  - 纯本地项目（`lan_enabled = 0`）严格留在本机，对其他机器**完全不可见**。
  - 中心机点击 1 次“共享给团队”（或 `team lan share`）后，团队成员通过 mTLS `POST /v1/lan/projects` 自动发现共享项目并呈现在看板与菜单 2 列表中（支持可选项目级 `machine_id` 白名单；无目录服务时保留 `agl1:` 加入码兜底）。
  - 在任意 PC 上，用户按会话通过菜单 2 选择性加入 Codex / Claude Code / Antigravity；未加入会话保持纯本地；同一台 PC 的不同会话可分别加入不同项目。
- **非中心机零入站端口**：
  - 非中心参与机（含热备机）开放 **0 个入站端口**（`Port = 0`，**0 次 Windows Defender 防火墙弹窗**）。仅承担某个项目中心职责的 PC 开放局域网 mTLS 监听端口 `TCP 46172`。
- **一份权威账本**：每个跨机项目仅由一台**中心机**（Center）持有该项目唯一的权威状态（仍落盘在既有 `team.db` 中）；参与机（Peer）不维护分叉业务副本，仅保留本机项目、`lan_outbox` 离线暂存队列、可选只读备份快照及设备信任信息。
- **三端平等支持**：Codex 桌面版、Claude Code CLI、Antigravity App 在中心机与参与机上享受同等成员资格、路由可靠性、任务账本与看板可见性。
- **原生继承 R6.7 / R6.8 全部能力**（零重新实现、零双套语义）：
  - `team task` 轻量任务账本（短号、依赖 DAG、独立验收、`task_tracker` 助理权限、二级组长域内权限、非侵入 `unsettled_task_ids` 提示）。
  - R6.8 自由分组二级控制（`groups`、`@group:<id>`、`two_tier` 路由与 `--bypass-tier`）与主动瘦身换班（`handoff-brief`、`session-rotate`）。
  - Claude Code 6 个窄接口 MCP 工具（`inbox`、`inbox_batch`、`recover_list`、`ack`、`ack_batch`、`consume`）。
  - 主控防失忆锚点 `master_hint` 与单调交接代次 `main_epoch`（`team main` 本地授权弹窗）。
  - `checkpoint`、结果登记与跨机 `takeover` / `session-takeover`。
  - 既有投递契约 `pointer_v1` / `structured_v1`（按原 ID 取件、ACK 前不消费、禁止自动重发未知件）。
  - Antigravity `agy_sidecar` 调度、`team pull` 队首主动领取及 `UNKNOWN` 忙时核对提醒。
  - 统一只读看板 `dashboard.html`（零 `innerHTML`、脱敏展示）。

### 1.2 与旧 R7 草案相比的裁剪与简化项

对照 [项目定位与设计取舍](spec.md#项目定位与设计取舍)“先说明具体故障、现有方案不足和最小验收方法”原则，本次最终定稿显式裁剪与简化以下设计：

| 旧草案设计项 | 处理 | 理由与替代方案 |
| --- | --- | --- |
| 独立 `cmd/lanlab` 双引擎 | **废除** | 双引擎导致协议、迁移、看板与手册双重维护，且无法无缝继承 R6.7 任务账本与 AGY 调度。统一复用 `cmd/agentlink` + `internal/team`。 |
| 每个项目单独粘贴 `agl1:` 加入码作为主路径 | **降级为兜底** | 团队多机多项目下逐项目传递加入码人工负担高。改用机器级一次性 `agt1:` 入网码（或预置 `lan-team.txt` 免粘贴）+ mTLS `POST /v1/lan/projects` 自动发现；`agl1:` 仅保留为无目录服务兜底。 |
| 60s 异步增量主备推送 + 三阶段自动故障仲裁 | **裁剪/简化** | 办公网少量开发机不具备多数据中心脑裂诉求；推送模式还会要求热备机开放入站端口，自动仲裁则抬高误切脑裂风险。改用参与机 **Pull 热备**（`POST /v1/lan/backup-pull`，每 10 分钟仅在版本变化时拉取，1 个开关，0 入站端口），计划内迁移采用 **1 步在线 Pull 迁移**（中心本地确认并置 `lan_retired = 1`）+ 离线 `export/import` 兜底。 |
| 类 TUF 自动更新器 | **裁剪** | 自建签名仓库、回滚保护与自动换二进制引入重型运维面。改用 `lan_protocol_version = 1` 显式协商 + 受控手动覆盖升级（保留 `team.db` 与 `machine-id.{key,pem}`）。 |

### 1.3 新增复杂度与解决的已知问题

按 `AGENTS.md` 评审要求，逐项说明新增机制对应的实际问题、用户操作次数与恢复路径：

| 新增机制 | 解决的已知问题 | 用户操作次数 | 故障恢复方式 |
| --- | --- | --- | --- |
| 持久设备身份 `machine-id.{key,pem}` + mTLS 1.3 | 跨机请求无原生本机回环隔离，易被局域网伪造来源或嗅探；重启/换 IP 后身份漂移 | **0**（自动生成；默认机器名取 OS 主机名/用户名） | 证书损坏或换机时重新生成并重新登记；覆盖升级保留原密钥对 |
| 机器级入网码 `agt1:` / 预置 `lan-team.txt` | 人工抄写 IP、端口、指纹或逐项目反复粘贴加入码易出错且有泄露风险 | 每台 PC **1 次**粘贴（便携包预置 `lan-team.txt` 时为 **0 次**） | 入网码过期或泄露可重新签发/撤销；参与机重贴新码或更新 `lan-team.txt` |
| 公网 Linux 注册服务 `cmd/agentlink-registry`（`TCP 18670`） | 办公网 DHCP 换 IP、重启或跨网段导致机器失联，且非中心机不应开入站端口 | **0**（启动/重启/内网 IPv4 变化时自动重签重注册，非中心机 `Port=0`） | 注册服务不可达时回退至本地缓存地址；仍失败走 `lan_outbox` 暂存 |
| 项目自动发现 `POST /v1/lan/projects` + 可选白名单 | 多项目协作下成员不知团队有哪些共享项目，同时又必须防止纯本地项目泄露 | 中心机 **1 次**“共享给团队”/ `team lan share`；参与机 **0 次**发现配置 | 无目录服务时可用 `agl1:` 兜底；不需要共享时取消共享或配置 `machine_id` 白名单 |
| `lan_outbox` 离线暂存队列 | 中心机重启/休眠/断网时参与机消息或操作直接丢失 | **0**（自动暂存与幂等补交） | 恢复连通后按原 `request_id` 自动补交，纯本地项目不受影响 |
| Pull 热备 `POST /v1/lan/backup-pull` + 在线 Pull 迁移 / 离线 `export/import` | 中心机损坏或需更换硬件时缺少零端口热备与无损迁移手段 | 热备 **1 个开关**（0 入站端口）；迁移 **1 步**在线 Pull（中心本地确认）或离线 2 条命令 | 旧中心事务置 `lan_retired = 1` 防双写；在线迁移受阻时退回离线 `export/import` 并核对 `lan_epoch` |

---

## 2. 用户操作次数对比与加入红线（守住 `AGENTS.md`）

严格对照 [加入项目的固定验收条件](spec.md#项目定位与设计取舍)，**不新增任何日常会话加入步骤，不改变菜单 2 统一加入提示**。

| 场景 | 旧方案 / 传统人工方式 | 本规格最终方案人工操作 | 入站端口 / 防火墙弹窗 | 凭证边界 |
| --- | --- | --- | --- | --- |
| **纯单机 / 不注册模式（默认）** | 菜单 2 选项目，每会话粘贴 1 次提示 | **0 变化**：未显式指定注册服务器时保持纯本机多 Agent 协调，**0 外联请求、0 身份文件、0 入站端口**（随时可 `team lan unregister` 退回） | 0 端口 / 0 弹窗 | 无跨机凭证 |
| **团队新 PC 显式登记（便携包预置 `lan-team.txt`）** | 手填机器名、IP、端口、逐项目贴加入码 | **0 次粘贴、0 表单**，但须用户显式点击/执行 `team lan register --from-package`（**绝不静默自动注册**；默认机器名 = OS 主机名/用户名） | 0 端口 / 0 弹窗 | `lan-team.txt` 不进入模型上下文 |
| **团队新 PC 首次登记（一次性 `agt1:` 入网码）** | 逐项目手填地址与令牌 | 每台 PC **1 次**粘贴 `agt1:`（经 stdin 传入，**0 表单**） | 0 端口 / 0 弹窗 | 入网码不进命令行参数、历史与模型上下文 |
| **机器重启 / DHCP 换 IP** | 人工重查 IP、更新各机配置 | **0 次**（自动用同一 `machine_id` 重签并 `POST /v1/machines/register` 更新 IP:Port） | 非中心机保持 0 端口 | 仅上报签名地址记录，无项目数据 |
| **中心机共享项目（A 机）** | 逐项目生成并分发 `agl1:` 加入码 | 建项或选老项目后，点击 **1 次**“共享给团队” / `team lan share`（可选设 `machine_id` 白名单） | **仅中心机**开 `TCP 46172` | 无凭据进入会话提示 |
| **参与机发现并加入会话（B 机）** | 先贴 `agl1:` 再逐会话加入 | 共享项目**自动出现**在看板与菜单 2 列表；每个想加入的 Codex / Claude Code / Antigravity 会话粘贴 **1 次**菜单 2 统一提示（未加入会话保持纯本地，不同会话可加不同项目） | 0 端口 / 0 弹窗 | 菜单 2 提示**无凭证、无 IP、无端口** |
| **无目录服务兜底** | 无法跨机发现 | 中心生成 `agl1:`，参与机经 stdin 粘贴 1 次 `team lan attach` | 非中心机 0 端口 | `agl1:` 不进模型上下文 |
| **可选热备机（Standby Backup）** | 配置主备双向监听、防火墙与仲裁 | 在参与机打开 **1 个开关**（Pull 模式，每 10 分钟仅在版本变化时拉取） | **0 端口 / 0 弹窗** | 仅经已认证 mTLS 拉取，不做自动切换 |
| **计划内中心迁移** | 多步导出/传输/修改配置/重绑 | **1 步**在线 Pull 迁移（中心机本地弹窗确认并置 `lan_retired = 1`）；离线兜底 `export/import` | 仅新中心接管后开 `TCP 46172` | 迁移快照含运行状态，禁入仓库 |
| **中心健康 + 主控 PC 失联** | 等待旧主控上线或改库 | 中心机操作者执行 `team main`（本地弹窗确认） | 0 新增端口 | 受 `main-admin.key` 保护 |
| **软件升级** | 维护自动更新器与回滚仓库 | 受控手动覆盖升级（保留 `team.db` 与 `machine-id.{key,pem}`）+ `lan_protocol_version = 1` 协商 | 0 新增端口 | 无额外凭据 |

**加入红线**：
1. 禁止把 `agt1:`、`lan-team.txt` 内容、`agl1:`、中心令牌、证书私钥或公网注册地址拼入菜单 2 提示或任何模型可见输出。
2. 禁止要求用户在正常加入过程中填写建档表单、手选平台、手填 `machine_id`、手改 JSON/数据库或手配端口。
3. 参与机完成团队登记并从看板/菜单 2 选中共享项目后，对已加入跨机项目的 `team` CLI 调用应透明代理至中心，保持会话侧命令形态与单机一致；同一台 PC 上未加入的会话及 `lan_enabled = 0` 的纯本地项目完全不受影响。

---

## 3. 三端 × 同机/跨机路由矩阵

所有消息仍遵守 R6.6/R6.7 的唯一性、队列顺序、`pointer_v1` / `structured_v1` 指针投递与 `UNKNOWN` 不换路不重发约束。发件会话不自选通道，由 `internal/team` 按发件人与收件人的 `(machine_id, platform)` 自动判定：

| 发件端 \ 收件端 | 同机 Codex | 跨机 Codex | 同机 Claude Code | 跨机 Claude Code | 同机 Antigravity | 跨机 Antigravity |
| --- | --- | --- | --- | --- | --- | --- |
| **Codex** | `native` | `center` | `center` | `center` | `agy_sidecar` | `agy_sidecar` |
| **Claude Code** | `center` | `center` | `native` | `center` | `agy_sidecar` | `agy_sidecar` |
| **Antigravity** | `center` | `center` | `center` | `center` | `native` | `agy_sidecar` |

### 3.1 路由语义

1. **同机同平台（含 Codex→Codex、Claude→Claude、Antigravity→Antigravity）**：先按原生直达策略拦截 `team send` 并引导使用客户端原生通知，业务正文不经中心中转。
2. **跨机或跨平台目标为 Antigravity**：统一走 `agy_sidecar`。信件在中心 `team.db` 持久化排队；目标机本地 Sidecar 投递（严格遵守活动代次、新鲜顶层 `fullyIdle` `Stop`、单在途租期与 `busy-notify` 规则）或由该 AGY 根会话通过 `team pull` 主动领取队首。
3. **跨机同平台（A Codex→B Codex、A Claude→B Claude）与全部跨平台（非 AGY）**：统一走 `center`。信件在中心 `team.db` 持久化；目标参与机（`Port = 0`，无入站端口）通过**主动出站 mTLS 长轮询** `POST /v1/lan/poll-dispatch` 拉取待投递指针（仅指针与元数据，不含正文/凭据/原生 ID），由目标机本地适配器投递至本机 Codex 队列或 Claude Channel，再由收件会话凭原 ID 取件、ACK 与消费。
4. **单机多项目隔离**：路由判定始终限定在消息所属的 `project_id` 内；同一台 PC 上不同会话可加入不同项目，跨项目消息严格拒绝；`lan_enabled = 0` 的纯本地项目不产生任何跨机路由。

### 3.2 `main_epoch` 与 `lan_epoch` 区分

两个代次相互独立、均单调递增，禁止混用：

| 字段 | 归属含义 | 何时递增 | 用途 |
| --- | --- | --- | --- |
| `main_epoch` | 项目**主控交接代次** | `team main` 将主控从旧成员切换至新成员时 | 配合 `projects.main_id` 与 `projects.version` 识别主控代次，生成防失忆 `master_hint` |
| `lan_epoch` | 项目**中心迁移代次** | 在线 Pull 迁移或 `team lan import` 在新中心承接迁入项目时 | 标识权威中心已切换，拒绝旧代次中心的陈旧写入或陈旧长轮询代理状态 |

---

## 4. 安全与寻址模型

### 4.1 持久设备身份、默认命名与 mTLS 1.3

- 每台安装 AgentLink 的电脑在首次启用跨机能力时自动生成持久 ECDSA P-256 密钥对与自签 TLS 1.3 证书：`machine-id.key`、`machine-id.pem`（仅本机当前用户可读权限，私钥禁止导出、禁止提交仓库、禁止进入模型上下文）。
- 设备唯一标识 `machine_id` 定义为证书 **SubjectPublicKeyInfo (SPKI) DER 编码的小写 64 位十六进制 SHA-256**，在**重启、DHCP 换 IP 与覆盖升级后保持不变**。
- 默认机器显示名直接取 OS 主机名/用户名，无需用户填写建档表单。
- `machine_id` 同时用于：
  1. mTLS 1.3 双向握手中的设备身份钉扎（Peer 与 Center 互验对端证书 SPKI 哈希是否匹配登记的 `machine_id`）；
  2. 公网 Linux 注册服务 `cmd/agentlink-registry` 中的唯一寻址键与签名校验锚点；
  3. 项目级可选 `machine_id` 白名单与成员归属校验键。

### 4.2 公网 Linux 注册服务（`cmd/agentlink-registry`，`TCP 18670`）

- **主协议端点**：`POST /v1/machines/register`（提交由本机 `machine-id.key` 签名的 `MachineAnnouncement` 记录）。
  - **自动重签重注册**：每台 PC 在启动、重启或检测到本机私网 IPv4 变更时，自动使用**同一 `machine_id`** 重新签名并调用 `POST /v1/machines/register` 更新最新 `IP:Port`。
  - **零入站端口语义**：仅作为参与机（含热备机）的 PC 上报 `Port = 0`，不监听任何入站端口；仅承担项目中心职责的 PC 上报其局域网 mTLS 监听端口 `TCP 46172`。
- **兼容端点**：继续兼容 `internal/directory` 既有 `POST /v1/publish` 与 `POST /v1/lookup` 地址注册协议。
- **数据最小化**：注册服务**仅存储签名的 `MachineAnnouncement`（设备公钥/ID、默认显示名、更新时间戳/序号、最新内网 `IP:Port` 及签名）与兼容地址映射**；**严禁存储或传输任何项目名、`project_id`、任务、成员列表、消息正文、`agt1:`/`agl1:` 加入码、令牌或原生会话 ID**。
- **端口规划**：
  - 公网 Linux 注册服务：`TCP 18670`（`cmd/agentlink-registry`）。
  - 中心机局域网 mTLS 监听：`TCP 46172`（仅当该 PC 共享项目担任中心机时开启）。
  - 非中心参与机（含热备机）：**0 入站端口**（`Port = 0`，无 Windows Defender 防火墙弹窗）。
- **边界约束**：公网注册入口**仅用于设备地址寻址**，部署侧必须配置来源访问限制（如办公网出口允许列表 / 限流 / 防滥用）；所有项目发现、业务信件、任务账本、备份拉取与控制请求一律在办公网内网经 mTLS 直连传输，**业务数据不出办公网内网**。
- **脱敏要求**：**禁止**在代码注释、测试夹具、规格文档或用户手册中写入真实服务器 IP、公网域名、密钥或令牌。

### 4.3 团队入网码 `agt1:`、项目自动发现、`agl1:` 兜底与归属校验

- **团队级入网码 `agt1:` / `lan-team.txt`**（主路径，与具体项目无关）：
  - 新 PC 通过一次性 `agt1:<base64url-payload>` 团队入网码登记 1 次（载荷仅含注册服务地址提示、一次性入网令牌及过期元数据；经 **stdin** 传入，不走命令行参数、不进 shell 历史、不进入模型上下文）。
  - 若分发的是预置 `lan-team.txt` 的团队便携包，也仅在用户显式执行 `team lan register --from-package`（或在看板/启动器点击加入团队）后才读取登记，**未显式指定远程注册服务器时绝不静默外联，始终保持纯本机协调模式**。随时可执行 `team lan unregister` 注销并退回纯本机模式（保留全部本地项目）。
  - 注册服务/中心仅保存令牌哈希、创建时间、过期时间与是否已兑换/撤销，不持久化明文令牌。
- **项目级共享与自动发现（主路径）**：
  - 纯本地项目默认 `lan_enabled = 0`，不对外暴露，不响应远端查询。
  - 中心机点击“共享给团队”或执行 `team lan share` 后置 `lan_enabled = 1`，开启 `TCP 46172` mTLS 监听，并支持可选的项目级 `machine_id` 允许列表（白名单）。
  - 已登记的团队参与机经已认证 mTLS 调用 `POST /v1/lan/projects` 自动拉取中心共享的项目摘要列表（按 `lan_enabled = 1` 及白名单过滤），直接呈现在本机看板与菜单 2 列表。
- **无目录服务兜底 `agl1:`**：
  - 当团队未部署或暂不可达公网注册服务时，保留项目级 `agl1:<base64url-payload>` 加入码（含中心 `machine_id` 钉扎、候选直连地址/端口、一次性/短期随机加入令牌及过期元数据）。
  - `team lan attach` 经 **stdin** 读取 `agl1:`；中心仅保存令牌哈希，不落明文。
- **成员归属校验（防跨机伪造 `machine_id`）**：
  - 所有跨机业务 API 在完成 mTLS 握手后，由服务端直接从对端已验证 TLS 证书提取真实 `authenticated_machine_id`。
  - 凡请求声称的 `machine_id` 或操作目标成员绑定的 `owner_machine_id` 与 `authenticated_machine_id` 不一致，一律以鉴权错误拒绝，**不得信任请求体自报的 `machine_id`**。
  - 成员凭据仍与具体项目及绑定严格关联，跨项目越权访问一律拒绝。

### 4.4 协议版本协商与受控升级

- 定义 `lan_protocol_version = 1`（与单机 `teamProtocolVersion = 3` 独立演进，互不破坏）。
- 在登记、项目发现 `POST /v1/lan/projects`、每次代理业务请求头、`/v1/lan/poll-dispatch` 与 `/v1/lan/backup-pull` 握手中携带/核对 `lan_protocol_version`。
- 当参与机与中心版本不兼容时，拒绝执行可能产生语义歧义的写操作，并返回明确错误码与升级指引。
- 升级方式采用**受控手动覆盖升级**：替换可执行文件时**保留 `team.db` 与 `machine-id.{key,pem}`**（`machine_id` 不变，无需重新入网或重新建项）。不做类 TUF 自动更新器。

---

## 5. 故障恢复与简化容灾

### 5.1 中心离线（`lan_outbox`）

- 当参与机无法连接跨机项目中心（网络中断、中心休眠/重启或暂不可达）时：
  - 将可幂等补交的出站写操作写入参与机本地 `lan_outbox` 表，立即向调用方返回状态 `STAGED_OFFLINE` 与稳定 `request_id`（不丢失、不阻塞返回、不假报已送达）。
  - 中心恢复可达后，后台补交按原 `request_id` 顺序幂等提交；服务端依据既有 `request_id` 去重语义保证不产生重复消息或重复状态推进。
  - **故障隔离**：参与机上托管的纯本地项目（`lan_enabled = 0`）完全走本地 `team.db`，不受跨机中心离线影响。
  - 对于结果已发出但网络中断、状态不明的消息，仍遵循 R6.6/R6.7 `UNKNOWN` 规则：不自动重发、不切换通道，待连通后按原 ID 核对或由发件方显式核销。

### 5.2 中心健康但主控失机

- 当中心机本身健康、仅原主控所在参与机宕机或离线时：
  - 中心本机操作者无需等待旧主控上线，直接在本机执行 `team main`（仍受本机 `main-admin.key` 与 Windows 交互式弹窗确认保护），将主控重授给任一已验证的 `READY` 成员。
  - 切换原子递增 `projects.version` 与 `projects.main_epoch`，原主控即使日后恢复上线也不再拥有主控权限；新主控按 `master_hint` 核对 `team events`、`team status` 与任务账本。

### 5.3 热备机制（参与机 Pull 模式，0 入站端口）

- 任一参与机可打开 **1 个热备开关**，作为指定共享项目的只读冷/热备副本机，全程**开放 0 个入站端口**（无防火墙弹窗）。
- 热备机每 **10 分钟**发起一次出站 mTLS 请求 `POST /v1/lan/backup-pull`：携带本地已拉取的项目版本/代次；仅当中心项目版本发生变更时才下载增量或完整一致快照并原子落盘，无变更时立即返回空响应。
- 热备副本为只读待命状态，**不做自动主备切换或三阶段仲裁**，避免办公网抖动引发误切与脑裂。

### 5.4 计划内中心迁移与离线兜底

- **主路径：1 步在线 Pull 迁移**：
  - 目标参与机发起在线 Pull 迁移请求；旧中心在本机弹出**本地确认对话框**，经管理员确认后在同一事务中将该项目标记为 `lan_retired = 1`（拒绝旧中心后续一切业务写入与新派发）并向目标机返回最新一致快照。
  - 目标机原子导入快照，递增 `lan_epoch = 旧值 + 1`，重置 `lan_retired = 0`，开启 `TCP 46172` 并以相同 `machine_id` 向注册服务更新为新中心；其余参与机通过自动发现与 `lan_epoch` 校验无感切换至新中心。
- **兜底路径：离线文件快照 `export` / `import`**：
  - `team lan export`：导出指定项目完整一致逻辑快照（含项目元数据、成员与绑定、主控与 `main_epoch`/`lan_epoch`、任务与事件、消息记录与 `mail_work_state` 等）。快照含敏感运行状态，仅限管理员本机妥善保存与带外迁移，禁止提交仓库。
  - `team lan export --retire`：导出并在同一事务中将旧中心该项目标记为 `lan_retired = 1`，避免双中心并发分叉。
  - `team lan import`：在新中心原子导入快照，递增 `lan_epoch = 旧值 + 1`，重置 `lan_retired = 0`。
- **原中心硬件彻底损毁（未执行退休确认）**：由操作者在最近一次 Pull 热备副本机或离线快照上手动提升/导入为新中心（递增 `lan_epoch`），并核对最后一次备份时间点后的缺失时段。

---

## 6. 分阶段里程碑与验收矩阵

> 以下 Phase A / B / C 的代码、单测、模拟 E2E、看板/启动器/手册与 PowerShell 5.1 脚本验证均已交付并合入 `master`；**真实两台物理办公电脑跨机实测、防火墙现场核验与生产服务器升级部署**仍列为待现场验证项。

### Phase A：规格定稿与存储/传输核心（已交付）

- **交付物**：
  - `docs/r7-unified-spec.md`（本规格，已完成最终设计定稿）。
  - `internal/directory`：兼容 `POST /v1/publish`、`POST /v1/lookup` 并扩展 `POST /v1/machines/register` 客户端（签名 `MachineAnnouncement`、最小化载荷、超时与缓存回退）。
  - `internal/lan`：ECDSA P-256 `machine-id.{key,pem}` 生成与 `machine_id = sha256(SPKI DER)` 小写 hex-64 计算、mTLS 1.3 配置构造、团队入网码 `agt1:` / `lan-team.txt` 与兜底 `agl1:` 编解码与令牌哈希、`lan_protocol_version = 1` 常量与协商结构。
  - `internal/team` 多机扩展（保持旧 R6.7 库幂等升级）：`lan_enabled` 隔离字段、`machine_id` 归属与可选项目级白名单、`lan_epoch`/`lan_retired`、`lan_outbox` 表、路由判定矩阵扩展（同机/跨机 × 三端）、快照 `export`/`import` 核心函数。
- **验收标准（单元测试）**：
  - 证书生成、SPKI SHA-256 小写 hex-64 稳定性与 mTLS 钉扎；模拟重启/换 IP 后 `machine_id` 不变。
  - `agt1:` / `lan-team.txt` 与兜底 `agl1:` 编解码、防伪与令牌哈希（不落明文）。
  - `MachineAnnouncement` 签名校验与载荷审计（零项目名、`project_id`、任务、消息或凭据字段）。
  - 老 R6.7 库幂等迁移、`lan_enabled = 0` 项目不可见、白名单过滤、路由矩阵 9 组合判定、跨机伪造 `machine_id` 拒绝、`lan_retired = 1` 拒绝写入、`export`/`import` 递增 `lan_epoch`、`lan_outbox` 幂等重放。

### Phase B：注册服务、中心服务、代理、派发泵与双进程 E2E（已交付）

- **交付物**：
  - `cmd/agentlink-registry` 公网 Linux 注册服务（`TCP 18670`）：存储签名 `MachineAnnouncement`（`POST /v1/machines/register`），兼容 `/v1/publish` 与 `/v1/lookup`，不含任何项目/业务数据。
  - `cmd/agentlink` 中心 LAN HTTPS 服务：仅在共享项目（`lan_enabled = 1`）的中心 PC 开启 `TCP 46172`（mTLS 1.3 + `lan_protocol_version` 校验 + 证书身份提取）；参与机（含热备机）保持 `Port = 0`（0 入站端口）。
  - 启动/重启/私网 IPv4 变更自动重签重注册（保持同一 `machine_id`）；默认机器名取 OS 主机名/用户名。
  - 项目自动发现端点 `POST /v1/lan/projects`（按 `lan_enabled = 1` 与可选 `machine_id` 白名单过滤）。
  - 参与机透明代理、`lan_outbox` 离线暂存（`STAGED_OFFLINE` + `request_id`）与长轮询派发泵 `POST /v1/lan/poll-dispatch`。
  - 热备与迁移端点：`POST /v1/lan/backup-pull`（每 10 分钟仅版本变化时拉取）、1 步在线 Pull 迁移（中心本地确认 + `lan_retired = 1`）。
  - CLI 子命令：团队登记（`agt1:` stdin / `lan-team.txt`）、`team lan share`（含可选白名单）、`team lan attach`（`agl1:` stdin 兜底）、`team lan export`（含 `--retire`）、`team lan import`、热备开关与状态诊断。
- **验收标准（双进程 / 模拟 E2E）**：
  - 覆盖 **9 条三端 × 跨机/同机路由**（Codex↔Codex、Claude↔Claude、AGY↔AGY、Codex↔Claude、Codex↔AGY、Claude↔AGY）。
  - 验证非中心 PC 全程 `Port = 0`（0 监听端口）；纯本地项目（`lan_enabled = 0`）对其他 PC 不可见；同机不同会话可选择性加入不同项目、未加入会话保持纯本地。
  - 验证重启与模拟 IPv4 变更后自动重注册且 `machine_id` 不变；验证 `STAGED_OFFLINE` 暂存与幂等补交、`UNKNOWN` 不重发不换路。
  - 验证中心健康下 `team main` 接管离线主控、10 分钟 Pull 热备仅在版本变化时拉取、1 步在线 Pull 迁移与离线 `export/import` 递增 `lan_epoch` 并锁定旧中心 `lan_retired = 1`。
  - 验证协议版本不兼容报错提示与覆盖升级保留 `team.db` / `machine-id.{key,pem}`。

### Phase C：看板、启动器、手册同步与实机双机验收（代码、看板、启动器、手册与脚本验证已交付；真实双机现场实测待完成）

- **交付物**：
  - `dashboard.html` 与启动器入口：
    - 团队首次登记（预置 `lan-team.txt` 免粘贴 / `agt1:` stdin 入口），0 建档表单（默认 OS 主机名/用户名）。
    - 中心机 1 按钮“共享给团队”与可选 `machine_id` 白名单；看板与菜单 2 自动展示发现的共享项目（过滤 `lan_enabled = 0`）。
    - 参与机 1 开关开启 Pull 热备（注明 0 入站端口）、1 步在线 Pull 迁移入口与兜底 `agl1:` stdin 入口。
    - 展示跨机角色（中心/参与机/热备）、`lan_epoch`、`lan_outbox` 计数、`lan_retired` 状态与版本兼容提示，绝不回显加入码明文、入网令牌或私钥。
  - 同步修订根目录权威手册 `使用手册.html` 与受影响操作指南（菜单编号与启动器严格一致，复制示例无凭据、无真实 IP，未实测项明确标注规划/未验证）。
  - 执行 `AGENTS.md` 规定的 Windows PowerShell 5.1 回归脚本：
    - `scripts/Test-PortableScripts.ps1`
    - `scripts/Test-Install-TeamStartMenu.ps1`
    - `scripts/Test-BuildPortable.ps1`
  - 从实际解压包复验受影响入口、手册相对路径、窄屏与打印版。
- **验收矩阵（实机与模拟分栏）**：
  - 分别记录：**Codex 内部**、**Claude Code 内部**、**Codex→Claude Code**、**Claude Code→Codex**，以及涉及 **Antigravity** 的同机/跨机路径（含 `agy_sidecar` 与 `team pull`）。
  - 额外核验：非中心机 Windows 防火墙 0 弹窗、纯本地项目不可见、同机多项目选择性加入、DHCP/重启后 `machine_id` 不变与自动恢复、10 分钟 Pull 热备、1 步在线 Pull 迁移、覆盖升级保留 `team.db`。
  - 每条记录须含：消息 ID、实际路由（`native`/`center`/`agy_sidecar`）、原生工具证据、实际收件与消费、失败重试及必要人工操作、软件版本及未验证项。
  - 严禁在验收报告或仓库中提交真实 IP、凭据、令牌、私密聊天正文或原生身份文件。

## 8. R6.8 兼容与跨机适配（同步 `master` `f28d0ac`）

R7 单引擎架构与 R6.8（二级控制组、主动瘦身换班、批量收件/签收）完全兼容，无需推翻核心设计；已完成以下 7 项跨机适配：

1. **快照、导入与修订号（18 张表 + 8 列）**：`ProjectSnapshot`、`ExportProjectSnapshotForMachine`、`ImportProjectSnapshot` 与 `ProjectDataRevision` 覆盖 `groups`、`session_handoff_briefs` 及 `projects.{tier_mode,cross_group_policy}`、`members.{group_id,rotated_to_member_id}`、`session_takeover_grants.{mode,expected_main_epoch,expected_lead_epoch}`、`tasks.group_id`，增量字段使用 `omitempty` 保持旧快照向后兼容。
2. **跨机 `@group:<id>` 解析**：`resolveGroupLeadTargetTx` 同步读取 `machine_id` 与 `machine_name`，防止参与机上的二级组长被中心机误判为同机 `native`。
3. **`lan_retired=1` 写保护**：`groups.go` 全部写事务与 `AdminGroupNotify`、`session_rotate.go` 的 `AdminSessionRotateAuthorize`/`AdminSessionRotateRevoke` 及 `AdminCloseHistoricalUnknown` 均接入 `ensureProjectNotRetiredTx`；只读操作 `group-list` 与 `mail-inbox-batch` 在退役旧中心仍保持可读。
4. **远端 RPC 鉴权与唤醒**：`isHostOnlyOp` 统一拦截所有 `admin-*` 前缀操作（含 R6.8 新增 12 个 `admin-group-*` / `admin-project-tier` / `admin-close-historical-unknown` / `admin-session-rotate-*`），禁止经 `/v1/lan/rpc` 调用；`isLanMutatingOp` 与 `handleLocal` 覆盖 R6.8 写操作并调用 `notifyLanIfMutated`，保证 `admin-group-notify` 等通知即时唤醒参与机长轮询。
5. **离线暂存 `Ref`/`BypassTier` 与远端换班清理**：远端 `send` 预解析与 `lan_outbox`（新增 `bypass_tier` 列）完整透传 `ref` 与 `bypass_tier`；参与机执行 `session-rotate` / `session-takeover` 退役旧成员时清理本机 `presence` 缓存；`mail-inbox-batch` 返回前剥离 `Self`。
6. **中心/参与机看板边界与远端快照拉取**：`/v1/team/lan` 新增只读 `remote-snapshot` 操作（无需 `admin_secret`，仍受 loopback + empty Origin + `installSecret` 保护），参与机看板通过 `hydrateDiscoveredRemoteProjects` 以 1.5s 超时拉取中心机完整项目快照（含 `tier_mode`、`groups`、成员与 `machine_name`，中心离线时优雅降级为占位卡片）；`buildTeamDashboardControls` 对 `member.MachineID != ""` 跳过本机进程/日志体积/人工等待探测；`handleDashboardClaudeNew` 在参与机查不到本地组时回退查远端快照，支持参与机直接组内「+ 新增 Claude」；`handleDashboardSessionRotateNotifyBrief` 允许对远端 `READY` 成员投递简报提醒；参与机看板隐藏/禁用 `admin-*` 宿主操作并提示回中心机操作，同时保留「复制入组提示」与「+ 新增 Claude」。
7. **跨机协议版本**：保持 `lan_protocol_version = 1`（`ProjectSnapshot` 新增字段均为 `omitempty` 可选字段）。中心机 `checkOwnerRunning` 仅检查中心本机进程，对远端会话不产生误拦截。

## 9. 看板中心服务器设置、机器显示名与按机器视图

- **本机显示名与跨机同步**：新增本机表 `lan_local_profile`（不纳入 18 表项目快照），注册前后均可通过看板 `lan/rename-machine` 或 CLI `team lan rename --name` 改名；看板跨机设置弹窗的「本机显示名」已统一为顶部单一输入栏（注册前加入/创建自动复用，注册后点击「保存名称」即时同步）。保存时同步更新 `lan_team_config`、本机成员与 `lan_machines`，若已配置 `directory_url` 则立即重新签名注册，并向已连接远端中心发送短超时 `poll-dispatch` 携名刷新（无目录服务 `agl1:` 场景亦即时生效）。`handleLANSnapshot` 仅在线路 JSON 副本中回填中心机 `machine_id` / `machine_name`，不在本机 `ReadDashboard` 中给本机成员写 `machine_id`，以保护宿主侧本地进程探测。
- **中心注册服务器设置**：看板右上角弹窗升级为「跨机协作与中心服务器设置」，未注册状态可在「创建新团队并设置中心注册服务器」填写 `directory_url` 与本机名称；已注册状态新增 `lan/set-directory` / `team lan set-directory --directory-url` 就地修改或清空中心注册服务器地址并生成更新后的 `agt1:` 团队码。
- **三视图与全局机器标识**：会话目录支持 `按二级组（树形）`、`按机器` 与 `按 Agent` 三视图（按项目记忆偏好）。`按二级组（树形）`、`按机器`、`按 Agent` 与详情面板均显示机器名称徽章（区分本机绿色、远端蓝色）并支持按机器名/短 ID 搜索。

## 10. 中心迁移归属修复、跨机分层交接、多项目 UI 与长轮询防泄漏修复

- **模块 A（中心迁移归属与旧中心回连）**：`ProjectSnapshot` 新增可选 `center_machine_id` / `center_machine_name` / `center_public_key`；`ImportProjectSnapshotForMachine` 在激活新中心时将新中心自身成员归一为 `machine_id=""`（并清理对应旧 `lan_session_bindings`），同时将旧中心自动补录为 `ACTIVE` `lan_peers`（不复活已吊销机器；若启用白名单且旧中心有存活成员则自动保留访问权限）。`RetiredMemberProject` 让旧中心存活会话在发现更高 `lan_epoch` 后透明路由至新中心。
- **模块 B（跨机会话职责交接）**：采用「事务过户 + ≤ 8 KiB 结构化 `handoff_brief` + Git 分支/相对路径引用」，不跨机传输大日志或本机绝对路径。`SessionRotateBundle` / `SessionTakeoverBundle` 新增 `cross_machine`、`previous_machine_name`、`new_machine_name`；跨机 `session-takeover` 附带 `handoff_brief` 并剥离旧机 `working_dir` / `worktree` / `memory_paths` / `previous_session_log`。`DashboardProject` 附带只读 `pending_rotations`，参与机看板提供 `session-rotate/local-prompt` 与 `session-rotate/local-launch-claude`（使用本机 `agentlink.exe` 路径与目录）。
- **模块 C（多项目角色角标、筛选与白名单 UI）**：左侧项目列表显示 `本机` / `中心` / `参与` / `未加入` 角标并提供 `全部项目` / `本机已参与` 筛选；`opStatus` 在 `SharedProjects` 中回传 `allowlist`，中心机 `#lan-modal` 提供「可见机器范围（白名单）」勾选界面。
- **泄漏修复（根因闭环）**：
  1. `lanPollDispatchRequest` 新增 `known_ids`，`handleLANPollDispatch` 仅在存在未见新消息时立即返回，否则正常长轮询等待 `wakeCh`/超时；`runRemotePump` 同时保留同集快返退避（`1s -> 2s -> 5s -> 15s`）防御旧中心。
  2. `lan.NewTransport` 限流连接池并在 `lanManager` 内按 `(centerPin, machineID)` 缓存复用（上限 64，`Stop()` 时统一 `CloseIdleConnections`）；`directory.NewClient` 限流连接池并提供 `Close()`（全部调用点 `defer client.Close()`，纯校验改用 `directory.ValidateBaseURL`）。
  3. `UpdateLanPeerMachineName` 与 `UpdateRemoteProjectStatus` 在稳态轮询下抑制冗余 SQLite 写事务。

### 10.1 单机模式与集群模式自动切换 UI

- **自动判定（无手动开关）**：`hasCrossMachineProjects()` 仅在实际存在共享项目、远端项目或跨机角色项目时返回 `true`，左侧边栏才展示 `全部项目 / 本机已参与` 筛选条与角色角标（已注册但尚无跨机项目的机器仍保持简洁侧边栏）。`isClusterMode()` 在 `lan.registered` 或 `hasCrossMachineProjects()` 时控制右上角入口文案（`跨机协作 · 机名` vs `启用跨机协作`）与弹窗展开；退回纯本机后自动恢复。
- **单机模式精简**：隐藏侧边栏 `全部项目 / 本机已参与` 筛选条与角色角标、标题区角色/代次徽章、视图切换 `按机器` 按钮（缓存自动回退）、成员行机器徽章与搜索框 `/ 机器` 提示、详情抽屉「所在机器」字段；右上角按钮收轻为 `启用跨机协作`，弹窗默认仅呈现「加入已有团队」与「创建跨机团队」，`agl1:` 直连与单项目共享收入折叠区。
- **集群模式按项目分层**：`isProjectMultiMachine(p)` 仅对跨机项目（或集群模式下包含 ≥2 台机器的项目）显示 `按机器` 视图、机器名徽章与「所在机器」字段；纯本机未共享项目在集群模式下仍保持简洁。
- **注销安全保护与模态框防误触**：`team lan unregister` 与看板注销按钮在存在活跃共享中心项目（`enabled && !retired`）或待补交 `STAGED` 暂存消息时默认拦截并提示先停止共享/等待补交，避免误断队友连接；CLI 可显式传 `--force` 强制注销。看板全部居中弹窗已禁止误点背景遮罩关闭，须点击取消/关闭按钮或按 `Esc` 关闭，防止编辑草稿丢失。

## 11. 可轮换团队码（旧码作废，不影响已加入同事）

- **数据分离与兼容**：在 `agt1:` 载荷新增可选 `invite_token`（`omitempty`），注册服务器通过可选请求头 `X-AgentLink-Invite` 校验新机入队口令，保持 `MachineAnnouncement` 线协议与 `lan_protocol_version = 1` 不变。
- **持久成员与平滑升级**：`regserver` 新增 `team_members` 与 `team_invites` 表，启动时自动从既有 `machines WHERE withdraw=0` 迁移活跃成员；轮换接口 `POST /v1/machines/rotate-invite` 支持客户端上传 `KeepMembers`（本机 + 本地 `ACTIVE` `lan_machines` + 本地共享项目 `ACTIVE` `lan_peers`，去重上限 64），确保离线同事也不受影响。
- **入口**：看板跨机设置弹窗「更换团队码」、菜单 `18 → 8`、`agentlink team lan rotate-team-code`。旧团队码对新机器立即失效（403 并自动回滚本地 `lan_team_config`），已加入同事（含旧版客户端与离线重启）继续无感续期。

## 12. R7.1 极简重构：废除团队码，统一注册服务 + 托管机项目邀请码（当前权威）

> 本节优先于前文第 1–11 节关于 `agt1:` 团队码、`lan-team.txt`、自动发现、`lan_project_allowlist` 与 `rotate-team-code` 的描述。

### 12.1 变更原因与收益

- 旧版同时维护 `agt1:` 团队码与 `agl1:` 项目加入码，并叠加 `team_members` / `team_invites` / `KeepMembers` / `lan_project_allowlist` 多租户补丁，复杂度高且与“必须由项目托管机发起邀请码才可加入项目”的协作边界冲突。
- **极简两层模型**：
  1. **中心注册服务 = 纯地址簿（零团队、零升级要求）**：所有电脑按需配置同一个 `directory_url`（保存在 `lan_local_profile.directory_url`，支持包内 `registry-server.txt` 一键读取 `--from-package`）。共享了项目的中心机调用既有 `POST /v1/publish` 上报签名的 `locator → IP:Port`，受邀参与机直连失败时调用既有 `POST /v1/lookup` 刷新中心新 IP（**已部署的 `agentlink-registry` 零停机、零升级**）。
  2. **项目接入 = 仅限托管机（中心机）签发 `agl1:` 项目邀请码**：
     - 取消自动发现（`POST /v1/lan/projects` 仅返回已获准的 `lan_peers(ACTIVE)` 项目）与 `lan_project_allowlist`；`lan_peers(ACTIVE)` 即为唯一项目级准入表。
     - 邀请码默认**长期有效，可随时作废或重新生成**：`team lan share --project <UUID>` 开启共享并生成邀请码；`--rotate-token` 重新生成并使旧码作废；`team lan revoke-invite --project <UUID>` 清空 `lan_token_hash` 作废当前邀请码（不影响已接入机器）；`team lan revoke-machine --project <UUID> --machine <id>` 仅从该项目移除指定机器（不影响其他项目）。
     - 取消 `team-init`、`register`、`rotate-team-code`、`unregister`、`allowlist` 与 `lan-team.txt` 打包入口（CLI 与看板 API 返回明确中文停用提示）。
     - 非中心机全程 **0 入站端口**；仅配置 `directory_url` 但无共享/远端/备份项目时 **0 外联请求、0 端口**；菜单 2 统一加入提示保持不变。

### 12.2 平滑原地升级（保持 `lan_protocol_version = 1`）

- **设备身份与数据库原样保留**：覆盖升级保留 `team.db` 与 `machine-id.{key,pem}`，不重建库、不断开现有会话。
- **幂等自动迁移**（`initLanSchema`）：
  - 若 `lan_team_config` 存在旧记录，自动将 `directory_url` 与 `machine_name` 继承至 `lan_local_profile`。
  - 对每个共享且未退役项目，自动将 `members` 中未退出/未退役且未被 `REVOKED` 或旧 `lan_project_allowlist` 排除的活跃远端 `machine_id` 补录进 `lan_peers(state='ACTIVE')`（`INSERT OR IGNORE` 绝不覆盖既有 `REVOKED` 墓碑）。
- **滚动升级兼容**：若参与机尚保留旧 `lan_team_config` 且 `/v1/lookup` 未命中（中心机尚未升级到 `/v1/publish`），自动回退一次 `/v1/machines/list` 刷新中心地址。
- **缺陷顺带修复**：`EnableLanSharing` 保留已有非空 `lan_locator`，防止重新共享时破坏参与机 `/v1/lookup` 续连；`opRevokeMachine --project` 改为仅项目级撤销，避免误踢其他项目。
- **2 分钟空闲心跳与在线状态列**：空闲长轮询 `lanDefaultPollMS` / `lanMaxPollTimeoutMS` 与 `lanDefaultSyncInterval` 调整为 `120s`（`lanPollHTTPTimeout = 135s`、`IdleTimeout`/`IdleConnTimeout = 150s`），`last_seen_at` / `last_connected_at` 写盘节流调整为 `90s`（空机器名也刷新 `last_seen_at` 且不覆盖既有名称）；托管机看板「已接入本项目的机器」表拆分为「权限」（`已接入`/`已移除`）与「连接状态」（`≤240s` 显示绿色 `在线`，否则 `离线 · XX 前` 或 `从未连接`），对端关机不丢授权、重启自动连回。
- **跨机设置弹窗 3 标签页拆分（`a378033`）**：将右上角跨机协作弹窗拆分为 **「邀请别人加入」**（当前选中参与项目时显示为 **「当前项目设置」**）、**「接入别人的项目」**、**「本机与服务器」** 三个清晰标签页，减少单页拥挤。
- **跨机路由与检测修复（`5c6048b`、`6b5427c`）**：修复 `lan_outbox` 已有 `TargetID` 补交 Antigravity 消息时误用 `center` 路由被判永久 `FAILED` 的缺陷；修复看板检测提示忽略机器归属并统一预览与提示的判定顺序。
