$ErrorActionPreference = 'Stop'
$root = Join-Path ([IO.Path]::GetTempPath()) ('AgentLink Antigravity app test-' + [guid]::NewGuid().ToString('N'))
$workspace = Join-Path $root 'workspace with spaces'
$agents = Join-Path $workspace '.agents'
$hooks = Join-Path $agents 'hooks.json'
$exe = Join-Path $root 'portable agentlink.exe'
$configRoot = Join-Path $root 'gemini config root'
$configDir = Join-Path $configRoot 'config'
$sidecarPath = Join-Path $configDir 'sidecars\agentlink-team\sidecar.json'
$configPath = Join-Path $configDir 'config.json'
[void][IO.Directory]::CreateDirectory($agents)
[IO.File]::WriteAllText($exe, 'fixture')

function Invoke-AppConfig([string]$Action) {
    & (Join-Path $PSScriptRoot 'Manage-TeamAntigravityApp.ps1') -Action $Action -Workspace $workspace -Exe $exe -ConfigRoot $configRoot | Out-Null
}
function Assert-True([bool]$Condition, [string]$Message) { if (-not $Condition) { throw $Message } }
function Read-Json([string]$Path) { return (Get-Content -LiteralPath $Path -Encoding UTF8 -Raw | ConvertFrom-Json) }
function New-NestedObject([int]$Wrappers) {
    $value = @{ preservedLeaf = 'boundary-value' }
    for ($index = 0; $index -lt $Wrappers; $index++) { $value = @{ next = $value } }
    return $value
}
function Assert-NoTransactionTemps {
    $temps = @(Get-ChildItem -LiteralPath $root -Filter '.agentlink-*.tmp' -File -Recurse -ErrorAction SilentlyContinue)
    Assert-True ($temps.Count -eq 0) 'A rejected configuration left a transaction temp file.'
}

