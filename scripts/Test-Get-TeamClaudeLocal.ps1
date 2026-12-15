$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'Get-TeamClaudeLocal.ps1')

$script:MockProcesses = @{}
function Get-Process {
    param([int]$Id, [string]$Name, [switch]$ErrorAction)
    if (-not $PSBoundParameters.ContainsKey('Id')) { throw 'Test rejected a process enumeration.' }
    if (-not $script:MockProcesses.ContainsKey($Id)) { Write-Error -Message 'Process not found.' -ErrorId NoProcessFoundForGivenId -Category ObjectNotFound -TargetObject $Id -ErrorAction Stop }
    return $script:MockProcesses[$Id]
}

function Assert-Equal($Actual, $Expected, [string]$Message) {
    if ($Actual -cne $Expected) { throw $Message }
}

function Get-TestHash([string]$Value) {
    $sha = [System.Security.Cryptography.SHA256]::Create()
    try { return ([BitConverter]::ToString($sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($Value.ToLowerInvariant())))).Replace('-', '').ToLowerInvariant() }
    finally { $sha.Dispose() }
}

$root = Join-Path ([IO.Path]::GetTempPath()) ('AgentLink Claude test 中文 空格 ' + [guid]::NewGuid().ToString('N'))
$oldConfig = $env:CLAUDE_CONFIG_DIR
try {
    $teamHome = Join-Path $root 'AgentLink home'
    $identityDir = Join-Path $teamHome 'team\claude'
    $config = Join-Path $root 'Claude config'
    $sessions = Join-Path $config 'sessions'
    $cwd = Join-Path $root '项目 工作目录'
    New-Item -ItemType Directory -Path $identityDir, $sessions, $cwd -Force | Out-Null
    $env:CLAUDE_CONFIG_DIR = $config

    $uuid = '01234567-89ab-cdef-0123-456789abcdef'
    $otherUuid = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee'
    [IO.File]::WriteAllText((Join-Path $identityDir ($uuid.ToUpperInvariant() + '.json')), '{"notRead":"private marker"}')
    [IO.File]::WriteAllText((Join-Path $identityDir ($otherUuid + '.json')), '{}')
    $key = Get-TestHash $uuid

    $result = Get-TeamClaudeLocal -Home $teamHome -SessionKey $key
    Assert-Equal $result.Session $uuid 'Identity filename was not normalized to lowercase.'
    Assert-Equal $result.Directory '' 'Missing metadata should not provide a directory.'
    Assert-Equal $result.Running $false 'Missing metadata should not report a running session.'

    $missingRejected = $false
    try { Get-TeamClaudeLocal -Home $teamHome -SessionKey (Get-TestHash 'bbbbbbbb-cccc-dddd-eeee-ffffffffffff') | Out-Null }
    catch { $missingRejected = $true }
    Assert-Equal $missingRejected $true 'A missing identity hash was accepted.'

    $emptyKey = Get-TestHash $otherUuid
    $empty = Get-TeamClaudeLocal -Home $teamHome -SessionKey $emptyKey
    Assert-Equal $empty.Running $false 'An empty Claude sessions directory should be treated as not running.'

    $pidOld = 42421
    $oldRecord = [ordered]@{ pid = $pidOld; sessionId = $uuid; cwd = $cwd; startedAt = 1 }
    [IO.File]::WriteAllText((Join-Path $sessions ($pidOld.ToString() + '.json')), (ConvertTo-Json $oldRecord))
    $oldResult = Get-TeamClaudeLocal -Home $teamHome -SessionKey $key
    Assert-Equal $oldResult.Running $false 'A stale PID should not report a running session.'
    Assert-Equal $oldResult.Directory '' 'A stale PID should not retain a working directory.'

    Remove-Item -LiteralPath (Join-Path $sessions ($pidOld.ToString() + '.json')) -Force
    $pidLive = 42422
    $start = [DateTime]::UtcNow.AddSeconds(-15)
    $startedAt = [DateTimeOffset]::new($start).ToUnixTimeMilliseconds()
    $liveRecord = [ordered]@{ pid = $pidLive; sessionId = $uuid; cwd = $cwd; startedAt = $startedAt }
    [IO.File]::WriteAllText((Join-Path $sessions ($pidLive.ToString() + '.json')), (ConvertTo-Json $liveRecord))
    $mockProcess = [pscustomobject]@{ Id = $pidLive; ProcessName = 'claude'; StartTime = $start; HasExited = $false }
    $mockProcess | Add-Member -MemberType ScriptMethod -Name Refresh -Value {}
    $script:MockProcesses[$pidLive] = $mockProcess
    $liveResult = Get-TeamClaudeLocal -Home $teamHome -SessionKey $key
    Assert-Equal $liveResult.Session $uuid 'The running session ID is incorrect.'
    Assert-Equal $liveResult.Directory ([IO.Path]::GetFullPath($cwd)) 'The local working directory was not preserved.'
    Assert-Equal $liveResult.Running $true 'A matching Claude process was not recognized.'

    Write-Output 'PASS: Get-TeamClaudeLocal isolated cases passed.'
}
finally {
    $env:CLAUDE_CONFIG_DIR = $oldConfig
    if (Test-Path -LiteralPath $root) { Remove-Item -LiteralPath $root -Recurse -Force }
}
