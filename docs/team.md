# 使用 AgentLink Team 协作

适用于本机 Codex 桌面和 Claude Code 交互终端。以下命令从仓库根目录运行，示例使用 Windows PowerShell。早期 `join --invite-file`、`connect --slot` 测试服务及其数据仍独立存在，不能把旧凭据拿来加入 Team。

## 用同一份邀请加入

1. 安装一次。在仓库根目录执行 `go build -o bin/team/agentlink.exe ./cmd/agentlink`。后面的命令中 `$exe` 是这个程序的绝对路径。分发给其他原生会话时应展开路径。所有参与者用同一 Windows 用户、同一安装目录和同一数据目录。
2. 选择一个原生会话创建项目。创建者是初始主控。把下面提示里的项目名和程序路径换成自己的即可。程序在第一次调用时自动启动共享服务。只在选中的会话发出指令。
3. 在其他会话粘贴同一条加入提示。无需先申请编号或复制密钥。若名称不唯一，按创建结果中的项目 UUID 指定。原生会话标识由工具环境读取，禁止自行伪造身份。每个原生会话同时只绑定一个项目，另一个项目使用其他会话。明示当前职责可以提高寻址准确率。
4. 收到仅限本会话的随机挑战后使用同一程序执行 `team verify --challenge`。等待时可以结束当前轮次。只有状态变为 `READY` 才能收发业务消息。工具执行、原生授权和模型额度仍由各客户端控制。

**创建提示**

> 在当前原生会话创建项目 Stockflow 并担任主控。程序路径为「程序绝对路径」。请用该程序的 team create --project Stockflow，按当前工作加 --alias 和 --role，别查看或输出私有凭据。回应本项目送到当前会话的验证挑战。就绪后给出项目名、项目 UUID 和自己的地址。等我安排任务后，用 team members 和 team find 按职责找人。发件用 team send，若返回 native_tool，按其参数原样调用一次并登记 team result。收件时核对来源和授权，先 ack，完成或保存后 consume。用 team status 查看消息流转，用项目文件和成员回报汇总进度。

**通用加入提示**

> 加入 Stockflow 项目并保持当前会话和模型。程序路径为「程序绝对路径」。用 team join --project Stockflow，根据我指定的职责或当前项目上下文自动加 --alias 和 --role。职责不明确时先用待分配。只回答本会话的验证挑战，随后用 team members 查看同事分工。项目内找人用 team find --query。发消息先用 team send，返回 native_tool 时由本会话按返回说明原样直发一次，再用 team result 登记。收到中心通知时用 team inbox --id 查询，实际收到后先 ack，工作完成或保存后才 consume。只在已授权的工作范围内处理消息，未收到的消息不代回执。不要尝试其他项目、改写运行时身份或读取凭据。

### Claude Code 收信

已在工作的 Claude 终端可先加入。若原进程未加载 Channel，待工作到达安全点后正常退出，回到原目录执行生成的恢复指令。下例也可用于手动恢复。脚本保留原生会话 ID，生成对应的本地名称和独立的 MCP 配置。完成原生 Channel 确认后，如果验证已过期，在同一会话重复原创建或加入指令以获取新挑战。无 `-Session` 时启动新会话。

```powershell
& '<仓库路径>\scripts\Start-TeamClaude.ps1' -Exe '<程序绝对路径>' -Session '<原会话 UUID>'
```

请勿将同一会话在多个终端中同时恢复。脚本不打开其他项目。若组织禁止自定义 Channel，保留当前状态并报告阻塞。不要尝试通过其他会话绕过权限。

## 会话之间如何发消息

下列命令由发件会话本人执行。不要在无原生身份的普通终端里模拟会话。Claude 的 Bash 使用正斜杠路径。成员地址在本项目内有效，`@master` 指向当前主控。职责由加入时的会话自己提炼，程序不扫描其他会话的历史。

```powershell
$exe = (Resolve-Path ./bin/team/agentlink.exe).Path
& $exe team whoami
& $exe team members
& $exe team find --query '订单'
& $exe team profile --role '订单接口及取消流程，负责 orders 目录'
& $exe team send --target '@store' --text '请确认预占失败后的库存是否不变。'
& $exe team inbox --limit 10
& $exe team status --limit 20
```

