# Cross Agent

AgentLink Team 让同一台 Windows 电脑上的多个 Codex 桌面线程和 Claude Code 会话在一个项目里协作。每个会话有自己的地址和职责。主控可以管理项目，成员之间可以直接联系。

| 收发双方 | 正文走哪条路 |
| --- | --- |
| Codex → Codex | 发件线程使用桌面原生消息工具，也可显式选择桌面随附的 `codex queue` |
| Claude Code → Claude Code | 发件会话使用 Claude Code 内置 `SendMessage` |
| Codex ↔ Claude Code | AgentLink 通过本地 SQLite 排队，由目标平台的原生入口接收 |

同平台的中心记录只含地址、消息标识、哈希和状态。原生发送异常时不把正文改投中心。接收方 `consume` 后中心清除正文，保留短期回执。原生客户端自行管理其聊天历史。

## 查看项目和故障

运行 `bin\team\agentlink.exe team dashboard` 打开本机项目看板，选择项目和成员查看职责、近期活动、跨平台与原生通讯量。运行 `bin\team\agentlink.exe team health` 检查服务、数据库、派发循环、监控心跳和队列。独立监控及登录启动见[运行指南](docs/monitor.md)。

## 开始协作

用 Go 在仓库根目录构建。使用单独的输出路径可保留正在运行的旧版探针。

```powershell
go build -o bin/team/agentlink.exe ./cmd/agentlink
$exe = (Resolve-Path ./bin/team/agentlink.exe).Path
$exe
```

打开[会话使用指南](docs/team.md)，把创建提示交给主控，把同一份加入提示交给其他成员。原生客户端内的命令示例如下。普通 PowerShell 没有会话身份，不能代替原生会话操作。

```powershell
# 在选定的 Codex 会话里执行
& $exe team create --project Stockflow --alias api --role 'HTTP 接口和集成'
# 在另一个原生会话里设置相同的 $exe 后执行
& $exe team join --project Stockflow --alias store --role '库存事务和并发'
```

先等待各自通道的挑战并完成验证，再查看 `team members`。Claude 需要加载该会话专属的接收通道，旧会话可在安全点从原目录通过 [Start-TeamClaude.ps1](scripts/Start-TeamClaude.ps1) 恢复。保留客户端登录及原生权限确认。

## 验证与边界

- [Stockflow 示例项目](examples/stockflow/README.md)包含库存、订单预占、发货、幂等和并发恢复测试。
- [协作验收记录](docs/team-report.md)区分真实客户端、Go 存储压力测试和模拟时间的容量试验。
- [需求规格](docs/spec.md)与[技术方案](docs/design.md)列出正式版目标，交付边界以使用指南和实测记录为准。
- [第一阶段操作手册](docs/probe.md)和[历史测试结果](docs/probe-report.md)适用于原有独立项目。Antigravity 当前只在探针版本中提供适配，尚未通过真实模型收发验收。
