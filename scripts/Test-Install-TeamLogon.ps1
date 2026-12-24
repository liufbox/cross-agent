$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'Install-TeamLogon.ps1')

$root = Join-Path ([System.IO.Path]::GetTempPath()) ([guid]::NewGuid().ToString('N'))
$startup = Join-Path $root 'Startup'
$exe = Join-Path $root 'agentlink.exe'
[void](New-Item -ItemType Directory -Path $startup -Force)
[System.IO.File]::WriteAllText($exe, 'mock executable')

$shortcut = [pscustomobject]@{
    Path = ''
    TargetPath = ''
    Arguments = ''
    WorkingDirectory = ''
    WindowStyle = 1
    Description = ''
    SaveCount = 0
}
$shortcut | Add-Member ScriptMethod Save {
    $this.SaveCount++
    [System.IO.File]::WriteAllText($this.Path, 'mock shortcut')
}
$shell = [pscustomobject]@{ Shortcut = $shortcut }
$shell | Add-Member ScriptMethod CreateShortcut {
    param([string]$Path)
    $this.Shortcut.Path = $Path
    return $this.Shortcut
}

function New-MockServiceTaskState {
    param(
        [string]$Execute,
        [string]$Arguments,
        [string]$WorkingDirectory,
        [string]$Delay,
        [string]$UserName,
        [string]$UserSid,
        [string]$ExecutionTimeLimit = 'PT0S',
        [bool]$DisallowStartIfOnBatteries = $false,
        [bool]$StopIfGoingOnBatteries = $false,
        [bool]$AllowHardTerminate = $false,
        [bool]$StartWhenAvailable = $true,
        [string]$MultipleInstances = 'IgnoreNew',
        [int]$Priority = 4,
        [bool]$StopOnIdleEnd = $false
    )
    return [pscustomobject]@{
        Actions = @([pscustomobject]@{
            Execute = $Execute
            Arguments = $Arguments
            WorkingDirectory = $WorkingDirectory
        })
        Triggers = @([pscustomobject]@{
            CimClass = [pscustomobject]@{ CimClassName = 'MSFT_TaskLogonTrigger' }
            Delay = $Delay
            UserId = $UserName
        })
        Principal = [pscustomobject]@{
            UserId = $UserSid
            LogonType = 'Interactive'
            RunLevel = 'Limited'
        }
        Settings = [pscustomobject]@{
            ExecutionTimeLimit = $ExecutionTimeLimit
            DisallowStartIfOnBatteries = $DisallowStartIfOnBatteries
            StopIfGoingOnBatteries = $StopIfGoingOnBatteries
            AllowHardTerminate = $AllowHardTerminate
            StartWhenAvailable = $StartWhenAvailable
            MultipleInstances = $MultipleInstances
            Priority = $Priority
            IdleSettings = [pscustomobject]@{ StopOnIdleEnd = $StopOnIdleEnd }
        }
    }
}

