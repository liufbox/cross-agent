param(
    [string]$RepoRoot = (Split-Path -Parent $PSScriptRoot),
    [string]$Addr = '127.0.0.1:17861',
    [string]$ExistingProject = '',
    [string]$ProjectName = 'CrossAgent-Lab',
    [string]$Platform = '',
    [int]$Count = 1
)

$ErrorActionPreference = 'Stop'
$startedBroker = $null

function ConvertTo-NativeArgumentString([string[]]$Arguments) {
    $quoted = foreach ($argument in $Arguments) {
        if ($argument.Length -gt 0 -and $argument -notmatch '[\s"]') {
            $argument
            continue
        }
        $builder = New-Object System.Text.StringBuilder
        [void]$builder.Append('"')
        $slashes = 0
        foreach ($character in $argument.ToCharArray()) {
            if ($character -eq '\') {
                $slashes++
                continue
            }
            if ($character -eq '"') {
                [void]$builder.Append(('\' * (2 * $slashes + 1)))
                [void]$builder.Append('"')
                $slashes = 0
                continue
            }
            if ($slashes -gt 0) {
                [void]$builder.Append(('\' * $slashes))
                $slashes = 0
            }
            [void]$builder.Append($character)
        }
        if ($slashes -gt 0) {
            [void]$builder.Append(('\' * (2 * $slashes)))
        }
        [void]$builder.Append('"')
        $builder.ToString()
    }
    return ($quoted -join ' ')
}

function ConvertTo-BashArgumentString([string[]]$Arguments) {
    $quoted = foreach ($argument in $Arguments) {
        $bashPath = $argument.Replace('\', '/')
        "'" + $bashPath.Replace("'", "'\''") + "'"
    }
    return ($quoted -join ' ')
}

function ConvertTo-PowerShellCommand([string[]]$Arguments) {
    $quoted = foreach ($argument in $Arguments) { "'" + $argument.Replace("'", "''") + "'" }
    return '& ' + ($quoted -join ' ')
}

function Write-Utf8NoBomJson([string]$Path, $Value) {
    $json = ConvertTo-Json -InputObject $Value -Depth 12
    $encoding = New-Object -TypeName System.Text.UTF8Encoding -ArgumentList $false
    [System.IO.File]::WriteAllText($Path, $json + [Environment]::NewLine, $encoding)
}

function Set-PrivateDirectoryAcl([string]$Path) {
    $currentUserSid = [System.Security.Principal.WindowsIdentity]::GetCurrent().User
    if ($null -eq $currentUserSid) {
        throw 'Could not determine the current Windows user SID.'
    }

    $security = New-Object System.Security.AccessControl.DirectorySecurity
    $security.SetAccessRuleProtection($true, $false)
    $inheritance = [System.Security.AccessControl.InheritanceFlags]::ContainerInherit -bor [System.Security.AccessControl.InheritanceFlags]::ObjectInherit
    $identities = @(
        $currentUserSid,
        (New-Object System.Security.Principal.SecurityIdentifier('S-1-5-18')),
        (New-Object System.Security.Principal.SecurityIdentifier('S-1-5-32-544'))
    )
    foreach ($identity in $identities) {
        $rule = New-Object System.Security.AccessControl.FileSystemAccessRule(
            $identity,
            [System.Security.AccessControl.FileSystemRights]::FullControl,
            $inheritance,
            [System.Security.AccessControl.PropagationFlags]::None,
            [System.Security.AccessControl.AccessControlType]::Allow
        )
        [void]$security.AddAccessRule($rule)
    }
    Set-Acl -LiteralPath $Path -AclObject $security -ErrorAction Stop
}

function Test-LoopbackPort([string]$Address) {
    $parts = $Address.Split(':')
    if ($parts.Length -ne 2 -or $parts[0] -ne '127.0.0.1') {
        throw 'Addr must be 127.0.0.1:port.'
    }
    $port = 0
    if (-not [int]::TryParse($parts[1], [ref]$port) -or $port -lt 1 -or $port -gt 65535) {
        throw 'Addr must include a valid TCP port.'
    }
    $client = New-Object System.Net.Sockets.TcpClient
    try {
        $pending = $client.BeginConnect('127.0.0.1', $port, $null, $null)
        if ($pending.AsyncWaitHandle.WaitOne(250) -and $client.Connected) {
            return $true
        }
        return $false
    }
    catch {
        return $false
    }
    finally {
        $client.Close()
    }
}

function Invoke-Agentlink([string]$Exe, [string[]]$Arguments) {
    $null = & $Exe @Arguments 2>$null
    if ($LASTEXITCODE -ne 0) {
        throw "agentlink command failed with exit code $LASTEXITCODE."
    }
}

try {
    if ($ProjectName -notmatch '^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,47}$' -or $ProjectName -ne $ProjectName.Trim()) {
        throw 'ProjectName must be 1-48 safe letters, numbers, spaces, dots, underscores, or hyphens.'
    }
    $isAppend = -not [string]::IsNullOrWhiteSpace($ExistingProject)
    if ($isAppend) {
        $publicPath = [System.IO.Path]::GetFullPath($ExistingProject)
        if (-not (Test-Path -LiteralPath $publicPath -PathType Leaf)) {
            throw "Existing public.json not found: $publicPath"
        }
        $public = Get-Content -LiteralPath $publicPath -Raw -Encoding UTF8 | ConvertFrom-Json
        $runDir = [System.IO.Path]::GetFullPath($public.directory)
        $projectId = [string]$public.project_id
        $manifestProjectName = [string]$public.display_name
        if ([string]::IsNullOrWhiteSpace($manifestProjectName)) { $manifestProjectName = 'CrossAgent-Lab' }
        if ($manifestProjectName -notmatch '^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,47}$') { throw 'Existing manifest project name is invalid.' }
        if ($PSBoundParameters.ContainsKey('ProjectName') -and $ProjectName -ne $manifestProjectName) { throw 'ProjectName does not match the selected manifest; the existing manifest name is authoritative.' }
        $ProjectName = $manifestProjectName
        $Addr = [string]$public.addr
        $exe = [System.IO.Path]::GetFullPath([string]$public.executable)
        if ([string]::IsNullOrWhiteSpace($projectId) -or [string]::IsNullOrWhiteSpace($Addr) -or -not (Test-Path -LiteralPath $exe -PathType Leaf)) {
            throw 'Existing public.json is missing required project fields.'
        }
        if ($Platform -notin @('codex', 'claude', 'antigravity') -or $Count -lt 1) {
            throw 'Appending invitations requires -Platform and -Count greater than zero.'
        }
        try { $brokerProcess = Get-Process -Id ([int]$public.broker_pid) -ErrorAction Stop }
        catch { throw 'The existing project broker is not running. First run Resume-ProbeProject.ps1 -Manifest <existing public.json>, then retry with -ExistingProject.' }
        $brokerProcess.Refresh()
        if ($brokerProcess.HasExited -or -not (Test-LoopbackPort $Addr)) {
            throw 'The existing project broker is not available. First run Resume-ProbeProject.ps1 -Manifest <existing public.json>, then retry with -ExistingProject.'
        }
        if ($brokerProcess.Path -and [System.IO.Path]::GetFullPath($brokerProcess.Path) -ne $exe) {
            throw 'The existing broker PID belongs to a different executable.'
        }
        $adminFile = Join-Path $runDir 'admin.token'
        $slots = @($public.slots)
        $hookFragmentPath = [string]$public.antigravity_hook_fragment_path
    }
    else {
        $root = [System.IO.Path]::GetFullPath($RepoRoot)
        $exe = [System.IO.Path]::GetFullPath((Join-Path $root 'bin\agentlink.exe'))
        if (-not (Test-Path -LiteralPath $exe -PathType Leaf)) {
            throw "agentlink executable not found: $exe"
        }
        if ($Addr -notmatch '^127\.0\.0\.1:[0-9]+$') {
            throw 'Addr must be 127.0.0.1:port.'
        }
        if (Test-LoopbackPort $Addr) {
            throw "The requested address is already listening: $Addr"
        }

        $baseDir = Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) 'AgentLink\probes'
        if (-not (Test-Path -LiteralPath $baseDir -PathType Container)) {
            $null = New-Item -ItemType Directory -Path $baseDir -ErrorAction Stop
        }
        do {
            $projectId = [guid]::NewGuid().ToString()
            $runDir = Join-Path $baseDir $projectId
        } while (Test-Path -LiteralPath $runDir)
        $null = New-Item -ItemType Directory -Path $runDir -ErrorAction Stop
        Set-PrivateDirectoryAcl $runDir
        $adminFile = Join-Path $runDir 'admin.token'
        $stateFile = Join-Path $runDir 'state.json'

        $serveArgs = @('serve', '--addr', $Addr, '--admin-file', $adminFile, '--state-file', $stateFile)
        $processArgs = ConvertTo-NativeArgumentString $serveArgs
        $startedBroker = Start-Process -FilePath $exe -ArgumentList $processArgs -WindowStyle Hidden -PassThru

        $ready = $false
        for ($attempt = 0; $attempt -lt 80; $attempt++) {
            $startedBroker.Refresh()
            if ($startedBroker.HasExited) {
                throw 'The newly started broker exited before becoming ready.'
            }
            if (Test-LoopbackPort $Addr) {
                $ready = $true
                break
            }
            Start-Sleep -Milliseconds 125
        }
        if (-not $ready) {
            throw 'The newly started broker did not become ready in time.'
        }
        $slots = @()
    }

    $platformsToAdd = @()
    if ($isAppend) {
        $platformsToAdd = @(@{ Platform = $Platform; Count = $Count })
    }
    else {
        $platformsToAdd = @(
            @{ Platform = 'codex'; Count = 3 },
            @{ Platform = 'claude'; Count = 3 },
            @{ Platform = 'antigravity'; Count = 3 }
        )
    }
    foreach ($plan in $platformsToAdd) {
        $platform = $plan.Platform
        $existingNumbers = @()
        foreach ($slot in $slots) {
            if ($slot.platform -eq $platform -and $slot.name -match ('^' + [regex]::Escape($platform) + '-([0-9]+)$')) {
                $existingNumbers += [int]$Matches[1]
            }
        }
        $number = 1
        if ($existingNumbers.Count -gt 0) {
            $number = (($existingNumbers | Measure-Object -Maximum).Maximum) + 1
        }
        for ($offset = 0; $offset -lt $plan.Count; $offset++) {
            $name = "$platform-$number"
            $invitePath = Join-Path $runDir "$name.invite.json"
            $bindingPath = Join-Path $runDir "$name.binding.json"
            Invoke-Agentlink $exe @('invite', '--addr', $Addr, '--admin-file', $adminFile, '--project', $projectId, '--platform', $platform, '--out', $invitePath)
            $joinCommand = (ConvertTo-NativeArgumentString @($exe, 'join', '--addr', $Addr, '--invite-file', $invitePath, '--out', $bindingPath))
            $slots += [ordered]@{
                name = $name
                platform = $platform
                invitation_path = $invitePath
                binding_path = $bindingPath
                join_command = $joinCommand
            }
            $number++
        }
    }

    if (-not $isAppend) {
        $adapterPath = Join-Path $runDir 'antigravity-adapter.json'
        Invoke-Agentlink $exe @('adapter', '--addr', $Addr, '--admin-file', $adminFile, '--platform', 'antigravity', '--out', $adapterPath)
        $hookCommand = (ConvertTo-NativeArgumentString @($exe, 'agy-hook', '--adapter-file', $adapterPath, '--addr', $Addr, '--exe', $exe))
        $hookFragmentPath = Join-Path $runDir 'antigravity-hooks.fragment.json'
        $hookFragment = [ordered]@{
            'agentlink-probe' = [ordered]@{
                PreToolUse = @(
                    [ordered]@{
                        matcher = 'run_command'
                        hooks = @(
                            [ordered]@{
                                type = 'command'
                                command = $hookCommand
                                timeout = 10
                            }
                        )
                    }
                )
            }
        }
        Write-Utf8NoBomJson $hookFragmentPath $hookFragment
    }

    $prompts = @()
    $manifestPath = Join-Path $runDir 'public.json'
    foreach ($slot in $slots) {
        $platformName = switch ($slot.platform) {
            'codex' { 'Codex' }
            'claude' { 'Claude Code' }
            'antigravity' { 'Antigravity' }
        }
        $ackCommand = ConvertTo-NativeArgumentString @($exe, 'ack', '--addr', $Addr, '--binding-file', $slot.binding_path, '--challenge', '挑战值')
        $connectCommand = $null
        if ($slot.platform -eq 'codex') {
            $connectCommand = ConvertTo-PowerShellCommand @($exe, 'connect', '--manifest', $manifestPath, '--slot', $slot.name)
        } elseif ($slot.platform -eq 'claude') {
            $connectCommand = ConvertTo-BashArgumentString @($exe, 'connect', '--manifest', $manifestPath, '--slot', $slot.name)
        }
        if ($null -ne $connectCommand) {
            if ($slot -is [System.Collections.IDictionary]) { $slot['connect_command'] = $connectCommand }
            else { $slot | Add-Member -NotePropertyName connect_command -NotePropertyValue $connectCommand -Force }
        }
        $prompts += @{ Name = $slot.name; Platform = $platformName; Join = $slot.join_command; Connect = $connectCommand; Ack = $ackCommand; BindingPath = $slot.binding_path }
    }
    $promptLines = New-Object 'System.Collections.Generic.List[string]'
    [void]$promptLines.Add('# ' + $ProjectName + ' 邀请提示词')
    [void]$promptLines.Add('')
    [void]$promptLines.Add('每份提示词只发给对应号位的原生会话。邀请文件和绑定文件均为本机私有文件；不要查看或复制其中的令牌。')
    [void]$promptLines.Add('')
    foreach ($prompt in $prompts) {
        [void]$promptLines.Add(('## ' + $prompt.Name + '（' + $prompt.Platform + '）'))
        [void]$promptLines.Add('')
        [void]$promptLines.Add(('当前项目：' + $ProjectName + '（项目 UUID：' + $projectId + '），号位：' + $prompt.Name + '。'))
        if ($prompt.Platform -eq 'Antigravity') {
            [void]$promptLines.Add(('仅在专用测试工作区继续，并确认该工作区级 Antigravity Hook 已配置（片段：' + $hookFragmentPath + '）。如果 Hook 尚未配置，停止并报告；不得自行安装或修改配置。如果已配置则不重复设置，也不得覆盖或替换已有 Hook 配置；不要在其他工作区或用户全局启用。'))
        }
        if ($prompt.Platform -eq 'Antigravity') {
            [void]$promptLines.Add('只运行下面这一条 join 命令，不要运行其他命令：')
        } else {
            [void]$promptLines.Add('在当前运行中的原生会话，或按原生会话 ID 恢复后的同一会话中，运行下面的 connect 命令。重复运行会回到本项目原绑定，不会创建新绑定：')
        }
        [void]$promptLines.Add('')
        $joinDisplay = $prompt.Join
        $ackDisplay = $prompt.Ack
        if ($prompt.Platform -eq 'Claude Code') {
            $ackDisplay = ConvertTo-BashArgumentString @($exe, 'ack', '--addr', $Addr, '--binding-file', $prompt.BindingPath, '--challenge', '挑战值')
            $joinDisplay = $prompt.Connect
            [void]$promptLines.Add('Claude Code 的终端类型：Windows Bash。以下代码必须在此 Bash 终端中运行；路径为 Bash 格式（正斜杠），包含空格的路径已按 Bash 引号处理。')
        } elseif ($prompt.Platform -eq 'Codex') {
            $joinDisplay = $prompt.Connect
            $ackDisplay = ConvertTo-PowerShellCommand @($exe, 'ack', '--addr', $Addr, '--binding-file', $prompt.BindingPath, '--challenge', '挑战值')
        }
        if ($prompt.Platform -eq 'Antigravity') { [void]$promptLines.Add('```powershell') } elseif ($prompt.Platform -eq 'Claude Code') { [void]$promptLines.Add('```bash') } else { [void]$promptLines.Add('```powershell') }
        [void]$promptLines.Add($joinDisplay)
        [void]$promptLines.Add('```')
        [void]$promptLines.Add('')
        [void]$promptLines.Add('完成绑定后只等待发给本会话的隔离挑战。仅当挑战确实投递给本会话的绑定时，才运行下面的实际 ACK 命令，将“挑战值”替换为挑战中的完整 challenge 值。不要 ACK 其他会话的挑战，也不要在收到匹配挑战前运行 ACK。')
        [void]$promptLines.Add('')
        if ($prompt.Platform -eq 'Claude Code') { [void]$promptLines.Add('```bash') } else { [void]$promptLines.Add('```powershell') }
        [void]$promptLines.Add($ackDisplay)
        [void]$promptLines.Add('```')
        [void]$promptLines.Add('')
        [void]$promptLines.Add('成功后只报告返回的绑定 ID。只回应该隔离探针，不处理其他任务。不要读取令牌、填写原生会话 ID、修改代码或自任主控。失败时停止并报告错误。')
        [void]$promptLines.Add('')
    }
    $promptPath = Join-Path $runDir 'invitations.md'
    $promptEncoding = New-Object -TypeName System.Text.UTF8Encoding -ArgumentList $true
    [System.IO.File]::WriteAllText($promptPath, ($promptLines -join [Environment]::NewLine) + [Environment]::NewLine, $promptEncoding)

    if ($isAppend) {
        $brokerProcess.Refresh()
        if ($brokerProcess.HasExited -or -not (Test-LoopbackPort $Addr)) {
            throw 'The existing broker exited while invitations were being created.'
        }
        $public | Add-Member -NotePropertyName slots -NotePropertyValue @($slots) -Force
        $public | Add-Member -NotePropertyName invitations_path -NotePropertyValue $promptPath -Force
        if (-not ($public.PSObject.Properties.Name -contains 'display_name')) { $public | Add-Member -NotePropertyName display_name -NotePropertyValue $ProjectName }
    }
    else {
        $startedBroker.Refresh()
        if ($startedBroker.HasExited -or -not (Test-LoopbackPort $Addr)) {
            throw 'The broker exited while invitations were being created.'
        }
        $public = [ordered]@{
            project_id = $projectId
            display_name = $ProjectName
            directory = $runDir
            broker_pid = $startedBroker.Id
            broker_started_at = $startedBroker.StartTime.ToUniversalTime().ToString('o')
            executable = $exe
            addr = $Addr
            state_file = $stateFile
            antigravity_hook_fragment_path = $hookFragmentPath
            invitations_path = $promptPath
            slots = $slots
        }
    }
    Write-Utf8NoBomJson (Join-Path $runDir 'public.json') $public
    Write-Output (Join-Path $runDir 'public.json')
}
catch {
    if ($null -ne $startedBroker) {
        try {
            $startedBroker.Refresh()
            if (-not $startedBroker.HasExited) {
                Stop-Process -Id $startedBroker.Id -Force -ErrorAction SilentlyContinue
            }
        }
        catch {
        }
    }
    throw
}
