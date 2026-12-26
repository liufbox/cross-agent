# R7 统一跨机局域网实现独立评审与修复记录

## 1. 评审范围与基准

- **评审对象**：Commit `f38a191`（分支 `feat/r7-unified`，基于 `master` `543be22`，跨 54 个文件，16,408 行新增 / 67 行删除）。
- **前置提交**：`5938c60`（规格、注册服务/客户端、mTLS 传输与跨机核心基础）。
- **评审方式**：两路只读独立评审交叉核验：
  1. **安全与协议评审**：聚焦凭据脱敏、mTLS/设备身份钉扎、撤权与白名单强校验、退役项目防写绕过、跨机 RPC 权限边界、迁移/备份数据一致性与防降级。
  2. **代码、易用性与容错性评审**：聚焦参与者看板体验、离线/暂存可观测性、粘贴容错、错误文案中文化、启动器空值防护、文件安全读取与纯本机模式隔离。
- **对照基准**：[AGENTS.md](../AGENTS.md)、[docs/spec.md](spec.md#项目定位与设计取舍) 与 [docs/r7-unified-spec.md](r7-unified-spec.md)。
- **备注**：本记录汇集两路只读评审结论及对应的合并去重修复方案与落实口径；各项修复需在合入后配合单元测试、E2E、便携包脚本测试及实机跨机验收复核。

---

## 2. P0 问题与修复记录表（8 项合并去重）

| 编号 | 涉及位置（`f38a191` 基线） | 评审发现的问题 | 修复措施 |
| --- | --- | --- | --- |
| **P0-1** | `cmd/agentlink/team_lan_manager.go`（`opStatus`）、`internal/team/lan.go`（`lan_outbox`） | `opStatus()` 返回 `lan_outbox` 条目时泄露明文 `SenderSecret` 与 `Text` | 在结构体上将 `SenderSecret` / `Text` 标记为 `json:"-"`，在状态接口侧执行脱敏输出，仅返回汇总计数 `staged_outbox_count` |
| **P0-2** | `internal/team/lan.go`、`cmd/agentlink/team_lan_manager.go`（`AttachLanPeer`、`canMachineAccessProjectQuery`、`lan_project_allowlist`） | `AttachLanPeer` 可复活状态为 `REVOKED` 的已撤销设备，并绕过 `lan_project_allowlist` 项目白名单限制 | 封堵 `REVOKED` 设备复活路径，并在 `AttachLanPeer` 与 `canMachineAccessProjectQuery` 两处同时强校验 `lan_project_allowlist` |
| **P0-3** | `cmd/agentlink/team_lan_manager.go`（在线 Pull 迁移处理链路） | 在线迁移存在 4 MiB 体量上限；确认超时（看板 7s / CLI 30s）后旧中心仍可能不可逆退役；响应写出前提前停止监听，易造成迁移失败或双端状态撕裂 | 统一提升体量上限至 64 MiB、迁移超时统一调整为 120s；管理员确认后先核查 `ctx.Err()` 再执行退役事务；确保响应完全写出后再异步停止监听，并在内存保留 5 分钟同目标幂等重试快照 |
| **P0-4** | `cmd/agentlink/team_lan_manager.go`（`handleLANBackupPull`）、`internal/team/lan.go`（`LanTokenHash`） | 备机 Pull 备份仅比对 `projects.version`，导致新增消息或任务变更被 `204` 跳过；且备份快照包含 `LanTokenHash` | 改用覆盖消息、任务、事件、成员与白名单的 `ProjectDataRevision` 及响应头 `X-AgentLink-Data-Rev` 判定变更，并在备份快照导出时剔除 `LanTokenHash` |
| **P0-5** | `internal/team/lan.go`、`internal/team/registry.go`、`internal/team/agy_mail.go`、`internal/team/member_removal.go`、`internal/team/session_takeover.go` | 已退役项目（`lan_retired=1`）仍存在写绕过入口：`PullAGY`、`ClaimAGY`、`FinishAGY`、`AdminRemove`、`AdminSessionTakeoverAuthorize`、`SetProjectAllowlist` 未统一拦截 | 为上述 6 个写入口全部补齐 `ensureProjectNotRetiredTx` 事务内强校验 |
| **P0-6** | `internal/team/lan.go`（迁移快照导出逻辑） | 迁出项目时，旧中心本地成员的 `machine_id=""` 未回填，导致新中心无法完成归属认证并造成同机路由判定错位 | 新增 `ExportProjectSnapshotForMachine`，在导出迁移快照时将旧中心本地成员的 `machine_id` / `machine_name` 回填为导出方真实设备身份 |
| **P0-7** | `cmd/agentlink/dashboard.html`、`cmd/agentlink/team_dashboard.go`、`internal/team/dashboard.go`、`Start-AgentLink.ps1` | 参与机看板在无法拉取远端成员明细或中心离线时显示空白“项目尚无成员”，且缺少离线与待补交暂存提示 | 新增 `RemoteStatus` 字段、中文离线横幅、待补交暂存计数展示，并在 `Start-AgentLink.ps1` 状态输出中同步呈现 |
| **P0-8** | `cmd/agentlink/team_lan_manager.go`（`lanBlockedRemoteOps`）、`cmd/agentlink/team_dispatch.go`（`isHostOnlyOp`） | 跨机 RPC 阻断列表 `lanBlockedRemoteOps` 与 `isHostOnlyOp` 漂移，漏拦部分仅限本机执行的管理与调度操作 | 统一复用 `isHostOnlyOp` 作为单一判定源，完整覆盖 `set-main`、`admin-remove*`、`agy-wait`、`agy-check`、`agy-finish`、`agy-release`、`agy-hint-check`、`busy-schedule`、`busy-check` |

---

## 3. P1 问题与易用性/容错改进表（13 项）

| 编号 | 涉及位置（`f38a191` 基线） | 问题与改进点 | 修复措施 |
| --- | --- | --- | --- |
| **P1-1** | `cmd/agentlink/team_lan_manager.go`（`opRevokeMachine`）、`internal/team/lan.go` | 撤销仅通过 `agl1:` 加入的成员时覆盖不足，缺少持久撤销墓碑 | `opRevokeMachine` 支持 `agl1:`-only 成员并写入 `REVOKED` tombstone |
| **P1-2** | `internal/regserver/store.go`（`RegisterMachine`） | 同毫秒时间戳 `Issued` 并发注册存在冲突/覆盖隐患 | 在 `RegisterMachine` 增加同毫秒 `Issued` 冲突校验 |
| **P1-3** | `internal/team/lan.go`（`UpsertLanMachine`）、`cmd/agentlink/team_lan_manager.go` | 旧中心迁出或退回参与机后，`Port=0` 公告可能无法清除旧端口，且乱序旧公告可能覆盖新记录 | `UpsertLanMachine` 引入 `issued_ms`，允许 `Port=0` 清除旧中心端口并拒绝陈旧公告覆盖 |
| **P1-4** | `cmd/agentlink/team_lan_manager.go`（`detectAnnouncementIP`） | 多网卡环境下可能选中虚拟网卡或非路由接口作为公告地址 | `detectAnnouncementIP` 优先选择默认路由对应的非虚拟物理网卡 RFC 1918 私网地址 |
| **P1-5** | `internal/team/lan.go`（`StageOutbox`）、`cmd/agentlink/team_lan_manager.go`（`flushOutboxForProject`） | 暂存队列缺少目标与凭据核对；补交时遇瞬时服务端错误可能误标永久失败 | `StageOutbox` 校对 `TargetID`/`SenderSecret`；`flushOutboxForProject` 复用 `TargetID`，且不对 HTTP `5xx`、`429`、`426` 永久置为 `FAILED` |
| **P1-6** | `internal/team/lan.go`、`cmd/agentlink/team_lan_manager.go`（`SaveRemoteProject`） | 远端项目持久化记录留存明文 `JoinToken` | `SaveRemoteProject` 不再落盘明文 `JoinToken` |
| **P1-7** | `internal/lan/teamcode.go`（`DecodeTeamCode`）、`internal/lan/joincode.go`（`DecodeJoinCode`） | 用户从聊天工具或文档复制入网码/加入码时易夹带引号、尖括号或换行空白，也易贴错 `agt1:` 与 `agl1:` | 自动清理引号、尖括号及换行空白；识别贴错 `agt1:`/`agl1:` 并给出明确中文指引，且错误输出不泄露密文 |
| **P1-8** | `cmd/agentlink/team_lan_manager.go`（`opRegister`） | 公网注册目录暂不可达时，本机入网登记状态返回不够清晰，易被误判为彻底失败 | `opRegister` 在目录暂不可达时返回部分成功状态与中文 `warning`，避免误报失败 |
| **P1-9** | `cmd/agentlink/team_lan_cli.go`（`readTeamLanSafeFile`）、`cmd/agentlink/team_lan_manager.go`（`opRegister`、`opImport`） | 入网与导入文件读取路径的安全校验需要统一收口 | `opRegister` 与 `opImport` 统一走 `readTeamLanSafeFile`，执行 symlink 与文件体量校验 |
| **P1-10** | `cmd/agentlink/dashboard.html` | 加入码轮换按钮语义不够直观，高影响状态变更缺少就地二次确认与数据留存说明 | 看板将按钮更名为「轮换并复制加入码（旧码失效）」并增加内联二次确认；`unshare`、`unregister`、`migrate` 增加二次确认并明确提示本地数据完整保留 |
| **P1-11** | `cmd/agentlink/dashboard.html`、`cmd/agentlink/team_dashboard_control.go`、`Start-AgentLink.ps1` | 看板与启动器部分跨机错误透出英文底层信息，不便于中文使用 | 统一通过 `teamLanFriendlyError` 与 `Format-AgentLinkLanError` 将跨机错误转为可执行的中文提示 |
| **P1-12** | `Start-AgentLink.ps1`（交互入口与 `Select-AgentLinkProject`） | 交互输入遇到 EOF/`$null` 或误输项目编号时缺少兜底容错 | 所有 `Read-Host` 增加 `$null` 防护；`Select-AgentLinkProject` 支持无效输入容错重输 |
| **P1-13** | `cmd/agentlink/team_lan_manager.go`（`opDetach`、`opStatus`、`backupLoop`） | 解绑远端项目后可能残留本地绑定记录；状态输出缺少热备清单；纯本机模式无需空转备份轮询 | `opDetach` 同步清理对应 `lan-bindings`；`opStatus` 展示 `ListAllBackups`；`backupLoop` 在纯本机模式下跳过轮询 |

---

## 4. 明确通过项与剩余边界

### 4.1 明确通过项

- **纯本机默认隔离**：未显式启用跨机或未登记远程注册服务时，保持 **0 外联请求、0 身份文件、0 入站端口**。
- **非中心机零入站端口**：参与机（含热备机）保持 `Port = 0`，不监听入站端口、不触发防火墙弹窗。
- **mTLS 1.3 设备身份钉扎**：对端证书 SPKI 哈希与登记 `machine_id` 双向校验成立。
- **凭证传递红线**：CLI 禁用 `--code` 参数传递敏感入网/加入码；菜单 2 统一加入提示零凭证、零 IP、零端口，符合 [加入验收条件](spec.md#项目定位与设计取舍)。
- **看板安全与显示基线**：`cmd/agentlink/dashboard.html` 保持零 `innerHTML` 与 `sessionNameDisplay(m) == 3`。
- **路径安全**：`cmd/agentlink/team_lan_bindings.go` 对 `lan-bindings` 的持久化读写路径约束有效。

### 4.2 剩余边界与待现场验收项

- **两台物理办公电脑跨机实测**：尚未完成真实双物理机跨网段/DHCP 换 IP、三端会话并发协作与离线补交现场实测（当前评审基于代码与模拟/集成测试基线）。
- **Windows 防火墙现场放行验证**：仅中心机开启 `TCP 46172` 时的 Windows Defender 防火墙弹窗与放行体验待实机复核。
- **公网 Linux 注册服务升级部署**：`cmd/agentlink-registry` 新版本部署、来源限制与限流配置待用户授权后在目标环境执行。
- **参与机看板远端成员明细**：当前修复已补齐在线/离线/暂存状态与代次展示，实时远端成员明细的按需拉取留待后续迭代评估。
- **备份拉取显式授权细化**：`handleLANBackupPull` 针对项目成员的显式备机授权粒度留待后续按需迭代。
- **发布包与文档复核**：合入全部修复后，须按 [AGENTS.md](../AGENTS.md) 要求使用 Windows PowerShell 5.1 复跑 `scripts/Test-PortableScripts.ps1`、`scripts/Test-Install-TeamStartMenu.ps1` 与 `scripts/Test-BuildPortable.ps1`，并对照实际解压包复验 `使用手册.html` 与启动器菜单文案一致性。
