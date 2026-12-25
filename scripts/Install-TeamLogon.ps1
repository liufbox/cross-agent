param(
    [string]$Exe = '',
    [switch]$Disable
)

$ErrorActionPreference = 'Stop'

$script:teamServiceShortcutName = 'AgentLink Team Service.lnk'
$script:teamServiceTaskName = 'AgentLink Team Service'
$script:teamServiceDescription = 'Start the current-user AgentLink team service'
$script:teamServiceLogonDelay = 'PT5S'
$script:teamServiceTaskPriority = 4

function Get-TeamServiceLaunch {
    param([Parameter(Mandatory)][string]$AgentLinkExe)
    $powershell = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
    $escapedExe = $AgentLinkExe.Replace("'", "''")
    $command = "Start-Process -WindowStyle Hidden -FilePath '$escapedExe' -ArgumentList 'team','serve','--existing'"
    return @{
        Target = [System.IO.Path]::GetFullPath($powershell)
        Arguments = '-NoProfile -NonInteractive -WindowStyle Hidden -Command "' + $command + '"'
    }
}

function Test-TeamServiceShortcut {
    param(
        [Parameter(Mandatory)]$Shortcut,
        [Parameter(Mandatory)][string]$AgentLinkExe,
        [Parameter(Mandatory)]$Launch
    )

    try {
        $targetPath = [System.IO.Path]::GetFullPath([string]$Shortcut.TargetPath)
    } catch {
        return $false
    }
    $arguments = ([string]$Shortcut.Arguments).Trim()
    $isLegacy = [string]::Equals($targetPath, [System.IO.Path]::GetFullPath($AgentLinkExe), [StringComparison]::OrdinalIgnoreCase) -and $arguments -eq 'team serve'
    $isCurrent = [string]::Equals($targetPath, [string]$Launch.Target, [StringComparison]::OrdinalIgnoreCase) -and $arguments -eq ([string]$Launch.Arguments)
    return ($isLegacy -or $isCurrent)
}

function Get-TeamServiceCurrentUserInfo {
    $identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
    return @{
        Name = [string]$identity.Name
        Sid = [string]$identity.User.Value
    }
}

