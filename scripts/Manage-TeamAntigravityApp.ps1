param(
    [Parameter(Mandatory)][ValidateSet('InstallBoth','InstallHook','RemoveHook','InstallSidecar','RemoveSidecar')][string]$Action,
    [string]$Workspace,
    [string]$Exe = (Join-Path $PSScriptRoot '..\bin\team\agentlink.exe'),
    [string]$ConfigRoot = (Join-Path ([Environment]::GetFolderPath('UserProfile')) '.gemini')
)

$ErrorActionPreference = 'Stop'

function ConvertTo-PlainValue($Value) {
    if ($null -eq $Value) { return $null }
    if ($Value -is [System.Management.Automation.PSCustomObject]) {
        $result = [ordered]@{}
        foreach ($property in $Value.PSObject.Properties) { $result[$property.Name] = ConvertTo-PlainValue $property.Value }
        return ,$result
    }
    if ($Value -is [System.Array]) {
        $result = @(); foreach ($item in $Value) { $result += ,(ConvertTo-PlainValue $item) }
        return ,$result
    }
    return $Value
}

function Get-DictionaryKeys([System.Collections.IDictionary]$Value) { return ,@($Value.psbase.Keys) }
function Get-DictionaryCount([System.Collections.IDictionary]$Value) { return [int]$Value.psbase.Count }
function Test-DictionaryKey([System.Collections.IDictionary]$Value, [string]$Key) { return $Value.psbase.Contains($Key) }
function Remove-DictionaryKey([System.Collections.IDictionary]$Value, [string]$Key) { $Value.psbase.Remove($Key) }

function Read-JsonObject([string]$Path, [switch]$Optional) {
    if (-not (Test-Path -LiteralPath $Path)) {
        if ($Optional) { return @{} }
        throw "Configuration file is missing: $Path"
    }
    $item = Get-Item -LiteralPath $Path -Force
    if ($item.PSIsContainer -or (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0)) { throw "Configuration path is not a regular file; preserving it: $Path" }
    $text = [IO.File]::ReadAllText($Path)
    if ([string]::IsNullOrWhiteSpace($text)) { throw "Configuration file is empty; preserving it: $Path" }
    try { $value = ConvertTo-PlainValue (ConvertFrom-Json -InputObject $text -ErrorAction Stop) } catch { throw "Cannot parse JSON; preserving it: $Path ($($_.Exception.Message))" }
    if ($value -isnot [System.Collections.IDictionary]) { throw "Configuration root must be an object; preserving it: $Path" }
    return $value
}

function Assert-JsonSafeDepth($Value, [string]$Path, [int]$Depth) {
    if ($Value -is [System.Collections.IDictionary] -or $Value -is [System.Array]) {
        if ($Depth -gt 30) { throw "Configuration value at $Path exceeds the supported JSON serialization depth (30); preserving existing data." }
        if ($Value -is [System.Collections.IDictionary]) {
            foreach ($key in (Get-DictionaryKeys $Value)) {
                Assert-JsonSafeDepth $Value[$key] ("$Path['{0}']" -f [string]$key) ($Depth + 1)
            }
        } else {
            for ($index = 0; $index -lt $Value.Length; $index++) {
                Assert-JsonSafeDepth $Value[$index] ("$Path[{0}]" -f $index) ($Depth + 1)
            }
        }
    }
}

