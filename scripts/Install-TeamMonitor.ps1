param(
    [string]$Exe = '',
    [switch]$Disable
)

$ErrorActionPreference = 'Stop'

$script:teamMonitorShortcutName = 'AgentLink Team Monitor.lnk'
$script:teamMonitorDescription = 'Start the current-user AgentLink team monitor'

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
        Invoke-TeamMonitorShortcut -AgentLinkExe $agentLinkExe -StartupDirectory $startup -Shell $shell -Remove:$Remove
    } finally {
        if ($null -ne $shell) { [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($shell) }
    }
}

if ($MyInvocation.InvocationName -ne '.') {
    Invoke-TeamMonitorInstallScript -Executable $Exe -Remove:$Disable
}
