param(
    [Parameter(Mandatory)][ValidateSet('Start','Stop')][string]$Action,
    [string]$Exe = (Join-Path $PSScriptRoot '..\bin\team\agentlink.exe')
)

$ErrorActionPreference = 'Stop'

function Get-TeamMonitorScope([string]$AgentLinkExe) {
    if (-not $env:APPDATA) { throw 'APPDATA is unavailable; cannot validate the default team home.' }
    $teamRoot = [System.IO.Path]::GetFullPath((Join-Path $env:APPDATA 'AgentLink\team'))
    if ($env:AGENTLINK_HOME) {
        if (-not [System.IO.Path]::IsPathRooted($env:AGENTLINK_HOME)) { throw 'AGENTLINK_HOME must be absolute.' }
        $configured = [System.IO.Path]::GetFullPath($env:AGENTLINK_HOME)
        if (-not [string]::Equals($configured.TrimEnd('\','/'), $teamRoot.TrimEnd('\','/'), [StringComparison]::OrdinalIgnoreCase)) { throw 'Custom AGENTLINK_HOME is unsupported; refusing to affect a different monitor.' }
    }
    $exePath = [System.IO.Path]::GetFullPath($AgentLinkExe)
    if (-not (Test-Path -LiteralPath $exePath -PathType Leaf)) { throw "AgentLink executable not found: $exePath" }
    $currentSid = [System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    $previousErrorAction = $ErrorActionPreference
    $previousOutputEncoding = [Console]::OutputEncoding
    try {
        $ErrorActionPreference = 'Continue'
        [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
        $healthLines = @(& $exePath team health 2>$null)
        try { $health = ($healthLines -join [Environment]::NewLine) | ConvertFrom-Json -ErrorAction Stop } catch { throw 'Read-only health check did not return JSON; refusing monitor actions.' }
    } finally {
        [Console]::OutputEncoding = $previousOutputEncoding
        $ErrorActionPreference = $previousErrorAction
    }
    $monitorKey = [string]$health.monitor_key
    if ($monitorKey -notmatch '^team-monitor-[0-9a-f]{24}$') { throw 'Health response has no valid monitor key; refusing monitor actions.' }
    $agentLinkRoot = Join-Path $env:APPDATA 'AgentLink'
    return [pscustomobject]@{
        Home = $teamRoot
        Exe = $exePath
        SID = $currentSid
        MonitorKey = $monitorKey
        Compatible = $health.service_compatible
        LockPath = Join-Path $agentLinkRoot ($monitorKey + '.lock')
        OwnerPath = Join-Path $teamRoot 'monitor-menu-owner.json'
    }
}

function Test-TeamMonitorLock([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path)) { return $false }
    try {
        $handle = [System.IO.File]::Open($Path, [System.IO.FileMode]::OpenOrCreate, [System.IO.FileAccess]::ReadWrite, [System.IO.FileShare]::None)
        $handle.Dispose()
        return $false
    } catch [System.IO.IOException] { return $true }
}

function Get-TeamMonitorProcess([int]$Id) {
    $candidates = if ($Id -gt 0) { @(Get-CimInstance Win32_Process -Filter "ProcessId=$Id" -ErrorAction SilentlyContinue) } else { @(Get-CimInstance Win32_Process -Filter "Name='agentlink.exe'" -ErrorAction SilentlyContinue) }
    foreach ($process in $candidates) {
        if (-not $process.ExecutablePath -or -not $process.CommandLine) { continue }
        $owner = Invoke-CimMethod -InputObject $process -MethodName GetOwnerSid -ErrorAction SilentlyContinue
        if ($owner.ReturnValue -ne 0) { continue }
        $created = if ($process.CreationDate -is [DateTime]) { $process.CreationDate.ToUniversalTime() } else { [Management.ManagementDateTimeConverter]::ToDateTime([string]$process.CreationDate).ToUniversalTime() }
        [pscustomobject]@{ Id = [int]$process.ProcessId; Exe = [System.IO.Path]::GetFullPath([string]$process.ExecutablePath); CommandLine = $process.CommandLine.Trim(); SID = [string]$owner.Sid; CreatedUtc = $created }
    }
}

function Test-TeamMonitorIdentity($Process, $Scope, [datetime]$CreatedUtc) {
    if ($null -eq $Process) { return $false }
    $pathMatch = [string]::Equals($Process.Exe, $Scope.Exe, [StringComparison]::OrdinalIgnoreCase)
    $commandMatch = [string]::Equals($Process.CommandLine, ('"' + $Scope.Exe + '" team watch'), [StringComparison]::OrdinalIgnoreCase) -or [string]::Equals($Process.CommandLine, ($Scope.Exe + ' team watch'), [StringComparison]::OrdinalIgnoreCase)
    return $pathMatch -and $commandMatch -and [string]::Equals($Process.SID, $Scope.SID, [StringComparison]::Ordinal) -and $Process.CreatedUtc -eq $CreatedUtc
}

function Get-TeamMonitorMarker($Scope) {
    if (-not (Test-Path -LiteralPath $Scope.OwnerPath -PathType Leaf)) { return $null }
    $marker = Get-Content -LiteralPath $Scope.OwnerPath -Encoding UTF8 -Raw | ConvertFrom-Json -ErrorAction Stop
    if (-not $marker.pid -or -not $marker.created_utc -or -not $marker.sid -or -not $marker.exe -or -not $marker.home) { throw 'Monitor ownership marker is incomplete; refusing to stop any process.' }
    if (-not [string]::Equals([string]$marker.sid, $Scope.SID, [StringComparison]::Ordinal) -or -not [string]::Equals([System.IO.Path]::GetFullPath([string]$marker.exe), $Scope.Exe, [StringComparison]::OrdinalIgnoreCase) -or -not [string]::Equals([System.IO.Path]::GetFullPath([string]$marker.home), $Scope.Home, [StringComparison]::OrdinalIgnoreCase)) { throw 'Monitor ownership marker belongs to a different user, binary, or home; refusing to stop it.' }
    return $marker
}

function Invoke-TeamMonitor {
    $scope = Get-TeamMonitorScope $Exe
    if (-not (Test-Path -LiteralPath $scope.Home -PathType Container)) { throw 'The default team home is missing; no monitor was started.' }
    if ($Action -eq 'Start') {
        if (-not (Test-Path -LiteralPath (Join-Path $scope.Home 'team.db') -PathType Leaf) -or -not (Test-Path -LiteralPath (Join-Path $scope.Home 'main-admin.key') -PathType Leaf)) { throw 'The team database and main admin credential must both exist before starting the monitor.' }
        if ($scope.Compatible -eq $false) { throw 'The running service is incompatible; refusing to start the monitor against it.' }
        if (Test-TeamMonitorLock $scope.LockPath) { Write-Output 'A monitor already holds the default-home lock. No process was started.'; return }
        if (Test-Path -LiteralPath $scope.OwnerPath -PathType Leaf) {
            $oldMarker = Get-TeamMonitorMarker $scope
            $oldProcess = Get-TeamMonitorProcess ([int]$oldMarker.pid)
            if (Test-TeamMonitorIdentity $oldProcess $scope ([datetime]::Parse([string]$oldMarker.created_utc, [Globalization.CultureInfo]::InvariantCulture, [Globalization.DateTimeStyles]::RoundtripKind).ToUniversalTime())) { Write-Output 'The AgentLink menu monitor is already running.'; return }
            Remove-Item -LiteralPath $scope.OwnerPath -Force
        }
        $process = Start-Process -FilePath $scope.Exe -ArgumentList @('team','watch') -WorkingDirectory (Split-Path -Parent $scope.Exe) -WindowStyle Hidden -PassThru
        $registered = $false
        $markerTemp = $scope.OwnerPath + '.' + [guid]::NewGuid().ToString('N') + '.tmp'
        try {
            for ($i = 0; $i -lt 20; $i++) {
                Start-Sleep -Milliseconds 250
                if ($process.HasExited) { throw 'Monitor exited before acquiring its lock.' }
                if (Test-TeamMonitorLock $scope.LockPath) { break }
            }
            $observed = Get-TeamMonitorProcess $process.Id
            if ($process.HasExited -or -not $observed -or -not (Test-TeamMonitorIdentity $observed $scope $observed.CreatedUtc) -or -not (Test-TeamMonitorLock $scope.LockPath)) {
                throw 'Could not verify monitor ownership and default-home lock.'
            }
            $record = @{ pid = $observed.Id; created_utc = $observed.CreatedUtc.ToString('o'); sid = $scope.SID; exe = $scope.Exe; home = $scope.Home }
            [System.IO.File]::WriteAllText($markerTemp, (ConvertTo-Json $record -Compress), (New-Object System.Text.UTF8Encoding($false)))
            [System.IO.File]::Move($markerTemp, $scope.OwnerPath)
            $registered = $true
        } finally {
            if (-not $registered -and -not $process.HasExited) { $process.Kill() }
            $process.Dispose()
            if (Test-Path -LiteralPath $markerTemp) { Remove-Item -LiteralPath $markerTemp -Force }
        }
        Write-Output 'Started the current-user AgentLink monitor for the default team home.'
        return
    }
    $marker = Get-TeamMonitorMarker $scope
    if ($null -eq $marker) { Write-Output 'No menu-owned monitor is registered; no process was stopped.'; return }
    $createdUtc = [datetime]::Parse([string]$marker.created_utc, [Globalization.CultureInfo]::InvariantCulture, [Globalization.DateTimeStyles]::RoundtripKind).ToUniversalTime()
    $target = Get-TeamMonitorProcess ([int]$marker.pid)
    if (-not (Test-TeamMonitorIdentity $target $scope $createdUtc) -or -not (Test-TeamMonitorLock $scope.LockPath)) { throw 'The recorded process no longer matches the current user, binary, command, creation time, and default-home lock; refusing to stop it.' }
    Stop-Process -Id $target.Id -ErrorAction Stop
    Wait-Process -Id $target.Id -Timeout 10 -ErrorAction SilentlyContinue
    if (@(Get-TeamMonitorProcess $target.Id).Count -gt 0) { throw 'The monitor did not stop; ownership marker was retained.' }
    Remove-Item -LiteralPath $scope.OwnerPath -Force
    Write-Output 'Stopped only the menu-owned AgentLink monitor.'
}

if ($MyInvocation.InvocationName -ne '.') { Invoke-TeamMonitor }
