param(
    [Parameter(Mandatory = $true)][string]$Manifest,
    [switch]$EnableLogon,
    [switch]$DisableLogon,
    [switch]$EnableCodex
)

$ErrorActionPreference = 'Stop'
if ($EnableLogon -and $DisableLogon) { throw 'Choose only one logon action.' }

function ConvertTo-NativeArgumentString([string[]]$Arguments) {
    $quoted = foreach ($argument in $Arguments) {
        if ($argument.Length -gt 0 -and $argument -notmatch '[\s"]') { $argument; continue }
        $builder = New-Object System.Text.StringBuilder
        [void]$builder.Append('"'); $slashes = 0
        foreach ($character in $argument.ToCharArray()) {
            if ($character -eq '\') { $slashes++; continue }
            if ($character -eq '"') { [void]$builder.Append(('\' * (2 * $slashes + 1))); [void]$builder.Append('"'); $slashes = 0; continue }
            if ($slashes -gt 0) { [void]$builder.Append(('\' * $slashes)); $slashes = 0 }
            [void]$builder.Append($character)
        }
        if ($slashes -gt 0) { [void]$builder.Append(('\' * (2 * $slashes))) }
        [void]$builder.Append('"'); $builder.ToString()
    }
    return ($quoted -join ' ')
}

function Test-Listening([string]$Address) {
    $parts = $Address.Split(':'); $port = 0
    if ($parts.Length -ne 2 -or $parts[0] -ne '127.0.0.1' -or -not [int]::TryParse($parts[1], [ref]$port) -or $port -lt 1 -or $port -gt 65535) { throw 'Manifest address is invalid.' }
    $client = New-Object System.Net.Sockets.TcpClient
    try { $pending = $client.BeginConnect('127.0.0.1', $port, $null, $null); return ($pending.AsyncWaitHandle.WaitOne(250) -and $client.Connected) }
    catch { return $false }
    finally { $client.Close() }
}

function Test-ListeningProcess([string]$Address, [int]$ProcessId) {
    $port = [int]($Address.Split(':')[1])
    $owners = @(Get-NetTCPConnection -State Listen -LocalPort $port -ErrorAction SilentlyContinue | Select-Object -ExpandProperty OwningProcess -Unique)
    return ($owners.Count -eq 1 -and [int]$owners[0] -eq $ProcessId)
}

function Get-ManifestStartTime($Value) {
    if ($Value -is [DateTime]) { return $Value.ToUniversalTime() }
    return [DateTime]::Parse([string]$Value, [Globalization.CultureInfo]::InvariantCulture, [Globalization.DateTimeStyles]::RoundtripKind).ToUniversalTime()
}

function Get-LogonShellPath {
    return (Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe')
}

function Stop-StartedBrokerIfOwned($Candidate, [string]$Executable) {
    if ($null -eq $Candidate) { return }
    try {
        $current = Get-Process -Id $Candidate.Id -ErrorAction Stop
        $current.Refresh()
        if (-not $current.HasExited -and $current.Path -and [System.IO.Path]::GetFullPath($current.Path) -eq $Executable -and [Math]::Abs(($current.StartTime.ToUniversalTime() - $Candidate.StartTime.ToUniversalTime()).TotalSeconds) -le 2) {
            Stop-Process -Id $current.Id -Force -ErrorAction Stop
        }
    } catch { }
}

function Invoke-Inspect($projectData, [string]$adminPath) {
    & $projectData.executable inspect --addr $projectData.addr --admin-file $adminPath --project $projectData.project_id *> $null
    if ($LASTEXITCODE -ne 0) { throw 'agentlink inspect rejected the project or administrator credential.' }
}

$manifestPath = [System.IO.Path]::GetFullPath($Manifest)
if (-not (Test-Path -LiteralPath $manifestPath -PathType Leaf)) { throw "Manifest not found: $manifestPath" }
try { $project = Get-Content -LiteralPath $manifestPath -Raw -Encoding UTF8 | ConvertFrom-Json } catch { throw 'Manifest JSON is damaged.' }
$required = @('project_id','directory','executable','addr','broker_pid','broker_started_at','state_file')
foreach ($field in $required) { if ([string]::IsNullOrWhiteSpace([string]$project.$field)) { throw "Manifest is missing $field; legacy temporary projects cannot be resumed." } }
$startup = [Environment]::GetFolderPath('Startup')
$linkPath = Join-Path $startup ('AgentLink-Probe-' + [string]$project.project_id + '.lnk')
if ($DisableLogon) {
    if ([string]$project.project_id -notmatch '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89aAbB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$') { throw 'Manifest project ID is invalid.' }
    if (Test-Path -LiteralPath $linkPath -PathType Leaf) {
        $existing = (New-Object -ComObject WScript.Shell).CreateShortcut($linkPath)
        $expectedArguments = ConvertTo-NativeArgumentString @('-NoProfile','-File',(Join-Path $PSScriptRoot 'Resume-ProbeProject.ps1'),'-Manifest',$manifestPath)
        if ($existing.Description -ne ('AgentLink probe recovery: ' + [string]$project.project_id) -or $existing.TargetPath -ne (Get-LogonShellPath) -or $existing.Arguments -ne $expectedArguments) { throw 'The matching startup shortcut belongs to a different command; leaving it untouched.' }
        Remove-Item -LiteralPath $linkPath -Force
    }
    return
}
$directory = [System.IO.Path]::GetFullPath([string]$project.directory)
$exe = [System.IO.Path]::GetFullPath([string]$project.executable)
$statePath = [System.IO.Path]::GetFullPath([string]$project.state_file)
$adminPath = Join-Path $directory 'admin.token'
if ([System.IO.Path]::GetFullPath((Join-Path $directory 'public.json')) -ne $manifestPath -or -not (Test-Path -LiteralPath $exe -PathType Leaf) -or -not (Test-Path -LiteralPath $adminPath -PathType Leaf) -or -not (Test-Path -LiteralPath $statePath -PathType Leaf)) { throw 'Manifest paths or durable project files are invalid.' }
if (-not (Test-Path -LiteralPath $project.directory -PathType Container) -or (Split-Path -Leaf $directory) -ne [string]$project.project_id) { throw 'Original project directory is unavailable or does not match its project ID.' }
if (Test-Path -LiteralPath $linkPath -PathType Leaf) {
    $existing = (New-Object -ComObject WScript.Shell).CreateShortcut($linkPath)
    $expectedArguments = ConvertTo-NativeArgumentString @('-NoProfile','-File',(Join-Path $PSScriptRoot 'Resume-ProbeProject.ps1'),'-Manifest',$manifestPath)
    if ($existing.Description -ne ('AgentLink probe recovery: ' + [string]$project.project_id) -or $existing.TargetPath -ne (Get-LogonShellPath) -or $existing.Arguments -ne $expectedArguments) { throw 'The matching startup shortcut belongs to a different command; leaving it untouched.' }
}
$running = $false
$process = $null
try { $process = Get-Process -Id ([int]$project.broker_pid) -ErrorAction Stop; $process.Refresh(); $running = -not $process.HasExited } catch { $running = $false }
if ($running) {
    $sameProcess = $process.Path -and [System.IO.Path]::GetFullPath($process.Path) -eq $exe
    if ($sameProcess) {
        try {
            $expectedStart = Get-ManifestStartTime $project.broker_started_at
            $sameProcess = [Math]::Abs(($process.StartTime.ToUniversalTime() - $expectedStart).TotalSeconds) -le 2
        } catch { $sameProcess = $false }
    }
    if ($sameProcess) {
        if (-not (Test-ListeningProcess ([string]$project.addr) $process.Id)) { throw 'Recorded broker process does not own the listening address.' }
        Invoke-Inspect $project $adminPath
    } else { $running = $false }
}
if (-not $running) {
    if (Test-Listening ([string]$project.addr)) { throw 'The original address is occupied by another process.' }
    $createdBroker = $null
    $tempPath = $null
    $backupPath = $null
    try {
        $arguments = ConvertTo-NativeArgumentString @('serve','--addr',[string]$project.addr,'--admin-file',$adminPath,'--state-file',$statePath,'--restore')
        $createdBroker = Start-Process -FilePath $exe -ArgumentList $arguments -WindowStyle Hidden -PassThru
        $createdBroker.Refresh()
        $createdStartTime = $createdBroker.StartTime.ToUniversalTime()
        $ready = $false
        for ($attempt = 0; $attempt -lt 80; $attempt++) {
            $createdBroker.Refresh()
            if ($createdBroker.HasExited) { throw 'Restored broker exited before becoming ready.' }
            if (Test-Listening ([string]$project.addr)) { $ready = $true; break }
            Start-Sleep -Milliseconds 125
        }
        if (-not $ready -or -not (Test-ListeningProcess ([string]$project.addr) $createdBroker.Id)) { throw 'Restored broker did not own the listening address in time.' }
        Invoke-Inspect $project $adminPath
        $project.broker_pid = $createdBroker.Id
        $project.broker_started_at = $createdStartTime.ToString('o')
        $json = ConvertTo-Json -InputObject $project -Depth 12
        $encoding = New-Object -TypeName System.Text.UTF8Encoding -ArgumentList $false
        $tempPath = $manifestPath + '.tmp-' + [guid]::NewGuid().ToString('N')
        $backupPath = $manifestPath + '.bak-' + [guid]::NewGuid().ToString('N')
        [System.IO.File]::WriteAllText($tempPath, $json + [Environment]::NewLine, $encoding)
        [System.IO.File]::Replace($tempPath, $manifestPath, $backupPath)
        $createdBroker = $null
        if (Test-Path -LiteralPath $backupPath -PathType Leaf) { Remove-Item -LiteralPath $backupPath -Force }
    }
    catch {
        Stop-StartedBrokerIfOwned $createdBroker $exe
        throw
    }
    finally {
        if ($tempPath -and (Test-Path -LiteralPath $tempPath -PathType Leaf)) { Remove-Item -LiteralPath $tempPath -Force }
        if ($backupPath -and (Test-Path -LiteralPath $backupPath -PathType Leaf)) { Remove-Item -LiteralPath $backupPath -Force }
    }
}

$adapterPath = Join-Path $directory 'codex-adapter.json'
if ($EnableCodex -and -not (Test-Path -LiteralPath $adapterPath -PathType Leaf)) {
    & $exe adapter --addr $project.addr --admin-file $adminPath --platform codex --out $adapterPath *> $null
    if ($LASTEXITCODE -ne 0 -or -not (Test-Path -LiteralPath $adapterPath -PathType Leaf)) { throw 'Could not create the Codex adapter.' }
}
if (Test-Path -LiteralPath $adapterPath -PathType Leaf) {
    $existingBridge = Get-CimInstance Win32_Process -Filter "Name = 'agentlink.exe'" | Where-Object { $_.CommandLine -and $_.CommandLine.Contains($adapterPath) }
    if (-not $existingBridge) {
        $package = Get-AppxPackage -Name OpenAI.Codex | Select-Object -First 1
        if (-not $package) { throw 'OpenAI.Codex desktop package was not found.' }
        $codexPath = Join-Path $package.InstallLocation 'app\resources\codex.exe'
        if (-not (Test-Path -LiteralPath $codexPath -PathType Leaf)) { throw 'Desktop package codex.exe was not found.' }
        $bridgeArgs = ConvertTo-NativeArgumentString @('bridge','--addr',[string]$project.addr,'--adapter-file',$adapterPath,'--exe',$codexPath)
        $null = Start-Process -FilePath $exe -ArgumentList $bridgeArgs -WindowStyle Hidden -PassThru
    }
}

if ($EnableLogon) {
    $powershell = Get-LogonShellPath
    if (-not (Test-Path -LiteralPath $powershell -PathType Leaf)) { throw 'Windows PowerShell 5.1 was not found at its system path.' }
    $shell = New-Object -ComObject WScript.Shell
    $shortcut = $shell.CreateShortcut($linkPath)
    $shortcut.TargetPath = $powershell
    $shortcut.Arguments = ConvertTo-NativeArgumentString @('-NoProfile','-File',$PSCommandPath,'-Manifest',$manifestPath)
    $shortcut.WorkingDirectory = Split-Path -Parent $PSCommandPath
    $shortcut.Description = 'AgentLink probe recovery: ' + [string]$project.project_id
    $shortcut.Save()
}
