param([switch]$Disable, [switch]$Pin, [switch]$Desktop)

$ErrorActionPreference = 'Stop'

function Get-TeamStartMenuSpecs {
    param([Parameter(Mandatory)][string]$InstallRoot)

    $root = [System.IO.Path]::GetFullPath($InstallRoot)
    $trimmed = $root.TrimEnd([char[]]@('\', '/'))
    $pathRoot = [System.IO.Path]::GetPathRoot($root)
    if ($pathRoot -and $trimmed.Length -lt $pathRoot.Length) {
        $root = $pathRoot
    } else {
        $root = $trimmed
    }
    $cmd = [System.IO.Path]::GetFullPath((Join-Path $env:SystemRoot 'System32\cmd.exe'))
    $powershell = [System.IO.Path]::GetFullPath((Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'))
    $agentCmd = [System.IO.Path]::GetFullPath((Join-Path $root 'Start-AgentLink.cmd'))
    $agentExe = [System.IO.Path]::GetFullPath((Join-Path $root 'bin\team\agentlink.exe'))
    $icon = (Join-Path $env:SystemRoot 'System32\shell32.dll') + ',15'
    $escapedExe = $agentExe.Replace("'", "''")
    $dashboardCommand = "Start-Process -WindowStyle Hidden -FilePath '$escapedExe' -ArgumentList 'team','dashboard'"
    $dashboardArguments = '-NoProfile -NonInteractive -WindowStyle Hidden -Command "' + $dashboardCommand + '"'

    return @(
        @{ Name = 'AgentLink.lnk'; Target = $cmd; Arguments = '/d /c ""' + $agentCmd + '""'; WorkingDirectory = $root; IconLocation = $icon },
        @{ Name = 'AgentLink 项目看板.lnk'; Target = $powershell; Arguments = $dashboardArguments; WorkingDirectory = [System.IO.Path]::GetFullPath((Join-Path $root 'bin\team')); IconLocation = $icon }
    )
}

function Get-TeamDesktopSpecs {
    param([Parameter(Mandatory)][string]$InstallRoot)
    $specs = @(Get-TeamStartMenuSpecs -InstallRoot $InstallRoot)
    return @($specs | Where-Object { $_.Name -eq 'AgentLink 项目看板.lnk' })
}

function Test-TeamStartMenuLink {
    param([Parameter(Mandatory)]$Shortcut, [Parameter(Mandatory)]$Spec)
    try { $target = [System.IO.Path]::GetFullPath([string]$Shortcut.TargetPath) } catch { return $false }
    return [System.StringComparer]::OrdinalIgnoreCase.Equals($target, $Spec.Target) -and
        [string]::Equals([string]$Shortcut.Arguments, [string]$Spec.Arguments, [System.StringComparison]::OrdinalIgnoreCase)
}

function Test-TeamStartMenuLinkExact {
    param([Parameter(Mandatory)]$Shortcut, [Parameter(Mandatory)]$Spec)
    if (-not (Test-TeamStartMenuLink -Shortcut $Shortcut -Spec $Spec)) { return $false }
    try { $working = [System.IO.Path]::GetFullPath([string]$Shortcut.WorkingDirectory) } catch { return $false }
    return [System.StringComparer]::OrdinalIgnoreCase.Equals($working, $Spec.WorkingDirectory) -and
        [string]$Shortcut.IconLocation -eq [string]$Spec.IconLocation
}

function Invoke-TeamShortcutSpecs {
    param(
        [Parameter(Mandatory)][array]$Specs,
        [Parameter(Mandatory)][string]$Directory,
        [Parameter(Mandatory)]$Shell,
        [Parameter(Mandatory)][string]$ConflictLabel,
        [switch]$Remove
    )

    # Check all names before writing any shortcut.
    if (-not $Remove) {
        foreach ($spec in $Specs) {
            $path = Join-Path $Directory $spec.Name
            if (Test-Path -LiteralPath $path) {
                $existing = Get-Item -LiteralPath $path -Force
                if ($existing.PSIsContainer -or ($existing.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
                    -not (Test-TeamStartMenuLink -Shortcut ($Shell.CreateShortcut($path)) -Spec $spec)) {
                    throw "${ConflictLabel}中存在同名的其他入口，请先核对原安装：$path"
                }
            }
        }
    }
    foreach ($spec in $Specs) {
        $path = Join-Path $Directory $spec.Name
        if (Test-Path -LiteralPath $path) {
            $link = $Shell.CreateShortcut($path)
            if ($Remove) {
                if ((Get-Item -LiteralPath $path -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) { continue }
                if (Test-TeamStartMenuLink -Shortcut $link -Spec $spec) { Remove-Item -LiteralPath $path -Force }
                continue
            }
            if (-not (Test-TeamStartMenuLink -Shortcut $link -Spec $spec)) {
                throw "Shortcut link name is occupied by a different target or arguments: $path"
            }
            if (Test-TeamStartMenuLinkExact -Shortcut $link -Spec $spec) { continue }
        } elseif ($Remove) {
            continue
        } else {
            $link = $Shell.CreateShortcut($path)
        }

        $link.TargetPath = $spec.Target
        $link.Arguments = $spec.Arguments
        $link.WorkingDirectory = $spec.WorkingDirectory
        $link.IconLocation = $spec.IconLocation
        $link.Save()
    }
}

function Invoke-TeamStartMenuLinks {
    param(
        [Parameter(Mandatory)][string]$InstallRoot,
        [Parameter(Mandatory)][string]$ProgramsDirectory,
        [Parameter(Mandatory)]$Shell,
        [switch]$Remove
    )

    Invoke-TeamShortcutSpecs -Specs (Get-TeamStartMenuSpecs -InstallRoot $InstallRoot) -Directory $ProgramsDirectory -Shell $Shell -ConflictLabel '开始菜单' -Remove:$Remove
}

function Invoke-TeamDesktopLinks {
    param(
        [Parameter(Mandatory)][string]$InstallRoot,
        [Parameter(Mandatory)][string]$DesktopDirectory,
        [Parameter(Mandatory)]$Shell,
        [switch]$Remove
    )

    Invoke-TeamShortcutSpecs -Specs @(Get-TeamDesktopSpecs -InstallRoot $InstallRoot) -Directory $DesktopDirectory -Shell $Shell -ConflictLabel '桌面' -Remove:$Remove
}

function Get-TeamPinAction($Verb) {
    $caption = ([string]$Verb.Name -replace '\(&.\)|&|[“”「」"]','').Trim()
    if ($caption -match '^(从开始菜单取消固定|从开始屏幕取消固定|从开始取消固定|Unpin from Start)$') { return 'Pinned' }
    if ($caption -match '^(固定到开始|固定到开始屏幕|Pin to Start)$') { return 'Offer' }
    return 'Other'
}

function Request-TeamStartPin($Folder, [string]$Name) {
    $item = $Folder.ParseName($Name)
    if (-not $item) { return $false }
    $verbs = @($item.Verbs())
    if ($verbs | Where-Object { (Get-TeamPinAction $_) -eq 'Pinned' }) { return $true }
    $offers = @($verbs | Where-Object { (Get-TeamPinAction $_) -eq 'Offer' })
    if ($offers.Count -ne 1) { return $false }
    $offers[0].DoIt()
    Start-Sleep -Milliseconds 800
    $item = $Folder.ParseName($Name)
    if (-not $item) { return $false }
    return [bool]($item.Verbs() | Where-Object { (Get-TeamPinAction $_) -eq 'Pinned' })
}

function Invoke-TeamStartMenuInstallScript {
    param([switch]$Remove, [switch]$IncludeDesktop)
    $installRoot = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
    if (-not $Remove) {
        foreach ($relative in @('Start-AgentLink.cmd','Start-AgentLink.ps1','bin\team\agentlink.exe')) {
            if (-not (Test-Path -LiteralPath (Join-Path $installRoot $relative) -PathType Leaf)) {
                throw "缺少 $relative，请先完整解压 AgentLink 安装包。"
            }
        }
    }
    $programs = [Environment]::GetFolderPath([Environment+SpecialFolder]::Programs)
    if (-not $programs) { throw 'Could not locate the current-user Programs folder.' }
    if (-not (Test-Path -LiteralPath $programs -PathType Container)) {
        if (-not $Remove) {
            [void](New-Item -ItemType Directory -Path $programs -Force)
        }
    }
    $desktopDir = [Environment]::GetFolderPath([Environment+SpecialFolder]::DesktopDirectory)
    $shell = New-Object -ComObject WScript.Shell
    try {
        if (Test-Path -LiteralPath $programs -PathType Container) {
            Invoke-TeamStartMenuLinks -InstallRoot $installRoot -ProgramsDirectory $programs -Shell $shell -Remove:$Remove
        }
        if ($Remove) {
            if ($desktopDir -and (Test-Path -LiteralPath $desktopDir -PathType Container)) {
                Invoke-TeamDesktopLinks -InstallRoot $installRoot -DesktopDirectory $desktopDir -Shell $shell -Remove
            }
        } elseif ($IncludeDesktop) {
            if (-not $desktopDir) { throw 'Could not locate the current-user Desktop folder.' }
            if (-not (Test-Path -LiteralPath $desktopDir -PathType Container)) {
                [void](New-Item -ItemType Directory -Path $desktopDir -Force)
            }
            Invoke-TeamDesktopLinks -InstallRoot $installRoot -DesktopDirectory $desktopDir -Shell $shell
        }
    } finally {
        if ($null -ne $shell) { [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($shell) }
    }
    if ($Remove) { Write-Host '已处理此安装目录对应的开始菜单与桌面入口。项目数据和登录项保持不变。'; return }
    Write-Host '已添加到当前用户的开始菜单。搜索 AgentLink 可找到以下两个入口。'
    Write-Host 'AgentLink          打开中文启动菜单'
    Write-Host 'AgentLink 项目看板   直接查看项目与会话状态'
    if ($IncludeDesktop) {
        Write-Host '已在桌面创建入口：AgentLink 项目看板'
    }
    if ($Pin) {
        $desktop = New-Object -ComObject Shell.Application
        try {
            foreach ($spec in (Get-TeamStartMenuSpecs -InstallRoot $installRoot)) {
                $label = [IO.Path]::GetFileNameWithoutExtension($spec.Name)
                $pinned = $false
                try {
                    $folder = $desktop.Namespace($programs)
                    if ($folder) { $pinned = Request-TeamStartPin $folder $spec.Name }
                } catch {
                    Write-Warning "Windows 未完成自动固定：$($_.Exception.Message)"
                }
                if ($pinned) { Write-Host "已固定到开始首页：$label" }
                else { Write-Host "请在开始菜单搜索 $label，右键选择「固定到开始」。如果看到「取消固定」则已固定。" -ForegroundColor Yellow }
            }
        } finally { [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($desktop) }
    }
}

if ($MyInvocation.InvocationName -ne '.') { Invoke-TeamStartMenuInstallScript -Remove:$Disable -IncludeDesktop:$Desktop }
