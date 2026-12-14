$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'Install-TeamStartMenu.ps1')

$base = Join-Path ([System.IO.Path]::GetTempPath()) ("AgentLink 开始菜单 '测试' " + [guid]::NewGuid().ToString('N'))
$root = Join-Path $base '安装 根'
$programs = Join-Path $base 'Programs 模拟'
[void](New-Item -ItemType Directory -Path $root -Force)
[void](New-Item -ItemType Directory -Path $programs -Force)
$store = @{}
$shell = [pscustomobject]@{ Store = $store }
$shell | Add-Member ScriptMethod CreateShortcut {
    param([string]$Path)
    if (-not $this.Store.ContainsKey($Path)) {
        $link = [pscustomobject]@{ Path = $Path; TargetPath = ''; Arguments = ''; WorkingDirectory = ''; IconLocation = ''; SaveCount = 0 }
        $link | Add-Member ScriptMethod Save {
            $this.SaveCount++
            [System.IO.File]::WriteAllText($this.Path, 'mock shortcut')
        }
        $this.Store[$Path] = $link
    }
    return $this.Store[$Path]
}

try {
    foreach ($sample in @(
        @{ Name = '固定到「开始」(&P)'; Expected = 'Offer' },
        @{ Name = '从「开始」菜单取消固定(&N)'; Expected = 'Pinned' },
        @{ Name = 'Pin to Start'; Expected = 'Offer' },
        @{ Name = 'Unpin from Start'; Expected = 'Pinned' },
        @{ Name = '固定到任务栏'; Expected = 'Other' }
    )) {
        if ((Get-TeamPinAction $sample) -ne $sample.Expected) { throw "Unexpected pin action for $($sample.Name)" }
    }
    $specs = Get-TeamStartMenuSpecs -InstallRoot $root
    if ($specs.Count -ne 2) { throw 'Expected two start menu shortcut specs.' }
    $cmdSpec = $specs | Where-Object Name -eq 'AgentLink.lnk'
    $dashboardSpec = $specs | Where-Object Name -eq 'AgentLink 项目看板.lnk'
    if ($cmdSpec.Arguments -ne ('/d /c ""' + (Join-Path $root 'Start-AgentLink.cmd') + '""')) { throw 'The cmd launcher arguments are malformed.' }
    if (-not $dashboardSpec.Arguments.Contains("''测试''")) { throw 'The dashboard executable path did not escape its apostrophe.' }

    Invoke-TeamStartMenuLinks -InstallRoot $root -ProgramsDirectory $programs -Shell $shell
    foreach ($spec in $specs) {
        $path = Join-Path $programs $spec.Name
        if (-not (Test-Path -LiteralPath $path -PathType Leaf)) { throw "Install did not create $($spec.Name)." }
        $link = $store[$path]
        if (-not (Test-TeamStartMenuLinkExact -Shortcut $link -Spec $spec)) { throw "Install did not configure $($spec.Name) correctly." }
        if ($link.IconLocation -ne ((Join-Path $env:SystemRoot 'System32\shell32.dll') + ',15')) { throw 'Icon location was not set.' }
    }

    Invoke-TeamStartMenuLinks -InstallRoot $root -ProgramsDirectory $programs -Shell $shell
    foreach ($spec in $specs) {
        if ($store[(Join-Path $programs $spec.Name)].SaveCount -ne 1) { throw 'Repeated install rewrote an already exact shortcut.' }
    }

    $firstPath = Join-Path $programs 'AgentLink.lnk'
    $first = $store[$firstPath]
    $first.IconLocation = 'old icon'
    Invoke-TeamStartMenuLinks -InstallRoot $root -ProgramsDirectory $programs -Shell $shell
    if ($first.SaveCount -ne 2 -or -not (Test-TeamStartMenuLinkExact -Shortcut $first -Spec $cmdSpec)) { throw 'Install did not update its matching shortcut.' }

    # A same-name shortcut with a different target is preserved and reported as a conflict.
    $dashboardPath = Join-Path $programs 'AgentLink 项目看板.lnk'
    $dashboard = $store[$dashboardPath]
    $dashboard.TargetPath = Join-Path $base 'foreign.exe'
    $conflict = $false
    try { Invoke-TeamStartMenuLinks -InstallRoot $root -ProgramsDirectory $programs -Shell $shell } catch { $conflict = $true }
    if (-not $conflict -or $dashboard.TargetPath -ne (Join-Path $base 'foreign.exe')) { throw 'Install did not protect a conflicting shortcut.' }

    # Disable removes only links matching this installation's exact target and arguments.
    Invoke-TeamStartMenuLinks -InstallRoot $root -ProgramsDirectory $programs -Shell $shell -Remove
    if (Test-Path -LiteralPath $firstPath) { throw 'Disable did not remove the matching link.' }
    if (-not (Test-Path -LiteralPath $dashboardPath)) { throw 'Disable removed a conflicting link.' }

    # A link from another installation is retained even when its display name matches.
    $otherRoot = Join-Path $base 'other install'
    $otherSpec = (Get-TeamStartMenuSpecs -InstallRoot $otherRoot | Where-Object Name -eq 'AgentLink.lnk')
    $foreign = $shell.CreateShortcut($firstPath)
    $foreign.TargetPath = $otherSpec.Target
    $foreign.Arguments = $otherSpec.Arguments
    $foreign.WorkingDirectory = $otherSpec.WorkingDirectory
    $foreign.IconLocation = $otherSpec.IconLocation
    $foreign.Save()
    Invoke-TeamStartMenuLinks -InstallRoot $root -ProgramsDirectory $programs -Shell $shell -Remove
    if (-not (Test-Path -LiteralPath $firstPath)) { throw 'Disable removed a link owned by another install root.' }
} finally {
    $resolvedBase = [IO.Path]::GetFullPath($base)
    $tempRoot = [IO.Path]::GetFullPath([IO.Path]::GetTempPath()).TrimEnd('\')
    if ([IO.Path]::GetDirectoryName($resolvedBase) -ne $tempRoot -or [IO.Path]::GetFileName($resolvedBase) -notlike 'AgentLink 开始菜单 *') { throw 'Unexpected test folder.' }
    Remove-Item -LiteralPath $resolvedBase -Recurse -Force
}

Write-Output 'Install-TeamStartMenu mock tests passed.'
