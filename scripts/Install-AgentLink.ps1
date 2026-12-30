param(
    [string]$InstallDir = '',
    [string]$DataDir = '',
    [switch]$NoStartMenu,
    [switch]$NoPin,
    [switch]$NoDesktop,
    [switch]$NoPath,
    [switch]$EnableServiceLogon,
    [switch]$SkipServiceLogon,
    [switch]$EnableMonitorLogon,
    [switch]$SkipMonitorLogon,
    [switch]$OpenDashboard,
    [switch]$NoOpenDashboard,
    [switch]$NonInteractive
)

$ErrorActionPreference = 'Stop'

function Get-AgentLinkDefaultInstallDir {
    if ($env:LOCALAPPDATA) {
        return [System.IO.Path]::GetFullPath((Join-Path $env:LOCALAPPDATA 'AgentLink'))
    }
    $userProfile = [Environment]::GetFolderPath([Environment+SpecialFolder]::UserProfile)
    if (-not $userProfile) {
        throw '无法定位当前用户目录，请使用 -InstallDir 指定本地安装目录。'
    }
    return [System.IO.Path]::GetFullPath((Join-Path $userProfile 'AgentLink'))
}

function Get-AgentLinkDefaultDataDir {
    if (-not $env:APPDATA) {
        return ''
    }
    return [System.IO.Path]::GetFullPath((Join-Path $env:APPDATA 'AgentLink\team'))
}

function Test-AgentLinkLocalPath {
    param([Parameter(Mandatory)][string]$Path, [string]$Label = '路径')
    if ([string]::IsNullOrWhiteSpace($Path)) {
        throw "${Label}不能为空。"
    }
    $trimmed = $Path.Trim()
    if ($trimmed.StartsWith('\\') -or $trimmed.StartsWith('//')) {
        throw "${Label}必须是本地磁盘绝对路径，不支持网络 UNC 路径：$trimmed"
    }
    if (-not [System.IO.Path]::IsPathRooted($trimmed)) {
        throw "${Label}必须是绝对路径：$trimmed"
    }
    $full = [System.IO.Path]::GetFullPath($trimmed)
    if ($full.StartsWith('\\')) {
        throw "${Label}必须是本地磁盘绝对路径，不支持网络 UNC 路径：$full"
    }
    if ($full.Length -lt 3 -or $full[1] -ne ':' -or $full[2] -ne '\') {
        throw "${Label}必须是有效的本地盘符路径（例如 C:\Users\...\AgentLink）：$full"
    }
    return $full
}

