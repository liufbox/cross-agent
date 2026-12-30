$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'Install-AgentLink.ps1')
. (Join-Path $PSScriptRoot 'Install-TeamStartMenu.ps1')
. (Join-Path $PSScriptRoot 'Start-TeamClaude.ps1')

$base = Join-Path ([System.IO.Path]::GetTempPath()) ('AgentLink installer test-' + [guid]::NewGuid().ToString('N'))
$src = Join-Path $base 'src pkg'
$dst = Join-Path $base 'dst install'
$oldPath = $env:PATH
$oldAppData = $env:APPDATA
$oldUserProfile = $env:USERPROFILE

try {
    # 1. Path validation tests.
    $valid = Test-AgentLinkInstallPath -TargetPath $dst -SourceRoot $src
    if (-not [string]::Equals($valid, [System.IO.Path]::GetFullPath($dst), [System.StringComparison]::OrdinalIgnoreCase)) {
        throw "Unexpected normalized install path: $valid"
    }
    foreach ($bad in @('', 'relative\dir', '\\server\share\AgentLink', (Join-Path $src 'inside'))) {
        $threw = $false
        try { [void](Test-AgentLinkInstallPath -TargetPath $bad -SourceRoot $src) } catch { $threw = $true }
        if (-not $threw) { throw "Expected Test-AgentLinkInstallPath to reject: '$bad'" }
    }

    # 2. Environment check tests.
    $envCheck = Get-AgentLinkEnvironmentCheck
    if (-not $envCheck.IsX64) { throw 'Expected Windows x64 environment check to pass on this host.' }
    if (-not $envCheck.PowerShellReady -or $envCheck.PowerShellPath -notlike '*\System32\WindowsPowerShell\v1.0\powershell.exe') {
        throw "Expected absolute Windows PowerShell 5.1 path, got: $($envCheck.PowerShellPath)"
    }

    # 3. Package copy & exclusion tests.
    foreach ($sub in @('bin\team', 'scripts', 'docs', 'docs\images')) {
        [void][System.IO.Directory]::CreateDirectory((Join-Path $src $sub))
    }
    foreach ($rel in @(
        'bin\team\agentlink.exe',
        'Start-AgentLink.ps1',
        'Start-AgentLink.cmd',
        '一键安装.cmd',
        '安装到开始菜单.cmd',
        '使用手册.html',
        'registry-server.txt',
        'SHA256SUMS.txt',
        'scripts\Install-AgentLink.ps1',
        'scripts\Install-TeamStartMenu.ps1',
        'scripts\Start-TeamClaude.ps1',
        'scripts\Install-TeamLogon.ps1',
        'scripts\Install-TeamMonitor.ps1',
        'scripts\Test-ShouldNotCopy.ps1',
        'docs\team.md',
        'docs\images\01-dashboard-overview.png'
    )) {
        [System.IO.File]::WriteAllText((Join-Path $src $rel), "content:$rel")
    }
    $copyRes = Copy-AgentLinkPackage -SourceRoot $src -TargetRoot $dst
    if ($copyRes.InPlace) { throw 'Expected copy install, got in-place.' }
    foreach ($mustExist in @('bin\team\agentlink.exe', 'Start-AgentLink.ps1', 'Start-AgentLink.cmd', '一键安装.cmd', '安装到开始菜单.cmd', '使用手册.html', 'registry-server.txt', 'scripts\Install-AgentLink.ps1', 'scripts\Install-TeamStartMenu.ps1', 'docs\team.md', 'docs\images\01-dashboard-overview.png')) {
        if (-not (Test-Path -LiteralPath (Join-Path $dst $mustExist) -PathType Leaf)) {
            throw "Copy-AgentLinkPackage missed required file: $mustExist"
        }
    }
    if (Test-Path -LiteralPath (Join-Path $dst 'scripts\Test-ShouldNotCopy.ps1')) {
        throw 'Copy-AgentLinkPackage copied a test script.'
    }

    # 4. In-place install test.
    $inPlaceRes = Copy-AgentLinkPackage -SourceRoot $src -TargetRoot $src
    if (-not $inPlaceRes.InPlace) { throw 'Expected in-place install when source equals target.' }

    # 5. Locked exe rename fallback test.
    $dstExe = Join-Path $dst 'bin\team\agentlink.exe'
    $srcExe = Join-Path $src 'bin\team\agentlink.exe'
    [System.IO.File]::WriteAllText($srcExe, 'new-binary-content')
    $lock = [System.IO.File]::Open($dstExe, [System.IO.FileMode]::Open, [System.IO.FileAccess]::Read, ([System.IO.FileShare]::Read -bor [System.IO.FileShare]::Delete))
    try {
        [void](Copy-AgentLinkPackage -SourceRoot $src -TargetRoot $dst)
    } finally {
        $lock.Dispose()
    }
    if ([System.IO.File]::ReadAllText($dstExe) -ne 'new-binary-content') {
        throw 'Locked exe fallback did not place new binary.'
    }
    $backups = @(Get-ChildItem -LiteralPath (Join-Path $dst 'bin\team') -Filter 'agentlink.old-*.exe')
    if ($backups.Count -ne 1) {
        throw "Expected 1 backup exe after locked overwrite, got $($backups.Count)"
    }

    # 6. Resolve-TeamClaudeCommand prefers claude.exe and falls back to claude.cmd.
    $mockBin = Join-Path $base 'claude-bin'
    $fakeHome = Join-Path $base 'fake-home'
    $fakeAppData = Join-Path $base 'fake-appdata'
    [void][System.IO.Directory]::CreateDirectory($mockBin)
    [void][System.IO.Directory]::CreateDirectory($fakeHome)
    [void][System.IO.Directory]::CreateDirectory($fakeAppData)
    $env:USERPROFILE = $fakeHome
    $env:APPDATA = $fakeAppData
    $env:PATH = $mockBin
    $cmdShim = Join-Path $mockBin 'claude.cmd'
    [System.IO.File]::WriteAllText($cmdShim, '@echo off')
    $foundCmd = Resolve-TeamClaudeCommand -UserProfileDir $fakeHome
    if (-not [string]::Equals($foundCmd, $cmdShim, [System.StringComparison]::OrdinalIgnoreCase)) {
        throw "Expected fallback to claude.cmd ($cmdShim), got: $foundCmd"
    }
    $localBin = Join-Path $fakeHome '.local\bin'
    [void][System.IO.Directory]::CreateDirectory($localBin)
    $localExe = Join-Path $localBin 'claude.exe'
    [System.IO.File]::WriteAllText($localExe, 'stub-local')
    $foundLocal = Resolve-TeamClaudeCommand -UserProfileDir $fakeHome
    if (-not [string]::Equals($foundLocal, $localExe, [System.StringComparison]::OrdinalIgnoreCase)) {
        throw "Expected .local\bin\claude.exe ($localExe) before claude.cmd, got: $foundLocal"
    }
    $exePath = Join-Path $mockBin 'claude.exe'
    [System.IO.File]::WriteAllText($exePath, 'stub')
    $foundExe = Resolve-TeamClaudeCommand -UserProfileDir $fakeHome
    if (-not [string]::Equals($foundExe, $exePath, [System.StringComparison]::OrdinalIgnoreCase)) {
        throw "Expected preference for claude.exe ($exePath), got: $foundExe"
    }

    # 7. Merge-TeamProcessPath prepends and deduplicates bin\team.
    $mergedProc = Merge-TeamProcessPath -CurrentPath 'C:\Windows\System32; f:\tools\bin\ ;C:\Other' -BinDir 'F:\Tools\Bin'
    if ($mergedProc -cne 'F:\Tools\Bin;C:\Windows\System32;C:\Other') {
        throw "Unexpected Merge-TeamProcessPath result: $mergedProc"
    }

    # 8. User PATH pure string helpers preserve %VAR% entries, dedupe, prepend on upgrade, and remove cleanly.
    $rawUserPath = '%USERPROFILE%\.local\bin;C:\Tools;F:\Old\bin\team\'
    $added1 = Add-AgentLinkBinToPathString -CurrentPath $rawUserPath -BinDir 'F:\New\bin\team'
    if (-not $added1.Changed -or $added1.Value -cne 'F:\New\bin\team;%USERPROFILE%\.local\bin;C:\Tools;F:\Old\bin\team\') {
        throw "Unexpected Add-AgentLinkBinToPathString(add): changed=$($added1.Changed) value=$($added1.Value)"
    }
    $added2 = Add-AgentLinkBinToPathString -CurrentPath $added1.Value -BinDir 'f:\new\bin\team\'
    if ($added2.Changed -or $added2.Value -cne $added1.Value) {
        throw "Expected idempotent Add-AgentLinkBinToPathString: changed=$($added2.Changed) value=$($added2.Value)"
    }
    $addedMove = Add-AgentLinkBinToPathString -CurrentPath $rawUserPath -BinDir 'F:\Old\bin\team'
    if (-not $addedMove.Changed -or $addedMove.Value -cne 'F:\Old\bin\team;%USERPROFILE%\.local\bin;C:\Tools') {
        throw "Expected Add-AgentLinkBinToPathString to move existing entry to front: changed=$($addedMove.Changed) value=$($addedMove.Value)"
    }
    $removed = Remove-AgentLinkBinFromPathString -CurrentPath $added1.Value -BinDir 'F:\NEW\bin\team\'
    if (-not $removed.Changed -or $removed.Value -cne '%USERPROFILE%\.local\bin;C:\Tools;F:\Old\bin\team\') {
        throw "Unexpected Remove-AgentLinkBinFromPathString: changed=$($removed.Changed) value=$($removed.Value)"
    }
    $removedMissing = Remove-AgentLinkBinFromPathString -CurrentPath $removed.Value -BinDir 'F:\Missing\bin\team'
    if ($removedMissing.Changed -or $removedMissing.Value -cne $removed.Value) {
        throw "Expected Remove-AgentLinkBinFromPathString no-op when absent: changed=$($removedMissing.Changed) value=$($removedMissing.Value)"
    }

    # 9. Update-AgentLinkRuntimeExeFile writes for default/custom dirs when service is absent and refuses overwrite when team-service.json exists.
    $rtData = Join-Path $base 'custom-data'
    $rtExe = Join-Path $base 'inst\bin\team\agentlink.exe'
    [void][System.IO.Directory]::CreateDirectory([System.IO.Path]::GetDirectoryName($rtExe))
    [System.IO.File]::WriteAllText($rtExe, 'stub')
    if (-not (Update-AgentLinkRuntimeExeFile -DataDir $rtData -ExePath $rtExe -Source 'installer')) {
        throw 'Expected Update-AgentLinkRuntimeExeFile to create runtime-exe.json in custom data dir.'
    }
    $rtObj = [System.IO.File]::ReadAllText((Join-Path $rtData 'runtime-exe.json'), (New-Object System.Text.UTF8Encoding($false))) | ConvertFrom-Json
    if ($rtObj.executable -cne [System.IO.Path]::GetFullPath($rtExe) -or $rtObj.source -cne 'installer') {
        throw "Unexpected runtime-exe.json contents: $($rtObj | ConvertTo-Json -Compress)"
    }
    [System.IO.File]::WriteAllText((Join-Path $rtData 'team-service.json'), '{}')
    if (Update-AgentLinkRuntimeExeFile -DataDir $rtData -ExePath $rtExe -Source 'installer') {
        throw 'Expected Update-AgentLinkRuntimeExeFile to refuse overwrite when team-service.json exists.'
    }
} finally {
    $env:PATH = $oldPath
    $env:APPDATA = $oldAppData
    $env:USERPROFILE = $oldUserProfile
    if (Test-Path -LiteralPath $base) { Remove-Item -LiteralPath $base -Recurse -Force }
}

Write-Output 'Install-AgentLink mock tests passed.'
