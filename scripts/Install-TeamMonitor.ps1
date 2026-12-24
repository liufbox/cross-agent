param(
    [string]$Exe = '',
    [switch]$Disable
)

$ErrorActionPreference = 'Stop'

$script:teamMonitorShortcutName = 'AgentLink Team Monitor.lnk'
$script:teamMonitorTaskName = 'AgentLink Team Monitor'
$script:teamMonitorDescription = 'Start the current-user AgentLink team monitor'
$script:teamMonitorLogonDelay = 'PT20S'
$script:teamMonitorTaskPriority = 4

function Get-TeamMonitorLaunch {
    param([Parameter(Mandatory)][string]$AgentLinkExe)
    $powershell = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
    $escapedExe = $AgentLinkExe.Replace("'", "''")
    $command = "Start-Process -WindowStyle Hidden -FilePath '$escapedExe' -ArgumentList 'team','watch'"
    $arguments = '-NoProfile -NonInteractive -WindowStyle Hidden -Command "' + $command + '"'
    return @{ Target = [System.IO.Path]::GetFullPath($powershell); Arguments = $arguments }
}

function Test-TeamMonitorShortcut {
    param(
        [Parameter(Mandatory)]$Shortcut,
        [Parameter(Mandatory)][string]$AgentLinkExe,
        [Parameter(Mandatory)][string]$PowerShellExe,
        [Parameter(Mandatory)][string]$LaunchArguments
    )

    try {
        $target = [System.IO.Path]::GetFullPath([string]$Shortcut.TargetPath)
        $working = [System.IO.Path]::GetFullPath([string]$Shortcut.WorkingDirectory)
    } catch {
        return $false
    }
    $expectedWorking = Split-Path -Parent $AgentLinkExe
    return [System.StringComparer]::OrdinalIgnoreCase.Equals($target, $PowerShellExe) -and
        ([string]$Shortcut.Arguments).Trim() -eq $LaunchArguments -and
        [System.StringComparer]::OrdinalIgnoreCase.Equals($working, $expectedWorking) -and
        [int]$Shortcut.WindowStyle -eq 7 -and
        [string]$Shortcut.Description -eq $script:teamMonitorDescription
}

function Get-TeamMonitorCurrentUserInfo {
    $identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
    return @{
        Name = [string]$identity.Name
        Sid = [string]$identity.User.Value
    }
}

function Test-TeamMonitorUserMatches {
    param(
        [string]$Candidate,
        [Parameter(Mandatory)]$CurrentUser
    )
    if ([string]::IsNullOrWhiteSpace($Candidate)) { return $false }
    $value = $Candidate.Trim()
    if ([string]::Equals($value, [string]$CurrentUser.Name, [StringComparison]::OrdinalIgnoreCase) -or
        [string]::Equals($value, [string]$CurrentUser.Sid, [StringComparison]::OrdinalIgnoreCase)) {
        return $true
    }
    try {
        $resolvedSid = (New-Object System.Security.Principal.NTAccount($value)).Translate([System.Security.Principal.SecurityIdentifier]).Value
        return [string]::Equals($resolvedSid, [string]$CurrentUser.Sid, [StringComparison]::OrdinalIgnoreCase)
    } catch {
        return $false
    }
}

