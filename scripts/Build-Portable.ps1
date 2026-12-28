param(
    [Parameter(Mandatory)][string]$Exe,
    [Parameter(Mandatory)][string]$OutputPath,
    [string]$RegistryUrl = '',
    [string]$LanTeamFile = ''
)

function Resolve-FullPathFromPwd([string]$Path) {
    if ([System.IO.Path]::IsPathRooted($Path)) {
        return [System.IO.Path]::GetFullPath($Path)
    }
    return [System.IO.Path]::GetFullPath((Join-Path $PWD.ProviderPath $Path))
}

$ErrorActionPreference = 'Stop'
$repoRoot = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$exePath = Resolve-FullPathFromPwd $Exe
$zipPath = Resolve-FullPathFromPwd $OutputPath
if (-not (Test-Path -LiteralPath $exePath -PathType Leaf)) { throw "Built executable not found: $exePath" }
$stream = [System.IO.File]::OpenRead($exePath)
try {
    $reader = New-Object System.IO.BinaryReader($stream)
    if ($reader.ReadUInt16() -ne 0x5a4d) { throw 'The supplied executable is not a Windows PE file.' }
    $stream.Position = 0x3c
    $peOffset = $reader.ReadInt32()
    if ($peOffset -lt 64 -or $peOffset -gt ($stream.Length - 6)) { throw 'The supplied executable has an invalid PE header.' }
    $stream.Position = $peOffset
    if ($reader.ReadUInt32() -ne 0x00004550 -or $reader.ReadUInt16() -ne 0x8664) { throw 'The supplied executable must be Windows x64 (AMD64).' }
} finally { $stream.Dispose() }
if ([string]::Equals($exePath, $zipPath, [StringComparison]::OrdinalIgnoreCase)) { throw 'OutputPath must not be the executable path.' }
$trimmedRegistryUrl = $RegistryUrl.Trim()
if ($trimmedRegistryUrl) {
    if ($trimmedRegistryUrl -match '[\s\r\n]') { throw 'RegistryUrl must not contain whitespace or newlines.' }
    if ($trimmedRegistryUrl -match '^(?i)(agt1:|agl1:)') { throw 'RegistryUrl must be an HTTP(S) registry server URL, not a team/join secret code.' }
    $regUri = $null
    if ($trimmedRegistryUrl -notmatch '^https?://[^\s]+$' -or -not [System.Uri]::TryCreate($trimmedRegistryUrl, [System.UriKind]::Absolute, [ref]$regUri) -or ($regUri.Scheme -notin @('http','https')) -or [string]::IsNullOrWhiteSpace($regUri.Host)) {
        throw "RegistryUrl must be a valid HTTP(S) URL: $trimmedRegistryUrl"
    }
}
$lanTeamContent = ''
if ($LanTeamFile) {
    $lanTeamPath = Resolve-FullPathFromPwd $LanTeamFile
    if (-not (Test-Path -LiteralPath $lanTeamPath -PathType Leaf)) { throw "LanTeamFile not found: $lanTeamPath" }
    $rawLanTeam = ([System.IO.File]::ReadAllText($lanTeamPath, [System.Text.Encoding]::UTF8)).Trim()
    if (-not $rawLanTeam) { throw 'LanTeamFile is empty.' }
    if ($rawLanTeam.Length -gt 8192) { throw 'LanTeamFile exceeds maximum allowed length.' }
    if ($rawLanTeam.StartsWith('agl1:', [System.StringComparison]::OrdinalIgnoreCase)) { throw 'LanTeamFile must contain an agt1: team code, not an agl1: join code.' }
    if (-not $rawLanTeam.StartsWith('agt1:', [System.StringComparison]::Ordinal)) { throw 'LanTeamFile must start with agt1: prefix.' }
    if ($rawLanTeam -match '[\s\r\n]') { throw 'LanTeamFile must not contain internal whitespace or newlines.' }
    $lanTeamContent = $rawLanTeam
}
$outputDir = Split-Path -Parent $zipPath
if (-not (Test-Path -LiteralPath $outputDir -PathType Container)) { [void][System.IO.Directory]::CreateDirectory($outputDir) }
$stage = Join-Path $outputDir ('.agentlink-portable-' + [guid]::NewGuid().ToString('N'))
$stageFull = [System.IO.Path]::GetFullPath($stage)
if (-not $stageFull.StartsWith($outputDir.TrimEnd('\') + '\', [StringComparison]::OrdinalIgnoreCase)) { throw 'Temporary staging path escaped the output directory.' }
try {
    if (Test-Path -LiteralPath $zipPath) { throw "OutputPath already exists; choose a new path to avoid replacing existing files: $zipPath" }
    $requiredDocs = @('team.md','monitor.md','protocol.md','session-acceptance.md','claude-code-acceptance.md','depotflow-messages.json')
    foreach ($doc in $requiredDocs) {
        if (-not (Test-Path -LiteralPath (Join-Path $repoRoot "docs\$doc") -PathType Leaf)) { throw "Required package documentation is missing: docs\$doc" }
    }
    $manualPath = Join-Path $repoRoot '使用手册.html'
    if (-not (Test-Path -LiteralPath $manualPath -PathType Leaf)) { throw 'Required package documentation is missing: 使用手册.html' }
    $aiGuidePath = Join-Path $repoRoot 'AI使用说明.md'
    if (-not (Test-Path -LiteralPath $aiGuidePath -PathType Leaf)) { throw 'Required package documentation is missing: AI使用说明.md' }
    $null = New-Item -ItemType Directory -Path (Join-Path $stage 'bin\team') -Force
    $null = New-Item -ItemType Directory -Path (Join-Path $stage 'scripts') -Force
    $null = New-Item -ItemType Directory -Path (Join-Path $stage 'docs') -Force
    Copy-Item -LiteralPath $exePath -Destination (Join-Path $stage 'bin\team\agentlink.exe')
    Copy-Item -LiteralPath (Join-Path $repoRoot 'Start-AgentLink.ps1') -Destination $stage
    Copy-Item -LiteralPath (Join-Path $repoRoot 'Start-AgentLink.cmd') -Destination $stage
    Copy-Item -LiteralPath $manualPath -Destination $stage
    Copy-Item -LiteralPath $aiGuidePath -Destination $stage
    Copy-Item -LiteralPath (Join-Path $repoRoot '一键安装.cmd') -Destination $stage
    Copy-Item -LiteralPath (Join-Path $repoRoot '安装到开始菜单.cmd') -Destination $stage
    foreach ($script in @('Install-AgentLink.ps1','Install-TeamStartMenu.ps1','New-TeamAntigravityHooks.ps1','Manage-TeamAntigravityHooks.ps1','Manage-TeamAntigravityApp.ps1','Manage-TeamMonitor.ps1','Install-TeamMonitor.ps1','Install-TeamLogon.ps1','Start-TeamClaude.ps1','Get-TeamClaudeLocal.ps1')) {
        Copy-Item -LiteralPath (Join-Path $PSScriptRoot $script) -Destination (Join-Path $stage 'scripts')
    }
    foreach ($doc in $requiredDocs) { Copy-Item -LiteralPath (Join-Path $repoRoot "docs\$doc") -Destination (Join-Path $stage 'docs') }
    if ($trimmedRegistryUrl) {
        [System.IO.File]::WriteAllText((Join-Path $stage 'registry-server.txt'), ($trimmedRegistryUrl + [Environment]::NewLine), (New-Object System.Text.UTF8Encoding($false)))
    }
    if ($lanTeamContent) {
        [System.IO.File]::WriteAllText((Join-Path $stage 'bin\team\lan-team.txt'), ($lanTeamContent + [Environment]::NewLine), (New-Object System.Text.UTF8Encoding($false)))
    }
    $files = @(Get-ChildItem -LiteralPath $stage -Recurse -File | Sort-Object FullName)
    $lines = foreach ($file in $files) {
        $relative = $file.FullName.Substring($stage.Length + 1).Replace('\','/')
        '{0}  {1}' -f (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256).Hash.ToLowerInvariant(), $relative
    }
    [System.IO.File]::WriteAllText((Join-Path $stage 'SHA256SUMS.txt'), (($lines -join [Environment]::NewLine) + [Environment]::NewLine), (New-Object System.Text.UTF8Encoding($true)))
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    [System.IO.Compression.ZipFile]::CreateFromDirectory($stage, $zipPath, [System.IO.Compression.CompressionLevel]::Optimal, $false)
    Write-Output "Portable ZIP created: $zipPath"
} finally {
    if (Test-Path -LiteralPath $stage -PathType Container) { Remove-Item -LiteralPath $stage -Recurse -Force }
}
