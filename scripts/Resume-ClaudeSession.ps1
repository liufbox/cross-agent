param(
    [Parameter(Mandatory = $true)][string]$Manifest,
    [Parameter(Mandatory = $true)][string]$Slot
)

$ErrorActionPreference = 'Stop'
$manifestPath = [System.IO.Path]::GetFullPath($Manifest)
& (Join-Path $PSScriptRoot 'Resume-ProbeProject.ps1') -Manifest $manifestPath
$project = Get-Content -LiteralPath $manifestPath -Raw -Encoding UTF8 | ConvertFrom-Json
if ($Slot -notmatch '^claude-([1-9][0-9]*)$') { throw 'Slot must be a numbered Claude slot such as claude-1.' }
$number = [int]$Matches[1]
$slotData = @($project.slots | Where-Object { $_.name -eq $Slot -and $_.platform -eq 'claude' })
if ($slotData.Count -ne 1) { throw 'The requested Claude slot does not belong to this project.' }
$bindingPath = [string]$slotData[0].binding_path
if (-not (Test-Path -LiteralPath $bindingPath -PathType Leaf)) { throw 'The slot binding file is missing.' }
$binding = Get-Content -LiteralPath $bindingPath -Raw -Encoding UTF8 | ConvertFrom-Json
$uuidPattern = '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89aAbB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$'
if ($binding.binding -notmatch $uuidPattern -or $binding.project -ne $project.project_id -or $binding.platform -ne 'claude' -or $binding.native_id -notmatch $uuidPattern) { throw 'Binding project, platform, or native identity is invalid.' }

$inspectText = & $project.executable inspect --addr $project.addr --admin-file (Join-Path $project.directory 'admin.token') --project $project.project_id 2>$null
if ($LASTEXITCODE -ne 0) { throw 'Project inspect failed.' }
try { $inspect = ($inspectText -join [Environment]::NewLine) | ConvertFrom-Json } catch { throw 'Project inspect returned invalid JSON.' }
$members = @($inspect.bindings | Where-Object { $_.binding -eq $binding.binding -and $_.project -eq $project.project_id -and $_.platform -eq 'claude' -and $_.native_id -eq $binding.native_id })
if ($members.Count -ne 1) { throw 'The binding does not match an inspected member of this project.' }

$adapterPath = Join-Path $project.directory ($Slot + '-adapter.json')
if (-not (Test-Path -LiteralPath $adapterPath -PathType Leaf)) {
    & $project.executable adapter --addr $project.addr --admin-file (Join-Path $project.directory 'admin.token') --platform claude --binding $binding.binding --out $adapterPath
    if ($LASTEXITCODE -ne 0 -or -not (Test-Path -LiteralPath $adapterPath -PathType Leaf)) { throw 'Could not create the slot adapter.' }
}
$mcpPath = Join-Path $project.directory ($Slot + '-mcp.json')
$mcp = [ordered]@{ mcpServers = [ordered]@{ ('lab' + $number) = [ordered]@{ type = 'stdio'; command = [string]$project.executable; args = @('bridge','--addr',[string]$project.addr,'--adapter-file',$adapterPath) } } }
$encoding = New-Object System.Text.UTF8Encoding($false)
[System.IO.File]::WriteAllText($mcpPath, (ConvertTo-Json -InputObject $mcp -Depth 8) + [Environment]::NewLine, $encoding)
function Resolve-TeamClaudeCommand {
    $cmd = Get-Command claude.exe -ErrorAction SilentlyContinue
    if ($cmd -and $cmd.Source) { return [string]$cmd.Source }
    $localExe = Join-Path ([Environment]::GetFolderPath('UserProfile')) '.local\bin\claude.exe'
    if (Test-Path -LiteralPath $localExe -PathType Leaf) { return $localExe }
    $cmdShim = Get-Command claude.cmd -ErrorAction SilentlyContinue
    if ($cmdShim -and $cmdShim.Source) { return [string]$cmdShim.Source }
    if ($env:APPDATA) {
        $npmShim = Join-Path $env:APPDATA 'npm\claude.cmd'
        if (Test-Path -LiteralPath $npmShim -PathType Leaf) { return $npmShim }
    }
    throw '未找到 Claude Code 可执行文件（claude.exe 或 claude.cmd）。请先安装 Claude Code 并确认其已加入 PATH。'
}
$claudeExe = Resolve-TeamClaudeCommand
$args = @('--resume',[string]$binding.native_id,'--mcp-config',$mcpPath,'--dangerously-load-development-channels',('server:lab' + $number))
& $claudeExe @args
exit $LASTEXITCODE