try {
    $fullExe = [System.IO.Path]::GetFullPath($exe)
    $workingDir = Split-Path -Parent $fullExe
    $launch = Get-TeamServiceLaunch -AgentLinkExe $fullExe
    $link = Join-Path $startup 'AgentLink Team Service.lnk'
    $mockUser = @{ Name = 'TESTHOST\tester'; Sid = 'S-1-5-21-1-2-3-1001' }
    $taskStore = @{
        Task = $null
        RegisterCount = 0
        UnregisterCount = 0
        LastDelay = ''
        LastWorkingDir = ''
    }
    $buildTask = (Get-Item function:New-MockServiceTaskState).ScriptBlock
    $provider = [pscustomobject]@{
        Get = { param([string]$Name) return $taskStore.Task }.GetNewClosure()
        Register = {
            param([string]$Name, [string]$Description, [string]$Execute, [string]$Arguments, [string]$WorkingDirectory, [string]$Delay)
            $taskStore.RegisterCount++
            $taskStore.LastDelay = $Delay
            $taskStore.LastWorkingDir = $WorkingDirectory
            $taskStore.Task = & $buildTask -Execute $Execute -Arguments $Arguments -WorkingDirectory $WorkingDirectory -Delay $Delay -UserName $mockUser.Name -UserSid $mockUser.Sid
        }.GetNewClosure()
        Unregister = {
            param([string]$Name)
            $taskStore.UnregisterCount++
            $taskStore.Task = $null
        }.GetNewClosure()
    }

    # 1. Migrating from legacy direct 'team serve' shortcut registers PT5S task and cleans legacy shortcut.
    $shortcut.Path = $link
    $shortcut.TargetPath = $fullExe
    $shortcut.Arguments = 'team serve'
    $shortcut.WorkingDirectory = $workingDir
    $shortcut.WindowStyle = 1
    $shortcut.Save()
    Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if ($taskStore.RegisterCount -ne 1) { throw 'Service install did not register scheduled task.' }
    if ($taskStore.LastDelay -ne 'PT5S') { throw "Expected service delay PT5S, got '$($taskStore.LastDelay)'." }
    if ($taskStore.LastWorkingDir -ne $workingDir) { throw 'Service task working directory mismatch.' }
    if (Test-Path -LiteralPath $link) { throw 'Service install did not clean up matching legacy shortcut.' }

    # 2. Idempotent repeat install skips re-register.
    Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if ($taskStore.RegisterCount -ne 1) { throw 'Repeated service install re-registered exact matching task.' }

    # 3. Current matching shortcut is also cleaned during upgrade.
    $shortcut.TargetPath = $launch.Target
    $shortcut.Arguments = $launch.Arguments
    $shortcut.WorkingDirectory = $workingDir
    $shortcut.WindowStyle = 7
    $shortcut.Save()
    Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if (Test-Path -LiteralPath $link) { throw 'Service install did not clean up current matching shortcut.' }

    # 4. Outdated task settings (e.g., ExecutionTimeLimit != PT0S or Priority = 7) trigger update.
    $taskStore.Task.Settings.ExecutionTimeLimit = 'PT72H'
    Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if ($taskStore.RegisterCount -ne 2 -or $taskStore.Task.Settings.ExecutionTimeLimit -ne 'PT0S') { throw 'Outdated service task was not updated to PT0S.' }
    $taskStore.Task.Settings.Priority = 7
    Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if ($taskStore.RegisterCount -ne 3 -or [int]$taskStore.Task.Settings.Priority -ne 4) { throw 'Outdated service task Priority 7 was not updated to 4.' }

    # 5. Foreign scheduled task is protected against overwrite and removal.
    $taskStore.Task = New-MockServiceTaskState -Execute 'C:\Windows\System32\notepad.exe' -Arguments '' -WorkingDirectory 'C:\Windows\System32' -Delay 'PT5S' -UserName $mockUser.Name -UserSid $mockUser.Sid
    $conflict = $false
    try {
        Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    } catch { $conflict = $true }
    if (-not $conflict -or $taskStore.RegisterCount -ne 3) { throw 'Service install overwrote a foreign scheduled task.' }

    $removeConflict = $false
    try {
        Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser -Remove
    } catch { $removeConflict = $true }
    if (-not $removeConflict -or $taskStore.UnregisterCount -ne 0) { throw 'Service remove unregistered a foreign scheduled task.' }

    # 6. Access denied falls back cleanly to Startup shortcut.
    $taskStore.Task = $null
    $deniedProvider = [pscustomobject]@{
        Get = { param([string]$Name) return $null }
        Register = { param($a,$b,$c,$d,$e,$f) throw 'Access is denied.' }
        Unregister = { param([string]$Name) }
    }
    $shortcut.SaveCount = 0
    Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $deniedProvider -CurrentUser $mockUser
    if (-not (Test-Path -LiteralPath $link -PathType Leaf) -or $shortcut.SaveCount -ne 1) { throw 'Service install did not fall back to Startup shortcut.' }
    if ($shortcut.TargetPath -ne $launch.Target -or $shortcut.Arguments -ne $launch.Arguments -or $shortcut.WindowStyle -ne 7) { throw 'Fallback service shortcut did not set hidden PowerShell launch.' }

    # 7. Dual remove cleans both matching task and matching shortcut.
    $taskStore.Task = New-MockServiceTaskState -Execute $launch.Target -Arguments $launch.Arguments -WorkingDirectory $workingDir -Delay 'PT5S' -UserName $mockUser.Name -UserSid $mockUser.Sid
    Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser -Remove
    if ($taskStore.UnregisterCount -ne 1 -or $null -ne $taskStore.Task) { throw 'Service remove did not unregister matching task.' }
    if (Test-Path -LiteralPath $link) { throw 'Service remove did not delete matching startup shortcut.' }

    # 8. Foreign startup shortcut is preserved on task install and refused on remove.
    $taskStore.Task = $null
    [System.IO.File]::WriteAllText($link, 'foreign shortcut')
    $shortcut.TargetPath = Join-Path $root 'other.exe'
    $shortcut.Arguments = 'other'
    Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if (-not (Test-Path -LiteralPath $link -PathType Leaf)) { throw 'Service task install removed a foreign shortcut.' }

    $shortcutRemoveConflict = $false
    try {
        Invoke-TeamLogonInstall -AgentLinkExe $fullExe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser -Remove
    } catch { $shortcutRemoveConflict = $true }
    if (-not $shortcutRemoveConflict -or -not (Test-Path -LiteralPath $link -PathType Leaf)) { throw 'Service remove deleted a foreign startup shortcut.' }
} finally {
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Output 'Install-TeamLogon mock tests passed.'
