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
    'Portable build tests passed.'
} finally {
    if (Test-Path -LiteralPath $tempRoot -PathType Container) { Remove-Item -LiteralPath $tempRoot -Recurse -Force }
}