function Write-JsonTransaction([System.Collections.IDictionary]$Values, [string[]]$RemovePaths = @()) {
    foreach ($path in (Get-DictionaryKeys $Values)) { Assert-JsonSafeDepth $Values[$path] '$' 1 }
    $records = @()
    foreach ($path in (Get-DictionaryKeys $Values)) {
        $parent = Split-Path -Parent $path
        if (-not (Test-Path -LiteralPath $parent -PathType Container)) { [void][IO.Directory]::CreateDirectory($parent) }
        $temp = Join-Path $parent ('.agentlink-' + [guid]::NewGuid().ToString('N') + '.tmp')
        $backup = Join-Path $parent ('.agentlink-' + [guid]::NewGuid().ToString('N') + '.bak')
        $json = ConvertTo-Json -InputObject $Values[$path] -Depth 30
        [IO.File]::WriteAllText($temp, $json + [Environment]::NewLine, (New-Object Text.UTF8Encoding($false)))
        $records += ,@{ Path = $path; Temp = $temp; Backup = $backup; Existed = (Test-Path -LiteralPath $path -PathType Leaf); Applied = $false; IsRemoval = $false; KeepBackup = $false }
    }
    foreach ($path in $RemovePaths) {
        $records += ,@{ Path = $path; Temp = $null; Backup = (Join-Path (Split-Path -Parent $path) ('.agentlink-' + [guid]::NewGuid().ToString('N') + '.bak')); Existed = $true; Applied = $false; IsRemoval = $true; KeepBackup = $false }
    }
    try {
        foreach ($record in $records) {
            if ($record.IsRemoval) { [IO.File]::Move($record.Path, $record.Backup) }
            elseif ($record.Existed) { [IO.File]::Replace($record.Temp, $record.Path, $record.Backup) }
            else { [IO.File]::Move($record.Temp, $record.Path) }
            $record.Applied = $true
        }
    } catch {
        $operationError = $_
        $rollbackErrors = @()
        foreach ($record in @($records | Where-Object { $_.Applied })) {
            try {
                if ($record.IsRemoval -and (Test-Path -LiteralPath $record.Backup -PathType Leaf)) { [IO.File]::Move($record.Backup, $record.Path) }
                elseif ($record.Existed -and (Test-Path -LiteralPath $record.Backup -PathType Leaf)) {
                    $rollback = Join-Path (Split-Path -Parent $record.Path) ('.agentlink-' + [guid]::NewGuid().ToString('N') + '.rollback')
                    [IO.File]::Replace($record.Backup, $record.Path, $rollback)
                    Remove-Item -LiteralPath $rollback -Force
                } elseif (-not $record.Existed -and (Test-Path -LiteralPath $record.Path -PathType Leaf)) { Remove-Item -LiteralPath $record.Path -Force }
            } catch {
                $record.KeepBackup = $true
                $rollbackErrors += ("$($record.Path): $($_.Exception.Message); backup preserved at $($record.Backup)")
            }
        }
        if ($rollbackErrors.Count -gt 0) { throw "Configuration update failed: $($operationError.Exception.Message). Rollback failed; recovery files were preserved: $($rollbackErrors -join ' | ')" }
        throw $operationError
    } finally {
        foreach ($record in $records) {
            if ($record.Temp -and (Test-Path -LiteralPath $record.Temp)) { Remove-Item -LiteralPath $record.Temp -Force }
            if (-not $record.KeepBackup -and (Test-Path -LiteralPath $record.Backup)) { Remove-Item -LiteralPath $record.Backup -Force }
        }
    }
}

function Get-ProgramPath([switch]$RequireExisting) {
    $program = [IO.Path]::GetFullPath($Exe)
    if ($program -match '["\r\n]') { throw 'Executable path contains characters unsafe for the native command line.' }
    if ($RequireExisting -and -not (Test-Path -LiteralPath $program -PathType Leaf)) { throw "AgentLink executable not found: $program" }
    return $program
}

