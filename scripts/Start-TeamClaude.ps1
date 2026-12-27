param(
    [string]$Session = '',
    [string]$Exe = '',
    [string[]]$AllowedTools = @(),
    [string]$Directory = '',
    [string[]]$ExtraClaudeArgs = @(),
    [string]$WindowTitle = '',
    [string]$Project = '',
    [string]$SessionName = '',
    [string]$InitialPrompt = ''
)

$ErrorActionPreference = 'Stop'
$uuidPattern = '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'

function Set-PrivateDirectoryAcl([string]$Path) {
    $currentSid = [System.Security.Principal.WindowsIdentity]::GetCurrent().User
    if ($null -eq $currentSid) { throw 'Could not determine the current Windows user SID.' }
    $directory = New-Object System.IO.DirectoryInfo($Path)
    $accessSections = [System.Security.AccessControl.AccessControlSections]::Access
    if ($PSVersionTable.PSVersion.Major -ge 6) {
        $security = [System.IO.FileSystemAclExtensions]::GetAccessControl($directory, $accessSections)
    } else {
        $security = [System.IO.Directory]::GetAccessControl($Path, $accessSections)
    }
    $security.SetAccessRuleProtection($true, $false)
    foreach ($existingRule in @($security.GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier]))) {
        [void]$security.RemoveAccessRuleSpecific($existingRule)
    }
    $inheritance = [System.Security.AccessControl.InheritanceFlags]::ContainerInherit -bor [System.Security.AccessControl.InheritanceFlags]::ObjectInherit
    $identities = @(
        $currentSid,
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
    if ($PSVersionTable.PSVersion.Major -ge 6) {
        [System.IO.FileSystemAclExtensions]::SetAccessControl($directory, $security)
    } else {
        [System.IO.Directory]::SetAccessControl($Path, $security)
    }
}

if ($Session -eq '') { $Session = [Guid]::NewGuid().ToString() }
if ($Session -notmatch $uuidPattern) { throw 'Session must be a UUID.' }
$Session = $Session.ToLowerInvariant()

function Resolve-FullPathFromPwd([string]$Path) {
    if ([System.IO.Path]::IsPathRooted($Path)) {
        return [System.IO.Path]::GetFullPath($Path)
    }
    return [System.IO.Path]::GetFullPath((Join-Path $PWD.ProviderPath $Path))
}

$repoRoot = Split-Path -Parent $PSScriptRoot
if ($Exe -eq '') { $Exe = Join-Path $repoRoot 'bin\team\agentlink.exe' }
$agentLinkExe = Resolve-FullPathFromPwd $Exe
if (-not (Test-Path -LiteralPath $agentLinkExe -PathType Leaf)) { throw "AgentLink executable not found: $agentLinkExe" }

$oldHome = [Environment]::GetEnvironmentVariable('AGENTLINK_HOME', 'Process')
$oldPeer = [Environment]::GetEnvironmentVariable('AGENTLINK_CLAUDE_PEER', 'Process')
$oldTitleExe = [Environment]::GetEnvironmentVariable('AGENTLINK_CLAUDE_TITLE_EXE', 'Process')
$oldPath = [Environment]::GetEnvironmentVariable('PATH', 'Process')
$oldAgentLinkExe = [Environment]::GetEnvironmentVariable('AGENTLINK_EXE', 'Process')