try {
    $foreignHooks = '{"other-hook":{"Stop":[{"type":"command","command":"keep","timeout":3}]},"metadata":{"keep":true}}'
    [IO.File]::WriteAllText($hooks, $foreignHooks, (New-Object Text.UTF8Encoding($false)))
    Invoke-AppConfig 'InstallHook'
    $installedHooks = Read-Json $hooks
    $expectedCommand = '"' + [IO.Path]::GetFullPath($exe) + '" team agy-event'
    $hookGroup = $installedHooks.'agentlink-team'
    foreach ($event in @('PreInvocation','Stop')) {
        $handler = $hookGroup.$event
        Assert-True ($handler.Count -eq 1 -and $handler[0].type -ceq 'command' -and $handler[0].command -ceq $expectedCommand -and $handler[0].timeout -eq 10) "Unexpected $event hook configuration."
    }
    Assert-True ($installedHooks.'other-hook' -and $installedHooks.metadata.keep) 'Hook install changed foreign workspace data.'
    $installedHookText = [IO.File]::ReadAllText($hooks)
    Invoke-AppConfig 'InstallHook'
    Assert-True ([IO.File]::ReadAllText($hooks) -ceq $installedHookText) 'Repeated Hook install was not idempotent.'
    Invoke-AppConfig 'RemoveHook'
    $removedHooks = Read-Json $hooks
    Assert-True (-not $removedHooks.'agentlink-team' -and $removedHooks.'other-hook' -and $removedHooks.metadata.keep) 'Hook removal changed foreign data or left its own entry.'
    Invoke-AppConfig 'RemoveHook'

    $conflict = '{"agentlink-team":{"PreInvocation":[]},"other-hook":{"keep":true}}'
    [IO.File]::WriteAllText($hooks, $conflict, (New-Object Text.UTF8Encoding($false)))
    $blocked = $false
    try { Invoke-AppConfig 'InstallHook' } catch { $blocked = $true }
    Assert-True ($blocked -and [IO.File]::ReadAllText($hooks) -ceq $conflict) 'Conflicting Hook entry was overwritten.'
    $blocked = $false
    try { Invoke-AppConfig 'RemoveHook' } catch { $blocked = $true }
    Assert-True ($blocked -and [IO.File]::ReadAllText($hooks) -ceq $conflict) 'Modified Hook entry was removed.'

    [void][IO.Directory]::CreateDirectory($configDir)
    $originalConfig = '{"theme":"dark","sidecars":{"cross-agent-lab":{"enabled":true,"projectId":"lab-42"},"other-app":{"enabled":false}}}'
    [IO.File]::WriteAllText($configPath, $originalConfig, (New-Object Text.UTF8Encoding($false)))
    Invoke-AppConfig 'InstallSidecar'
    $installedConfig = Read-Json $configPath
    Assert-True ($installedConfig.theme -ceq 'dark' -and $installedConfig.sidecars.'cross-agent-lab'.enabled -eq $true -and $installedConfig.sidecars.'cross-agent-lab'.projectId -ceq 'lab-42' -and $installedConfig.sidecars.'other-app'.enabled -eq $false -and $installedConfig.sidecars.'agentlink-team'.enabled -eq $true) 'Sidecar install changed unrelated config or omitted enablement.'
    $sidecar = Read-Json $sidecarPath
    Assert-True ($sidecar.command -ceq [IO.Path]::GetFullPath($exe) -and $sidecar.args.Count -eq 2 -and $sidecar.args[0] -ceq 'team' -and $sidecar.args[1] -ceq 'agy-sidecar' -and $sidecar.restart_policy -ceq 'on-failure') 'Sidecar configuration does not match the required command.'
    $installedConfigText = [IO.File]::ReadAllText($configPath)
    $installedSidecarText = [IO.File]::ReadAllText($sidecarPath)
    Invoke-AppConfig 'InstallSidecar'
    Assert-True ([IO.File]::ReadAllText($configPath) -ceq $installedConfigText -and [IO.File]::ReadAllText($sidecarPath) -ceq $installedSidecarText) 'Repeated Sidecar install was not idempotent.'

    # Existing semantic matches with user formatting/order are read-only.
    $formattedConfig = "{`n  `"sidecars`": {`n    `"other-app`": { `"enabled`": false },`n    `"agentlink-team`": { `"projectId`": `"keep-me`", `"enabled`": true, `"schemaVersion`": 1 },`n    `"cross-agent-lab`": { `"projectId`": `"lab-42`", `"enabled`": true }`n  },`n  `"theme`": `"dark`"`n}"
    $escapedExe = [IO.Path]::GetFullPath($exe).Replace('\', '\\')
    $formattedSidecar = "{`n  `"restart_policy`": `"on-failure`",`n  `"args`": [ `"team`", `"agy-sidecar`" ],`n  `"command`": `"$escapedExe`"`n}"
    [IO.File]::WriteAllText($configPath, $formattedConfig, (New-Object Text.UTF8Encoding($false)))
    [IO.File]::WriteAllText($sidecarPath, $formattedSidecar, (New-Object Text.UTF8Encoding($false)))
    $fixedTime = [DateTime]::SpecifyKind([DateTime]::new(2001, 2, 3, 4, 5, 6), [DateTimeKind]::Utc)
    [IO.File]::SetLastWriteTimeUtc($configPath, $fixedTime)
    [IO.File]::SetLastWriteTimeUtc($sidecarPath, $fixedTime)
    $formattedConfigBytes = [IO.File]::ReadAllBytes($configPath)
    $formattedSidecarBytes = [IO.File]::ReadAllBytes($sidecarPath)
    $formattedConfigTime = [IO.File]::GetLastWriteTimeUtc($configPath)
    $formattedSidecarTime = [IO.File]::GetLastWriteTimeUtc($sidecarPath)
    Invoke-AppConfig 'InstallSidecar'
    Assert-True ([Linq.Enumerable]::SequenceEqual([byte[]]$formattedConfigBytes, [byte[]][IO.File]::ReadAllBytes($configPath)) -and [Linq.Enumerable]::SequenceEqual([byte[]]$formattedSidecarBytes, [byte[]][IO.File]::ReadAllBytes($sidecarPath)) -and [IO.File]::GetLastWriteTimeUtc($configPath) -eq $formattedConfigTime -and [IO.File]::GetLastWriteTimeUtc($sidecarPath) -eq $formattedSidecarTime) 'A matching Sidecar install rewrote formatted config bytes or timestamps.'

    # If config is already enabled and only sidecar.json is missing, add only that file.
    Remove-Item -LiteralPath $sidecarPath -Force
    $configBeforeMissingSidecar = [IO.File]::ReadAllBytes($configPath)
    [IO.File]::SetLastWriteTimeUtc($configPath, $fixedTime)
    $configTimeBeforeMissingSidecar = [IO.File]::GetLastWriteTimeUtc($configPath)
    Invoke-AppConfig 'InstallSidecar'
    Assert-True ((Test-Path -LiteralPath $sidecarPath -PathType Leaf) -and [Linq.Enumerable]::SequenceEqual([byte[]]$configBeforeMissingSidecar, [byte[]][IO.File]::ReadAllBytes($configPath)) -and [IO.File]::GetLastWriteTimeUtc($configPath) -eq $configTimeBeforeMissingSidecar) 'Install did not add only the missing Sidecar file.'
    Invoke-AppConfig 'RemoveSidecar'
    $removedConfig = Read-Json $configPath
    Assert-True ($removedConfig.sidecars.'agentlink-team'.projectId -ceq 'keep-me' -and $removedConfig.sidecars.'agentlink-team'.schemaVersion -eq 1 -and -not $removedConfig.sidecars.'agentlink-team'.enabled -and $removedConfig.sidecars.'cross-agent-lab'.projectId -ceq 'lab-42' -and $removedConfig.sidecars.'other-app'.enabled -eq $false -and -not (Test-Path -LiteralPath $sidecarPath)) 'Sidecar removal changed unrelated config or failed to preserve schemaVersion.'
    Invoke-AppConfig 'RemoveSidecar'

    $configWithProject = '{"sidecars":{"agentlink-team":{"projectId":"auto-added"},"cross-agent-lab":{"enabled":true}}}'
    [IO.File]::WriteAllText($configPath, $configWithProject, (New-Object Text.UTF8Encoding($false)))
    [IO.File]::WriteAllText($sidecarPath, $formattedSidecar, (New-Object Text.UTF8Encoding($false)))
    $sidecarBeforeMissingEnabled = [IO.File]::ReadAllBytes($sidecarPath)
    [IO.File]::SetLastWriteTimeUtc($sidecarPath, $fixedTime)
    $sidecarTimeBeforeMissingEnabled = [IO.File]::GetLastWriteTimeUtc($sidecarPath)
    Invoke-AppConfig 'InstallSidecar'
    $projectConfig = Read-Json $configPath
    Assert-True ($projectConfig.sidecars.'agentlink-team'.enabled -eq $true -and $projectConfig.sidecars.'agentlink-team'.projectId -ceq 'auto-added' -and [Linq.Enumerable]::SequenceEqual([byte[]]$sidecarBeforeMissingEnabled, [byte[]][IO.File]::ReadAllBytes($sidecarPath)) -and [IO.File]::GetLastWriteTimeUtc($sidecarPath) -eq $sidecarTimeBeforeMissingEnabled) 'Install did not enable the App-added projectId while preserving the existing Sidecar file.'
    Invoke-AppConfig 'RemoveSidecar'
    $projectConfig = Read-Json $configPath
    Assert-True ($projectConfig.sidecars.'agentlink-team'.projectId -ceq 'auto-added' -and -not $projectConfig.sidecars.'agentlink-team'.enabled) 'Removal failed to preserve App-added projectId.'

    [IO.File]::WriteAllText($configPath, '{"sidecars":{"agentlink-team":{"enabled":true}}}', (New-Object Text.UTF8Encoding($false)))
    Invoke-AppConfig 'InstallSidecar'
    $edited = Read-Json $configPath
    $edited.sidecars.'agentlink-team' | Add-Member -NotePropertyName customNote -NotePropertyValue 'user edit'
    [IO.File]::WriteAllText($configPath, (ConvertTo-Json $edited -Depth 10), (New-Object Text.UTF8Encoding($false)))
    $beforeModifiedRemove = [IO.File]::ReadAllText($configPath)
    $blocked = $false
    try { Invoke-AppConfig 'RemoveSidecar' } catch { $blocked = $true }
    Assert-True ($blocked -and [IO.File]::ReadAllText($configPath) -ceq $beforeModifiedRemove -and (Test-Path -LiteralPath $sidecarPath)) 'Removal altered a user-modified managed entry.'
    Remove-Item -LiteralPath $sidecarPath -Force

    $blockedSidecar = '{"sidecars":{"agentlink-team":{"enabled":false},"cross-agent-lab":{"enabled":true}}}'
    [IO.File]::WriteAllText($configPath, $blockedSidecar, (New-Object Text.UTF8Encoding($false)))
    $blocked = $false
    try { Invoke-AppConfig 'InstallSidecar' } catch { $blocked = $true }
    Assert-True ($blocked -and [IO.File]::ReadAllText($configPath) -ceq $blockedSidecar -and -not (Test-Path -LiteralPath $sidecarPath)) ("Conflicting Sidecar enablement was overwritten or partially installed. blocked=$blocked sidecarExists=$(Test-Path -LiteralPath $sidecarPath) config=$([IO.File]::ReadAllText($configPath))")

    [IO.File]::WriteAllText($hooks, $foreignHooks, (New-Object Text.UTF8Encoding($false)))
    $blocked = $false
    try { Invoke-AppConfig 'InstallBoth' } catch { $blocked = $true }
    Assert-True ($blocked -and [IO.File]::ReadAllText($hooks) -ceq $foreignHooks -and -not (Test-Path -LiteralPath $sidecarPath)) 'Combined installation partially configured the workspace before detecting the Sidecar conflict.'
    $combinedConfig = '{"theme":"dark","sidecars":{"cross-agent-lab":{"enabled":true}}}'
    [IO.File]::WriteAllText($configPath, $combinedConfig, (New-Object Text.UTF8Encoding($false)))
    Invoke-AppConfig 'InstallBoth'
    Assert-True ((Read-Json $hooks).'agentlink-team' -and (Read-Json $sidecarPath).args[1] -ceq 'agy-sidecar' -and (Read-Json $configPath).sidecars.'agentlink-team'.enabled -eq $true) 'Combined installation did not configure both workspace and shared Sidecar.'
    $combinedFiles = @($hooks, $sidecarPath, $configPath)
    $combinedBytes = @{}; $combinedTimes = @{}
    foreach ($file in $combinedFiles) { $combinedBytes[$file] = [IO.File]::ReadAllBytes($file); $combinedTimes[$file] = [IO.File]::GetLastWriteTimeUtc($file) }
    Invoke-AppConfig 'InstallBoth'
    foreach ($file in $combinedFiles) {
        Assert-True ([Linq.Enumerable]::SequenceEqual([byte[]]$combinedBytes[$file], [byte[]][IO.File]::ReadAllBytes($file)) -and [IO.File]::GetLastWriteTimeUtc($file) -eq $combinedTimes[$file]) "Repeated InstallBoth rewrote matching file: $file"
    }
    # Updating config.json succeeds first. A locked sidecar then forces rollback.
    $oldConfig = [IO.File]::ReadAllText($configPath)
    $oldSidecar = [IO.File]::ReadAllText($sidecarPath)
    $locked = [IO.File]::Open($sidecarPath, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::Read)
    $blocked = $false
    try { Invoke-AppConfig 'RemoveSidecar' } catch { $blocked = $true } finally { $locked.Dispose() }
    Assert-True ($blocked -and [IO.File]::ReadAllText($configPath) -ceq $oldConfig -and [IO.File]::ReadAllText($sidecarPath) -ceq $oldSidecar) 'A failed Sidecar removal did not restore the original shared configuration.'
    Invoke-AppConfig 'RemoveSidecar'
    Assert-True (-not (Test-Path -LiteralPath $sidecarPath)) 'Removal after unlocking failed.'

    # 30 container levels are safe for the existing ConvertTo-Json -Depth 30.
    $boundaryConfig = @{ metadata = (New-NestedObject 28); sidecars = @{ 'cross-agent-lab' = @{ enabled = $true } } }
    [IO.File]::WriteAllText($configPath, (ConvertTo-Json -InputObject $boundaryConfig -Depth 40), (New-Object Text.UTF8Encoding($false)))
    Invoke-AppConfig 'InstallSidecar'
    $boundaryValue = (Read-Json $configPath).metadata
    for ($index = 0; $index -lt 28; $index++) { $boundaryValue = $boundaryValue.next }
    Assert-True ($boundaryValue.preservedLeaf -ceq 'boundary-value') 'The 30-level boundary value changed during serialization.'
    Invoke-AppConfig 'RemoveSidecar'

    # InstallBoth must preflight every destination before writing any temp or replacing a file.
    $deepObject = @{ keys = @(); count = 0; metadata = (New-NestedObject 29); sidecars = @{ 'cross-agent-lab' = @{ enabled = $true } } }
    $deepObjectText = ConvertTo-Json -InputObject $deepObject -Depth 40
    [IO.File]::WriteAllText($configPath, $deepObjectText, (New-Object Text.UTF8Encoding($false)))
    $beforeDeepObject = [IO.File]::ReadAllBytes($configPath)
    $hooksBeforeDeepObject = [IO.File]::ReadAllBytes($hooks)
    $blocked = $false; $depthError = ''
    try { Invoke-AppConfig 'InstallBoth' } catch { $blocked = $true; $depthError = $_.Exception.Message }
    Assert-True ($blocked -and $depthError -match '\$.*metadata' -and $depthError -notmatch 'boundary-value' -and [Linq.Enumerable]::SequenceEqual([byte[]]$beforeDeepObject, [byte[]][IO.File]::ReadAllBytes($configPath)) -and [Linq.Enumerable]::SequenceEqual([byte[]]$hooksBeforeDeepObject, [byte[]][IO.File]::ReadAllBytes($hooks)) -and -not (Test-Path -LiteralPath $sidecarPath)) 'An over-depth dictionary was not rejected without changing source files or partially installing.'
    Assert-NoTransactionTemps

    # Unexpected user fields named like collection members are still detected as fields.
    $invalidEntryConfig = '{"sidecars":{"agentlink-team":{"enabled":true,"count":0}}}'
    $invalidEntrySidecar = @{ command = [IO.Path]::GetFullPath($exe); args = @('team','agy-sidecar'); restart_policy = 'on-failure' }
    [IO.File]::WriteAllText($configPath, $invalidEntryConfig, (New-Object Text.UTF8Encoding($false)))
    [void][IO.Directory]::CreateDirectory((Split-Path -Parent $sidecarPath))
    [IO.File]::WriteAllText($sidecarPath, (ConvertTo-Json -InputObject $invalidEntrySidecar -Depth 10), (New-Object Text.UTF8Encoding($false)))
    $beforeInvalidEntryConfig = [IO.File]::ReadAllBytes($configPath)
    $beforeInvalidEntrySidecar = [IO.File]::ReadAllBytes($sidecarPath)
    $blocked = $false
    try { Invoke-AppConfig 'RemoveSidecar' } catch { $blocked = $_.Exception.Message -match 'unexpected user data' }
    Assert-True ($blocked -and [Linq.Enumerable]::SequenceEqual([byte[]]$beforeInvalidEntryConfig, [byte[]][IO.File]::ReadAllBytes($configPath)) -and [Linq.Enumerable]::SequenceEqual([byte[]]$beforeInvalidEntrySidecar, [byte[]][IO.File]::ReadAllBytes($sidecarPath))) 'Removal did not reject an unexpected count field while preserving both files.'
    Assert-NoTransactionTemps
    Remove-Item -LiteralPath $sidecarPath -Force

    # Antigravity adds only the exact integer schemaVersion 1; all other forms are preserved and rejected.
    [IO.File]::WriteAllText($configPath, '{"sidecars":{"cross-agent-lab":{"enabled":true}}}', (New-Object Text.UTF8Encoding($false)))
    Invoke-AppConfig 'InstallBoth'
    $invalidSchemaValues = @(
        [pscustomobject]@{ Name = 'boolean'; Value = 'true' },
        [pscustomobject]@{ Name = 'string'; Value = '"1"' },
        [pscustomobject]@{ Name = 'unsupported version'; Value = '2' },
        [pscustomobject]@{ Name = 'non-integer number'; Value = '1.0' },
        [pscustomobject]@{ Name = 'case variant'; Value = '1'; Key = 'SchemaVersion' }
    )
    foreach ($schemaCase in $invalidSchemaValues) {
        $schemaKey = if ($schemaCase.Key) { $schemaCase.Key } else { 'schemaVersion' }
        $invalidSchemaConfig = '{"sidecars":{"agentlink-team":{"enabled":true,"' + $schemaKey + '":' + $schemaCase.Value + '}}}'
        [IO.File]::WriteAllText($configPath, $invalidSchemaConfig, (New-Object Text.UTF8Encoding($false)))
        foreach ($action in @('InstallSidecar','InstallBoth','RemoveSidecar')) {
            $beforeSchemaConfig = [IO.File]::ReadAllBytes($configPath)
            $beforeSchemaSidecar = [IO.File]::ReadAllBytes($sidecarPath)
            $beforeSchemaHooks = [IO.File]::ReadAllBytes($hooks)
            $blocked = $false
            try { Invoke-AppConfig $action } catch { $blocked = $true }
            Assert-True ($blocked -and [Linq.Enumerable]::SequenceEqual([byte[]]$beforeSchemaConfig, [byte[]][IO.File]::ReadAllBytes($configPath)) -and [Linq.Enumerable]::SequenceEqual([byte[]]$beforeSchemaSidecar, [byte[]][IO.File]::ReadAllBytes($sidecarPath)) -and [Linq.Enumerable]::SequenceEqual([byte[]]$beforeSchemaHooks, [byte[]][IO.File]::ReadAllBytes($hooks))) "$action accepted $($schemaCase.Name) schemaVersion or changed configuration."
            Assert-NoTransactionTemps
        }
    }
    [IO.File]::WriteAllText($configPath, '{"sidecars":{"agentlink-team":{"enabled":true,"schemaVersion":1}}}', (New-Object Text.UTF8Encoding($false)))
    $validSchemaBytes = [IO.File]::ReadAllBytes($configPath)
    $validSchemaTime = [IO.File]::GetLastWriteTimeUtc($configPath)
    Invoke-AppConfig 'InstallBoth'
    Assert-True ((Read-Json $configPath).sidecars.'agentlink-team'.schemaVersion -eq 1 -and [Linq.Enumerable]::SequenceEqual([byte[]]$validSchemaBytes, [byte[]][IO.File]::ReadAllBytes($configPath)) -and [IO.File]::GetLastWriteTimeUtc($configPath) -eq $validSchemaTime) 'InstallBoth did not preserve a matching integer schemaVersion 1 byte-for-byte.'
    Invoke-AppConfig 'RemoveSidecar'
    Assert-True ((Read-Json $configPath).sidecars.'agentlink-team'.schemaVersion -eq 1) 'Sidecar removal did not retain integer schemaVersion 1.'

    # Arrays receive the same depth check, and their original bytes remain intact.
    $deepArrayJson = '0'
    for ($index = 0; $index -lt 30; $index++) { $deepArrayJson = '[' + $deepArrayJson + ']' }
    $arrayConfigText = '{"metadata":' + $deepArrayJson + ',"sidecars":{"cross-agent-lab":{"enabled":true}}}'
    [IO.File]::WriteAllText($configPath, $arrayConfigText, (New-Object Text.UTF8Encoding($false)))
    $beforeDeepArray = [IO.File]::ReadAllBytes($configPath)
    $blocked = $false; $depthError = ''
    try { Invoke-AppConfig 'InstallSidecar' } catch { $blocked = $true; $depthError = $_.Exception.Message }
    Assert-True ($blocked -and $depthError -match '\$.*metadata' -and [Linq.Enumerable]::SequenceEqual([byte[]]$beforeDeepArray, [byte[]][IO.File]::ReadAllBytes($configPath))) 'An over-depth array was not rejected with its source file unchanged.'
    Assert-NoTransactionTemps

    'Antigravity app configuration tests passed.'
} finally {
    if (Test-Path -LiteralPath $root -PathType Container) { Remove-Item -LiteralPath $root -Recurse -Force }
}
