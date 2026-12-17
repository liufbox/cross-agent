# R6.6 Antigravity 桌面接入实施计划

按 [接入规格](../../spec.md) 和 [技术设计](../../design.md) 分层实现，工作区与服务数据隔离，使用 Go、现有 SQLite 驱动和 Windows PowerShell 5.1。保留旧探针，不发布或改动现役服务。

### 1. 信箱与旧库

- [x] 在 internal/team/mail.go 和 agy_mail.go 增加 agy_sidecar。由目标平台优先选路，旧表事务升级。取件与确认、消费按顺序处理。
- [x] 运行 `go test ./internal/team -count=1`，验证历史消息、独立统计、跨平台、同平台、错误目标、租期、迟到确认和重复提交。

### 2. 绑定、挑战与调度

- [x] 在 internal/team/registry.go 和 cmd/agentlink/team.go 增加身份与待验证取件。team_dispatch.go 接入独立状态事件和 Sidecar 的领取、调用前确认、结果上报。
- [x] 运行 `go test ./cmd/agentlink -count=1`，覆盖首次加入、重开、缺失根 ID、子代理、撤销领取、旧尝试、取件与排队。原生事件乱序和取消仍需实机核实。按消息编号复核实际取件和消费。

### 3. 交付与复验

- [x] 调整 Start-AgentLink.ps1 和 scripts 下的配置与打包入口，保留既有配置并支持撤销。更新 internal/team/dashboard.go、health.go、cmd/agentlink/dashboard.html，区分观察和正式身份。
- [x] 按实测更新使用手册.html、README.md、docs/team.md 与 docs/monitor.md。隔离执行 `go test ./... -count=1`、Windows PowerShell 5.1 的 Test-PortableScripts.ps1、Test-Install-TeamStartMenu.ps1、Test-BuildPortable.ps1。复验解压包、示例、窄屏和打印。
- [x] 完成实机 30 件与 635 秒长任务、通道离线积压、领取后强停并原 ID 补查，以及隔离测试台调用中断验证。
- [x] 完成本轮客户端验收。原四向与新增五向有隔离实机证据，Windows 桌面重开和 Sidecar 强停后已按原编号恢复。12 月 17 日按项目负责人决定，独立账户原版首装、三端同版启动恢复及跨版本兼容改为静态复核。详见[实机、模拟及静态复核记录](../../session-acceptance.md)。未实测的版本和环境不作兼容承诺。
