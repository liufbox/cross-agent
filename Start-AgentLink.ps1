param()

$ErrorActionPreference = 'Stop'
$script:AgentLinkExe = Join-Path $PSScriptRoot 'bin\team\agentlink.exe'
$script:AgentLinkHome = if ($env:AGENTLINK_HOME) { [System.IO.Path]::GetFullPath($env:AGENTLINK_HOME) } elseif ($env:APPDATA) { Join-Path $env:APPDATA 'AgentLink\team' } else { '' }

function Get-AgentLinkPrompt([string]$Kind, [string]$Project) {
    $exe = $script:AgentLinkExe
    $guide = Join-Path $PSScriptRoot 'docs\team.md'
    switch ($Kind) {
        'Create' { return "请按以下本机发布文件操作：AgentLink 可执行文件：$exe；操作指南：$guide。先执行该文件的 team health，只读核对 service_compatible。若显式为 false，停止并提示使用原安装；干净新安装且无服务时允许继续创建。只询问项目名称。根据用户明确分工和当前项目上下文提炼简短职责；有可靠职责时执行 team create --project <名称> --role `"<职责>`"，否则省略 --role，不要猜测。创建此项目的当前会话即为主控。职责非空也须核对是否反映当前明确分工；默认投影不代表已登记业务职责。完成 READY 验证后，接受新任务以及开始、交付或移交任务前，若职责变化，本会话更新自己的职责并读回确认。按指南完成原生身份核验，逐项说明需要我的平台许可；不得显示一次性挑战值。若 CLI 返回 PENDING，先检查输出中的 resume_command 和 resume_note。若有恢复要求，原样交付 PowerShell 命令并说明先保存工作、在安全点正常退出原 Claude 终端，再回到原工作目录执行并确认本地开发 Channel 已加载及授权；不要新开其他会话，也不要复制或显示挑战值；交付说明后立即结束当前轮。若无恢复要求，立即结束当前轮并等待原生挑战。禁止忙等或先做长任务。若 PowerShell 执行策略阻止启动脚本，可用菜单 7 选择恢复及原项目会话。若挑战过期，先核对本人身份和原项目 UUID，再用 team join --project <原项目 UUID> 恢复；不得重复创建项目或泄露挑战。" }
        'Join' { return "请使用本机 AgentLink：$exe；操作指南：$guide。所选项目完整 UUID：$Project。先执行 team health，只读核对 service_compatible；显式不兼容时停止。根据用户明确分工和当前项目上下文提炼简短职责；有可靠职责时执行 team join --project $Project --role `"<职责>`"，否则省略 --role；不要猜测。地址别名使用 CLI 自动建议。职责非空也须核对是否反映当前明确分工；默认投影不代表已登记业务职责。完成 READY 验证后，接受新任务以及开始、交付或移交任务前，若职责变化，本会话更新自己的职责并读回确认。按指南完成原生身份核验，说明需要我的平台许可；不得显示一次性挑战值，也不得在核验完成前报告就绪。若 CLI 返回 PENDING，先检查输出中的 resume_command 和 resume_note。若有恢复要求，原样交付 PowerShell 命令并说明先保存工作、在安全点正常退出原 Claude 终端，再回到原工作目录执行并确认本地开发 Channel 已加载及授权；不要新开其他会话，也不要复制或显示挑战值；交付说明后立即结束当前轮。若无恢复要求，立即结束当前轮并等待原生挑战。禁止忙等或先做长任务。若 PowerShell 执行策略阻止启动脚本，可用菜单 7 选择恢复及原项目会话。若挑战过期，先核对本人身份及原项目 UUID $Project，再执行 team join --project $Project 恢复；不得重复创建项目或泄露挑战。" }
        'Events' { return "请使用本机 AgentLink：$exe；操作指南：$guide。只读执行 team events，列出未确认事件及项目、事件 ID、类型、成员地址和时间。查指定编号只从列表中筛选，严禁把 --id 当成只读查询。不要自动确认。如我明确指定某事件确认，再核实当前会话为该项目现任主控后执行 team events --confirm --id <数字事件 ID>，只确认我指定的编号。" }
        'Leave' { return "请使用本机 AgentLink：$exe；操作指南：$guide。先执行 team health，只读核对 service_compatible；显式不兼容时停止。先执行无参数的 team leave 预览本人当前项目、绑定、角色和未结收发；如有多个项目，按项目名称和短 ID 编号让我选择，不要让我抄写 UUID。使用预览返回的完整项目 UUID、成员 UUID 和版本执行 team leave --state begin --project <项目 UUID> --id <member UUID> --version N。展示清单，只有我确认处理完毕后再执行 team leave --state finish --project <项目 UUID> --id <member UUID> --version N。若我取消，执行 team leave --state cancel --project <项目 UUID> --id <member UUID> --version N；若加错项目且尚未验证且 CLI 明确允许撤销，执行 team leave --state withdraw --project <项目 UUID> --id <member UUID> --version N。不得自行决定继任者或代替我批准。" }
        default { throw 'Unknown prompt kind.' }
    }
}

function Get-AgentLinkNamedSendHint {
    return '用户明确指定原生会话名称时，可执行 team send --target "<完整原生名称>" --text "<内容>"；若名称以 @ 开头，使用 --target-name "<完整原生名称>"。命令只接受完整且唯一的原生名称；若重名，先展示个人地址、平台和职责并询问用户选择。不要把职责、主控身份或近似名称当作收件人，不要发送探针。明确 @地址仍用 team send --target @alias。'
}

function Get-AgentLinkPromptForKind([string]$Kind, [string]$Project) {
    $text = Get-AgentLinkPrompt -Kind $Kind -Project $Project
    if ($Kind -eq 'Create' -or $Kind -eq 'Join') {
        $text += ' READY 后、原会话恢复后、阶段交付时以及转入空闲前，按项目和原消息 ID 核对本人来信及工作记录。verify、team whoami 或消费已返回 recovery 时先看该页，缺失或失败时执行 team recover，按需翻页，无消息即停止。UNKNOWN 有正文由本人 team inbox --id 精确取回，旧原生信封查原生记录。核对原文和授权后才 ack，仅 disposition=first 开始新工作。不代回执，不重复执行，不盲目重发。无需礼貌回复，合并普通进展，阻塞和决策直达责任人，变更只通知受影响者，交付一次汇报。保留 PENDING 核验流程。'
        $text += ' ' + (Get-AgentLinkNamedSendHint)
    }
    return $text
}

function Copy-AgentLinkPrompt([string]$Text) {
    try {
        Set-Clipboard -Value $Text -ErrorAction Stop
        Write-Host '提示已复制到剪贴板，请粘贴到你选择的原生会话。' -ForegroundColor Green
    } catch {
        Write-Host '无法访问剪贴板。请复制下方提示并粘贴到你选择的原生会话。' -ForegroundColor Yellow
        Write-Host $Text
    }
}

function Get-AgentLinkDataState([switch]$CheckCreate) {
    $dataRoot = $script:AgentLinkHome
    $canCreate = $false
    try {
        if (-not $dataRoot) { throw '无法定位当前用户数据目录。' }
        if (-not [IO.Directory]::Exists($dataRoot)) {
            # A broken junction can be visible only when enumerating its parent.
            $parent = Split-Path -Parent $dataRoot
            $leaf = Split-Path -Leaf $dataRoot
            if ((Test-Path -LiteralPath $parent) -and (Get-ChildItem -LiteralPath $parent -Force | Where-Object { $_.Name -eq $leaf })) {
                throw '数据目录不可安全访问，请核对原目录联接。'
            }
            $message = "未发现团队数据目录：$dataRoot`n首次使用可继续；此诊断本身不会创建数据。"
            $canCreate = $true
        } else {
            $db = Join-Path $dataRoot 'team.db'
            $cred = Join-Path $dataRoot 'main-admin.key'
            $dbExists = Test-Path -LiteralPath $db
            $credExists = Test-Path -LiteralPath $cred
            if (-not $dbExists -and -not $credExists) {
                $message = "发现空或未初始化目录：$dataRoot`n请核对安装后再继续；诊断不会初始化服务。"
            } elseif (-not (Test-Path -LiteralPath $db -PathType Leaf) -or -not (Test-Path -LiteralPath $cred -PathType Leaf) -or (Get-Item -LiteralPath $db).Length -eq 0 -or (Get-Item -LiteralPath $cred).Length -eq 0) {
                throw '数据不完整，请核对原安装，不要覆盖或重建。'
            } else {
                $message = "发现已有团队数据：$dataRoot`n先运行只读健康检查；若服务版本不匹配，停止并使用原安装程序。"
            }
            $canCreate = $true
        }
    } catch { $message = "已停止：$dataRoot`n$($_.Exception.Message)" }
    if ($CheckCreate) { return $canCreate }
    return $message
}

function Get-AgentLinkHealth {
    $previousErrorAction = $ErrorActionPreference
    $previousOutputEncoding = [Console]::OutputEncoding
    try {
        $ErrorActionPreference = 'Continue'
        [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
        $lines = @(& $script:AgentLinkExe team health 2>$null)
        $rawJson = $lines -join [Environment]::NewLine
        try { return ($rawJson | ConvertFrom-Json -ErrorAction Stop) } catch { throw '健康检查没有返回有效 JSON；本入口未启动或更改服务。请使用原安装核对。' }
    } finally {
        [Console]::OutputEncoding = $previousOutputEncoding
        $ErrorActionPreference = $previousErrorAction
    }
}

function Assert-AgentLinkCompatible($Health, [switch]$AllowUnavailable) {
    if ($Health.service_compatible -eq $true) { return }
    if ($Health.service_compatible -eq $false) { throw '运行中服务版本不兼容；已停止，请使用原安装版本核对。' }
    if ($AllowUnavailable -and $null -eq $Health.service_compatible) { return }
    throw '服务兼容性未知；已停止，请核对原安装。'
}

function Show-AgentLinkHealthSummary($Health) {
    $projects = @($Health.projects)
    $issues = @($Health.issues)
    Write-Host ("项目 {0} 个；问题 {1} 项。" -f $projects.Count, $issues.Count)
    foreach ($project in $projects) {
        Write-Host ("项目 {0} [{1}]：就绪 {2}，加入中 {3}，交接中 {4}，排队消息 {5}，投递超时 {6}，结果未知 {7}，待消费 {8}" -f $project.Name, $project.Project.Substring(0,8), $project.Ready, $project.Joining, $project.Handoff, $project.Queued, $project.Stalled, $project.Unknown, $project.awaiting_consumption)
        $anomalies = @($project.anomalies | Where-Object { $_.recent -gt 0 -or $_.historical -gt 0 -or $_.undated -gt 0 })
        foreach ($anomaly in $anomalies) {
            $alias = Get-AgentLinkSafeDisplay ([string]$anomaly.alias)
            $stage = switch ([string]$anomaly.stage) {
                'QUEUED' { '排队超时'; '检查收件通道' }
                'CLAIMED' { '领取后未登记结果'; '核对接收端及投递结果' }
                'ATTEMPTED' { '尝试后未确认'; '核对原生调用记录和收件端' }
                'UNKNOWN' { '结果待核清'; '按原消息 ID 核实，先不要重发' }
                default { continue }
            }
            $ageText = if ($anomaly.oldest_seconds -gt 0) { "最久等待 $([int64]$anomaly.oldest_seconds) 秒" } else { '最久等待时间未知' }
            Write-Host ("  收件 @{0} · {1} · 近期 {2} / 历史 {3} / 时间未知 {4} · {5}。建议：{6}" -f $alias, $stage[0], $anomaly.recent, $anomaly.historical, $anomaly.undated, $ageText, $stage[1]) -ForegroundColor Yellow
        }
        if ($project.anomaly_detail_limited) { Write-Host '  异常明细仅汇总；本次未保留逐件差异。' -ForegroundColor DarkYellow }
    }
    if ($Health.checked_at_utc) { Write-Host ("健康检查采样时间（UTC）：{0}" -f $Health.checked_at_utc) }
    foreach ($issue in $issues) {
        $code = if ($issue -is [string]) { $issue } else { $issue.Code }
        $countText = if ($issue -isnot [string] -and $issue.Count -gt 0) { "（数量 $($issue.Count)）" } else { '' }
        $label = switch ($code) {
            'SERVICE_UNAVAILABLE' { '服务未运行；已有数据可由用户显式恢复。' }
            'SERVICE_INCOMPATIBLE' { '服务版本不匹配；请使用原安装。' }
            'DATABASE_UNAVAILABLE' { '数据文件不可用；停止写操作并检查原安装。' }
            'QUEUED_OVER_120S' { '消息已排队超过两分钟，请在看板检查收件会话和通道。' }
            { $_ -in @('UNKNOWN','UNCONFIRMED') } { '投递结果待核实，请收件会话按原消息 ID 查收，先不要重发。' }
            { $_ -in @('WATCHDOG_STALE','WATCHDOG_MISSING') } { '未检测到最近的独立巡检，主动暂停时属正常现象。' }
            default { "需要核对：$code" }
        }
        Write-Host ("问题 {0}{1}: {2}" -f $code, $countText, $label) -ForegroundColor Yellow
    }
    if ($Health.watchdog.state -eq 'stopped') { Write-Host '监控已停止；这不代表模型或会话发生故障。' -ForegroundColor DarkYellow }
    elseif ($Health.watchdog.state) { Write-Host ("监控状态：{0}" -f $Health.watchdog.state) }
}

function Assert-AgentLinkDefaultHome {
    if (-not $env:APPDATA) { throw '无法定位当前用户数据目录。' }
    if ($env:AGENTLINK_HOME) {
        if (-not [System.IO.Path]::IsPathRooted($env:AGENTLINK_HOME)) { throw 'AGENTLINK_HOME 必须是绝对路径。' }
        $expected = [System.IO.Path]::GetFullPath((Join-Path $env:APPDATA 'AgentLink\team'))
        $actual = [System.IO.Path]::GetFullPath($env:AGENTLINK_HOME)
        if (-not [string]::Equals($actual.TrimEnd('\','/'), $expected.TrimEnd('\','/'), [StringComparison]::OrdinalIgnoreCase)) { throw '检测到自定义 AGENTLINK_HOME；此便携包不会操作其他数据目录。' }
    }
}

function Select-AgentLinkProject($Projects) {
    $items = @($Projects | Where-Object { $_.Project -and $_.Name })
    if ($items.Count -eq 0) { throw '健康检查没有发现可选项目。' }
    for ($i = 0; $i -lt $items.Count; $i++) { Write-Host ("{0}. {1} [{2}]" -f ($i + 1), $items[$i].Name, $items[$i].Project.Substring(0,8)) }
    $indexText = (Read-Host '选择项目编号').Trim()
    $index = 0
    if (-not [int]::TryParse($indexText, [ref]$index) -or $index -lt 1 -or $index -gt $items.Count) { throw '项目编号无效。' }
    return $items[$index - 1]
}

function Get-AgentLinkSafeDisplay([string]$Value) {
    if ($null -eq $Value) { return '' }
    return [regex]::Replace($Value, '[\x00-\x1f\x7f]', '')
}

function Select-AgentLinkDirectory([string]$Description) {
    try {
        Add-Type -AssemblyName System.Windows.Forms -ErrorAction Stop
        $dialog = New-Object System.Windows.Forms.FolderBrowserDialog
        $dialog.Description = $Description
        $dialog.ShowNewFolderButton = $false
        if ($dialog.ShowDialog() -ne [System.Windows.Forms.DialogResult]::OK) { return '' }
        if ([string]::IsNullOrWhiteSpace($dialog.SelectedPath)) { return '' }
        $path = [System.IO.Path]::GetFullPath($dialog.SelectedPath)
        if (-not (Test-Path -LiteralPath $path -PathType Container)) { return '' }
        return $path
    } catch {
        Write-Host '文件夹选择器不可用。请使用有桌面的 Windows PowerShell 选择目录。' -ForegroundColor Yellow
        return ''
    } finally {
        if ($dialog) { $dialog.Dispose() }
    }
}

function Get-AgentLinkClaudeChoices {
    $previousErrorAction = $ErrorActionPreference
    $previousOutputEncoding = [Console]::OutputEncoding
    try {
        $ErrorActionPreference = 'Continue'
        [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
        $lines = @(& $script:AgentLinkExe team claude-choices 2>$null)
        if ($LASTEXITCODE -ne 0) { throw '无法读取本机 Claude 会话登记。' }
        $rawJson = $lines -join [Environment]::NewLine
        try { $result = $rawJson | ConvertFrom-Json -ErrorAction Stop } catch { throw '本机 Claude 会话登记没有返回有效 JSON。' }
        if ($null -eq $result.choices) { throw '本机 Claude 会话登记格式无效。' }
        return @($result.choices)
    } finally {
        [Console]::OutputEncoding = $previousOutputEncoding
        $ErrorActionPreference = $previousErrorAction
    }
}

function Assert-AgentLinkSameClaudeChoice($Choice) {
    $current = @(Get-AgentLinkClaudeChoices | Where-Object {
        $_.project -ceq $Choice.project -and $_.alias -ceq $Choice.alias -and
        $_.member -ceq $Choice.member -and $_.session_key -ceq $Choice.session_key
    })
    if ($current.Count -ne 1) { throw '所选 Claude 会话登记已变化或不再唯一；请重新打开菜单选择。' }
    return $current[0]
}

function Select-AgentLinkClaudeChoice($Choices) {
    $valid = @($Choices | Where-Object {
        $_.project -match '^[0-9a-fA-F-]{36}$' -and $_.name -and $_.alias -and
        $_.member -and $_.session_key -match '^[0-9a-fA-F]{64}$' -and
        $_.state -in @('READY','PENDING','HANDOFF')
    })
    if ($valid.Count -eq 0) { throw '没有可恢复的 Claude 会话。仅本机已登记且具有对应身份文件的成员会显示；新建通道请重新打开菜单选择“2”。' }
    $projects = @($valid | Group-Object project | ForEach-Object {
        [pscustomobject]@{ Project = $_.Name; Name = (Get-AgentLinkSafeDisplay ([string]$_.Group[0].name)) }
    })
    $project = Select-AgentLinkProject $projects
    $members = @($valid | Where-Object { $_.project -ceq $project.Project } | Sort-Object alias, member)
    for ($i = 0; $i -lt $members.Count; $i++) {
        $item = $members[$i]
        $title = Get-AgentLinkSafeDisplay ([string]$item.title)
        if (-not $title) { $title = Get-AgentLinkSafeDisplay ([string]$item.alias) }
        $address = Get-AgentLinkSafeDisplay ([string]$item.alias)
        $state = Get-AgentLinkSafeDisplay ([string]$item.state)
        Write-Host ("{0}. {1}  @{2}  {3}" -f ($i + 1), $title, $address, $state)
    }
    $indexText = (Read-Host '选择成员编号').Trim()
    $index = 0
    if (-not [int]::TryParse($indexText, [ref]$index) -or $index -lt 1 -or $index -gt $members.Count) { throw '成员编号无效。' }
    return $members[$index - 1]
}

function Get-AgentLinkClaudeLocal($Choice) {
    if (-not (Get-Command Get-TeamClaudeLocal -ErrorAction SilentlyContinue)) {
        $helper = Join-Path $PSScriptRoot 'scripts\Get-TeamClaudeLocal.ps1'
        if (-not (Test-Path -LiteralPath $helper -PathType Leaf)) { throw '缺少本机 Claude 会话检测脚本。请重新解压完整 ZIP。' }
        . $helper
    }
    return Get-TeamClaudeLocal -Home $script:AgentLinkHome -SessionKey $Choice.session_key
}

function Invoke-AgentLinkClaudeStart($Arguments) {
    & (Join-Path $PSScriptRoot 'scripts\Start-TeamClaude.ps1') @Arguments
}

function Invoke-AgentLinkMenuHookAction($Arguments) {
    & (Join-Path $PSScriptRoot 'scripts\Manage-TeamAntigravityHooks.ps1') @Arguments
}

function Start-AgentLinkClaudeMenu {
    $mode = (Read-Host '1. 恢复已有项目会话  2. 新建会话  0. 返回').Trim()
    if ($mode -eq '0') { return }
    if ($mode -eq '2') {
        $directory = Select-AgentLinkDirectory '选择 Claude Code 工作目录'
        if (-not $directory) { return }
        try { Invoke-AgentLinkClaudeStart @{ Exe = $script:AgentLinkExe; Directory = $directory } }
        catch { Write-Host $_.Exception.Message -ForegroundColor Yellow }
        return
    }
    if ($mode -ne '1') { Write-Host '选择无效。' -ForegroundColor Yellow; return }
    try {
        $choice = Select-AgentLinkClaudeChoice (Get-AgentLinkClaudeChoices)
        $null = Assert-AgentLinkSameClaudeChoice $choice
        $local = Get-AgentLinkClaudeLocal $choice
        if ($local.Session -notmatch '^[0-9a-fA-F-]{36}$') { throw '本机 Claude 会话映射无效；已停止恢复。' }
        $session = ([guid]$local.Session).ToString().ToLowerInvariant()
        $directory = [string]$local.Directory
        $runningProcess = $null
        if ($local.Running) {
            $runningProcess = $local.RunningProcess
            Write-Host '请先在原终端保存工作并正常退出 Claude Code，然后按回车复查；仍在运行时不会重复启动。' -ForegroundColor Yellow
            [void](Read-Host '原终端退出后按回车复查')
            if ($null -eq $runningProcess -or $runningProcess.HasExited -ne $true) { throw '无法确认原 Claude Code 进程已退出；已停止恢复。' }
            $local = Get-AgentLinkClaudeLocal $choice
            if ($local.Running) { throw '原 Claude Code 会话仍在运行；已停止恢复。' }
            if ([guid]$local.Session -ne [guid]$session) { throw '本机 Claude 会话映射已变化；已停止恢复。' }
            if ($local.Directory) { $directory = [string]$local.Directory }
        }
        if (-not $directory) {
            $directory = Select-AgentLinkDirectory '选择 Claude Code 工作目录'
            if (-not $directory) { return }
        }
        while ($true) {
            $safeName = Get-AgentLinkSafeDisplay ([string]$choice.name)
            $safeAlias = Get-AgentLinkSafeDisplay ([string]$choice.alias)
            if ($directory) { Write-Host ("项目：{0}；成员：{1} (@{2})`n目录：{3}" -f $safeName, (Get-AgentLinkSafeDisplay ([string]$choice.title)), $safeAlias, (Get-AgentLinkSafeDisplay $directory)) }
            else { Write-Host ("项目：{0}；成员：{1} (@{2})`n尚无已记录目录。" -f $safeName, (Get-AgentLinkSafeDisplay ([string]$choice.title)), $safeAlias) }
            $confirm = (Read-Host '1. 确认原终端已退出并恢复  2. 重新选择目录  0. 返回；回车取消').Trim()
            if ($confirm -in @('', '0')) { return }
            if ($confirm -eq '2') {
                $selectedDirectory = Select-AgentLinkDirectory '选择 Claude Code 工作目录'
                if (-not $selectedDirectory) { return }
                $directory = $selectedDirectory
                continue
            }
            if ($confirm -ne '1') { Write-Host '选择无效。' -ForegroundColor Yellow; continue }
            $null = Assert-AgentLinkSameClaudeChoice $choice
            $latestLocal = Get-AgentLinkClaudeLocal $choice
            if ([guid]$latestLocal.Session -ne [guid]$session) { throw '本机 Claude 会话映射已变化；已停止恢复。' }
            if ($latestLocal.Running) { throw '原 Claude Code 会话仍在运行；已停止恢复。' }
            $launchArgs = @{ Exe = $script:AgentLinkExe; Directory = $directory; Session = $session }
            Invoke-AgentLinkClaudeStart $launchArgs
            return
        }
    } catch { Write-Host $_.Exception.Message -ForegroundColor Yellow }
}

function Start-AgentLinkHookMenu {
    $workspace = Select-AgentLinkDirectory '选择 Antigravity 工作区目录'
    if (-not $workspace) { return }
    try {
        $health = Get-AgentLinkHealth
        Assert-AgentLinkCompatible $health
        $project = (Select-AgentLinkProject $health.projects).Project
    } catch { Write-Host $_.Exception.Message -ForegroundColor Yellow; return }
    Write-Host '撤销 Hook 前，请先在已登记的会话中单独发送一行：AgentLink 看板移除'
    $action = (Read-Host '1. 启用 Hook  2. 撤销 Hook  0. 返回').Trim()
    if ($action -eq '0' -or $action -notin @('1','2')) { return }
    $remove = $action -eq '2'
    $hookArgs = @{ Workspace = $workspace; Project = $project; Exe = $script:AgentLinkExe }
    if ($remove) { $hookArgs.Remove = $true }
    try {
        Invoke-AgentLinkMenuHookAction $hookArgs
        if (-not $remove) { Write-Host '在选定会话单独发送 AgentLink 看板登记 <标签>，停止展示时发送 AgentLink 看板移除。仅供展示，不能收发任务。' }
    } catch { Write-Host $_.Exception.Message -ForegroundColor Red }
}

function Start-AgentLinkMenu {
    Assert-AgentLinkDefaultHome
    if (-not (Test-Path -LiteralPath $script:AgentLinkExe -PathType Leaf)) { throw "缺少程序文件：$script:AgentLinkExe。请重新解压完整 ZIP。" }
    while ($true) {
        Clear-Host
        Write-Host 'AgentLink 便携入口' -ForegroundColor Cyan
        Write-Host '1. 生成创建项目提示'
        Write-Host '2. 生成加入项目提示'
        Write-Host '3. 生成退出项目提示（先预览）'
        Write-Host '4. 生成主控事件查询提示'
        Write-Host '5. 只读检查本机数据目录'
        Write-Host '6. 只读检查正在运行的服务兼容性'
        Write-Host '7. 启动或恢复 Claude Code 接收通道'
        Write-Host '8. 为选定工作区启用/撤销 Antigravity Hook'
        Write-Host '9. 打开本机看板'
        Write-Host '10. 显式恢复已有数据服务'
        Write-Host '11. 显式启动本机监控'
        Write-Host '12. 停止由此菜单启动的监控'
        Write-Host '13. 启用当前用户登录时启动服务'
        Write-Host '14. 移除本工具的服务登录项'
        Write-Host '15. 启用当前用户登录时启动监控'
        Write-Host '16. 移除本工具的监控登录项'
        Write-Host '17. 打开操作说明'
        Write-Host '0. 退出'
        $choice = Read-Host '请选择'
        if ($choice -eq '0') { return }
        if ($choice -eq '5') { Write-Host (Get-AgentLinkDataState); [void](Read-Host '回车返回'); continue }
        if ($choice -eq '6') {
            try {
                $health = Get-AgentLinkHealth
                Assert-AgentLinkCompatible $health -AllowUnavailable
                Show-AgentLinkHealthSummary $health
                if ($health.service_compatible -eq $true) { Write-Host '正在运行的服务兼容。' -ForegroundColor Green }
                else { Write-Host '服务不可用。本入口不会自动启动服务；若已有数据，请用恢复已有服务显式操作。' -ForegroundColor Yellow }
            } catch { Write-Host $_.Exception.Message -ForegroundColor Red }
            [void](Read-Host '回车返回'); continue
        }
        if ($choice -eq '7') {
            Start-AgentLinkClaudeMenu
            [void](Read-Host '回车返回'); continue
        }
        if ($choice -eq '8') {
            Start-AgentLinkHookMenu
            [void](Read-Host '回车返回'); continue
        }
        if ($choice -eq '9') { try { Start-Process -FilePath $script:AgentLinkExe -ArgumentList @('team','dashboard') -WindowStyle Hidden } catch { Write-Host $_.Exception.Message -ForegroundColor Red }; [void](Read-Host '回车返回'); continue }
        if ($choice -eq '10') {
            try {
                $health = Get-AgentLinkHealth
                if ($health.service_compatible -eq $true) { Write-Host '服务已在运行。' -ForegroundColor Green }
                elseif ($health.service_compatible -eq $false) { throw '发现版本不匹配的运行中服务；拒绝启动第二个服务。' }
                else {
                    $db = Join-Path $script:AgentLinkHome 'team.db'
                    $key = Join-Path $script:AgentLinkHome 'main-admin.key'
                    if (-not (Test-Path -LiteralPath $db -PathType Leaf) -or -not (Test-Path -LiteralPath $key -PathType Leaf)) { throw '缺少数据库或主控凭据；此操作只恢复已有数据，不会创建。' }
                    $codes = @($health.issues | ForEach-Object { if ($_ -is [string]) { $_ } else { $_.Code } })
                    if ($codes -notcontains 'SERVICE_UNAVAILABLE' -and $null -ne $health.service_compatible) { throw '服务状态不是明确的不可用；拒绝启动。' }
                    Start-Process -FilePath $script:AgentLinkExe -ArgumentList @('team','serve','--existing') -WorkingDirectory (Split-Path -Parent $script:AgentLinkExe) -WindowStyle Hidden
                    Write-Host '已按用户选择请求恢复现有服务。' -ForegroundColor Green
                }
            } catch { Write-Host $_.Exception.Message -ForegroundColor Red }
            [void](Read-Host '回车返回'); continue
        }
        if ($choice -eq '11' -or $choice -eq '12') {
            $action = if ($choice -eq '11') { 'Start' } else { 'Stop' }
            try { & (Join-Path $PSScriptRoot 'scripts\Manage-TeamMonitor.ps1') -Action $action -Exe $script:AgentLinkExe } catch { Write-Host $_.Exception.Message -ForegroundColor Red }
            [void](Read-Host '回车返回'); continue
        }
        if ($choice -in @('13','14')) {
            $installArgs = @{ Exe = $script:AgentLinkExe; Disable = ($choice -eq '14') }
            try { & (Join-Path $PSScriptRoot 'scripts\Install-TeamLogon.ps1') @installArgs } catch { Write-Host $_.Exception.Message -ForegroundColor Red }
            [void](Read-Host '回车返回'); continue
        }
        if ($choice -in @('15','16')) {
            $installArgs = @{ Exe = $script:AgentLinkExe; Disable = ($choice -eq '16') }
            try { & (Join-Path $PSScriptRoot 'scripts\Install-TeamMonitor.ps1') @installArgs } catch { Write-Host $_.Exception.Message -ForegroundColor Red }
            [void](Read-Host '回车返回'); continue
        }
        if ($choice -eq '17') {
            $manual = Join-Path $PSScriptRoot '使用手册.html'
            if (Test-Path -LiteralPath $manual -PathType Leaf) { Start-Process -FilePath $manual }
            else { Write-Host "缺少使用手册：$manual。请重新解压完整 ZIP。" -ForegroundColor Red; [void](Read-Host '回车返回') }
            continue
        }
        if ($choice -notin @('1','2','3','4')) { continue }
        $project = ''
        if ($choice -eq '1' -and -not (Get-AgentLinkDataState -CheckCreate)) { Write-Host (Get-AgentLinkDataState) -ForegroundColor Red; [void](Read-Host '回车返回'); continue }
        if ($choice -eq '2') {
            try { $health = Get-AgentLinkHealth; Assert-AgentLinkCompatible $health; $project = (Select-AgentLinkProject $health.projects).Project }
            catch { Write-Host $_.Exception.Message -ForegroundColor Yellow; [void](Read-Host '回车返回'); continue }
        }
        $kind = @{ '1'='Create'; '2'='Join'; '3'='Leave'; '4'='Events' }[$choice]
        Copy-AgentLinkPrompt (Get-AgentLinkPromptForKind -Kind $kind -Project $project)
        [void](Read-Host '回车返回')
    }
}

if ($MyInvocation.InvocationName -ne '.') { Start-AgentLinkMenu }
