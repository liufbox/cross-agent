function Get-TeamClaudeLocal {
    [CmdletBinding()]
    param(
        [Parameter(Mandatory = $true)][Alias('Home')][string]$TeamHome,
        [Parameter(Mandatory = $true)][string]$SessionKey,
        [string]$Project = ''
    )

    if ($SessionKey -cnotmatch '^[0-9a-f]{64}$') { throw '会话标识无效，请重新选择。' }
    try { $homePath = [System.IO.Path]::GetFullPath($TeamHome) } catch { throw '无法找到 AgentLink 数据目录，请核对原安装。' }
    $identityDirectory = Join-Path $homePath 'team\claude'
    if (-not (Test-Path -LiteralPath $identityDirectory -PathType Container)) { throw '本机未找到唯一的 Claude 会话登记，请核对原安装和个人地址。' }

    $uuidPattern = '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'
    $identityMatches = @()
    try { $identityFiles = @(Get-ChildItem -LiteralPath $identityDirectory -File -ErrorAction Stop) }
    catch { throw '本机未找到唯一的 Claude 会话登记，请核对原安装和个人地址。' }
    foreach ($file in $identityFiles) {
        $identityNameMatch = [regex]::Match($file.Name, '^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})\.json$')
        if (-not $identityNameMatch.Success) { continue }
        $nativeSession = $identityNameMatch.Groups[1].Value.ToLowerInvariant()
        if ($nativeSession -notmatch $uuidPattern) { continue }
        $sha = [System.Security.Cryptography.SHA256]::Create()
        try { $digest = ([BitConverter]::ToString($sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($nativeSession)))).Replace('-', '').ToLowerInvariant() }
        finally { $sha.Dispose() }
        if ($digest -ceq $SessionKey) { $identityMatches += $file }
    }
    if ($identityMatches.Count -ne 1) { throw '本机未找到唯一的 Claude 会话登记，请核对原安装和个人地址。' }
    $identityFile = $identityMatches[0]
    if (($identityFile.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { throw '本机未找到唯一的 Claude 会话登记，请核对原安装和个人地址。' }
    $session = [IO.Path]::GetFileNameWithoutExtension($identityFile.Name).ToLowerInvariant()

    $configRoot = if (-not [string]::IsNullOrWhiteSpace($env:CLAUDE_CONFIG_DIR)) {
        $env:CLAUDE_CONFIG_DIR
    } else {
        Join-Path ([Environment]::GetFolderPath('UserProfile')) '.claude'
    }
    $sessionsDirectory = Join-Path $configRoot 'sessions'
    $sessionRows = @()
    if (Test-Path -LiteralPath $sessionsDirectory -PathType Container) {
        try { $recordFiles = @(Get-ChildItem -LiteralPath $sessionsDirectory -File -ErrorAction Stop) }
        catch { throw '暂时无法核对 Claude 的运行登记，请稍后再试。' }
        foreach ($recordFile in $recordFiles) {
            $pidNameMatch = [regex]::Match($recordFile.Name, '^([1-9][0-9]*)\.json$')
            if (-not $pidNameMatch.Success) { continue }
            $filenamePid = $pidNameMatch.Groups[1].Value
            if (($recordFile.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or $recordFile.Length -gt 65536) { throw '暂时无法核对 Claude 的运行登记，请稍后再试。' }
            try { $record = Get-Content -LiteralPath $recordFile.FullName -Raw -Encoding UTF8 | ConvertFrom-Json -ErrorAction Stop }
            catch { throw '暂时无法核对 Claude 的运行登记，请稍后再试。' }
            if ([string]$record.sessionId -ine $session) { continue }
            $recordPid = 0
            $filePid = 0
            $startedAt = [long]0
            if (-not [int]::TryParse([string]$record.pid, [ref]$recordPid) -or
                -not [int]::TryParse($filenamePid, [ref]$filePid) -or $recordPid -ne $filePid -or
                -not [long]::TryParse([string]$record.startedAt, [ref]$startedAt) -or $startedAt -le 0) {
                throw '暂时无法核对 Claude 的运行登记，请稍后再试。'
            }
            $sessionRows += [pscustomobject]@{ Pid = $recordPid; Cwd = [string]$record.cwd; StartedAt = $startedAt }
        }
    }

    if ($sessionRows.Count -gt 1) { throw '发现多份相同会话的运行登记，请检查原终端，避免重复打开。' }
    $directory = ''
    $running = $false
    $runningProcess = $null
    if ($sessionRows.Count -eq 1) {
        $row = $sessionRows[0]
        try { $process = Get-Process -Id $row.Pid -ErrorAction Stop }
        catch {
            if ($_.FullyQualifiedErrorId -like 'NoProcessFoundForGivenId*') { $process = $null }
            else { throw '无法判断原进程是否已退出，请检查原终端后再试。' }
        }
        if ($null -ne $process) {
            try {
                $process.Refresh()
                if ($process.HasExited) { $process = $null }
            } catch { throw '无法判断原进程是否已退出，请检查原终端后再试。' }
        }
        if ($null -ne $process) {
            if ($process.ProcessName -notin @('claude', 'node')) { throw 'Claude 进程与会话登记不一致，已停止恢复。请检查原终端。' }
            try { $processStart = $process.StartTime.ToUniversalTime() }
            catch { throw '无法判断原进程是否已退出，请检查原终端后再试。' }
            try { $recordStart = [DateTimeOffset]::FromUnixTimeMilliseconds($row.StartedAt).UtcDateTime }
            catch { throw 'Claude 进程与会话登记不一致，已停止恢复。请检查原终端。' }
            if ([Math]::Abs(($processStart - $recordStart).TotalSeconds) -gt 120) { throw 'Claude 进程与会话登记不一致，已停止恢复。请检查原终端。' }
            $running = $true
            $runningProcess = $process
            try {
                if ($row.Cwd -match '^[A-Za-z]:\\' -and
                    (Test-Path -LiteralPath $row.Cwd -PathType Container)) {
                    $directory = [IO.Path]::GetFullPath($row.Cwd)
                }
            } catch { $directory = '' }
        }
    }

    if (-not $directory) {
        try {
            $wsPath = Join-Path $homePath 'local-workspaces.json'
            if (Test-Path -LiteralPath $wsPath -PathType Leaf) {
                $ws = [System.IO.File]::ReadAllText($wsPath, (New-Object System.Text.UTF8Encoding($false))) | ConvertFrom-Json
                if ($ws.sessions -and $ws.sessions.PSObject.Properties[$session]) {
                    $cand = [string]$ws.sessions.PSObject.Properties[$session].Value
                    if ($cand -match '^[A-Za-z]:\\' -and (Test-Path -LiteralPath $cand -PathType Container)) { $directory = [IO.Path]::GetFullPath($cand) }
                }
                if (-not $directory -and $Project -and $ws.projects -and $ws.projects.PSObject.Properties[$Project.ToLowerInvariant()]) {
                    $cand = [string]$ws.projects.PSObject.Properties[$Project.ToLowerInvariant()].Value
                    if ($cand -match '^[A-Za-z]:\\' -and (Test-Path -LiteralPath $cand -PathType Container)) { $directory = [IO.Path]::GetFullPath($cand) }
                }
            }
        } catch {}
    }
    if (-not $directory) {
        try {
            $projectsRoot = Join-Path $configRoot 'projects'
            if (Test-Path -LiteralPath $projectsRoot -PathType Container) {
                $targetFile = "$session.jsonl"
                foreach ($bucket in @(Get-ChildItem -LiteralPath $projectsRoot -Directory -ErrorAction SilentlyContinue)) {
                    $jsonlPath = Join-Path $bucket.FullName $targetFile
                    if (-not (Test-Path -LiteralPath $jsonlPath -PathType Leaf)) { continue }
                    $fs = [IO.File]::Open($jsonlPath, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::ReadWrite)
                    try {
                        $sr = New-Object System.IO.StreamReader($fs, [Text.Encoding]::UTF8)
                        for ($lineIdx = 0; $lineIdx -lt 12 -and -not $sr.EndOfStream; $lineIdx++) {
                            $line = $sr.ReadLine()
                            if (-not $line -or $line.Length -gt 16384) { continue }
                            if ($line -notmatch '"cwd"') { continue }
                            try {
                                $hdr = $line | ConvertFrom-Json -ErrorAction Stop
                                if ($hdr.cwd -and [string]$hdr.cwd -match '^[A-Za-z]:\\' -and (Test-Path -LiteralPath ([string]$hdr.cwd) -PathType Container)) {
                                    $directory = [IO.Path]::GetFullPath([string]$hdr.cwd)
                                    break
                                }
                            } catch {}
                        }
                    } finally { $fs.Dispose() }
                    if ($directory) { break }
                }
            }
        } catch {}
    }

    return [pscustomobject]@{ Session = $session; Directory = $directory; Running = [bool]$running; RunningProcess = $runningProcess }
}