function Assert-OrdinaryDirectories([string]$Path) {
    $fullPath = [IO.Path]::GetFullPath($Path)
    $current = [IO.Path]::GetPathRoot($fullPath)
    $relative = $fullPath.Substring($current.Length).TrimEnd('\')
    foreach ($part in $relative.Split('\')) {
        if (-not $part) { continue }
        $current = Join-Path $current $part
        if (Test-Path -LiteralPath $current) {
            $item = Get-Item -LiteralPath $current -Force
            if (-not $item.PSIsContainer -or (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0)) { throw "Configuration directory path is redirected or not a directory; preserving it: $current" }
        }
    }
}

function Assert-AgentLinkSidecarEntry([System.Collections.IDictionary]$Entry) {
    foreach ($name in (Get-DictionaryKeys $Entry)) {
        if ($name -cnotin @('enabled','projectId','schemaVersion')) { throw "config.json sidecars.agentlink-team contains unexpected user data '$name'; preserving it." }
        if ($name -ceq 'schemaVersion') {
            $value = $Entry[$name]
            if ($value -is [bool] -or ($value -isnot [int] -and $value -isnot [long] -and $value -isnot [short] -and $value -isnot [byte] -and $value -isnot [uint16] -and $value -isnot [uint32] -and $value -isnot [uint64]) -or $value -ne 1) {
                throw 'config.json sidecars.agentlink-team.schemaVersion must be the integer 1; preserving it.'
            }
        }
    }
}

function Test-ExactHook($Entry, [string]$Command) {
    if ($Entry -isnot [System.Collections.IDictionary] -or (Get-DictionaryCount $Entry) -ne 2) { return $false }
    foreach ($event in @('PreInvocation','Stop')) {
        if (-not (Test-DictionaryKey $Entry $event) -or @($Entry[$event]).Count -ne 1) { return $false }
        $handler = @($Entry[$event])[0]
        if ($handler -isnot [System.Collections.IDictionary] -or (Get-DictionaryCount $handler) -ne 3 -or [string]$handler['type'] -cne 'command' -or [string]$handler['command'] -cne $Command -or [int]$handler['timeout'] -ne 10) { return $false }
    }
    return $true
}

function Invoke-Hook {
    $workspacePath = [IO.Path]::GetFullPath($Workspace)
    if (-not (Test-Path -LiteralPath $workspacePath -PathType Container)) { throw "Workspace not found: $workspacePath" }
    $agents = Join-Path $workspacePath '.agents'
    if (Test-Path -LiteralPath $agents) {
        $item = Get-Item -LiteralPath $agents -Force
        if (-not $item.PSIsContainer -or (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0)) { throw 'The .agents path is not a regular directory; preserving it.' }
    }
    $path = Join-Path $agents 'hooks.json'
    $program = Get-ProgramPath -RequireExisting:($Action -eq 'InstallHook')
    $command = '"' + $program + '" team agy-event'
    $expected = @{ PreInvocation = @(@{ type = 'command'; command = $command; timeout = 10 }); Stop = @(@{ type = 'command'; command = $command; timeout = 10 }) }
    if ($Action -eq 'RemoveHook' -and -not (Test-Path -LiteralPath $path)) { Write-Output 'No workspace Hook file found.'; return }
    if ($Action -eq 'InstallHook' -and -not (Test-Path -LiteralPath $agents -PathType Container)) { [void][IO.Directory]::CreateDirectory($agents) }
    $root = Read-JsonObject $path -Optional:($Action -eq 'InstallHook')
    $key = 'agentlink-team'
    if ($Action -eq 'InstallHook') {
        if (Test-DictionaryKey $root $key) {
            if (Test-ExactHook $root[$key] $command) { Write-Output 'Workspace Hook is already configured.'; return }
            throw "Hook group '$key' conflicts with existing user data; preserving it."
        }
        $root[$key] = $expected
    } else {
        if (-not (Test-DictionaryKey $root $key)) { Write-Output 'No AgentLink workspace Hook found.'; return }
        if (-not (Test-ExactHook $root[$key] $command)) { throw "Hook group '$key' was changed or targets a different executable; preserving it." }
        Remove-DictionaryKey $root $key
    }
    $writes = @{}; $writes[$path] = $root
    Write-JsonTransaction $writes
    if ($Action -eq 'InstallHook') { Write-Output 'Installed workspace Hook for team agy-event.' } else { Write-Output 'Removed the matching workspace Hook.' }
}

function Invoke-Sidecar {
    $gemini = [IO.Path]::GetFullPath($ConfigRoot)
    $configDir = Join-Path $gemini 'config'
    $sidecarPath = Join-Path $configDir 'sidecars\agentlink-team\sidecar.json'
    $configPath = Join-Path $configDir 'config.json'
    Assert-OrdinaryDirectories (Split-Path -Parent $sidecarPath)
    Assert-OrdinaryDirectories $configDir
    $program = Get-ProgramPath -RequireExisting:($Action -eq 'InstallSidecar')
    $expected = @{ command = $program; args = @('team','agy-sidecar'); restart_policy = 'on-failure' }
    if ($Action -eq 'RemoveSidecar' -and -not (Test-Path -LiteralPath $sidecarPath)) { Write-Output 'No AgentLink Sidecar file found.'; return }
    $sidecarExists = Test-Path -LiteralPath $sidecarPath -PathType Leaf
    $sidecar = Read-JsonObject $sidecarPath -Optional:($Action -eq 'InstallSidecar')
    $config = Read-JsonObject $configPath -Optional:($Action -eq 'InstallSidecar')
    $sidecars = @{}
    if (Test-DictionaryKey $config 'sidecars') {
        if ($config['sidecars'] -isnot [System.Collections.IDictionary]) { throw 'config.json sidecars must be an object; preserving it.' }
        $sidecars = $config['sidecars']
    }
    $key = 'agentlink-team'
    if ($Action -eq 'InstallSidecar') {
        Assert-JsonSafeDepth $sidecar '$' 1
        Assert-JsonSafeDepth $config '$' 1
        if ($sidecarExists -and ((Get-DictionaryCount $sidecar) -ne 3 -or [string]$sidecar['command'] -cne $expected.command -or @($sidecar['args']).Count -ne 2 -or [string]$sidecar['args'][0] -cne 'team' -or [string]$sidecar['args'][1] -cne 'agy-sidecar' -or [string]$sidecar['restart_policy'] -cne 'on-failure')) { throw 'Existing AgentLink Sidecar file differs from the managed configuration; preserving it.' }
        if ((Test-DictionaryKey $sidecars $key) -and $sidecars[$key] -isnot [System.Collections.IDictionary]) { throw 'config.json sidecars.agentlink-team is not an object; preserving it.' }
        if (Test-DictionaryKey $sidecars $key) { Assert-AgentLinkSidecarEntry $sidecars[$key] }
        if (Test-DictionaryKey $sidecars 'cross-agent-lab') { Write-Output '检测到旧的 cross-agent-lab Sidecar 探针；本次不会修改它。建议确认无人使用后再停用旧探针。' }
        $entry = @{}
        if (Test-DictionaryKey $sidecars $key) { $entry = $sidecars[$key] }
        if ((Test-DictionaryKey $entry 'enabled') -and $entry['enabled'] -ne $true) { throw 'config.json sidecars.agentlink-team.enabled is not true; preserving it.' }
        $configNeedsWrite = -not (Test-Path -LiteralPath $configPath -PathType Leaf) -or -not (Test-DictionaryKey $entry 'enabled')
        $entry['enabled'] = $true
        $sidecars[$key] = $entry
        $config['sidecars'] = $sidecars
        $writes = @{}
        if (-not $sidecarExists) { $writes[$sidecarPath] = $expected }
        if ($configNeedsWrite) { $writes[$configPath] = $config }
    } else {
        if ((Get-DictionaryCount $sidecar) -ne 3 -or [string]$sidecar['command'] -cne $expected.command -or @($sidecar['args']).Count -ne 2 -or [string]$sidecar['args'][0] -cne 'team' -or [string]$sidecar['args'][1] -cne 'agy-sidecar' -or [string]$sidecar['restart_policy'] -cne 'on-failure') { throw 'AgentLink Sidecar file was changed or targets another executable; preserving it.' }
        if (-not (Test-DictionaryKey $sidecars $key) -or $sidecars[$key] -isnot [System.Collections.IDictionary] -or $sidecars[$key]['enabled'] -ne $true) { throw 'config.json sidecars.agentlink-team.enabled was changed or is missing; preserving both files.' }
        Assert-AgentLinkSidecarEntry $sidecars[$key]
        Remove-DictionaryKey $sidecars[$key] 'enabled'
        if ((Get-DictionaryCount $sidecars[$key]) -eq 0) { Remove-DictionaryKey $sidecars $key }
        if ((Get-DictionaryCount $sidecars) -eq 0) { Remove-DictionaryKey $config 'sidecars' } else { $config['sidecars'] = $sidecars }
        $writes = @{}; $writes[$configPath] = $config
        $removePaths = @($sidecarPath)
    }
    if ($Action -eq 'RemoveSidecar') { Write-JsonTransaction $writes $removePaths; Write-Output 'Removed shared AgentLink Sidecar configuration.' }
    else { Write-JsonTransaction $writes }
    if ($Action -eq 'InstallSidecar') { Write-Output 'Installed shared AgentLink Sidecar configuration.' }
}

function Invoke-InstallBoth {
    if ([string]::IsNullOrWhiteSpace($Workspace)) { throw 'Workspace is required for combined installation.' }
    $workspacePath = [IO.Path]::GetFullPath($Workspace)
    if (-not (Test-Path -LiteralPath $workspacePath -PathType Container)) { throw "Workspace not found: $workspacePath" }
    $agents = Join-Path $workspacePath '.agents'
    if (Test-Path -LiteralPath $agents) {
        $item = Get-Item -LiteralPath $agents -Force
        if (-not $item.PSIsContainer -or (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0)) { throw 'The .agents path is not a regular directory; preserving it.' }
    }
    $program = Get-ProgramPath -RequireExisting
    $hookPath = Join-Path $agents 'hooks.json'
    $command = '"' + $program + '" team agy-event'
    $expectedHook = @{ PreInvocation = @(@{ type = 'command'; command = $command; timeout = 10 }); Stop = @(@{ type = 'command'; command = $command; timeout = 10 }) }
    $hooks = Read-JsonObject $hookPath -Optional
    $hookNeedsWrite = -not (Test-DictionaryKey $hooks 'agentlink-team')
    if (Test-DictionaryKey $hooks 'agentlink-team') {
        if (-not (Test-ExactHook $hooks['agentlink-team'] $command)) { throw "Hook group 'agentlink-team' conflicts with existing user data; preserving it." }
    }

    $gemini = [IO.Path]::GetFullPath($ConfigRoot)
    $configDir = Join-Path $gemini 'config'
    $sidecarPath = Join-Path $configDir 'sidecars\agentlink-team\sidecar.json'
    $configPath = Join-Path $configDir 'config.json'
    Assert-OrdinaryDirectories (Split-Path -Parent $sidecarPath)
    Assert-OrdinaryDirectories $configDir
    $sidecarExists = Test-Path -LiteralPath $sidecarPath -PathType Leaf
    $sidecar = Read-JsonObject $sidecarPath -Optional
    $expectedSidecar = @{ command = $program; args = @('team','agy-sidecar'); restart_policy = 'on-failure' }
    if ($sidecarExists -and ((Get-DictionaryCount $sidecar) -ne 3 -or [string]$sidecar['command'] -cne $program -or @($sidecar['args']).Count -ne 2 -or [string]$sidecar['args'][0] -cne 'team' -or [string]$sidecar['args'][1] -cne 'agy-sidecar' -or [string]$sidecar['restart_policy'] -cne 'on-failure')) { throw 'Existing AgentLink Sidecar file differs from the managed configuration; preserving it.' }
    $config = Read-JsonObject $configPath -Optional
    $sidecars = @{}
    if (Test-DictionaryKey $config 'sidecars') {
        if ($config['sidecars'] -isnot [System.Collections.IDictionary]) { throw 'config.json sidecars must be an object; preserving it.' }
        $sidecars = $config['sidecars']
    }
    if ((Test-DictionaryKey $sidecars 'agentlink-team') -and $sidecars['agentlink-team'] -isnot [System.Collections.IDictionary]) { throw 'config.json sidecars.agentlink-team is not an object; preserving it.' }
    if (Test-DictionaryKey $sidecars 'agentlink-team') { Assert-AgentLinkSidecarEntry $sidecars['agentlink-team'] }
    if (Test-DictionaryKey $sidecars 'cross-agent-lab') { Write-Output '检测到旧的 cross-agent-lab Sidecar 探针；本次不会修改它。建议确认无人使用后再停用旧探针。' }
    $entry = @{}
    if (Test-DictionaryKey $sidecars 'agentlink-team') { $entry = $sidecars['agentlink-team'] }
    if ((Test-DictionaryKey $entry 'enabled') -and $entry['enabled'] -ne $true) { throw 'config.json sidecars.agentlink-team.enabled is not true; preserving it.' }
    Assert-JsonSafeDepth $hooks '$' 1
    Assert-JsonSafeDepth $sidecar '$' 1
    Assert-JsonSafeDepth $config '$' 1
    $configNeedsWrite = -not (Test-Path -LiteralPath $configPath -PathType Leaf) -or -not (Test-DictionaryKey $entry 'enabled')
    $sidecarNeedsWrite = -not $sidecarExists
    if ($hookNeedsWrite) { $hooks['agentlink-team'] = $expectedHook }
    $entry['enabled'] = $true
    $sidecars['agentlink-team'] = $entry
    $config['sidecars'] = $sidecars
    if (-not (Test-Path -LiteralPath $agents -PathType Container)) { [void][IO.Directory]::CreateDirectory($agents) }
    $writes = @{}
    if ($hookNeedsWrite) { $writes[$hookPath] = $hooks }
    if ($sidecarNeedsWrite) { $writes[$sidecarPath] = $expectedSidecar }
    if ($configNeedsWrite) { $writes[$configPath] = $config }
    if ((Get-DictionaryCount $writes) -gt 0) { Write-JsonTransaction $writes }
    Write-Output 'Installed workspace Hook and shared Sidecar configuration.'
}

if ($Action -in @('InstallBoth','InstallHook','RemoveHook') -and [string]::IsNullOrWhiteSpace($Workspace)) { throw 'Workspace is required for Hook actions.' }
if ($Action -eq 'InstallBoth') { Invoke-InstallBoth }
elseif ($Action -in @('InstallHook','RemoveHook')) { Invoke-Hook }
else { Invoke-Sidecar }
