param(
    [ValidateSet('arm64', 'amd64')]
    [string]$Arch = 'arm64',
    [Parameter(Mandatory)]
    [string]$OutputPath
)

$ErrorActionPreference = 'Stop'

function Resolve-FullPathFromPwd([string]$Path) {
    if ([System.IO.Path]::IsPathRooted($Path)) {
        return [System.IO.Path]::GetFullPath($Path)
    }
    return [System.IO.Path]::GetFullPath((Join-Path $PWD.ProviderPath $Path))
}

function Copy-FileLF([string]$Src, [string]$Dst) {
    $raw = [System.IO.File]::ReadAllText($Src, [System.Text.Encoding]::UTF8)
    $lf = $raw.Replace("`r`n", "`n").Replace("`r", "`n")
    $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
    [System.IO.File]::WriteAllText($Dst, $lf, $utf8NoBom)
}

$repoRoot = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$outFull = Resolve-FullPathFromPwd $OutputPath
if (Test-Path -LiteralPath $outFull) {
    throw "OutputPath already exists; choose a new path: $outFull"
}
$outDir = Split-Path -Parent $outFull
if (-not (Test-Path -LiteralPath $outDir -PathType Container)) {
    [void][System.IO.Directory]::CreateDirectory($outDir)
}

$stage = Join-Path $outDir ('.agentlink-macos-' + [guid]::NewGuid().ToString('N'))
try {
    $binDir = Join-Path $stage 'bin\team'
    $scriptsDir = Join-Path $stage 'scripts'
    $docsDir = Join-Path $stage 'docs'
    [void][System.IO.Directory]::CreateDirectory($binDir)
    [void][System.IO.Directory]::CreateDirectory($scriptsDir)
    [void][System.IO.Directory]::CreateDirectory($docsDir)

    $prevGOOS = $env:GOOS
    $prevGOARCH = $env:GOARCH
    $prevCGO = $env:CGO_ENABLED
    try {
        $env:GOOS = 'darwin'
        $env:GOARCH = $Arch
        $env:CGO_ENABLED = '0'
        Push-Location $repoRoot
        try {
            & go build -o (Join-Path $binDir 'agentlink') ./cmd/agentlink
            if ($LASTEXITCODE -ne 0) {
                throw "go build darwin/$Arch failed with exit code $LASTEXITCODE"
            }
        } finally {
            Pop-Location
        }
    } finally {
        if ($null -eq $prevGOOS) { Remove-Item Env:GOOS -ErrorAction SilentlyContinue } else { $env:GOOS = $prevGOOS }
        if ($null -eq $prevGOARCH) { Remove-Item Env:GOARCH -ErrorAction SilentlyContinue } else { $env:GOARCH = $prevGOARCH }
        if ($null -eq $prevCGO) { Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue } else { $env:CGO_ENABLED = $prevCGO }
    }

    foreach ($sh in @('install-macos.sh', 'start-agentlink.sh', 'start-team-claude.sh')) {
        $srcSh = Join-Path $repoRoot "scripts\$sh"
        if (-not (Test-Path -LiteralPath $srcSh -PathType Leaf)) {
            throw "Missing required script: $srcSh"
        }
        Copy-FileLF -Src $srcSh -Dst (Join-Path $scriptsDir $sh)
    }

    foreach ($doc in @('使用手册.html', 'AI使用说明.md')) {
        $srcDoc = Join-Path $repoRoot $doc
        if (-not (Test-Path -LiteralPath $srcDoc -PathType Leaf)) {
            throw "Missing required doc: $srcDoc"
        }
        Copy-Item -LiteralPath $srcDoc -Destination (Join-Path $stage $doc) -Force
    }

    $requiredDocs = @('team.md','monitor.md','protocol.md','session-acceptance.md','claude-code-acceptance.md','depotflow-messages.json','macos-support.md')
    foreach ($d in $requiredDocs) {
        $srcD = Join-Path $repoRoot "docs\$d"
        if (Test-Path -LiteralPath $srcD -PathType Leaf) {
            Copy-Item -LiteralPath $srcD -Destination (Join-Path $docsDir $d) -Force
        }
    }

    & tar.exe -czf $outFull -C $stage .
    if ($LASTEXITCODE -ne 0) {
        throw "tar.exe failed with exit code $LASTEXITCODE"
    }
    $hash = (Get-FileHash -LiteralPath $outFull -Algorithm SHA256).Hash.ToLowerInvariant()
    $fileName = Split-Path -Leaf $outFull
    $shaPath = "$outFull.sha256"
    $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
    [System.IO.File]::WriteAllText($shaPath, "$hash  $fileName`n", $utf8NoBom)
    Write-Output "macOS portable package created ($Arch): $outFull"
    Write-Output "SHA256: $hash ($shaPath)"
} finally {
    if (Test-Path -LiteralPath $stage) {
        Remove-Item -LiteralPath $stage -Recurse -Force -ErrorAction SilentlyContinue
    }
}
