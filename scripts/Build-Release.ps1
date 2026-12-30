param(
    [Parameter(Mandatory)][string]$Version,
    [string]$OutputDir = 'dist',
    [string]$Exe = '',
    [switch]$Force
)

$ErrorActionPreference = 'Stop'

function Resolve-FullPathFromPwd([string]$Path) {
    if ([System.IO.Path]::IsPathRooted($Path)) {
        return [System.IO.Path]::GetFullPath($Path)
    }
    return [System.IO.Path]::GetFullPath((Join-Path $PWD.ProviderPath $Path))
}

if ($Version -notmatch '^v[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$') {
    throw "Invalid Version format '$Version'. Expected semantic tag like v0.7.1 or v1.0.0-rc1."
}

$repoRoot = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$outDirFull = Resolve-FullPathFromPwd $OutputDir
if (-not (Test-Path -LiteralPath $outDirFull -PathType Container)) {
    [void][System.IO.Directory]::CreateDirectory($outDirFull)
}

$zipName = "AgentLink-Team-$Version-windows-x64.zip"
$zipPath = Join-Path $outDirFull $zipName
$shaPath = "$zipPath.sha256"

if ($Force) {
    if (Test-Path -LiteralPath $zipPath) { Remove-Item -LiteralPath $zipPath -Force }
    if (Test-Path -LiteralPath $shaPath) { Remove-Item -LiteralPath $shaPath -Force }
} else {
    if (Test-Path -LiteralPath $zipPath) { throw "Output already exists: $zipPath (pass -Force to rebuild)" }
    if (Test-Path -LiteralPath $shaPath) { throw "Output already exists: $shaPath (pass -Force to rebuild)" }
}

$tempBuildDir = ''
try {
    $exePath = ''
    if ([string]::IsNullOrWhiteSpace($Exe)) {
        $tempBuildDir = Join-Path ([System.IO.Path]::GetTempPath()) ('AgentLink-release-build-' + [guid]::NewGuid().ToString('N'))
        [void][System.IO.Directory]::CreateDirectory($tempBuildDir)
        $exePath = Join-Path $tempBuildDir 'agentlink.exe'
        $prevCgo = $env:CGO_ENABLED
        $prevLocation = Get-Location
        try {
            $env:CGO_ENABLED = '0'
            Set-Location -LiteralPath $repoRoot
            & go build -trimpath -o $exePath .\cmd\agentlink
            if ($LASTEXITCODE -ne 0) { throw "go build failed with exit code $LASTEXITCODE" }
        } finally {
            Set-Location -LiteralPath $prevLocation
            $env:CGO_ENABLED = $prevCgo
        }
    } else {
        $exePath = Resolve-FullPathFromPwd $Exe
        if (-not (Test-Path -LiteralPath $exePath -PathType Leaf)) {
            throw "Executable not found: $exePath"
        }
    }

    # Public release packages MUST NOT bundle any internal registry URL or team secrets.
    $buildPortable = Join-Path $PSScriptRoot 'Build-Portable.ps1'
    & $buildPortable -Exe $exePath -OutputPath $zipPath

    Add-Type -AssemblyName System.IO.Compression.FileSystem
    $archive = [System.IO.Compression.ZipFile]::OpenRead($zipPath)
    try {
        $entries = @($archive.Entries | ForEach-Object { $_.FullName.Replace('\', '/') })
        foreach ($required in @('SHA256SUMS.txt', '使用手册.html', 'bin/team/agentlink.exe')) {
            if ($entries -notcontains $required) {
                throw "Release ZIP missing required entry: $required"
            }
        }
        foreach ($forbidden in @('registry-server.txt', 'bin/team/lan-team.txt')) {
            if ($entries -contains $forbidden) {
                throw "Public release ZIP must NOT contain secret/internal file: $forbidden"
            }
        }
    } finally {
        $archive.Dispose()
    }

    $hash = (Get-FileHash -LiteralPath $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
    $shaLine = "$hash  $zipName`n"
    [System.IO.File]::WriteAllText($shaPath, $shaLine, (New-Object System.Text.UTF8Encoding($false)))

    $sizeBytes = (Get-Item -LiteralPath $zipPath).Length
    Write-Output "RELEASE_ZIP=$zipPath"
    Write-Output "RELEASE_SHA256_FILE=$shaPath"
    Write-Output "RELEASE_SIZE_BYTES=$sizeBytes"
    Write-Output "RELEASE_SHA256=$hash"
} finally {
    if ($tempBuildDir -and (Test-Path -LiteralPath $tempBuildDir -PathType Container)) {
        Remove-Item -LiteralPath $tempBuildDir -Recurse -Force
    }
}
