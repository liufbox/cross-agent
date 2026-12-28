$ErrorActionPreference = 'Stop'
$repoRoot = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$exe = Join-Path $repoRoot 'bin\team\agentlink.exe'
$tempRoot = Join-Path ([System.IO.Path]::GetTempPath()) ('AgentLink build check-' + [guid]::NewGuid().ToString('N'))
[void][System.IO.Directory]::CreateDirectory($tempRoot)
$zip = Join-Path $tempRoot 'portable.zip'
try {
    & (Join-Path $PSScriptRoot 'Build-Portable.ps1') -Exe $exe -OutputPath $zip
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $archive = [System.IO.Compression.ZipFile]::OpenRead($zip)
    try {
        $names = @($archive.Entries | ForEach-Object { $_.FullName.Replace('\','/') })
        foreach ($required in @('bin/team/agentlink.exe','Start-AgentLink.ps1','Start-AgentLink.cmd','一键安装.cmd','安装到开始菜单.cmd','scripts/Install-AgentLink.ps1','scripts/Install-TeamStartMenu.ps1','scripts/Start-TeamClaude.ps1','scripts/Get-TeamClaudeLocal.ps1','使用手册.html','AI使用说明.md','scripts/Manage-TeamAntigravityHooks.ps1','scripts/Manage-TeamAntigravityApp.ps1','scripts/Manage-TeamMonitor.ps1','scripts/Install-TeamLogon.ps1','docs/team.md','docs/monitor.md','docs/protocol.md','docs/session-acceptance.md','docs/claude-code-acceptance.md','docs/depotflow-messages.json','SHA256SUMS.txt')) {
            if ($names -notcontains $required) { throw "Missing package entry: $required" }
        }
        if ($names -contains 'registry-server.txt') { throw 'Default build without -RegistryUrl must not include registry-server.txt.' }
        if ($names -contains 'bin/team/lan-team.txt') { throw 'Default build without -LanTeamFile must not include bin/team/lan-team.txt.' }
        $manifest = New-Object System.IO.StreamReader($archive.GetEntry('SHA256SUMS.txt').Open())
        try { $manifestText = $manifest.ReadToEnd() } finally { $manifest.Dispose() }
        foreach ($required in @('bin/team/agentlink.exe','Start-AgentLink.ps1','Start-AgentLink.cmd','一键安装.cmd','安装到开始菜单.cmd','scripts/Install-AgentLink.ps1','scripts/Install-TeamStartMenu.ps1','scripts/Start-TeamClaude.ps1','scripts/Get-TeamClaudeLocal.ps1','使用手册.html','AI使用说明.md','docs/session-acceptance.md','docs/claude-code-acceptance.md','docs/depotflow-messages.json')) {
            if ($manifestText -notmatch [regex]::Escape($required)) { throw "Missing checksum entry: $required" }
        }
    } finally { $archive.Dispose() }
    $installRoot = Join-Path $tempRoot '实际解压 包 with spaces'
    [System.IO.Compression.ZipFile]::ExtractToDirectory($zip, $installRoot)
    . (Join-Path $installRoot 'Start-AgentLink.ps1')
    $installedJoinPrompt = Get-AgentLinkPromptForKind -Kind Join -Project '11111111-2222-4333-8444-555555555555'
    $joinPromptPathToken = '<AgentLink 完整路径>'
    $installedExe = $script:AgentLinkExe
    $installedJoinPromptPathCount = [regex]::Matches($installedJoinPrompt, [regex]::Escape($installedExe)).Count
    if ($installedJoinPromptPathCount -ne 2) { throw "Extracted Join prompt must contain exactly two executable path occurrences; actual=$installedJoinPromptPathCount" }
    $normalizedInstalledJoinPrompt = $installedJoinPrompt.Replace($installedExe, $joinPromptPathToken)
    try {
        $script:AgentLinkExe = 'C:\A\agentlink.exe'
        $shortPathNormalizedJoinPrompt = (Get-AgentLinkPromptForKind -Kind Join -Project '11111111-2222-4333-8444-555555555555').Replace($script:AgentLinkExe, $joinPromptPathToken)
        $script:AgentLinkExe = 'D:\' + ('超长目录 with spaces\' * 24) + 'agentlink.exe'
        $longPathNormalizedJoinPrompt = (Get-AgentLinkPromptForKind -Kind Join -Project '11111111-2222-4333-8444-555555555555').Replace($script:AgentLinkExe, $joinPromptPathToken)
    } finally { $script:AgentLinkExe = $installedExe }
    if ($normalizedInstalledJoinPrompt -cne $shortPathNormalizedJoinPrompt -or $normalizedInstalledJoinPrompt -cne $longPathNormalizedJoinPrompt) { throw 'Extracted Join prompt path-normalized content must be identical for short and long installation paths.' }
    if ($normalizedInstalledJoinPrompt.Length -gt 800) { throw "Extracted Join prompt path-normalized content must fit the short single-paste flow; actual length=$($normalizedInstalledJoinPrompt.Length)" }
    $installedTarget = Join-Path $tempRoot 'installed target'
    & (Join-Path $installRoot 'scripts\Install-AgentLink.ps1') -NonInteractive -InstallDir $installedTarget -NoStartMenu -NoDesktop -NoPath -SkipServiceLogon -SkipMonitorLogon -NoOpenDashboard
    foreach ($installedRel in @('bin\team\agentlink.exe','一键安装.cmd','Start-AgentLink.cmd','使用手册.html','scripts\Install-TeamStartMenu.ps1')) {
        if (-not (Test-Path -LiteralPath (Join-Path $installedTarget $installedRel) -PathType Leaf)) {
            throw "End-to-end extracted install missing: $installedRel"
        }
    }
    Write-Output "Extracted Join prompt chars: actual=$($installedJoinPrompt.Length); path-normalized=$($normalizedInstalledJoinPrompt.Length)"

    # Optional -RegistryUrl and -LanTeamFile validation and packaging tests (RFC 5737 test IP + synthetic code).
    $testRegUrl = 'http://192.0.2.10:18670'
    $syntheticLanTeam = Join-Path $tempRoot 'synthetic-lan-team.txt'
    $syntheticCode = 'agt1:TEST_SYNTHETIC_CODE_DO_NOT_USE_0123456789'
    [System.IO.File]::WriteAllText($syntheticLanTeam, ($syntheticCode + [Environment]::NewLine), (New-Object System.Text.UTF8Encoding($false)))
    $regZip = Join-Path $tempRoot 'portable-reg.zip'
    & (Join-Path $PSScriptRoot 'Build-Portable.ps1') -Exe $exe -OutputPath $regZip -RegistryUrl $testRegUrl -LanTeamFile $syntheticLanTeam
    $regArchive = [System.IO.Compression.ZipFile]::OpenRead($regZip)
    try {
        $regNames = @($regArchive.Entries | ForEach-Object { $_.FullName.Replace('\','/') })
        if ($regNames -notcontains 'registry-server.txt') { throw 'Missing registry-server.txt when -RegistryUrl is provided.' }
        if ($regNames -notcontains 'bin/team/lan-team.txt') { throw 'Missing bin/team/lan-team.txt when -LanTeamFile is provided.' }
        $regManifestReader = New-Object System.IO.StreamReader($regArchive.GetEntry('SHA256SUMS.txt').Open())
        try { $regManifestText = $regManifestReader.ReadToEnd() } finally { $regManifestReader.Dispose() }
        if ($regManifestText -notmatch [regex]::Escape('registry-server.txt')) { throw 'Missing registry-server.txt checksum entry.' }
        if ($regManifestText -notmatch [regex]::Escape('bin/team/lan-team.txt')) { throw 'Missing bin/team/lan-team.txt checksum entry.' }
    } finally { $regArchive.Dispose() }
    $regExtract = Join-Path $tempRoot 'extract-reg'
    [System.IO.Compression.ZipFile]::ExtractToDirectory($regZip, $regExtract)
    $extractedReg = (Get-Content -LiteralPath (Join-Path $regExtract 'registry-server.txt') -Raw -Encoding UTF8).Trim()
    if ($extractedReg -cne $testRegUrl) { throw "Unexpected registry-server.txt content: '$extractedReg'" }
    $extractedTeam = (Get-Content -LiteralPath (Join-Path $regExtract 'bin\team\lan-team.txt') -Raw -Encoding UTF8).Trim()
    if ($extractedTeam -cne $syntheticCode) { throw 'Extracted bin\team\lan-team.txt content mismatch.' }
    $regTarget = Join-Path $tempRoot 'installed-reg'
    & (Join-Path $regExtract 'scripts\Install-AgentLink.ps1') -NonInteractive -InstallDir $regTarget -NoStartMenu -NoDesktop -NoPath -SkipServiceLogon -SkipMonitorLogon -NoOpenDashboard
    $installedRegPath = Join-Path $regTarget 'registry-server.txt'
    if (-not (Test-Path -LiteralPath $installedRegPath -PathType Leaf)) { throw 'Installer did not copy registry-server.txt.' }
    if ((Get-Content -LiteralPath $installedRegPath -Raw -Encoding UTF8).Trim() -cne $testRegUrl) { throw 'Installed registry-server.txt content mismatch.' }
    $installedTeamPath = Join-Path $regTarget 'bin\team\lan-team.txt'
    if (-not (Test-Path -LiteralPath $installedTeamPath -PathType Leaf)) { throw 'Installer did not copy bin\team\lan-team.txt.' }
    if ((Get-Content -LiteralPath $installedTeamPath -Raw -Encoding UTF8).Trim() -cne $syntheticCode) { throw 'Installed bin\team\lan-team.txt content mismatch.' }
    foreach ($badUrl in @('agt1:forbidden', 'agl1:forbidden', 'ftp://192.0.2.10:18670', 'http://192.0.2.10:18670 bad')) {
        $threw = $false
        try { & (Join-Path $PSScriptRoot 'Build-Portable.ps1') -Exe $exe -OutputPath (Join-Path $tempRoot ('bad-' + [guid]::NewGuid().ToString('N') + '.zip')) -RegistryUrl $badUrl } catch { $threw = $true }
        if (-not $threw) { throw "Expected Build-Portable.ps1 to reject invalid RegistryUrl: '$badUrl'" }
    }
    $badLanTeam = Join-Path $tempRoot 'bad-lan-team.txt'
    $badPayload = 'agl1:SHOULD_NOT_LEAK_PAYLOAD'
    [System.IO.File]::WriteAllText($badLanTeam, $badPayload, (New-Object System.Text.UTF8Encoding($false)))
    $lanThrew = $false
    try {
        & (Join-Path $PSScriptRoot 'Build-Portable.ps1') -Exe $exe -OutputPath (Join-Path $tempRoot ('bad-lan-' + [guid]::NewGuid().ToString('N') + '.zip')) -LanTeamFile $badLanTeam
    } catch {
        $lanThrew = $true
        if ($_.Exception.Message -like '*SHOULD_NOT_LEAK_PAYLOAD*') { throw 'Build-Portable.ps1 leaked LanTeamFile content in error message.' }
    }
    if (-not $lanThrew) { throw 'Expected Build-Portable.ps1 to reject agl1: LanTeamFile.' }
    'Portable build tests passed.'
} finally {
    if (Test-Path -LiteralPath $tempRoot -PathType Container) { Remove-Item -LiteralPath $tempRoot -Recurse -Force }
}
