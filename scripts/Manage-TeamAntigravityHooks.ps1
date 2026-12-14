param(
    [Parameter(Mandatory)][string]$Workspace,
    [Parameter(Mandatory)][guid]$Project,
    [string]$Exe = (Join-Path $PSScriptRoot '..\bin\team\agentlink.exe'),
    [switch]$Remove
)

$ErrorActionPreference = 'Stop'

function ConvertTo-PlainObject($Value) {
    if ($null -eq $Value) { return $null }
    if ($Value -is [System.Management.Automation.PSCustomObject]) {
        $result = @{}
        foreach ($property in $Value.PSObject.Properties) { $result[$property.Name] = ConvertTo-PlainObject $property.Value }
        return ,$result
    }
    if ($Value -is [System.Array]) { $items = @(); foreach ($item in $Value) { $items += ,(ConvertTo-PlainObject $item) }; return ,$items }
    return $Value
}

function Get-AgentLinkHookConfig([string]$AgentLinkExe, [guid]$ProjectID) {
    $program = [System.IO.Path]::GetFullPath($AgentLinkExe)
    if (-not (Test-Path -LiteralPath $program -PathType Leaf)) { throw "AgentLink executable not found: $program" }
    if ($program -match '["\r\n]') { throw 'Executable path contains characters unsafe for the native command line.' }
    $quoted = '"' + $program + '"'
    $command = "$quoted team agy-presence --project $($ProjectID.ToString('D'))"
    $handler = @{ type = 'command'; command = $command; timeout = 5 }
    return @{ 'agentlink-presence' = @{ PreInvocation = @($handler); Stop = @($handler) } }
}

function Update-AgentLinkHookFile([string]$Path, [string]$AgentLinkExe, [guid]$ProjectID, [switch]$RemoveEntry) {
    $fullPath = [System.IO.Path]::GetFullPath($Path)
    $config = Get-AgentLinkHookConfig $AgentLinkExe $ProjectID
    $ownedKey = 'agentlink-presence'
    $existing = @{}
    if (Test-Path -LiteralPath $fullPath -PathType Leaf) {
        $text = [System.IO.File]::ReadAllText($fullPath)
        if ([string]::IsNullOrWhiteSpace($text)) { throw 'Existing hooks.json is empty; preserving it.' }
        try { $existing = ConvertTo-PlainObject (ConvertFrom-Json -InputObject $text -ErrorAction Stop) } catch { throw "Cannot parse hooks.json; preserving it: $($_.Exception.Message)" }
        if ($existing -isnot [System.Collections.IDictionary]) { throw 'hooks.json root must be an object; preserving it.' }
    }
    if ($RemoveEntry) {
        if (-not $existing.Contains($ownedKey)) { return $false }
        $expected = $config[$ownedKey]
        $current = $existing[$ownedKey]
        foreach ($event in @('PreInvocation','Stop')) {
            if ($current -isnot [System.Collections.IDictionary] -or -not $current.Contains($event)) { throw 'The AgentLink hook key has an unexpected shape; preserving it.' }
            $matched = $false
            $kept = @()
            foreach ($handler in @($current[$event])) {
                $isOwned = $handler -is [System.Collections.IDictionary] -and [string]$handler.type -eq 'command' -and [string]$handler.command -ceq [string]$expected[$event][0].command -and [int]$handler.timeout -eq 5 -and $handler.Count -eq 3
                if ($isOwned) { $matched = $true } else { $kept += ,$handler }
            }
            if (-not $matched) { return $false }
            if ($kept.Count -gt 0) { $current[$event] = $kept } else { $current.Remove($event) }
        }
        if ($current.Count -eq 0) { $existing.Remove($ownedKey) }
    } else {
        if ($existing.Contains($ownedKey)) { throw "Hook name '$ownedKey' already exists; preserving hooks.json." }
        $existing[$ownedKey] = $config[$ownedKey]
    }
    $parent = Split-Path -Parent $fullPath
    if (-not (Test-Path -LiteralPath $parent -PathType Container)) { throw "Workspace hook directory does not exist: $parent" }
    $tmp = Join-Path $parent ('.hooks-' + [guid]::NewGuid().ToString('N') + '.tmp')
    $backup = Join-Path $parent ('.hooks-' + [guid]::NewGuid().ToString('N') + '.bak')
    try {
        $json = ConvertTo-Json -InputObject $existing -Depth 20
        [System.IO.File]::WriteAllText($tmp, $json + [Environment]::NewLine, (New-Object System.Text.UTF8Encoding($false)))
        if (Test-Path -LiteralPath $fullPath -PathType Leaf) { [System.IO.File]::Replace($tmp, $fullPath, $backup); Remove-Item -LiteralPath $backup -Force }
        else { [System.IO.File]::Move($tmp, $fullPath) }
    } finally {
        if (Test-Path -LiteralPath $tmp) { Remove-Item -LiteralPath $tmp -Force }
        if (Test-Path -LiteralPath $backup) { Remove-Item -LiteralPath $backup -Force }
    }
    return $true
}

function Invoke-AgentLinkHookManagement {
    $workspacePath = [System.IO.Path]::GetFullPath($Workspace)
    if (-not (Test-Path -LiteralPath $workspacePath -PathType Container)) { throw "Workspace not found: $workspacePath" }
    $hooksDir = Join-Path $workspacePath '.agents'
    if (Test-Path -LiteralPath $hooksDir) {
        $directoryInfo = Get-Item -LiteralPath $hooksDir -Force
        if (($directoryInfo.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0 -or -not $directoryInfo.PSIsContainer) { throw 'The .agents path is a reparse point or not a directory; preserving it.' }
    }
    if (-not (Test-Path -LiteralPath $hooksDir -PathType Container)) {
        if ($Remove) { Write-Output 'No AgentLink hook directory found.'; return }
        [void][System.IO.Directory]::CreateDirectory($hooksDir)
    }
    $file = Join-Path $hooksDir 'hooks.json'
    if (Test-Path -LiteralPath $file) {
        $fileInfo = Get-Item -LiteralPath $file -Force
        if (($fileInfo.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0 -or $fileInfo.PSIsContainer) { throw 'hooks.json is a reparse point or not a regular file; preserving it.' }
    }
    if (Update-AgentLinkHookFile -Path $file -AgentLinkExe $Exe -ProjectID $Project -RemoveEntry:$Remove) {
        if ($Remove) { Write-Output 'Removed only the matching AgentLink hook entry.' } else { Write-Output 'Added the opt-in AgentLink hook entry.' }
    } else { Write-Output 'No complete matching hook pair found. Existing settings preserved.' }
}

if ($MyInvocation.InvocationName -ne '.') { Invoke-AgentLinkHookManagement }
