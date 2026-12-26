$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'Install-AgentLink.ps1')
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
    foreach ($sub in @('bin\team', 'scripts', 'docs')) {
        [void][System.IO.Directory]::CreateDirectory((Join-Path $src $sub))
    }
    foreach ($rel in @(
        'bin\team\agentlink.exe',
        'Start-AgentLink.ps1',
        'Start-AgentLink.cmd',
        '一键安装.cmd',
        '安装到开始菜单.cmd',
        '使用手册.html',
        'SHA256SUMS.txt',
        'scripts\Install-AgentLink.ps1',
        'scripts\Install-TeamStartMenu.ps1',
        'scripts\Start-TeamClaude.ps1',
        'scripts\Install-TeamLogon.ps1',
        'scripts\Install-TeamMonitor.ps1',
        'scripts\Test-ShouldNotCopy.ps1',
        'docs\team.md'
    )) {
        [System.IO.File]::WriteAllText((Join-Path $src $rel), "content:$rel")
    }
    $copyRes = Copy-AgentLinkPackage -SourceRoot $src -TargetRoot $dst
    if ($copyRes.InPlace) { throw 'Expected copy install, got in-place.' }
    foreach ($mustExist in @('bin\team\agentlink.exe', 'Start-AgentLink.ps1', 'Start-AgentLink.cmd', '一键安装.cmd', '安装到开始菜单.cmd', '使用手册.html', 'scripts\Install-AgentLink.ps1', 'scripts\Install-TeamStartMenu.ps1', 'docs\team.md')) {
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
} finally {
    $env:PATH = $oldPath
    $env:APPDATA = $oldAppData
    $env:USERPROFILE = $oldUserProfile
    if (Test-Path -LiteralPath $base) { Remove-Item -LiteralPath $base -Recurse -Force }
}

Write-Output 'Install-AgentLink mock tests passed.'
