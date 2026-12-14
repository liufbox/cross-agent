param(
    [string]$Exe = '',
    [switch]$Disable
)

$ErrorActionPreference = 'Stop'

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

if (-not $env:APPDATA) { throw 'APPDATA is unavailable; cannot locate the current-user startup folder.' }
$defaultHome = [System.IO.Path]::GetFullPath((Join-Path $env:APPDATA 'AgentLink\team'))
if ($env:AGENTLINK_HOME) {
    if (-not [System.IO.Path]::IsPathRooted($env:AGENTLINK_HOME)) { throw 'AGENTLINK_HOME must be absolute.' }
    $configuredHome = [System.IO.Path]::GetFullPath($env:AGENTLINK_HOME)
    if (-not [string]::Equals($configuredHome.TrimEnd('\'), $defaultHome.TrimEnd('\'), [StringComparison]::OrdinalIgnoreCase)) {
        throw 'A custom AGENTLINK_HOME needs a dedicated launcher; refusing to create a shortcut that would start the wrong service home.'
    }
}

$repoRoot = Split-Path -Parent $PSScriptRoot
if ($Exe -eq '') { $Exe = Join-Path $repoRoot 'bin\team\agentlink.exe' }
$agentLinkExe = [System.IO.Path]::GetFullPath($Exe)
if (-not $Disable -and -not (Test-Path -LiteralPath $agentLinkExe -PathType Leaf)) { throw "AgentLink executable not found: $agentLinkExe" }
$startup = [Environment]::GetFolderPath([Environment+SpecialFolder]::Startup)
if (-not $startup) { throw 'Could not locate the current-user Startup folder.' }
$shortcutPath = Join-Path $startup 'AgentLink Team Service.lnk'
$launch = Get-TeamServiceLaunch -AgentLinkExe $agentLinkExe

$shell = New-Object -ComObject WScript.Shell
try {
    if ($Disable) {
        if (-not (Test-Path -LiteralPath $shortcutPath -PathType Leaf)) { return }
        $shortcut = $shell.CreateShortcut($shortcutPath)
        $target = [string]$shortcut.TargetPath
        $arguments = ([string]$shortcut.Arguments).Trim()
        $targetPath = [System.IO.Path]::GetFullPath($target)
        $isLegacy = [string]::Equals($targetPath, $agentLinkExe, [StringComparison]::OrdinalIgnoreCase) -and $arguments -eq 'team serve'
        $isCurrent = [string]::Equals($targetPath, $launch.Target, [StringComparison]::OrdinalIgnoreCase) -and $arguments -eq $launch.Arguments
        if (-not $isLegacy -and -not $isCurrent) {
            throw 'The startup shortcut name is occupied by a different target; refusing to remove it.'
        }
        Remove-Item -LiteralPath $shortcutPath
        return
    }

    if (Test-Path -LiteralPath $shortcutPath) {
        $shortcut = $shell.CreateShortcut($shortcutPath)
        $targetPath = [System.IO.Path]::GetFullPath([string]$shortcut.TargetPath)
        $arguments = ([string]$shortcut.Arguments).Trim()
        $isLegacy = [string]::Equals($targetPath, $agentLinkExe, [StringComparison]::OrdinalIgnoreCase) -and $arguments -eq 'team serve'
        $isCurrent = [string]::Equals($targetPath, $launch.Target, [StringComparison]::OrdinalIgnoreCase) -and $arguments -eq $launch.Arguments
        if (-not $isLegacy -and -not $isCurrent) { throw 'The AgentLink startup shortcut already exists; refusing to overwrite it.' }
        if ($isCurrent -and [int]$shortcut.WindowStyle -eq 7) { return }
    } else {
        $shortcut = $shell.CreateShortcut($shortcutPath)
    }
    $shortcut.TargetPath = $launch.Target
    $shortcut.Arguments = $launch.Arguments
    $shortcut.WorkingDirectory = Split-Path -Parent $agentLinkExe
    $shortcut.WindowStyle = 7
    $shortcut.Description = 'Start the current-user AgentLink team service'
    $shortcut.Save()
} finally {
    if ($null -ne $shell) { [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($shell) }
}
