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
        foreach ($required in @('bin/team/agentlink.exe','Start-AgentLink.ps1','Start-AgentLink.cmd','一键安装.cmd','安装到开始菜单.cmd','scripts/Install-AgentLink.ps1','scripts/Install-TeamStartMenu.ps1','scripts/Start-TeamClaude.ps1','scripts/Get-TeamClaudeLocal.ps1','使用手册.html','AI使用说明.md','scripts/Manage-TeamAntigravityHooks.ps1','scripts/Manage-TeamAntigravityApp.ps1','scripts/Manage-TeamMonitor.ps1','scripts/Install-TeamLogon.ps1','docs/team.md','docs/monitor.md','docs/protocol.md','docs/session-acceptance.md','docs/claude-code-acceptance.md','docs/depotflow-messages.json','docs/images/01-dashboard-overview.png','docs/images/02-tasks-and-detail.png','docs/images/03-lan-modal-share.png','docs/images/04-lan-modal-join.png','SHA256SUMS.txt')) {
            if ($names -notcontains $required) { throw "Missing package entry: $required" }
        }
        if ($names -contains 'registry-server.txt') { throw 'Default build without -RegistryUrl must not include registry-server.txt.' }
        if ($names -contains 'bin/team/lan-team.txt') { throw 'Default build without -LanTeamFile must not include bin/team/lan-team.txt.' }
        $manifest = New-Object System.IO.StreamReader($archive.GetEntry('SHA256SUMS.txt').Open())
        try { $manifestText = $manifest.ReadToEnd() } finally { $manifest.Dispose() }
        foreach ($required in @('bin/team/agentlink.exe','Start-AgentLink.ps1','Start-AgentLink.cmd','一键安装.cmd','安装到开始菜单.cmd','scripts/Install-AgentLink.ps1','scripts/Install-TeamStartMenu.ps1','scripts/Start-TeamClaude.ps1','scripts/Get-TeamClaudeLocal.ps1','使用手册.html','AI使用说明.md','docs/session-acceptance.md','docs/claude-code-acceptance.md','docs/depotflow-messages.json','docs/images/01-dashboard-overview.png','docs/images/02-tasks-and-detail.png','docs/images/03-lan-modal-share.png','docs/images/04-lan-modal-join.png')) {
            if ($manifestText -notmatch [regex]::Escape($required)) { throw "Missing checksum entry: $required" }
        }
    } finally { $archive.Dispose() }
    $installRoot = Join-Path $tempRoot '实际解压 包 with spaces'
    [System.IO.Compression.ZipFile]::ExtractToDirectory($zip, $installRoot)
    . (Join-Path $installRoot 'Start-AgentLink.ps1')
    $installedJoinPrompt = Get-AgentLinkPromptForKind -Kind Join -Project '11111111-2222-4333-8444-555555555555'
    $installedExe = $script:AgentLinkExe
    if ($installedJoinPrompt.Contains($installedExe) -or $installedJoinPrompt -like "*& '*" -or $installedJoinPrompt -like '*docs\team.md*') {
        throw 'Extracted Join prompt must not embed local exe path, PowerShell call prefix, or guide path.'
    }
    foreach ($req in @('runtime-exe.json','AGENTLINK_HOME','Start-AgentLink.cmd','一键安装.cmd','executable_match=false')) {
        if ($installedJoinPrompt -notlike "*$req*") { throw "Extracted Join prompt missing required token: $req" }
    }
    try {
        $script:AgentLinkExe = 'C:\A\agentlink.exe'
        $shortJoinPrompt = Get-AgentLinkPromptForKind -Kind Join -Project '11111111-2222-4333-8444-555555555555'
        $script:AgentLinkExe = 'D:\' + ('超长目录 with spaces\' * 24) + 'agentlink.exe'
        $longJoinPrompt = Get-AgentLinkPromptForKind -Kind Join -Project '11111111-2222-4333-8444-555555555555'
    } finally { $script:AgentLinkExe = $installedExe }
    if ($installedJoinPrompt -cne $shortJoinPrompt -or $installedJoinPrompt -cne $longJoinPrompt) { throw 'Extracted Join prompt must be byte-for-byte identical for short and long installation paths.' }
    if ($installedJoinPrompt.Length -gt 800) { throw "Extracted Join prompt must fit the short single-paste flow; actual length=$($installedJoinPrompt.Length)" }
    $installedTarget = Join-Path $tempRoot 'installed target'
    & (Join-Path $installRoot 'scripts\Install-AgentLink.ps1') -NonInteractive -InstallDir $installedTarget -NoStartMenu -NoDesktop -NoPath -SkipServiceLogon -SkipMonitorLogon -NoOpenDashboard
    foreach ($installedRel in @('bin\team\agentlink.exe','一键安装.cmd','Start-AgentLink.cmd','使用手册.html','scripts\Install-TeamStartMenu.ps1','docs\images\01-dashboard-overview.png','docs\images\02-tasks-and-detail.png','docs\images\03-lan-modal-share.png','docs\images\04-lan-modal-join.png')) {
        if (-not (Test-Path -LiteralPath (Join-Path $installedTarget $installedRel) -PathType Leaf)) {
            throw "End-to-end extracted install missing: $installedRel"
        }
    }
    Write-Output "Extracted Join prompt chars: actual=$($installedJoinPrompt.Length)"

    # Optional -RegistryUrl validation and packaging tests (RFC 5737 test IP).
    $testRegUrl = 'http://192.0.2.10:18670'
    $regZip = Join-Path $tempRoot 'portable-reg.zip'
    & (Join-Path $PSScriptRoot 'Build-Portable.ps1') -Exe $exe -OutputPath $regZip -RegistryUrl $testRegUrl
    $regArchive = [System.IO.Compression.ZipFile]::OpenRead($regZip)
    try {
        $regNames = @($regArchive.Entries | ForEach-Object { $_.FullName.Replace('\','/') })
        if ($regNames -notcontains 'registry-server.txt') { throw 'Missing registry-server.txt when -RegistryUrl is provided.' }
        if ($regNames -contains 'bin/team/lan-team.txt') { throw 'Simplified build must not include bin/team/lan-team.txt.' }
        $regManifestReader = New-Object System.IO.StreamReader($regArchive.GetEntry('SHA256SUMS.txt').Open())
        try { $regManifestText = $regManifestReader.ReadToEnd() } finally { $regManifestReader.Dispose() }
        if ($regManifestText -notmatch [regex]::Escape('registry-server.txt')) { throw 'Missing registry-server.txt checksum entry.' }
    } finally { $regArchive.Dispose() }
    $regExtract = Join-Path $tempRoot 'extract-reg'
    [System.IO.Compression.ZipFile]::ExtractToDirectory($regZip, $regExtract)
    $extractedReg = (Get-Content -LiteralPath (Join-Path $regExtract 'registry-server.txt') -Raw -Encoding UTF8).Trim()
    if ($extractedReg -cne $testRegUrl) { throw "Unexpected registry-server.txt content: '$extractedReg'" }
    $regTarget = Join-Path $tempRoot 'installed-reg'
    & (Join-Path $regExtract 'scripts\Install-AgentLink.ps1') -NonInteractive -InstallDir $regTarget -NoStartMenu -NoDesktop -NoPath -SkipServiceLogon -SkipMonitorLogon -NoOpenDashboard
    $installedRegPath = Join-Path $regTarget 'registry-server.txt'
    if (-not (Test-Path -LiteralPath $installedRegPath -PathType Leaf)) { throw 'Installer did not copy registry-server.txt.' }
    if ((Get-Content -LiteralPath $installedRegPath -Raw -Encoding UTF8).Trim() -cne $testRegUrl) { throw 'Installed registry-server.txt content mismatch.' }
    foreach ($badUrl in @('agt1:forbidden', 'agl1:forbidden', 'ftp://192.0.2.10:18670', 'http://192.0.2.10:18670 bad')) {
        $threw = $false
        try { & (Join-Path $PSScriptRoot 'Build-Portable.ps1') -Exe $exe -OutputPath (Join-Path $tempRoot ('bad-' + [guid]::NewGuid().ToString('N') + '.zip')) -RegistryUrl $badUrl } catch { $threw = $true }
        if (-not $threw) { throw "Expected Build-Portable.ps1 to reject invalid RegistryUrl: '$badUrl'" }
    }
    'Portable build tests passed.'
} finally {
    if (Test-Path -LiteralPath $tempRoot -PathType Container) { Remove-Item -LiteralPath $tempRoot -Recurse -Force }
}