function Merge-TeamProcessPath {
    param(
        [string]$CurrentPath = '',
        [Parameter(Mandatory)][string]$BinDir
    )
    $norm = {
        param([string]$Entry)
        if ($null -eq $Entry) { return '' }
        $t = $Entry.Trim().Trim('"').Trim()
        if ($t -eq '') { return '' }
        $t = $t.Replace('/', '\')
        if ($t.Length -gt 3) { $t = $t.TrimEnd('\') }
        return $t
    }
    $target = & $norm $BinDir
    if (-not $target) { return $CurrentPath }
    $items = New-Object System.Collections.Generic.List[string]
    $items.Add($target)
    if ($CurrentPath) {
        foreach ($part in ($CurrentPath -split ';')) {
            $cleaned = & $norm $part
            if (-not $cleaned) { continue }
            if ([string]::Equals($cleaned, $target, [System.StringComparison]::OrdinalIgnoreCase)) { continue }
            $items.Add($part.Trim())
        }
    }
    return ($items.ToArray() -join ';')
}

function Resolve-TeamClaudeCommand {
    param([string]$UserProfileDir = ([Environment]::GetFolderPath('UserProfile')))
    $cmd = Get-Command claude.exe -ErrorAction SilentlyContinue
    if ($cmd -and $cmd.Source) { return [string]$cmd.Source }
    if ($UserProfileDir) {
        $localExe = Join-Path $UserProfileDir '.local\bin\claude.exe'
        if (Test-Path -LiteralPath $localExe -PathType Leaf) { return $localExe }
    }
    $cmdShim = Get-Command claude.cmd -ErrorAction SilentlyContinue
    if ($cmdShim -and $cmdShim.Source) { return [string]$cmdShim.Source }
    if ($env:APPDATA) {
        $npmShim = Join-Path $env:APPDATA 'npm\claude.cmd'
        if (Test-Path -LiteralPath $npmShim -PathType Leaf) { return $npmShim }
    }
    throw '未找到 Claude Code 可执行文件（claude.exe 或 claude.cmd）。请先安装 Claude Code 并确认其已加入 PATH。'
}

if ($MyInvocation.InvocationName -eq '.') { return }

$claudeExe = Resolve-TeamClaudeCommand
if ($Directory) {
    $Directory = Resolve-FullPathFromPwd $Directory
    if (-not (Test-Path -LiteralPath $Directory -PathType Container)) { throw "Claude workspace not found: $Directory" }
}
if ($oldHome) {
    if (-not [System.IO.Path]::IsPathRooted($oldHome)) { throw 'AGENTLINK_HOME must be an absolute path.' }
    $teamHome = [System.IO.Path]::GetFullPath($oldHome)
} else {
    if (-not $env:APPDATA) { throw 'APPDATA is unavailable; set AGENTLINK_HOME to a private absolute directory.' }
    $teamHome = [System.IO.Path]::GetFullPath((Join-Path $env:APPDATA 'AgentLink\team'))
}
if ($Directory) {
    $wsTmp = ''
    try {
        $wsPath = Join-Path $teamHome 'local-workspaces.json'
        $wsObj = @{ projects = @{}; sessions = @{}; project_claude_args = @{} }
        if (Test-Path -LiteralPath $wsPath -PathType Leaf) {
            $rawWs = [System.IO.File]::ReadAllText($wsPath, (New-Object System.Text.UTF8Encoding($false))) | ConvertFrom-Json
            if ($rawWs.projects) { foreach ($p in $rawWs.projects.PSObject.Properties) { $wsObj.projects[$p.Name] = [string]$p.Value } }
            if ($rawWs.sessions) { foreach ($p in $rawWs.sessions.PSObject.Properties) { $wsObj.sessions[$p.Name] = [string]$p.Value } }
            if ($rawWs.claude_default_args) { $wsObj.claude_default_args = @($rawWs.claude_default_args) }
            if ($rawWs.project_claude_args) { foreach ($p in $rawWs.project_claude_args.PSObject.Properties) { $wsObj.project_claude_args[$p.Name] = @($p.Value) } }
        }
        $wsObj.sessions[$Session] = $Directory
        if ($Project -and $Project -match $uuidPattern) { $wsObj.projects[$Project.ToLowerInvariant()] = $Directory }
        if (-not (Test-Path -LiteralPath $teamHome -PathType Container)) { [void][System.IO.Directory]::CreateDirectory($teamHome) }
        $wsTmp = Join-Path $teamHome ('.local-workspaces-' + [Guid]::NewGuid().ToString('N') + '.tmp')
        [System.IO.File]::WriteAllText($wsTmp, (ConvertTo-Json -InputObject $wsObj -Depth 6) + [Environment]::NewLine, (New-Object System.Text.UTF8Encoding($false)))
        if (Test-Path -LiteralPath $wsPath -PathType Leaf) { [System.IO.File]::Replace($wsTmp, $wsPath, $null) } else { [System.IO.File]::Move($wsTmp, $wsPath) }
        $wsTmp = ''
    } catch {
    } finally {
        if ($wsTmp -and (Test-Path -LiteralPath $wsTmp -PathType Leaf)) {
            Remove-Item -LiteralPath $wsTmp -Force -ErrorAction SilentlyContinue
        }
    }
}
if ($WindowTitle) {
    try { $Host.UI.RawUI.WindowTitle = ($WindowTitle -replace '[\x00-\x1f\x7f]', '') } catch {}
}
Write-Host '提示：启动首屏 10-20 秒内若短暂出现 "server:agentlink · no MCP server configured with that name"，属 MCP 预热时序现象，可输入 /mcp 确认已连接。' -ForegroundColor DarkCyan
$peerName = 'al-' + $Session.Replace('-', '').Substring(0, 12)
$sessionDir = Join-Path (Join-Path $teamHome 'claude-sessions') $Session
if (-not (Test-Path -LiteralPath $sessionDir -PathType Container)) {
    [void][System.IO.Directory]::CreateDirectory($sessionDir)
}
Set-PrivateDirectoryAcl $sessionDir
$mcpPath = Join-Path $sessionDir 'mcp.json'
$settingsPath = Join-Path $sessionDir 'settings.json'
$mcp = [ordered]@{
    mcpServers = [ordered]@{
        agentlink = [ordered]@{
            type = 'stdio'
            command = $agentLinkExe
            args = @('team', 'channel', '--session', $Session)
            env = [ordered]@{ AGENTLINK_HOME = $teamHome }
        }
    }
}
$json = ConvertTo-Json -InputObject $mcp -Depth 8
$encoding = New-Object System.Text.UTF8Encoding($false)
[System.IO.File]::WriteAllText($mcpPath, $json + [Environment]::NewLine, $encoding)
$hookCommand = '"$AGENTLINK_CLAUDE_TITLE_EXE" team claude-title --session ' + $Session
$requiredAllow = @(
    'mcp__agentlink__inbox',
    'mcp__agentlink__inbox_batch',
    'mcp__agentlink__recover_list',
    'mcp__agentlink__ack',
    'mcp__agentlink__ack_batch',
    'mcp__agentlink__consume'
)
$settingsHooks = [ordered]@{
    SessionStart = @(@{ hooks = @(@{ type = 'command'; command = $hookCommand }) })
    UserPromptSubmit = @(@{ hooks = @(@{ type = 'command'; command = $hookCommand }) })
}
$settings = $null
if (Test-Path -LiteralPath $settingsPath -PathType Leaf) {
    try {
        $rawSettings = [System.IO.File]::ReadAllText($settingsPath, $encoding)
        $parsedSettings = ConvertFrom-Json -InputObject $rawSettings
        if ($parsedSettings -is [System.Management.Automation.PSCustomObject]) {
            $settings = $parsedSettings
        }
    } catch {
        $settings = $null
    }
}
if ($null -eq $settings) {
    $settings = [ordered]@{
        permissions = [ordered]@{
            allow = @($requiredAllow)
        }
        hooks = $settingsHooks
    }
} else {
    if (-not $settings.PSObject.Properties['permissions'] -or $null -eq $settings.permissions -or -not ($settings.permissions -is [System.Management.Automation.PSCustomObject])) {
        $settings | Add-Member -MemberType NoteProperty -Name 'permissions' -Value ([pscustomobject]@{ allow = @($requiredAllow) }) -Force
    } else {
        $mergedAllow = New-Object System.Collections.Generic.List[object]
        if ($settings.permissions.PSObject.Properties['allow'] -and $null -ne $settings.permissions.allow) {
            foreach ($item in @($settings.permissions.allow)) {
                $mergedAllow.Add($item)
            }
        }
        foreach ($entry in $requiredAllow) {
            $exists = $false
            foreach ($existing in $mergedAllow) {
                if ($existing -is [string] -and $existing -ceq $entry) {
                    $exists = $true
                    break
                }
            }
            if (-not $exists) { $mergedAllow.Add($entry) }
        }
        $settings.permissions | Add-Member -MemberType NoteProperty -Name 'allow' -Value @($mergedAllow.ToArray()) -Force
    }
    if (-not $settings.PSObject.Properties['hooks'] -or $null -eq $settings.hooks -or -not ($settings.hooks -is [System.Management.Automation.PSCustomObject])) {
        $settings | Add-Member -MemberType NoteProperty -Name 'hooks' -Value $settingsHooks -Force
    } else {
        $settings.hooks | Add-Member -MemberType NoteProperty -Name 'SessionStart' -Value $settingsHooks.SessionStart -Force
        $settings.hooks | Add-Member -MemberType NoteProperty -Name 'UserPromptSubmit' -Value $settingsHooks.UserPromptSubmit -Force
    }
}
$settingsJson = ConvertTo-Json -InputObject $settings -Depth 8
[System.IO.File]::WriteAllText($settingsPath, $settingsJson + [Environment]::NewLine, $encoding)

try {
    [Environment]::SetEnvironmentVariable('AGENTLINK_HOME', $teamHome, 'Process')
    [Environment]::SetEnvironmentVariable('AGENTLINK_CLAUDE_PEER', $peerName, 'Process')
    [Environment]::SetEnvironmentVariable('AGENTLINK_CLAUDE_TITLE_EXE', $agentLinkExe, 'Process')
    $agentLinkBinDir = Split-Path -Parent $agentLinkExe
    [Environment]::SetEnvironmentVariable('PATH', (Merge-TeamProcessPath -CurrentPath $oldPath -BinDir $agentLinkBinDir), 'Process')
    [Environment]::SetEnvironmentVariable('AGENTLINK_EXE', $agentLinkExe, 'Process')
    if ($Directory) { Push-Location -LiteralPath $Directory }
    $isResume = $PSBoundParameters.ContainsKey('Session') -and $PSBoundParameters['Session'] -ne ''
    $cleanSessionName = (($SessionName -replace '[\x00-\x1f\x7f"]', '').Trim()).TrimEnd([char[]]@('\')).Trim()
    if ($cleanSessionName -match '^al-[0-9a-f]{12}$') { $cleanSessionName = '' }
    if ($isResume -and -not $cleanSessionName) {
        $titleFile = Join-Path $sessionDir 'title.json'
        if (Test-Path -LiteralPath $titleFile -PathType Leaf) {
            try {
                $titleObj = [System.IO.File]::ReadAllText($titleFile, (New-Object System.Text.UTF8Encoding($false))) | ConvertFrom-Json
                $savedTitle = (([string]$titleObj.title -replace '[\x00-\x1f\x7f"]', '').Trim()).TrimEnd([char[]]@('\')).Trim()
                if ($savedTitle -and $savedTitle -notmatch '^al-[0-9a-f]{12}$') { $cleanSessionName = $savedTitle }
            } catch {}
        }
    }
    $claudeArgs = @()
    if ($isResume) {
        $claudeArgs += @('--resume', $Session)
    } else {
        $claudeArgs += @('--session-id', $Session)
    }
    if ($cleanSessionName) {
        $claudeArgs += @('--name', $cleanSessionName)
    } elseif (-not $isResume) {
        $claudeArgs += @('--name', $peerName)
    }
    $claudeArgs += @('--mcp-config', $mcpPath, '--settings', $settingsPath, '--dangerously-load-development-channels', 'server:agentlink')
    if ($ExtraClaudeArgs -cnotcontains '--allow-dangerously-skip-permissions') {
        $claudeArgs += '--allow-dangerously-skip-permissions'
    }
    if ($AllowedTools.Count -gt 0) {
        $claudeArgs += '--allowedTools'
        $claudeArgs += $AllowedTools
    }
    if ($ExtraClaudeArgs.Count -gt 0) {
        $claudeArgs += $ExtraClaudeArgs
    }
    if (-not $isResume -and $InitialPrompt) {
        $cleanPrompt = ((($InitialPrompt -replace '[\r\n]+', ' ') -replace '[\x00-\x1f\x7f"]', ' ') -replace '\s+', ' ').Trim()
        if ($cleanPrompt) {
            $claudeArgs += @('--', $cleanPrompt)
        }
    }
    try {
        if ($env:OS -eq 'Windows_NT' -and -not [Console]::IsOutputRedirected) {
            $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
            [Console]::InputEncoding = $utf8NoBom
            [Console]::OutputEncoding = $utf8NoBom
            $OutputEncoding = $utf8NoBom
            $chcp = Join-Path $env:SystemRoot 'System32\chcp.com'
            if (Test-Path -LiteralPath $chcp -PathType Leaf) { $null = & $chcp 65001 2>$null }
        }
    } catch {}
    & $claudeExe @claudeArgs
    $result = $LASTEXITCODE
} finally {
    if ($Directory) { Pop-Location }
    [Environment]::SetEnvironmentVariable('AGENTLINK_HOME', $oldHome, 'Process')
    [Environment]::SetEnvironmentVariable('AGENTLINK_CLAUDE_PEER', $oldPeer, 'Process')
    [Environment]::SetEnvironmentVariable('AGENTLINK_CLAUDE_TITLE_EXE', $oldTitleExe, 'Process')
    [Environment]::SetEnvironmentVariable('PATH', $oldPath, 'Process')
    [Environment]::SetEnvironmentVariable('AGENTLINK_EXE', $oldAgentLinkExe, 'Process')
}
exit $result
