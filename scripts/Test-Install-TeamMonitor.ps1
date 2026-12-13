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