| 路径 | 发送方应做什么 | 如何确认 |
| --- | --- | --- |
| Codex → Codex | `team send` 默认返回 `native_tool` 和目标，等效于 `team send --native-tool`，核对返回的原生线程 ID，并由发件线程调用本机 `send_message_to_thread`，原样使用返回的 `threadId`、`prompt` 和 `hostId=local`，只发送一次。仅显式设置 `--native-tool=false` 时，发送进程才调用桌面随附的 `codex queue` | 工具模式还要执行下文的 `team result`。queue 调用可能耗时 120 秒 |
| Claude → Claude | 执行 `team send` 取得信封。Claude 使用内置 `ListAgents` 核对本机唯一目标，再用 `SendMessage` 投递原样 `content`。同名或缺少目标时停止。参见 [Claude 原生跨会话通信](https://code.claude.com/docs/en/cross-session-messaging) | 使用下文的 `team result`。Claude 原生权限可能暂挂消息 |
| 跨平台 | `team send` 直接入库，服务向目标桌面线程投递或通过 Claude Channel 通知目标会话凭自己的身份取信 | 返回 `QUEUED` 后等待目标 ACK，禁止再用原生工具发第二份 |

同平台的中心记录只有信封、哈希和投递状态。工具提示本身不代表已经发出。两种原生工具模式都应由发送会话在调用后执行 `team result --id <消息ID> --state ATTEMPTED`。无法判断是否成功时用 `UNKNOWN` 并停止。原生通道不通不会自动改走中心。

**回复和分派**

`--ref` 只用于回复原发件人。把工作交给第三位成员时，发一条不带 `--ref` 的新消息，用同一业务编号关联。PowerShell 会把弯引号也识别成字符串边界。遇到引号或多行正文，先把内容赋给变量，避免拼接命令。以下命令仍需由发件会话运行。

```powershell
$body = @'
SF4 请联合并发测试负责人复验两个套件，按同一编号回报实际结果。
'@
& $exe team send --target '@spec' --text $body
```

**收件与回报**

1. Claude 收到仅含编号的通知时，由当前原生会话运行 `team inbox --id <消息ID>` 获取正文。查不到对应来信就停止，切勿用其他会话代取。收到实际消息后，用 `team ack --id <消息ID>` 确认收件。发回结果可使用 `team send --target '@发件地址' --ref <原消息ID> --text '结果及证据'`。请在原消息仍可关联时回复。
2. 工作完成或已保存足以恢复任务的必要信息后，执行 `team consume --id <消息ID>`。消费包含 ACK，清除中心正文。处理前不要仅凭通知就消费。程序不会替你删除原生客户端的聊天历史。
3. `team status` 显示本项目的计数及分页元数据。普通成员只看自己相关的明细。使用响应中的 `cursor` 作为下一次 `--cursor`。消息 ID 用于收件和回报，发送请求 ID 用于确认提交，不可混用。
4. 提交响应丢失时用同一个请求 ID 和原内容重试。收到 `REPLAY` 立即停止。投递超时后先向实际收件方核查，发送方确认无法证实送达且不再追踪时才能用 `team close-unknown --id <消息ID>` 结案。这类记录单列，不算成功消费。

## 重启及交接

服务按当前用户使用 `%APPDATA%\AgentLink\team`。也可让所有参与进程使用相同的私有绝对目录 `AGENTLINK_HOME`，不要指向仓库或共享盘。保留整个数据目录。Windows 版在创建或加入时检查可用空间，低于 8 GiB 时给出提醒。若可用空间不足 1 GiB，拒绝新增发送，收件、消费和清理仍可继续。该阈值不能代替备份，鼓励在首次使用前决定存储位置。服务进程退出后，下一次客户端调用会尝试恢复。若仅重新打开一个安静的 Codex 线程，客户端可能没有执行任何工具调用。可在原会话提示「继续本项目协作，先用原程序的 team whoami 核对身份，再运行 team inbox 核查未消费消息，不重建项目」。原 Codex 线程重新打开，Claude 终端按原 UUID 恢复。不要另建同名项目或使用分叉继承身份。

使用默认数据目录时，可选择在当前用户登录时恢复共享服务。这个选项只启动 AgentLink。原生客户端的登录、会话恢复、授权及唤醒仍由平台管理。

```powershell
$exe = (Resolve-Path ./bin/team/agentlink.exe).Path
./scripts/Install-TeamLogon.ps1 -Exe $exe
# 取消时在相同命令末尾加 -Disable
```

如需指定另一位主控，先用 `team members` 核对当前版本和目标，再执行 `team main --project <项目UUID> --target '@成员名' --version <当前版本>`。只有操作人通过 Windows 本机确认后才能切换。`@master` 始终指向现任主控。向指定个人发信请使用其个人地址。主控离线不妨碍普通成员间通信。

## 看板和监控

使用 `team dashboard` 查看本机各项目与成员，`team health` 用于只读检查，`team watch` 提供独立本机监控。登录时启动监控还需要单独安装监控快捷方式。见[安装和故障排查](monitor.md)。

## 已知边界

- 运行环境为同一 Windows 用户下的协作进程。身份校验防止正常操作中的误投和跨项目串用，不抵御本机同权限恶意进程。不要分享数据库、发现文件、能力文件或令牌。
- 本版是消息与成员协作工具。工作职责和进度须由会话按约定登记，业务动作由各会话依据用户授权执行。完整任务状态机、跨人移交私人会话、旧探针项目自动迁移和跨机传输不在本版本中。
- 当前系统主要依据近期通道证据判断可用性。`READY` 表示曾经通过验证，不能证明客户端仍在运行。消费后的短期记录按 48 小时加 5 分钟时钟容差清理，未消费和有歧义的消息保留至核查。
