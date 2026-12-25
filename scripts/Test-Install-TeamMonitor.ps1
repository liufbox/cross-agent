$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'Install-TeamMonitor.ps1')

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

function New-MockTaskState {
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
    $launch = Get-TeamMonitorLaunch -AgentLinkExe ([System.IO.Path]::GetFullPath($exe))
    Invoke-TeamMonitorShortcut -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell
    $link = Join-Path $startup 'AgentLink Team Monitor.lnk'
    if (-not (Test-Path -LiteralPath $link -PathType Leaf)) { throw 'Install did not create the mock shortcut.' }
    if ($shortcut.TargetPath -ne $launch.Target -or $shortcut.Arguments -ne $launch.Arguments -or $shortcut.WindowStyle -ne 7) { throw 'Install did not set the hidden PowerShell launcher.' }

    Invoke-TeamMonitorShortcut -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell
    if ($shortcut.SaveCount -ne 1) { throw 'Repeated install rewrote the exact matching shortcut.' }

    Invoke-TeamMonitorShortcut -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -Remove
    if (Test-Path -LiteralPath $link) { throw 'Disable did not remove its exact matching shortcut.' }

    [System.IO.File]::WriteAllText($link, 'foreign shortcut')
    $shortcut.TargetPath = Join-Path $root 'other-agentlink.exe'
    $removed = $false
    try {
        Invoke-TeamMonitorShortcut -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -Remove
        $removed = $true
    } catch { }
    if ($removed -or -not (Test-Path -LiteralPath $link)) { throw 'Disable removed a foreign shortcut.' }

    $overwrote = $false
    try {
        Invoke-TeamMonitorShortcut -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell
        $overwrote = $true
    } catch { }
    if ($overwrote) { throw 'Install overwrote a foreign shortcut.' }

    # --- Scheduled task priority, legacy cleanup, idempotency, conflict guard, fallback, dual remove ---
    $mockUser = @{ Name = 'TESTHOST\tester'; Sid = 'S-1-5-21-1-2-3-1001' }
    $taskStore = @{
        Task = $null
        RegisterCount = 0
        UnregisterCount = 0
        LastDelay = ''
        LastWorkingDir = ''
    }
    $buildTask = (Get-Item function:New-MockTaskState).ScriptBlock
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

    # Seed matching legacy shortcut and install via scheduled task; legacy shortcut should be removed.
    $shortcut.Path = $link
    $shortcut.TargetPath = $launch.Target
    $shortcut.Arguments = $launch.Arguments
    $shortcut.WorkingDirectory = Split-Path -Parent $exe
    $shortcut.WindowStyle = 7
    $shortcut.Description = $script:teamMonitorDescription
    $shortcut.Save()
    Invoke-TeamMonitorInstall -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if ($taskStore.RegisterCount -ne 1) { throw 'Monitor install did not register the scheduled task.' }
    if ($taskStore.LastDelay -ne 'PT20S') { throw "Expected monitor delay PT20S, got '$($taskStore.LastDelay)'." }
    if ($taskStore.LastWorkingDir -ne (Split-Path -Parent $exe)) { throw 'Monitor task working directory mismatch.' }
    if (Test-Path -LiteralPath $link) { throw 'Monitor install did not clean up matching legacy startup shortcut.' }

    # Repeated install is idempotent.
    Invoke-TeamMonitorInstall -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if ($taskStore.RegisterCount -ne 1) { throw 'Repeated monitor install re-registered an exact matching task.' }

    # Legacy matching settings update (e.g., wrong delay or Priority = 7) triggers re-register.
    $taskStore.Task.Triggers[0].Delay = 'PT0S'
    Invoke-TeamMonitorInstall -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if ($taskStore.RegisterCount -ne 2 -or $taskStore.Task.Triggers[0].Delay -ne 'PT20S') { throw 'Outdated monitor task was not updated to PT20S.' }
    $taskStore.Task.Settings.Priority = 7
    Invoke-TeamMonitorInstall -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if ($taskStore.RegisterCount -ne 3 -or [int]$taskStore.Task.Settings.Priority -ne 4) { throw 'Outdated monitor task Priority 7 was not updated to 4.' }

    # Foreign task with same name is protected against overwrite and removal.
    $foreignTask = New-MockTaskState -Execute 'C:\Windows\System32\notepad.exe' -Arguments '' -WorkingDirectory 'C:\Windows\System32' -Delay 'PT20S' -UserName $mockUser.Name -UserSid $mockUser.Sid
    $taskStore.Task = $foreignTask
    $taskConflict = $false
    try {
        Invoke-TeamMonitorInstall -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    } catch { $taskConflict = $true }
    if (-not $taskConflict -or $taskStore.RegisterCount -ne 3) { throw 'Monitor install overwrote a foreign scheduled task.' }

    $removeConflict = $false
    try {
        Invoke-TeamMonitorInstall -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser -Remove
    } catch { $removeConflict = $true }
    if (-not $removeConflict -or $taskStore.UnregisterCount -ne 0) { throw 'Monitor remove unregistered a foreign scheduled task.' }

    # Permission error falls back to Startup shortcut cleanly.
    $taskStore.Task = $null
    $deniedProvider = [pscustomobject]@{
        Get = { param([string]$Name) return $null }
        Register = { param($a,$b,$c,$d,$e,$f) throw 'Access is denied.' }
        Unregister = { param([string]$Name) }
    }
    $shortcut.SaveCount = 0
    Invoke-TeamMonitorInstall -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -TaskProvider $deniedProvider -CurrentUser $mockUser
    if (-not (Test-Path -LiteralPath $link -PathType Leaf) -or $shortcut.SaveCount -ne 1) { throw 'Monitor install did not fall back to Startup shortcut when task registration failed.' }

    # Dual remove cleans both matching task and matching shortcut.
    $taskStore.Task = New-MockTaskState -Execute $launch.Target -Arguments $launch.Arguments -WorkingDirectory (Split-Path -Parent $exe) -Delay 'PT20S' -UserName $mockUser.Name -UserSid $mockUser.Sid
    Invoke-TeamMonitorInstall -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser -Remove
    if ($taskStore.UnregisterCount -ne 1 -or $null -ne $taskStore.Task) { throw 'Monitor remove did not unregister matching scheduled task.' }
    if (Test-Path -LiteralPath $link) { throw 'Monitor remove did not delete matching startup shortcut.' }

    # Foreign startup shortcut is preserved with warning when task install succeeds.
    $taskStore.Task = $null
    [System.IO.File]::WriteAllText($link, 'foreign shortcut')
    $shortcut.TargetPath = Join-Path $root 'other-agentlink.exe'
    $shortcut.Arguments = 'something-else'
    Invoke-TeamMonitorInstall -AgentLinkExe $exe -StartupDirectory $startup -Shell $shell -TaskProvider $provider -CurrentUser $mockUser
    if (-not (Test-Path -LiteralPath $link -PathType Leaf)) { throw 'Monitor task install removed a foreign startup shortcut.' }

    if ($IsWindows -and (Get-Command New-Object -ErrorAction SilentlyContinue)) {
        $actualPath = Join-Path $startup 'AgentLink Team Monitor actual.lnk'
        $wsh = New-Object -ComObject WScript.Shell
        try {
            $actual = $wsh.CreateShortcut($actualPath)
            $actual.TargetPath = $launch.Target
            $actual.Arguments = $launch.Arguments
            $actual.WorkingDirectory = Split-Path -Parent $exe
            $actual.WindowStyle = 7
            $actual.Description = $script:teamMonitorDescription
            $actual.Save()
            $readback = $wsh.CreateShortcut($actualPath)
            if ([int]$readback.WindowStyle -ne 7 -or -not (Test-TeamMonitorShortcut -Shortcut $readback -AgentLinkExe $exe -PowerShellExe $launch.Target -LaunchArguments $launch.Arguments)) {
                throw 'Real temporary WScript shortcut did not preserve the hidden launch configuration.'
            }
        } finally {
            [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($wsh)
            Remove-Item -LiteralPath $actualPath -Force -ErrorAction SilentlyContinue
        }
    }
} finally {
    Remove-Item -LiteralPath $root -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Output 'Install-TeamMonitor mock tests passed.'