function Test-TeamServiceUserMatches {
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

function Test-TeamServiceScheduledTask {
    param(
        [Parameter(Mandatory)]$Task,
        [Parameter(Mandatory)][string]$AgentLinkExe,
        [Parameter(Mandatory)]$Launch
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
    $arguments = ([string]$action.Arguments).Trim()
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
    $isLegacy = [string]::Equals($execute, [System.IO.Path]::GetFullPath($AgentLinkExe), [StringComparison]::OrdinalIgnoreCase) -and $arguments -eq 'team serve'
    $isCurrent = [string]::Equals($execute, [string]$Launch.Target, [StringComparison]::OrdinalIgnoreCase) -and $arguments -eq ([string]$Launch.Arguments)
    return ($isLegacy -or $isCurrent) -and $workingOk
}

function Test-TeamServiceScheduledTaskExact {
    param(
        [Parameter(Mandatory)]$Task,
        [Parameter(Mandatory)][string]$AgentLinkExe,
        [Parameter(Mandatory)]$Launch,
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
    if (-not [string]::Equals($execute, [string]$Launch.Target, [StringComparison]::OrdinalIgnoreCase)) { return $false }
    if (([string]$action.Arguments).Trim() -ne ([string]$Launch.Arguments)) { return $false }
    if (-not [string]::Equals($working.TrimEnd('\','/'), $expectedWorking.TrimEnd('\','/'), [StringComparison]::OrdinalIgnoreCase)) { return $false }

    $triggers = @($Task.Triggers)
    if ($triggers.Count -ne 1) { return $false }
    $trigger = $triggers[0]
    $triggerClass = if ($trigger.CimClass) { [string]$trigger.CimClass.CimClassName } else { [string]$trigger.Kind }
    if ($triggerClass -and $triggerClass -notin @('MSFT_TaskLogonTrigger', 'Logon')) { return $false }
    if ([string]$trigger.Delay -ne $Delay) { return $false }
    if (-not (Test-TeamServiceUserMatches -Candidate ([string]$trigger.UserId) -CurrentUser $CurrentUser)) { return $false }

    $principal = $Task.Principal
    if ($null -eq $principal) { return $false }
    if (-not (Test-TeamServiceUserMatches -Candidate ([string]$principal.UserId) -CurrentUser $CurrentUser)) { return $false }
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
    if ([int]$settings.Priority -ne $script:teamServiceTaskPriority) { return $false }
    if ($null -ne $settings.IdleSettings -and [bool]$settings.IdleSettings.StopOnIdleEnd) { return $false }

    return $true
}

function New-TeamServiceTaskProvider {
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
            $settings.Priority = $script:teamServiceTaskPriority
            Register-ScheduledTask -TaskName $TaskName -TaskPath '\' -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Description $Description -Force | Out-Null
        }
        Unregister = {
            param([string]$TaskName)
            Unregister-ScheduledTask -TaskName $TaskName -TaskPath '\' -Confirm:$false
        }
    }
}

function Invoke-TeamServiceShortcut {
    param(
        [Parameter(Mandatory)][string]$AgentLinkExe,
        [Parameter(Mandatory)][string]$StartupDirectory,
        [Parameter(Mandatory)]$Shell,
        [switch]$Remove
    )

    $shortcutPath = Join-Path $StartupDirectory $script:teamServiceShortcutName
    $launch = Get-TeamServiceLaunch -AgentLinkExe $AgentLinkExe
    if ($Remove) {
        if (-not (Test-Path -LiteralPath $shortcutPath -PathType Leaf)) { return $false }
        $shortcut = $Shell.CreateShortcut($shortcutPath)
        if (-not (Test-TeamServiceShortcut -Shortcut $shortcut -AgentLinkExe $AgentLinkExe -Launch $launch)) {
            throw 'The startup shortcut name is occupied by a different target; refusing to remove it.'
        }
        Remove-Item -LiteralPath $shortcutPath
        return $true
    }

    if (Test-Path -LiteralPath $shortcutPath -PathType Leaf) {
        $shortcut = $Shell.CreateShortcut($shortcutPath)
        $isMatch = Test-TeamServiceShortcut -Shortcut $shortcut -AgentLinkExe $AgentLinkExe -Launch $launch
        if (-not $isMatch) { throw 'The AgentLink startup shortcut already exists; refusing to overwrite it.' }
        $targetPath = [System.IO.Path]::GetFullPath([string]$shortcut.TargetPath)
        $isCurrent = [string]::Equals($targetPath, [string]$launch.Target, [StringComparison]::OrdinalIgnoreCase) -and ([string]$shortcut.Arguments).Trim() -eq ([string]$launch.Arguments)
        if ($isCurrent -and [int]$shortcut.WindowStyle -eq 7) { return $false }
    } else {
        $shortcut = $Shell.CreateShortcut($shortcutPath)
    }
    $shortcut.TargetPath = $launch.Target
    $shortcut.Arguments = $launch.Arguments
    $shortcut.WorkingDirectory = Split-Path -Parent $AgentLinkExe
    $shortcut.WindowStyle = 7
    $shortcut.Description = $script:teamServiceDescription
    $shortcut.Save()
    return $true
}

function Invoke-TeamLogonInstall {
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
    $launch = Get-TeamServiceLaunch -AgentLinkExe $fullExe
    if ($null -eq $CurrentUser) { $CurrentUser = Get-TeamServiceCurrentUserInfo }
    if ($null -eq $TaskProvider) { $TaskProvider = New-TeamServiceTaskProvider }

    if ($Remove) {
        $removedTask = $false
        $removedShortcut = $false
        $taskError = $null
        try {
            $existingTask = & $TaskProvider.Get $script:teamServiceTaskName
            if ($null -ne $existingTask) {
                if (-not (Test-TeamServiceScheduledTask -Task $existingTask -AgentLinkExe $fullExe -Launch $launch)) {
                    throw 'The AgentLink service scheduled task name is occupied by a different target; refusing to remove it.'
                }
                & $TaskProvider.Unregister $script:teamServiceTaskName
                $removedTask = $true
            }
        } catch {
            if ($_.Exception.Message -like '*occupied by a different target*') { throw }
            $taskError = $_.Exception.Message
        }
        $removedShortcut = Invoke-TeamServiceShortcut -AgentLinkExe $fullExe -StartupDirectory $StartupDirectory -Shell $Shell -Remove
        if ($taskError) { Write-Warning "未能查询或移除计划任务：$taskError" }
        if ($removedTask -or $removedShortcut) {
            Write-Host '已移除 AgentLink 服务登录自启项。' -ForegroundColor Green
        } else {
            Write-Host '未发现本工具安装的 AgentLink 服务登录自启项。'
        }
        return
    }

    $taskReady = $false
    $taskChanged = $false
    try {
        $existingTask = & $TaskProvider.Get $script:teamServiceTaskName
        if ($null -ne $existingTask) {
            if (-not (Test-TeamServiceScheduledTask -Task $existingTask -AgentLinkExe $fullExe -Launch $launch)) {
                throw 'The AgentLink service scheduled task name is occupied by a different target; refusing to overwrite it.'
            }
            if (Test-TeamServiceScheduledTaskExact -Task $existingTask -AgentLinkExe $fullExe -Launch $launch -Delay $script:teamServiceLogonDelay -CurrentUser $CurrentUser) {
                $taskReady = $true
            } else {
                & $TaskProvider.Register $script:teamServiceTaskName $script:teamServiceDescription $launch.Target $launch.Arguments $workingDir $script:teamServiceLogonDelay
                $taskReady = $true
                $taskChanged = $true
            }
        } else {
            & $TaskProvider.Register $script:teamServiceTaskName $script:teamServiceDescription $launch.Target $launch.Arguments $workingDir $script:teamServiceLogonDelay
            $taskReady = $true
            $taskChanged = $true
        }
    } catch {
        if ($_.Exception.Message -like '*occupied by a different target*') { throw }
        Write-Warning "当前环境无法注册登录计划任务（$($_.Exception.Message)），已自动回退到启动文件夹快捷方式。"
    }

    if ($taskReady) {
        $shortcutPath = Join-Path $StartupDirectory $script:teamServiceShortcutName
        $cleanedLegacy = $false
        if (Test-Path -LiteralPath $shortcutPath -PathType Leaf) {
            $shortcut = $Shell.CreateShortcut($shortcutPath)
            if (Test-TeamServiceShortcut -Shortcut $shortcut -AgentLinkExe $fullExe -Launch $launch) {
                Remove-Item -LiteralPath $shortcutPath
                $cleanedLegacy = $true
            } else {
                Write-Warning "启动文件夹存在非本工具的同名快捷方式，已保留：$shortcutPath"
            }
        }
        if ($cleanedLegacy) {
            Write-Host '已启用登录计划任务启动 AgentLink 服务（登录后约 5 秒），并已清理旧版启动文件夹快捷方式。' -ForegroundColor Green
        } elseif ($taskChanged) {
            Write-Host '已启用登录计划任务启动 AgentLink 服务（登录后约 5 秒）。' -ForegroundColor Green
        } else {
            Write-Host 'AgentLink 服务登录计划任务已就绪（登录后约 5 秒）。' -ForegroundColor Green
        }
        return
    }

    [void](Invoke-TeamServiceShortcut -AgentLinkExe $fullExe -StartupDirectory $StartupDirectory -Shell $Shell)
    Write-Host '已回退为启动文件夹快捷方式启动 AgentLink 服务。' -ForegroundColor Yellow
}

function Invoke-TeamLogonInstallScript {
    param(
        [string]$Executable,
        [switch]$Remove
    )

    if (-not $env:APPDATA) { throw 'APPDATA is unavailable; cannot locate the current-user startup folder.' }
    $defaultHome = [System.IO.Path]::GetFullPath((Join-Path $env:APPDATA 'AgentLink\team'))
    if ($env:AGENTLINK_HOME) {
        if (-not [System.IO.Path]::IsPathRooted($env:AGENTLINK_HOME)) { throw 'AGENTLINK_HOME must be absolute.' }
        $configuredHome = [System.IO.Path]::GetFullPath($env:AGENTLINK_HOME)
        if (-not [string]::Equals($configuredHome.TrimEnd('\','/'), $defaultHome.TrimEnd('\','/'), [StringComparison]::OrdinalIgnoreCase)) {
            throw 'A custom AGENTLINK_HOME needs a dedicated launcher; refusing to create a shortcut that would start the wrong service home.'
        }
    }

    $repoRoot = Split-Path -Parent $PSScriptRoot
    if (-not $Executable) { $Executable = Join-Path $repoRoot 'bin\team\agentlink.exe' }
    $agentLinkExe = [System.IO.Path]::GetFullPath($Executable)
    if (-not $Remove -and -not (Test-Path -LiteralPath $agentLinkExe -PathType Leaf)) { throw "AgentLink executable not found: $agentLinkExe" }
    $startup = [Environment]::GetFolderPath([Environment+SpecialFolder]::Startup)
    if (-not $startup) { throw 'Could not locate the current-user Startup folder.' }

    $shell = New-Object -ComObject WScript.Shell
    try {
        Invoke-TeamLogonInstall -AgentLinkExe $agentLinkExe -StartupDirectory $startup -Shell $shell -Remove:$Remove
    } finally {
        if ($null -ne $shell) { [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($shell) }
    }
}

if ($MyInvocation.InvocationName -ne '.') {
    Invoke-TeamLogonInstallScript -Executable $Exe -Remove:$Disable
}