function Test-TeamMonitorScheduledTask {
    param(
        [Parameter(Mandatory)]$Task,
        [Parameter(Mandatory)][string]$AgentLinkExe,
        [Parameter(Mandatory)][string]$PowerShellExe,
        [Parameter(Mandatory)][string]$LaunchArguments
    )

    $actions = @($Task.Actions)
    if ($actions.Count -ne 1) { return $false }
    $action = $actions[0]
    $executeRaw = [string]$action.Execute
    if ([string]::IsNullOrWhiteSpace($executeRaw)) { return $false }
    try {
        $execute = [System.IO.Path]::GetFullPath($executeRaw)
    } catch {
        return $false
    }
    $expectedWorking = Split-Path -Parent ([System.IO.Path]::GetFullPath($AgentLinkExe))
    $workingOk = $true
    if (-not [string]::IsNullOrWhiteSpace([string]$action.WorkingDirectory)) {
        try {
            $working = [System.IO.Path]::GetFullPath([string]$action.WorkingDirectory)
            $workingOk = [string]::Equals($working.TrimEnd('\','/'), $expectedWorking.TrimEnd('\','/'), [StringComparison]::OrdinalIgnoreCase)
        } catch {
            $workingOk = $false
        }
    }
    return [System.StringComparer]::OrdinalIgnoreCase.Equals($execute, $PowerShellExe) -and
        ([string]$action.Arguments).Trim() -eq $LaunchArguments -and
        $workingOk
}

function Test-TeamMonitorScheduledTaskExact {
    param(
        [Parameter(Mandatory)]$Task,
        [Parameter(Mandatory)][string]$AgentLinkExe,
        [Parameter(Mandatory)][string]$PowerShellExe,
        [Parameter(Mandatory)][string]$LaunchArguments,
        [Parameter(Mandatory)][string]$Delay,
        [Parameter(Mandatory)]$CurrentUser
    )

    $actions = @($Task.Actions)
    if ($actions.Count -ne 1) { return $false }
    $action = $actions[0]
    try {
        $execute = [System.IO.Path]::GetFullPath([string]$action.Execute)
        $working = [System.IO.Path]::GetFullPath([string]$action.WorkingDirectory)
    } catch {
        return $false
    }
    $expectedWorking = Split-Path -Parent ([System.IO.Path]::GetFullPath($AgentLinkExe))
    if (-not [System.StringComparer]::OrdinalIgnoreCase.Equals($execute, $PowerShellExe)) { return $false }
    if (([string]$action.Arguments).Trim() -ne $LaunchArguments) { return $false }
    if (-not [string]::Equals($working.TrimEnd('\','/'), $expectedWorking.TrimEnd('\','/'), [StringComparison]::OrdinalIgnoreCase)) { return $false }

    $triggers = @($Task.Triggers)
    if ($triggers.Count -ne 1) { return $false }
    $trigger = $triggers[0]
    $triggerClass = if ($trigger.CimClass) { [string]$trigger.CimClass.CimClassName } else { [string]$trigger.Kind }
    if ($triggerClass -and $triggerClass -notin @('MSFT_TaskLogonTrigger', 'Logon')) { return $false }
    if ([string]$trigger.Delay -ne $Delay) { return $false }
    if (-not (Test-TeamMonitorUserMatches -Candidate ([string]$trigger.UserId) -CurrentUser $CurrentUser)) { return $false }

    $principal = $Task.Principal
    if ($null -eq $principal) { return $false }
    if (-not (Test-TeamMonitorUserMatches -Candidate ([string]$principal.UserId) -CurrentUser $CurrentUser)) { return $false }
    if ([string]$principal.LogonType -notin @('Interactive', 'InteractiveToken')) { return $false }
    if ([string]$principal.RunLevel -notin @('Limited', 'LeastPrivilege')) { return $false }

    $settings = $Task.Settings
    if ($null -eq $settings) { return $false }
    if ([string]$settings.ExecutionTimeLimit -ne 'PT0S') { return $false }
    if ([bool]$settings.DisallowStartIfOnBatteries) { return $false }
    if ([bool]$settings.StopIfGoingOnBatteries) { return $false }
    if ([bool]$settings.AllowHardTerminate) { return $false }
    if (-not [bool]$settings.StartWhenAvailable) { return $false }
    if ([string]$settings.MultipleInstances -ne 'IgnoreNew') { return $false }
    if ([int]$settings.Priority -ne $script:teamMonitorTaskPriority) { return $false }
    if ($null -ne $settings.IdleSettings -and [bool]$settings.IdleSettings.StopOnIdleEnd) { return $false }

    return $true
}

function New-TeamMonitorTaskProvider {
    return [pscustomobject]@{
        Get = {
            param([string]$TaskName)
            Get-ScheduledTask -TaskPath '\' -TaskName $TaskName -ErrorAction SilentlyContinue
        }
        Register = {
            param([string]$TaskName, [string]$Description, [string]$Execute, [string]$Arguments, [string]$WorkingDirectory, [string]$Delay)
            $currentUser = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
            $action = New-ScheduledTaskAction -Execute $Execute -Argument $Arguments -WorkingDirectory $WorkingDirectory
            $trigger = New-ScheduledTaskTrigger -AtLogOn -User $currentUser
            if ($Delay) { $trigger.Delay = $Delay }
            $principal = New-ScheduledTaskPrincipal -UserId $currentUser -LogonType Interactive -RunLevel Limited
            $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit ([TimeSpan]::Zero) -StartWhenAvailable -MultipleInstances IgnoreNew
            $settings.AllowHardTerminate = $false
            $settings.IdleSettings.StopOnIdleEnd = $false
            $settings.Priority = $script:teamMonitorTaskPriority
            Register-ScheduledTask -TaskName $TaskName -TaskPath '\' -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Description $Description -Force | Out-Null
        }
        Unregister = {
            param([string]$TaskName)
            Unregister-ScheduledTask -TaskName $TaskName -TaskPath '\' -Confirm:$false
        }
    }
}

function Invoke-TeamMonitorShortcut {
    param(
        [Parameter(Mandatory)][string]$AgentLinkExe,
        [Parameter(Mandatory)][string]$StartupDirectory,
        [Parameter(Mandatory)]$Shell,
        [switch]$Remove
    )

    $shortcutPath = Join-Path $StartupDirectory $script:teamMonitorShortcutName
    $launch = Get-TeamMonitorLaunch -AgentLinkExe $AgentLinkExe
    if ($Remove) {
        if (-not (Test-Path -LiteralPath $shortcutPath -PathType Leaf)) { return }
        $shortcut = $Shell.CreateShortcut($shortcutPath)
        if (-not (Test-TeamMonitorShortcut -Shortcut $shortcut -AgentLinkExe $AgentLinkExe -PowerShellExe $launch.Target -LaunchArguments $launch.Arguments)) {
            throw 'The monitor startup shortcut is occupied by a different target; refusing to remove it.'
        }
        Remove-Item -LiteralPath $shortcutPath
        return
    }

    if (Test-Path -LiteralPath $shortcutPath -PathType Leaf) {
        $existing = $Shell.CreateShortcut($shortcutPath)
        if (Test-TeamMonitorShortcut -Shortcut $existing -AgentLinkExe $AgentLinkExe -PowerShellExe $launch.Target -LaunchArguments $launch.Arguments) { return }
        throw 'The monitor startup shortcut name is occupied by a different target; refusing to overwrite it.'
    }

    $shortcut = $Shell.CreateShortcut($shortcutPath)
    $shortcut.TargetPath = $launch.Target
    $shortcut.Arguments = $launch.Arguments
    $shortcut.WorkingDirectory = Split-Path -Parent $AgentLinkExe
    $shortcut.WindowStyle = 7
    $shortcut.Description = $script:teamMonitorDescription
    $shortcut.Save()
}

function Invoke-TeamMonitorInstall {
    param(
        [Parameter(Mandatory)][string]$AgentLinkExe,
        [Parameter(Mandatory)][string]$StartupDirectory,
        [Parameter(Mandatory)]$Shell,
        $TaskProvider = $null,
        $CurrentUser = $null,
        [switch]$Remove
    )

    $fullExe = [System.IO.Path]::GetFullPath($AgentLinkExe)
    $workingDir = Split-Path -Parent $fullExe
    $launch = Get-TeamMonitorLaunch -AgentLinkExe $fullExe
    if ($null -eq $CurrentUser) { $CurrentUser = Get-TeamMonitorCurrentUserInfo }
    if ($null -eq $TaskProvider) { $TaskProvider = New-TeamMonitorTaskProvider }

    if ($Remove) {
        $removedTask = $false
        $removedShortcut = $false
        $taskError = $null
        try {
            $existingTask = & $TaskProvider.Get $script:teamMonitorTaskName
            if ($null -ne $existingTask) {
                if (-not (Test-TeamMonitorScheduledTask -Task $existingTask -AgentLinkExe $fullExe -PowerShellExe $launch.Target -LaunchArguments $launch.Arguments)) {
                    throw 'The monitor scheduled task name is occupied by a different target; refusing to remove it.'
                }
                & $TaskProvider.Unregister $script:teamMonitorTaskName
                $removedTask = $true
            }
        } catch {
            if ($_.Exception.Message -like '*occupied by a different target*') { throw }
            $taskError = $_.Exception.Message
        }
        $shortcutPath = Join-Path $StartupDirectory $script:teamMonitorShortcutName
        $hadShortcut = Test-Path -LiteralPath $shortcutPath -PathType Leaf
        Invoke-TeamMonitorShortcut -AgentLinkExe $fullExe -StartupDirectory $StartupDirectory -Shell $Shell -Remove
        if ($hadShortcut -and -not (Test-Path -LiteralPath $shortcutPath -PathType Leaf)) { $removedShortcut = $true }
        if ($taskError) { Write-Warning "未能查询或移除监控计划任务：$taskError" }
        if ($removedTask -or $removedShortcut) {
            Write-Host '已移除 AgentLink 监控登录自启项。' -ForegroundColor Green
        } else {
            Write-Host '未发现本工具安装的 AgentLink 监控登录自启项。'
        }
        return
    }

    $taskReady = $false
    $taskChanged = $false
    try {
        $existingTask = & $TaskProvider.Get $script:teamMonitorTaskName
        if ($null -ne $existingTask) {
            if (-not (Test-TeamMonitorScheduledTask -Task $existingTask -AgentLinkExe $fullExe -PowerShellExe $launch.Target -LaunchArguments $launch.Arguments)) {
                throw 'The monitor scheduled task name is occupied by a different target; refusing to overwrite it.'
            }
            if (Test-TeamMonitorScheduledTaskExact -Task $existingTask -AgentLinkExe $fullExe -PowerShellExe $launch.Target -LaunchArguments $launch.Arguments -Delay $script:teamMonitorLogonDelay -CurrentUser $CurrentUser) {
                $taskReady = $true
            } else {
                & $TaskProvider.Register $script:teamMonitorTaskName $script:teamMonitorDescription $launch.Target $launch.Arguments $workingDir $script:teamMonitorLogonDelay
                $taskReady = $true
                $taskChanged = $true
            }
        } else {
            & $TaskProvider.Register $script:teamMonitorTaskName $script:teamMonitorDescription $launch.Target $launch.Arguments $workingDir $script:teamMonitorLogonDelay
            $taskReady = $true
            $taskChanged = $true
        }
    } catch {
        if ($_.Exception.Message -like '*occupied by a different target*') { throw }
        Write-Warning "当前环境无法注册监控登录计划任务（$($_.Exception.Message)），已自动回退到启动文件夹快捷方式。"
    }

    if ($taskReady) {
        $shortcutPath = Join-Path $StartupDirectory $script:teamMonitorShortcutName
        $cleanedLegacy = $false
        if (Test-Path -LiteralPath $shortcutPath -PathType Leaf) {
            $shortcut = $Shell.CreateShortcut($shortcutPath)
            if (Test-TeamMonitorShortcut -Shortcut $shortcut -AgentLinkExe $fullExe -PowerShellExe $launch.Target -LaunchArguments $launch.Arguments) {
                Remove-Item -LiteralPath $shortcutPath
                $cleanedLegacy = $true
            } else {
                Write-Warning "启动文件夹存在非本工具的同名监控快捷方式，已保留：$shortcutPath"
            }
        }
        if ($cleanedLegacy) {
            Write-Host '已启用登录计划任务启动 AgentLink 监控（登录后约 20 秒），并已清理旧版启动文件夹快捷方式。' -ForegroundColor Green
        } elseif ($taskChanged) {
            Write-Host '已启用登录计划任务启动 AgentLink 监控（登录后约 20 秒）。' -ForegroundColor Green
        } else {
            Write-Host 'AgentLink 监控登录计划任务已就绪（登录后约 20 秒）。' -ForegroundColor Green
        }
        return
    }

    Invoke-TeamMonitorShortcut -AgentLinkExe $fullExe -StartupDirectory $StartupDirectory -Shell $Shell
    Write-Host '已回退为启动文件夹快捷方式启动 AgentLink 监控。' -ForegroundColor Yellow
}

function Invoke-TeamMonitorInstallScript {
    param(
        [string]$Executable,
        [switch]$Remove
    )

    if (-not $env:APPDATA) { throw 'APPDATA is unavailable; cannot validate the current-user AgentLink home.' }
    $defaultHome = [System.IO.Path]::GetFullPath((Join-Path $env:APPDATA 'AgentLink\team'))
    if ($env:AGENTLINK_HOME) {
        if (-not [System.IO.Path]::IsPathRooted($env:AGENTLINK_HOME)) { throw 'AGENTLINK_HOME must be absolute.' }
        $configuredHome = [System.IO.Path]::GetFullPath($env:AGENTLINK_HOME)
        $trimChars = [char[]]@('\', '/')
        if (-not [string]::Equals($configuredHome.TrimEnd($trimChars), $defaultHome.TrimEnd($trimChars), [StringComparison]::OrdinalIgnoreCase)) {
            throw 'A custom AGENTLINK_HOME needs a dedicated monitor launcher; refusing to start the wrong project home.'
        }
    }

    $repoRoot = Split-Path -Parent $PSScriptRoot
    if (-not $Executable) { $Executable = Join-Path $repoRoot 'bin\team\agentlink.exe' }
    $agentLinkExe = [System.IO.Path]::GetFullPath($Executable)
    if (-not $Remove -and -not (Test-Path -LiteralPath $agentLinkExe -PathType Leaf)) {
        throw "AgentLink executable not found: $agentLinkExe"
    }

    $startup = [Environment]::GetFolderPath([Environment+SpecialFolder]::Startup)
    if (-not $startup) { throw 'Could not locate the current-user Startup folder.' }
    $shell = New-Object -ComObject WScript.Shell
    try {
        Invoke-TeamMonitorInstall -AgentLinkExe $agentLinkExe -StartupDirectory $startup -Shell $shell -Remove:$Remove
    } finally {
        if ($null -ne $shell) { [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($shell) }
    }
}

if ($MyInvocation.InvocationName -ne '.') {
    Invoke-TeamMonitorInstallScript -Executable $Exe -Remove:$Disable
}
