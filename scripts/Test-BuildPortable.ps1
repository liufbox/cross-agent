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
        foreach ($required in @('bin/team/agentlink.exe','Start-AgentLink.ps1','Start-AgentLink.cmd','安装到开始菜单.cmd','scripts/Install-TeamStartMenu.ps1','scripts/Start-TeamClaude.ps1','scripts/Get-TeamClaudeLocal.ps1','使用手册.html','scripts/Manage-TeamAntigravityHooks.ps1','scripts/Manage-TeamAntigravityApp.ps1','scripts/Manage-TeamMonitor.ps1','scripts/Install-TeamLogon.ps1','docs/team.md','docs/monitor.md','docs/session-acceptance.md','docs/claude-code-acceptance.md','docs/depotflow-messages.json','SHA256SUMS.txt')) {
            if ($names -notcontains $required) { throw "Missing package entry: $required" }
        }
        $manifest = New-Object System.IO.StreamReader($archive.GetEntry('SHA256SUMS.txt').Open())
        try { $manifestText = $manifest.ReadToEnd() } finally { $manifest.Dispose() }
        foreach ($required in @('bin/team/agentlink.exe','Start-AgentLink.ps1','Start-AgentLink.cmd','安装到开始菜单.cmd','scripts/Install-TeamStartMenu.ps1','scripts/Start-TeamClaude.ps1','scripts/Get-TeamClaudeLocal.ps1','使用手册.html','docs/session-acceptance.md','docs/claude-code-acceptance.md','docs/depotflow-messages.json')) {
            if ($manifestText -notmatch [regex]::Escape($required)) { throw "Missing checksum entry: $required" }
        }
    } finally { $archive.Dispose() }
    'Portable build tests passed.'
} finally {
    if (Test-Path -LiteralPath $tempRoot -PathType Container) { Remove-Item -LiteralPath $tempRoot -Recurse -Force }
}
