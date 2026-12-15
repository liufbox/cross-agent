$ErrorActionPreference = 'Stop'
$root = Join-Path ([System.IO.Path]::GetTempPath()) ('AgentLink 测试 空格-' + [guid]::NewGuid().ToString('N'))
$workspace = Join-Path $root '工作区 with spaces'
$agents = Join-Path $workspace '.agents'
$exe = Join-Path $root 'portable agentlink.exe'
[void][System.IO.Directory]::CreateDirectory($agents)
[System.IO.File]::WriteAllText($exe, 'mock executable')
. (Join-Path $PSScriptRoot '..\Start-AgentLink.ps1')
. (Join-Path $PSScriptRoot 'Manage-TeamAntigravityHooks.ps1') -Workspace $workspace -Project '11111111-2222-4333-8444-555555555555' -Exe $exe
. (Join-Path $PSScriptRoot 'Manage-TeamMonitor.ps1') -Action Stop -Exe $exe

try {
    $manual = Join-Path (Split-Path -Parent $PSScriptRoot) '使用手册.html'
    if (-not (Test-Path -LiteralPath $manual -PathType Leaf)) { throw "Portable user manual is missing: $manual" }
    $launcherSource = [System.IO.File]::ReadAllText((Join-Path $PSScriptRoot '..\Start-AgentLink.ps1'))
    if ($launcherSource -notlike "*Join-Path `$PSScriptRoot '使用手册.html'*" -or $launcherSource -notlike '*Start-Process -FilePath $manual*') { throw 'Launcher menu does not open the root user manual in its associated browser.' }
    $menuItems = @{}
    foreach ($match in [regex]::Matches($launcherSource, "(?m)^\s*Write-Host\s+'(?<id>\d+)\.\s+(?<label>[^']+)'")) {
        $menuID = [int]$match.Groups['id'].Value
        if ($menuItems.ContainsKey($menuID)) { throw "Launcher menu repeats item $menuID." }
        $menuItems[$menuID] = $match.Groups['label'].Value
    }
    $manualHtml = [System.IO.File]::ReadAllText($manual)
    $manualItems = @{}
    foreach ($match in [regex]::Matches($manualHtml, '<tr\b[^>]*\bdata-menu=["''](?<id>\d+)["''][^>]*>\s*<th>\s*(?<heading>\d+)\s*</th>\s*<td>(?<label>.*?)</td>', [System.Text.RegularExpressions.RegexOptions]::Singleline -bor [System.Text.RegularExpressions.RegexOptions]::IgnoreCase)) {
        $menuID = [int]$match.Groups['id'].Value
        if ($manualItems.ContainsKey($menuID)) { throw "User manual repeats menu item $menuID." }
        if ($match.Groups['heading'].Value -ne $match.Groups['id'].Value) { throw "User manual menu item $menuID has a mismatched heading." }
        $manualItems[$menuID] = [System.Net.WebUtility]::HtmlDecode($match.Groups['label'].Value).Trim()
    }
    foreach ($menuID in 0..17) {
        if (-not $menuItems.ContainsKey($menuID)) { throw "Launcher menu is missing item $menuID." }
        if (-not $manualItems.ContainsKey($menuID)) { throw "User manual is missing menu row $menuID." }
        if ($menuItems[$menuID] -cne $manualItems[$menuID]) { throw "Menu item $menuID differs: launcher='$($menuItems[$menuID])'; manual='$($manualItems[$menuID])'." }
    }
    if ($menuItems.Count -ne 18 -or $manualItems.Count -ne 18) { throw 'Launcher and user manual must each contain exactly menu items 0 through 17.' }
    $healthFixture = [pscustomobject]@{
        checked_at_utc = '2026-12-15T07:35:49Z'
        projects = @([pscustomobject]@{
            Name = '测试项目'; Project = '11111111-2222-4333-8444-555555555555'
            Ready = 2; Joining = 0; Handoff = 0; Queued = 1; Stalled = 0; Unknown = 1; awaiting_consumption = 0
            anomalies = @([pscustomobject]@{ alias = 'builder'; stage = 'UNKNOWN'; recent = 2; historical = 1; undated = 1; oldest_seconds = 900 })
            anomaly_detail_limited = $false
        })
        issues = @(); watchdog = [pscustomobject]@{ state = 'running' }
    }
    $healthDisplay = (& { Show-AgentLinkHealthSummary $healthFixture } 6>&1 | Out-String)
    foreach ($required in @('2026-12-15T07:35:49Z','@builder','结果待核清','近期 2 / 历史 1 / 时间未知 1','最久等待 900 秒','按原消息 ID 核实，先不要重发')) {
        if ($healthDisplay -notlike "*$required*") { throw "Menu 6 health summary omitted anomaly evidence: $required" }
    }
    foreach ($scriptFile in @((Join-Path $PSScriptRoot '..\Start-AgentLink.ps1'), (Join-Path $PSScriptRoot 'Build-Portable.ps1'), (Join-Path $PSScriptRoot 'Install-TeamLogon.ps1'), (Join-Path $PSScriptRoot 'Install-TeamMonitor.ps1'), (Join-Path $PSScriptRoot 'Manage-TeamAntigravityHooks.ps1'), (Join-Path $PSScriptRoot 'Manage-TeamMonitor.ps1'), (Join-Path $PSScriptRoot 'New-TeamAntigravityHooks.ps1'), (Join-Path $PSScriptRoot 'Start-TeamClaude.ps1'))) {
        $sourceBytes = [System.IO.File]::ReadAllBytes([System.IO.Path]::GetFullPath($scriptFile))
        if ($sourceBytes.Length -lt 3 -or $sourceBytes[0] -ne 0xEF -or $sourceBytes[1] -ne 0xBB -or $sourceBytes[2] -ne 0xBF) { throw "PowerShell source must use UTF-8 BOM for Windows PowerShell 5.1: $scriptFile" }
        $tokens = $null; $parseErrors = $null
        [System.Management.Automation.Language.Parser]::ParseFile([System.IO.Path]::GetFullPath($scriptFile), [ref]$tokens, [ref]$parseErrors) | Out-Null
        if ($parseErrors.Count -gt 0) { throw "PowerShell 5.1 parse error in $scriptFile`: $($parseErrors[0].Message)" }
    }
    & (Join-Path $PSScriptRoot 'Test-ClaudeLaunchPermissions.ps1')
    $eventPrompt = Get-AgentLinkPrompt -Kind Events -Project ''
    if ($eventPrompt -notlike '*team events --confirm --id*' -or $eventPrompt -like '*team events --id*') { throw 'Event prompt must require explicit confirmation.' }
    $prompt = Get-AgentLinkPrompt -Kind Leave -Project '11111111-2222-4333-8444-555555555555'
    foreach ($required in @('team leave','--state begin','--state cancel','--state finish','--state withdraw','--project','--id <member UUID>','--version N')) {
        if ($prompt -notlike "*$required*") { throw "Exit prompt omitted required workflow item: $required" }
    }
    $joinPrompt = Get-AgentLinkPromptForKind -Kind Join -Project '11111111-2222-4333-8444-555555555555'
    if ($joinPrompt -notlike '*11111111-2222-4333-8444-555555555555*' -or $joinPrompt -notlike '*否则省略 --role*' -or $joinPrompt -like '*<challenge>*') { throw 'Join prompt did not preserve the selected UUID/optional responsibility/privacy flow.' }
    foreach ($required in @('根据用户明确分工和当前项目上下文提炼简短职责','有可靠职责时执行 team join','接受新任务','READY','更新自己的职责','读回确认')) {
        if ($joinPrompt -notlike "*$required*") { throw "Join prompt omitted role synchronization instruction: $required" }
    }
    foreach ($required in @('PENDING','立即结束当前轮','等待原生挑战','禁止忙等','先做长任务','挑战过期','核对本人身份','原项目 UUID','team join --project','不得重复创建项目','泄露挑战')) {
        if ($joinPrompt -notlike "*$required*") { throw "Join prompt omitted pending/expiry recovery instruction: $required" }
    }
    foreach ($required in @('resume_command','resume_note','原样交付 PowerShell 命令','保存工作','安全点','原工作目录','本地开发 Channel','不要新开其他会话','交付说明后立即结束当前轮','若无恢复要求，立即结束当前轮并等待原生挑战','PowerShell 执行策略','菜单 7')) {
        if ($joinPrompt -notlike "*$required*") { throw "Join prompt omitted old-Claude recovery instruction: $required" }
    }
    foreach ($required in @('team send --target','--target-name','完整且唯一','询问用户选择','不要发送探针','明确 @地址')) {
        if ($joinPrompt -notlike "*$required*") { throw "Join prompt omitted exact native-name send guidance: $required" }
    }
    foreach ($required in @('READY 后','原会话恢复后','阶段交付时','转入空闲前','team recover','team inbox --id','按项目和原消息 ID','不代回执','不重复执行','不盲目重发','PENDING 核验流程','recovery','disposition=first','无需礼貌回复','阻塞和决策直达责任人')) {
        if ($joinPrompt -notlike "*$required*") { throw "Join prompt omitted safe recovery guidance: $required" }
    }
    $createPrompt = Get-AgentLinkPromptForKind -Kind Create -Project ''
    if ($createPrompt -notlike '*当前会话即为主控*' -or $createPrompt -like '*<challenge>*') { throw 'Create prompt did not use the creating session as main or exposed challenge text.' }
    foreach ($required in @('根据用户明确分工和当前项目上下文提炼简短职责','有可靠职责时执行 team create','省略 --role','接受新任务','READY','更新自己的职责','读回确认')) {
        if ($createPrompt -notlike "*$required*") { throw "Create prompt omitted role synchronization instruction: $required" }
    }
    foreach ($required in @('PENDING','立即结束当前轮','等待原生挑战','禁止忙等','先做长任务','挑战过期','核对本人身份','原项目 UUID','team join --project','不得重复创建项目','泄露挑战')) {
        if ($createPrompt -notlike "*$required*") { throw "Create prompt omitted pending/expiry recovery instruction: $required" }
    }
    foreach ($required in @('resume_command','resume_note','原样交付 PowerShell 命令','保存工作','安全点','原工作目录','本地开发 Channel','不要新开其他会话','交付说明后立即结束当前轮','若无恢复要求，立即结束当前轮并等待原生挑战','PowerShell 执行策略','菜单 7')) {
        if ($createPrompt -notlike "*$required*") { throw "Create prompt omitted old-Claude recovery instruction: $required" }
    }
    foreach ($required in @('READY 后','原会话恢复后','阶段交付时','转入空闲前','team recover','team inbox --id','按项目和原消息 ID','不代回执','不重复执行','不盲目重发','PENDING 核验流程','recovery','disposition=first','无需礼貌回复','阻塞和决策直达责任人')) {
        if ($createPrompt -notlike "*$required*") { throw "Create prompt omitted safe recovery guidance: $required" }
    }
    Assert-AgentLinkCompatible ([pscustomobject]@{ service_compatible = $true })
    $blockedCompatibility = $false
    try { Assert-AgentLinkCompatible ([pscustomobject]@{ service_compatible = $false }) } catch { $blockedCompatibility = $true }
    if (-not $blockedCompatibility) { throw 'An explicitly incompatible service was not blocked.' }
    Assert-AgentLinkCompatible ([pscustomobject]@{}) -AllowUnavailable
    $script:PortableReadQueue = @()
    function Read-Host {
        param([string]$Prompt)
        if ($script:PortableReadQueue.Count -gt 0) {
            $value = $script:PortableReadQueue[0]
            if ($script:PortableReadQueue.Count -eq 1) { $script:PortableReadQueue = @() }
            else { $script:PortableReadQueue = @($script:PortableReadQueue | Select-Object -Skip 1) }
            return $value
        }
        return '1'
    }
    $selected = Select-AgentLinkProject @([pscustomobject]@{ Name = '中文项目'; Project = '11111111-2222-4333-8444-555555555555' })
    if ($selected.Project -ne '11111111-2222-4333-8444-555555555555') { throw 'Numbered project selection returned the wrong project.' }

    $choiceFixture = [pscustomobject]@{ project = '11111111-2222-4333-8444-555555555555'; name = '测试项目'; alias = 'member'; title = 'Claude 标题'; state = 'READY'; member = 'member-id'; session_key = ('a' * 64) }
    $script:PortableClaudeChoices = @($choiceFixture)
    $script:PortableClaudeChoiceCalls = 0
    $script:PortableClaudeLocal = [pscustomobject]@{ Session = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'; Directory = $workspace; Running = $false; RunningProcess = $null }
    $script:PortableClaudeLaunches = @()
    $script:PortableHookCalls = @()
    function Get-AgentLinkClaudeChoices {
        $script:PortableClaudeChoiceCalls++
        return @($script:PortableClaudeChoices)
    }
    function Get-AgentLinkClaudeLocal($Choice) { return $script:PortableClaudeLocal }
    function Select-AgentLinkDirectory([string]$Description) { return $script:PortableSelectedDirectory }
    function Invoke-AgentLinkClaudeStart($Arguments) { $script:PortableClaudeLaunches += ,$Arguments }
    function Invoke-AgentLinkMenuHookAction($Arguments) { $script:PortableHookCalls += ,$Arguments }
    function Get-AgentLinkHealth { return [pscustomobject]@{ service_compatible = $true; projects = @([pscustomobject]@{ Name = '测试项目'; Project = '11111111-2222-4333-8444-555555555555' }) } }

    $script:PortableSelectedDirectory = $workspace
    $script:PortableReadQueue = @('1','1','1','1')
    Start-AgentLinkClaudeMenu
    if ($script:PortableClaudeLaunches.Count -ne 1 -or $script:PortableClaudeLaunches[0].Session -ne 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee' -or $script:PortableClaudeChoiceCalls -lt 3) { throw 'Claude restore did not recheck the selected registration before launch.' }

    $script:PortableClaudeLaunches = @()
    $script:PortableReadQueue = @('2')
    Start-AgentLinkClaudeMenu
    if ($script:PortableClaudeLaunches.Count -ne 1 -or $script:PortableClaudeLaunches[0].ContainsKey('Session')) { throw 'Claude new-session launch passed an old Session value.' }

    $script:PortableClaudeLaunches = @()
    $script:PortableSelectedDirectory = ''
    $script:PortableReadQueue = @('2')
    Start-AgentLinkClaudeMenu
    if ($script:PortableClaudeLaunches.Count -ne 0) { throw 'Cancelled Claude folder selection launched a client.' }

    $script:PortableClaudeLocal = [pscustomobject]@{ Session = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'; Directory = ''; Running = $false; RunningProcess = $null }
    $script:PortableSelectedDirectory = ''
    $script:PortableReadQueue = @('1','1','1')
    Start-AgentLinkClaudeMenu
    if ($script:PortableClaudeLaunches.Count -ne 0) { throw 'Cancelled restore folder selection launched a client.' }
    $script:PortableClaudeLocal = [pscustomobject]@{ Session = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'; Directory = $workspace; Running = $false; RunningProcess = $null }

    $script:PortableClaudeChoiceCalls = 0
    $script:PortableClaudeChoices = @($choiceFixture)
    function Get-AgentLinkClaudeChoices {
        $script:PortableClaudeChoiceCalls++
        if ($script:PortableClaudeChoiceCalls -gt 1) { return @([pscustomobject]@{ project = $choiceFixture.project; name = $choiceFixture.name; alias = $choiceFixture.alias; title = $choiceFixture.title; state = 'READY'; member = 'changed-member'; session_key = $choiceFixture.session_key }) }
        return @($script:PortableClaudeChoices)
    }
    $script:PortableClaudeLaunches = @()
    $script:PortableSelectedDirectory = $workspace
    $script:PortableReadQueue = @('1','1','1')
    Start-AgentLinkClaudeMenu
    if ($script:PortableClaudeLaunches.Count -ne 0) { throw 'Changed Claude registration launched a client.' }

    function Get-AgentLinkClaudeChoices {
        $script:PortableClaudeChoiceCalls++
        return @($script:PortableClaudeChoices)
    }
    $script:PortableClaudeLocal = [pscustomobject]@{ Session = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'; Directory = $workspace; Running = $true; RunningProcess = [pscustomobject]@{ HasExited = $false } }
    $script:PortableClaudeLaunches = @()
    $script:PortableReadQueue = @('1','1','1','')
    Start-AgentLinkClaudeMenu
    if ($script:PortableClaudeLaunches.Count -ne 0) { throw 'Running Claude session launched a duplicate client.' }
    $script:PortableClaudeLocal = [pscustomobject]@{ Session = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'; Directory = $workspace; Running = $true; RunningProcess = [pscustomobject]@{ HasExited = $true } }
    $script:PortableClaudeLaunches = @()
    $script:PortableReadQueue = @('1','1','1','')
    Start-AgentLinkClaudeMenu
    if ($script:PortableClaudeLaunches.Count -ne 0) { throw 'Still-running Claude mapping launched a duplicate client.' }
    $script:PortableClaudeLocal = [pscustomobject]@{ Session = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'; Directory = $workspace; Running = $false; RunningProcess = $null }

    $script:PortableHookCalls = @()
    $script:PortableSelectedDirectory = $workspace
    $script:PortableReadQueue = @('1','9')
    Start-AgentLinkHookMenu
    if ($script:PortableHookCalls.Count -ne 0) { throw 'Invalid Hook action invoked configuration management.' }
    $script:PortableReadQueue = @('1','0')
    Start-AgentLinkHookMenu
    if ($script:PortableHookCalls.Count -ne 0) { throw 'Cancelled Hook action invoked configuration management.' }
    $script:PortableSelectedDirectory = ''
    $script:PortableReadQueue = @('1')
    Start-AgentLinkHookMenu
    if ($script:PortableHookCalls.Count -ne 0) { throw 'Cancelled Hook folder selection invoked configuration management.' }
    $script:PortableSelectedDirectory = $workspace
    $script:PortableReadQueue = @('1','1')
    Start-AgentLinkHookMenu
    if ($script:PortableHookCalls.Count -ne 1 -or $script:PortableHookCalls[0].ContainsKey('Remove')) { throw 'Explicit Hook enable did not invoke management as enable.' }
    $script:PortableReadQueue = @('1','2')
    Start-AgentLinkHookMenu
    if ($script:PortableHookCalls.Count -ne 2 -or !$script:PortableHookCalls[1].Remove) { throw 'Explicit Hook remove did not request disable.' }
    $sampleTime = [datetime]::SpecifyKind([datetime]'2026-12-14T00:00:00', [DateTimeKind]::Utc)
    $scope = [pscustomobject]@{ Exe = $exe; SID = 'S-1-test' }
    $ownedProcess = [pscustomobject]@{ Id = 45; Exe = [System.IO.Path]::GetFullPath($exe); CommandLine = '"' + [System.IO.Path]::GetFullPath($exe) + '" team watch'; SID = 'S-1-test'; CreatedUtc = $sampleTime }
    if (-not (Test-TeamMonitorIdentity $ownedProcess $scope $sampleTime)) { throw 'Monitor identity rejected a matching isolated process record.' }
    $ownedProcess.SID = 'S-1-other'
    if (Test-TeamMonitorIdentity $ownedProcess $scope $sampleTime) { throw 'Monitor identity accepted a different user SID.' }
    $ownedProcess.SID = 'S-1-test'; $ownedProcess.Exe = Join-Path $root 'other.exe'
    if (Test-TeamMonitorIdentity $ownedProcess $scope $sampleTime) { throw 'Monitor identity accepted a different executable.' }
    $path = Join-Path $agents 'hooks.json'
    $original = '{"other-hook":{"Stop":[{"type":"command","command":"foreign"}]},"metadata":{"keep":true}}'
    [System.IO.File]::WriteAllText($path, $original)
    [void](Update-AgentLinkHookFile -Path $path -AgentLinkExe $exe -ProjectID ([guid]'11111111-2222-4333-8444-555555555555'))
    $added = Get-Content -LiteralPath $path -Encoding UTF8 -Raw | ConvertFrom-Json
    if (-not $added.'other-hook' -or -not $added.metadata.keep -or -not $added.'agentlink-presence') { throw 'Hook merge did not preserve existing data and add AgentLink.' }
    $command = $added.'agentlink-presence'.PreInvocation[0].command
    if ($command.IndexOf('portable agentlink.exe"', [StringComparison]::Ordinal) -lt 0 -or $command[0] -ne '"') { throw "Hook command did not quote the executable path with spaces: $command" }
    $hookBytes = [System.IO.File]::ReadAllBytes($path)
    if ($hookBytes.Length -ge 3 -and $hookBytes[0] -eq 0xEF -and $hookBytes[1] -eq 0xBB -and $hookBytes[2] -eq 0xBF) { throw 'hooks.json must be UTF-8 without a BOM.' }
    [void](Update-AgentLinkHookFile -Path $path -AgentLinkExe $exe -ProjectID ([guid]'11111111-2222-4333-8444-555555555555') -RemoveEntry)
    $removed = Get-Content -LiteralPath $path -Encoding UTF8 -Raw | ConvertFrom-Json
    if ($removed.'agentlink-presence' -or -not $removed.'other-hook' -or -not $removed.metadata.keep) { throw 'Hook removal changed foreign data or left the AgentLink entry.' }

    $conflictBefore = '{"agentlink-presence":{"PreInvocation":[],"Stop":[]},"other-hook":{}}'
    [System.IO.File]::WriteAllText($path, $conflictBefore)
    $blocked = $false
    try { [void](Update-AgentLinkHookFile -Path $path -AgentLinkExe $exe -ProjectID ([guid]'11111111-2222-4333-8444-555555555555')) } catch { $blocked = $true }
    if (-not $blocked -or [System.IO.File]::ReadAllText($path) -ne $conflictBefore) { throw 'Conflicting hook key was not safely preserved.' }

    $validHook = Get-AgentLinkHookConfig $exe ([guid]'11111111-2222-4333-8444-555555555555')
    [System.IO.File]::WriteAllText($path, (ConvertTo-Json -InputObject $validHook -Depth 10), (New-Object System.Text.UTF8Encoding($false)))
    $wrongTarget = Get-Content -LiteralPath $path -Encoding UTF8 -Raw | ConvertFrom-Json
    $wrongTarget.'agentlink-presence'.Stop[0].command = '"C:\other\agentlink.exe" team agy-presence --project 11111111-2222-4333-8444-555555555555'
    $wrongTargetText = ConvertTo-Json -InputObject $wrongTarget -Depth 20
    [System.IO.File]::WriteAllText($path, $wrongTargetText, (New-Object System.Text.UTF8Encoding($false)))
    $beforeWrongRemove = [System.IO.File]::ReadAllText($path)
    $removedWrong = Update-AgentLinkHookFile -Path $path -AgentLinkExe $exe -ProjectID ([guid]'11111111-2222-4333-8444-555555555555') -RemoveEntry
    if ($removedWrong -or [System.IO.File]::ReadAllText($path) -cne $beforeWrongRemove) { throw 'Removal changed a same-name hook with a different target.' }

    $emptyHome = Join-Path $root 'empty home'
    $script:AgentLinkHome = $emptyHome
    $emptyState = Get-AgentLinkDataState
    if ($emptyState -notlike '*不会创建数据*') { throw 'Empty data directory diagnostic did not state it is read-only.' }
    [void][System.IO.Directory]::CreateDirectory($emptyHome)
    [System.IO.File]::WriteAllText((Join-Path $emptyHome 'team.db'), 'partial')
    if ((Get-AgentLinkDataState) -notlike '*数据不完整*') { throw 'Partial data diagnostic did not stop safely.' }
    'Portable script UI and hook tests passed.'
} finally {
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
}