function Test-AgentLinkInstallPath {
    param(
        [Parameter(Mandatory)][string]$TargetPath,
        [Parameter(Mandatory)][string]$SourceRoot
    )
    $targetFull = Test-AgentLinkLocalPath -Path $TargetPath -Label '安装目录'
    $sourceFull = [System.IO.Path]::GetFullPath($SourceRoot)
    $srcNorm = $sourceFull.TrimEnd([char[]]@('\', '/'))
    $dstNorm = $targetFull.TrimEnd([char[]]@('\', '/'))
    if ($dstNorm.StartsWith($srcNorm + '\', [System.StringComparison]::OrdinalIgnoreCase)) {
        throw "安装目录不能位于安装包目录内部：$targetFull"
    }
    return $targetFull
}

function Get-AgentLinkEnvironmentCheck {
    $isX64 = [Environment]::Is64BitOperatingSystem -and (
        $env:PROCESSOR_ARCHITECTURE -eq 'AMD64' -or
        $env:PROCESSOR_ARCHITEW6432 -eq 'AMD64'
    )
    $psPath = ''
    $psReady = $false
    if ($env:SystemRoot) {
        $psPath = [System.IO.Path]::GetFullPath((Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'))
        $psReady = Test-Path -LiteralPath $psPath -PathType Leaf
    }

    $claudePath = ''
    $claudeCmd = Get-Command claude.exe -ErrorAction SilentlyContinue
    if ($claudeCmd -and $claudeCmd.Source) {
        $claudePath = [string]$claudeCmd.Source
    } else {
        $userProfile = [Environment]::GetFolderPath([Environment+SpecialFolder]::UserProfile)
        if ($userProfile) {
            $localClaude = Join-Path $userProfile '.local\bin\claude.exe'
            if (Test-Path -LiteralPath $localClaude -PathType Leaf) { $claudePath = $localClaude }
        }
    }
    if (-not $claudePath) {
        $claudeShim = Get-Command claude.cmd -ErrorAction SilentlyContinue
        if ($claudeShim -and $claudeShim.Source) {
            $claudePath = [string]$claudeShim.Source
        } elseif ($env:APPDATA) {
            $npmClaude = Join-Path $env:APPDATA 'npm\claude.cmd'
            if (Test-Path -LiteralPath $npmClaude -PathType Leaf) { $claudePath = $npmClaude }
        }
    }

    $codexReady = $false
    $codexPath = ''
    try {
        $pkgs = @(Get-AppxPackage -Name OpenAI.Codex -ErrorAction Stop)
        if ($pkgs.Count -eq 1 -and $pkgs[0].InstallLocation) {
            $codexReady = $true
            $codexPath = [string]$pkgs[0].InstallLocation
        }
    } catch {}

    $agyReady = $false
    $agyPath = ''
    if ($env:LOCALAPPDATA) {
        $agyDir = Join-Path $env:LOCALAPPDATA 'Programs\Antigravity'
        if (Test-Path -LiteralPath $agyDir -PathType Container) {
            $agyReady = $true
            $agyPath = $agyDir
        }
    }
    if (-not $agyReady) {
        $agentApi = Get-Command agentapi -ErrorAction SilentlyContinue
        if ($agentApi -and $agentApi.Source) {
            $agyReady = $true
            $agyPath = [string]$agentApi.Source
        }
    }

    return [pscustomobject]@{
        IsX64            = [bool]$isX64
        PowerShellPath   = $psPath
        PowerShellReady  = [bool]$psReady
        ClaudeReady      = [bool]($claudePath -ne '')
        ClaudePath       = $claudePath
        CodexReady       = [bool]$codexReady
        CodexPath        = $codexPath
        AntigravityReady = [bool]$agyReady
        AntigravityPath  = $agyPath
    }
}

function Copy-AgentLinkFileWithLockFallback {
    param(
        [Parameter(Mandatory)][string]$SourceFile,
        [Parameter(Mandatory)][string]$DestinationFile
    )
    if ([string]::Equals([System.IO.Path]::GetFullPath($SourceFile), [System.IO.Path]::GetFullPath($DestinationFile), [System.StringComparison]::OrdinalIgnoreCase)) {
        return
    }
    try {
        Copy-Item -LiteralPath $SourceFile -Destination $DestinationFile -Force
    } catch {
        if (-not (Test-Path -LiteralPath $DestinationFile -PathType Leaf)) {
            throw
        }
        $stamp = Get-Date -Format 'yyyyMMdd-HHmmss'
        $dir = Split-Path -Parent $DestinationFile
        $base = [System.IO.Path]::GetFileNameWithoutExtension($DestinationFile)
        $ext = [System.IO.Path]::GetExtension($DestinationFile)
        $backupName = "$base.old-$stamp$ext"
        $backupPath = Join-Path $dir $backupName
        $suffix = 0
        while (Test-Path -LiteralPath $backupPath) {
            $suffix++
            $backupName = "$base.old-$stamp-$suffix$ext"
            $backupPath = Join-Path $dir $backupName
        }
        Rename-Item -LiteralPath $DestinationFile -NewName $backupName
        Copy-Item -LiteralPath $SourceFile -Destination $DestinationFile -Force
    }
}

function Copy-AgentLinkPackage {
    param(
        [Parameter(Mandatory)][string]$SourceRoot,
        [Parameter(Mandatory)][string]$TargetRoot
    )
    $srcFull = [System.IO.Path]::GetFullPath($SourceRoot)
    $dstFull = Test-AgentLinkInstallPath -TargetPath $TargetRoot -SourceRoot $srcFull

    $requiredFiles = @(
        'bin\team\agentlink.exe',
        'Start-AgentLink.ps1',
        'Start-AgentLink.cmd',
        '安装到开始菜单.cmd',
        '使用手册.html',
        'scripts\Install-TeamStartMenu.ps1',
        'scripts\Start-TeamClaude.ps1',
        'scripts\Install-TeamLogon.ps1',
        'scripts\Install-TeamMonitor.ps1'
    )
    foreach ($rel in $requiredFiles) {
        $srcItem = Join-Path $srcFull $rel
        if (-not (Test-Path -LiteralPath $srcItem -PathType Leaf)) {
            throw "缺少必要文件 $rel，请先完整解压 AgentLink 安装包。"
        }
    }

    $inPlace = [string]::Equals($srcFull.TrimEnd([char[]]@('\', '/')), $dstFull.TrimEnd([char[]]@('\', '/')), [System.StringComparison]::OrdinalIgnoreCase)
    if ($inPlace) {
        Get-ChildItem -LiteralPath $dstFull -Recurse -File -ErrorAction SilentlyContinue | Unblock-File -ErrorAction SilentlyContinue
        return [pscustomobject]@{ TargetRoot = $dstFull; InPlace = $true }
    }

    foreach ($sub in @('', 'bin\team', 'scripts', 'docs')) {
        $dir = if ($sub) { Join-Path $dstFull $sub } else { $dstFull }
        if (-not (Test-Path -LiteralPath $dir -PathType Container)) {
            [void][System.IO.Directory]::CreateDirectory($dir)
        }
    }

    $rootFiles = @('Start-AgentLink.ps1', 'Start-AgentLink.cmd', '一键安装.cmd', '安装到开始菜单.cmd', '使用手册.html', 'AI使用说明.md', 'registry-server.txt', 'SHA256SUMS.txt')
    foreach ($name in $rootFiles) {
        $src = Join-Path $srcFull $name
        if (Test-Path -LiteralPath $src -PathType Leaf) {
            Copy-Item -LiteralPath $src -Destination (Join-Path $dstFull $name) -Force
        }
    }

    $exeSrc = Join-Path $srcFull 'bin\team\agentlink.exe'
    $exeDst = Join-Path $dstFull 'bin\team\agentlink.exe'
    Copy-AgentLinkFileWithLockFallback -SourceFile $exeSrc -DestinationFile $exeDst

    $scripts = @(
        'Install-AgentLink.ps1',
        'Install-TeamStartMenu.ps1',
        'New-TeamAntigravityHooks.ps1',
        'Manage-TeamAntigravityHooks.ps1',
        'Manage-TeamAntigravityApp.ps1',
        'Manage-TeamMonitor.ps1',
        'Install-TeamMonitor.ps1',
        'Install-TeamLogon.ps1',
        'Start-TeamClaude.ps1',
        'Get-TeamClaudeLocal.ps1'
    )
    foreach ($name in $scripts) {
        $src = Join-Path $srcFull "scripts\$name"
        if (Test-Path -LiteralPath $src -PathType Leaf) {
            Copy-Item -LiteralPath $src -Destination (Join-Path $dstFull "scripts\$name") -Force
        }
    }

    $docs = @('team.md', 'monitor.md', 'protocol.md', 'session-acceptance.md', 'claude-code-acceptance.md', 'depotflow-messages.json')
    foreach ($name in $docs) {
        $src = Join-Path $srcFull "docs\$name"
        if (Test-Path -LiteralPath $src -PathType Leaf) {
            Copy-Item -LiteralPath $src -Destination (Join-Path $dstFull "docs\$name") -Force
        }
    }

    $srcImages = Join-Path $srcFull 'docs\images'
    if (Test-Path -LiteralPath $srcImages -PathType Container) {
        $dstImages = Join-Path $dstFull 'docs\images'
        if (-not (Test-Path -LiteralPath $dstImages -PathType Container)) {
            [void][System.IO.Directory]::CreateDirectory($dstImages)
        }
        foreach ($imgFile in @(Get-ChildItem -LiteralPath $srcImages -Filter '*.png' -File)) {
            Copy-Item -LiteralPath $imgFile.FullName -Destination (Join-Path $dstImages $imgFile.Name) -Force
        }
    }

    Get-ChildItem -LiteralPath $dstFull -Recurse -File -ErrorAction SilentlyContinue | Unblock-File -ErrorAction SilentlyContinue
    return [pscustomobject]@{ TargetRoot = $dstFull; InPlace = $false }
}

function Read-AgentLinkYesNo {
    param(
        [Parameter(Mandatory)][string]$Prompt,
        [bool]$DefaultYes = $false
    )
    $suffix = if ($DefaultYes) { '[Y/n]' } else { '[y/N]' }
    $reply = (Read-Host "$Prompt $suffix").Trim()
    if ([string]::IsNullOrEmpty($reply)) { return $DefaultYes }
    return ($reply -match '^(y|yes|是)$')
}

function Invoke-AgentLinkInstaller {
    $sourceRoot = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))

    Write-Host '=== AgentLink Team 安装向导（Windows x64，免管理员）===' -ForegroundColor Cyan
    Write-Host ''
    Write-Host '[1/5] 环境体检...' -ForegroundColor Cyan
    $envCheck = Get-AgentLinkEnvironmentCheck
    Write-Host ("  - Windows x64:        {0}" -f $(if ($envCheck.IsX64) { '就绪' } else { '不支持' }))
    Write-Host ("  - PowerShell 5.1:     {0} ({1})" -f $(if ($envCheck.PowerShellReady) { '就绪' } else { '未找到' }), $envCheck.PowerShellPath)
    Write-Host ("  - Claude Code CLI:    {0}" -f $(if ($envCheck.ClaudeReady) { "就绪 ($($envCheck.ClaudePath))" } else { '未检测到（如需使用 Claude Code 可稍后安装）' }))
    Write-Host ("  - Codex 桌面版(Appx): {0}" -f $(if ($envCheck.CodexReady) { '就绪' } else { '未检测到（如需使用 Codex 桌面版可稍后安装）' }))
    Write-Host ("  - Antigravity 桌面版: {0}" -f $(if ($envCheck.AntigravityReady) { '就绪' } else { '未检测到（如需使用 Antigravity 可稍后安装）' }))
    if (-not $envCheck.IsX64) {
        throw '当前系统不是 Windows x64 (AMD64)，无法安装此版本 AgentLink。'
    }
    if (-not $envCheck.PowerShellReady) {
        throw "未找到 Windows PowerShell 5.1：$($envCheck.PowerShellPath)"
    }

    Write-Host ''
    Write-Host '[2/5] 选择并安装程序目录...' -ForegroundColor Cyan
    $defaultInstall = Get-AgentLinkDefaultInstallDir
    $chosenInstall = ''
    if ($InstallDir) {
        $chosenInstall = if ($InstallDir.Trim() -eq '.') { $sourceRoot } else { $InstallDir.Trim() }
    } elseif ($NonInteractive) {
        $chosenInstall = $defaultInstall
    } else {
        Write-Host "  默认安装目录：$defaultInstall"
        Write-Host '  直接按回车使用默认目录；输入 . 表示原地使用当前解压目录；也可输入其他本地路径。'
        $inputDir = (Read-Host '  安装目录').Trim()
        if (-not $inputDir) {
            $chosenInstall = $defaultInstall
        } elseif ($inputDir -eq '.') {
            $chosenInstall = $sourceRoot
        } else {
            $chosenInstall = $inputDir
        }
    }
    $targetRoot = Test-AgentLinkInstallPath -TargetPath $chosenInstall -SourceRoot $sourceRoot
    $copyResult = Copy-AgentLinkPackage -SourceRoot $sourceRoot -TargetRoot $targetRoot
    $targetExe = Join-Path $targetRoot 'bin\team\agentlink.exe'
    if ($copyResult.InPlace) {
        Write-Host "  原地安装：$targetRoot" -ForegroundColor Green
    } else {
        Write-Host "  已安装到：$targetRoot" -ForegroundColor Green
    }

    Write-Host ''
    Write-Host '[3/5] 确认数据目录（程序与数据分离，升级不丢数据）...' -ForegroundColor Cyan
    $defaultDataDir = Get-AgentLinkDefaultDataDir
    $existingCustomHome = [Environment]::GetEnvironmentVariable('AGENTLINK_HOME', 'Process')
    if (-not $existingCustomHome) { $existingCustomHome = [Environment]::GetEnvironmentVariable('AGENTLINK_HOME', 'User') }
    $currentDataDir = if ($existingCustomHome) { [System.IO.Path]::GetFullPath($existingCustomHome) } else { $defaultDataDir }
    $chosenDataDir = $currentDataDir
    if ($DataDir) {
        $chosenDataDir = Test-AgentLinkLocalPath -Path $DataDir -Label '数据目录'
    } elseif (-not $NonInteractive) {
        Write-Host "  当前数据目录：$currentDataDir"
        $inputData = (Read-Host '  数据目录（直接回车保持不变，建议默认）').Trim()
        if ($inputData) {
            $chosenDataDir = Test-AgentLinkLocalPath -Path $inputData -Label '数据目录'
        }
    }
    if (-not $chosenDataDir) {
        throw '无法确定数据目录（APPDATA 不可用且未指定 -DataDir）。'
    }
    $isDefaultDataDir = [bool]($defaultDataDir -and [string]::Equals($chosenDataDir.TrimEnd([char[]]@('\', '/')), $defaultDataDir.TrimEnd([char[]]@('\', '/')), [System.StringComparison]::OrdinalIgnoreCase))
    if (-not $isDefaultDataDir) {
        if (-not (Test-Path -LiteralPath $chosenDataDir -PathType Container)) {
            [void][System.IO.Directory]::CreateDirectory($chosenDataDir)
        }
        [Environment]::SetEnvironmentVariable('AGENTLINK_HOME', $chosenDataDir, 'User')
        [Environment]::SetEnvironmentVariable('AGENTLINK_HOME', $chosenDataDir, 'Process')
        Write-Host "  已配置用户环境变量 AGENTLINK_HOME = $chosenDataDir" -ForegroundColor Green
    }
    $dbExists = Test-Path -LiteralPath (Join-Path $chosenDataDir 'team.db') -PathType Leaf
    $credExists = Test-Path -LiteralPath (Join-Path $chosenDataDir 'main-admin.key') -PathType Leaf
    if ($dbExists -or $credExists) {
        Write-Host "  检测到已有团队数据，已保留不覆盖：$chosenDataDir" -ForegroundColor Green
    } else {
        Write-Host "  首次新机安装（数据将在首次建项时创建于：$chosenDataDir）"
    }

    Write-Host ''
    Write-Host '[4/5] 创建开始菜单、开始屏幕与桌面入口...' -ForegroundColor Cyan
    $startMenuStatus = '已跳过'
    $desktopStatus = '已跳过'
    $pathStatus = '已跳过'
    $startMenuScript = Join-Path $targetRoot 'scripts\Install-TeamStartMenu.ps1'
    try {
        if (-not $NoStartMenu) {
            & $startMenuScript -Pin:(-not $NoPin) -Desktop:(-not $NoDesktop) -NoPath -NoRuntimeRegister
            $startMenuStatus = '已创建（AgentLink / AgentLink 项目看板）'
            if (-not $NoDesktop) { $desktopStatus = '已创建（AgentLink 项目看板）' }
        } elseif (-not $NoDesktop) {
            $desktopDir = [Environment]::GetFolderPath([Environment+SpecialFolder]::DesktopDirectory)
            if (-not $desktopDir) { throw 'Could not locate the current-user Desktop folder.' }
            if (-not (Test-Path -LiteralPath $desktopDir -PathType Container)) {
                [void][System.IO.Directory]::CreateDirectory($desktopDir)
            }
            . $startMenuScript
            $shell = New-Object -ComObject WScript.Shell
            try {
                Invoke-TeamDesktopLinks -InstallRoot $targetRoot -DesktopDirectory $desktopDir -Shell $shell
            } finally {
                if ($null -ne $shell) { [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($shell) }
            }
            $desktopStatus = '已创建（AgentLink 项目看板）'
            Write-Host '  已在桌面创建入口：AgentLink 项目看板' -ForegroundColor Green
        }
        if (-not $NoPath) {
            . $startMenuScript
            $targetBinDir = Join-Path $targetRoot 'bin\team'
            $null = Update-AgentLinkUserPath -BinDir $targetBinDir
            $pathStatus = "已自动加入（$targetBinDir，新开终端与 Agent 可直接运行 agentlink）"
            Write-Host "  已自动将命令行目录加入当前用户 PATH：$targetBinDir" -ForegroundColor Green
        }
        if (-not (Get-Command Update-AgentLinkRuntimeExeFile -ErrorAction SilentlyContinue)) {
            . $startMenuScript
        }
        [void](Update-AgentLinkRuntimeExeFile -DataDir $chosenDataDir -ExePath $targetExe -Source 'installer')
    } catch {
        Write-Warning "快捷方式创建受阻：$($_.Exception.Message)"
        Write-Warning '若旧安装目录仍占用同名入口，请先在旧目录执行：powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\Install-TeamStartMenu.ps1 -Disable'
        throw
    }

    Write-Host ''
    Write-Host '[5/5] 配置开机自启（当前用户，免管理员）...' -ForegroundColor Cyan
    $serviceLogonStatus = '已跳过'
    $monitorLogonStatus = '已跳过（默认关闭，按需开启）'
    if (-not $isDefaultDataDir) {
        Write-Warning '已使用自定义 AGENTLINK_HOME；默认开机计划任务仅适用于 %APPDATA%\AgentLink\team，已跳过自动注册自启项。'
        $serviceLogonStatus = '已跳过（自定义 AGENTLINK_HOME）'
        $monitorLogonStatus = '已跳过（自定义 AGENTLINK_HOME）'
    } else {
        $doServiceLogon = $false
        if ($EnableServiceLogon) {
            $doServiceLogon = $true
        } elseif ($SkipServiceLogon) {
            $doServiceLogon = $false
        } elseif ($NonInteractive) {
            $doServiceLogon = $true
        } else {
            $doServiceLogon = Read-AgentLinkYesNo -Prompt '  是否启用登录时自动启动 AgentLink 服务（登录后约 5 秒）？' -DefaultYes $true
        }
        if ($doServiceLogon) {
            & (Join-Path $targetRoot 'scripts\Install-TeamLogon.ps1') -Exe $targetExe
            $serviceLogonStatus = '已启用（登录后约 5 秒）'
        }

        $doMonitorLogon = $false
        if ($EnableMonitorLogon) {
            $doMonitorLogon = $true
        } elseif ($SkipMonitorLogon) {
            $doMonitorLogon = $false
        } elseif (-not $NonInteractive) {
            $doMonitorLogon = Read-AgentLinkYesNo -Prompt '  是否启用登录时自动启动独立告警监控（默认不开启，完成后可在菜单 15 开启）？' -DefaultYes $false
        }
        if ($doMonitorLogon) {
            & (Join-Path $targetRoot 'scripts\Install-TeamMonitor.ps1') -Exe $targetExe
            $monitorLogonStatus = '已启用（登录后约 20 秒）'
        }
    }

    $shouldOpenDashboard = $false
    if ($OpenDashboard) {
        $shouldOpenDashboard = $true
    } elseif (-not $NoOpenDashboard -and -not $NonInteractive) {
        $shouldOpenDashboard = Read-AgentLinkYesNo -Prompt '  是否立即打开「AgentLink 项目看板」？' -DefaultYes $true
    }
    if ($shouldOpenDashboard) {
        Start-Process -WindowStyle Hidden -FilePath $targetExe -ArgumentList 'team', 'dashboard'
    }

    Write-Host ''
    Write-Host '=== 安装完成 ===' -ForegroundColor Green
    Write-Host "  安装目录：$targetRoot"
    Write-Host "  数据目录：$chosenDataDir"
    Write-Host "  开始菜单：$startMenuStatus"
    Write-Host "  桌面快捷：$desktopStatus"
    Write-Host "  命令 PATH：$pathStatus"
    Write-Host "  服务自启：$serviceLogonStatus"
    Write-Host "  监控自启：$monitorLogonStatus"
    Write-Host ''
    Write-Host '下一步：打开桌面「AgentLink 项目看板」或开始菜单「AgentLink」（菜单 1 建项目、菜单 2 复制加入提示、菜单 9 看看板）。'
}

if ($MyInvocation.InvocationName -ne '.') {
    Invoke-AgentLinkInstaller
}
