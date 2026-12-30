param([switch]$Disable, [switch]$Pin, [switch]$Desktop, [switch]$NoPath, [switch]$NoRuntimeRegister)

$ErrorActionPreference = 'Stop'

function Update-AgentLinkRuntimeExeFile {
    param(
        [string]$DataDir,
        [Parameter(Mandatory)][string]$ExePath,
        [string]$Source = 'installer'
    )
    if ([string]::IsNullOrWhiteSpace($DataDir)) { return $false }
    if (-not (Test-Path -LiteralPath $ExePath -PathType Leaf)) { return $false }
    $fullExe = [System.IO.Path]::GetFullPath($ExePath)
    if ($fullExe.StartsWith('\\')) { return $false }
    $fullData = [System.IO.Path]::GetFullPath($DataDir)
    $discPath = Join-Path $fullData 'team-service.json'
    if (Test-Path -LiteralPath $discPath) { return $false }
    if (-not (Test-Path -LiteralPath $fullData -PathType Container)) {
        [void][System.IO.Directory]::CreateDirectory($fullData)
    }
    $targetPath = Join-Path $fullData 'runtime-exe.json'
    $unixSec = [int64][DateTimeOffset]::UtcNow.ToUnixTimeSeconds()
    $payload = ([pscustomobject]@{
        executable = $fullExe
        source     = $Source
        pid        = [int]$PID
        updated_at = $unixSec
    } | ConvertTo-Json -Compress) + "`n"
    $tmpPath = Join-Path $fullData ('.runtime-exe-' + [Guid]::NewGuid().ToString('N') + '.tmp')
    $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
    try {
        [System.IO.File]::WriteAllText($tmpPath, $payload, $utf8NoBom)
        Move-Item -LiteralPath $tmpPath -Destination $targetPath -Force
        return $true
    } finally {
        if (Test-Path -LiteralPath $tmpPath) {
            Remove-Item -LiteralPath $tmpPath -Force -ErrorAction SilentlyContinue
        }
    }
}

function Normalize-AgentLinkPathEntry {
    param([string]$Entry)
    if ($null -eq $Entry) { return '' }
    $trimmed = $Entry.Trim().Trim('"').Trim()
    if (-not $trimmed) { return '' }
    $normalized = $trimmed.Replace('/', '\')
    if ($normalized.Length -gt 3) {
        $normalized = $normalized.TrimEnd('\')
    }
    return $normalized
}

function Add-AgentLinkBinToPathString {
    param(
        [string]$CurrentPath = '',
        [Parameter(Mandatory)][string]$BinDir
    )
    $target = Normalize-AgentLinkPathEntry -Entry $BinDir
    if (-not $target) {
        return [pscustomobject]@{ Value = $CurrentPath; Changed = $false }
    }
    $parts = @()
    if ($CurrentPath) {
        $parts = @($CurrentPath -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
    }
    $newParts = New-Object System.Collections.Generic.List[string]
    $newParts.Add($target)
    $seenTargetCount = 0
    foreach ($part in $parts) {
        $norm = Normalize-AgentLinkPathEntry -Entry $part
        if (-not $norm) { continue }
        if ([string]::Equals($norm, $target, [System.StringComparison]::OrdinalIgnoreCase)) {
            $seenTargetCount++
            continue
        }
        $newParts.Add($part.Trim())
    }
    $newValue = $newParts.ToArray() -join ';'
    $alreadyFirstExact = ($parts.Count -gt 0 -and $seenTargetCount -eq 1 -and [string]::Equals($parts[0].Trim(), $target, [System.StringComparison]::OrdinalIgnoreCase))
    $changed = -not $alreadyFirstExact
    if (-not $changed) {
        return [pscustomobject]@{ Value = $CurrentPath; Changed = $false }
    }
    return [pscustomobject]@{ Value = $newValue; Changed = $true }
}

function Remove-AgentLinkBinFromPathString {
    param(
        [string]$CurrentPath = '',
        [Parameter(Mandatory)][string]$BinDir
    )
    $target = Normalize-AgentLinkPathEntry -Entry $BinDir
    if (-not $target -or -not $CurrentPath) {
        return [pscustomobject]@{ Value = $CurrentPath; Changed = $false }
    }
    $parts = @($CurrentPath -split ';')
    $kept = New-Object System.Collections.Generic.List[string]
    $removed = $false
    foreach ($part in $parts) {
        if ([string]::IsNullOrWhiteSpace($part)) { continue }
        $norm = Normalize-AgentLinkPathEntry -Entry $part
        if ([string]::Equals($norm, $target, [System.StringComparison]::OrdinalIgnoreCase)) {
            $removed = $true
            continue
        }
        $kept.Add($part.Trim())
    }
    if (-not $removed) {
        return [pscustomobject]@{ Value = $CurrentPath; Changed = $false }
    }
    return [pscustomobject]@{ Value = ($kept.ToArray() -join ';'); Changed = $true }
}

function Broadcast-AgentLinkEnvironmentChange {
    try {
        if (-not ('AgentLink.NativeMethods' -as [type])) {
            Add-Type -Namespace 'AgentLink' -Name 'NativeMethods' -MemberDefinition @'
[System.Runtime.InteropServices.DllImport("user32.dll", SetLastError = true, CharSet = System.Runtime.InteropServices.CharSet.Auto)]
public static extern System.IntPtr SendMessageTimeout(
    System.IntPtr hWnd,
    uint Msg,
    System.UIntPtr wParam,
    string lParam,
    uint fuFlags,
    uint uTimeout,
    out System.UIntPtr lpdwResult
);
'@
        }
        $result = [UIntPtr]::Zero
        [void][AgentLink.NativeMethods]::SendMessageTimeout(
            [IntPtr]0xFFFF,
            0x001A,
            [UIntPtr]::Zero,
            'Environment',
            0x0002,
            5000,
            [ref]$result
        )
    } catch {}
}

function Update-AgentLinkUserPath {
    param(
        [Parameter(Mandatory)][string]$BinDir,
        [switch]$Remove
    )
    $target = Normalize-AgentLinkPathEntry -Entry $BinDir
    if (-not $target) { return [pscustomobject]@{ Changed = $false; BinDir = '' } }
    $envKey = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    if ($null -eq $envKey) {
        throw '无法打开当前用户环境变量注册表项 HKCU\Environment。'
    }
    try {
        $rawCurrent = [string]$envKey.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        $kind = [Microsoft.Win32.RegistryValueKind]::ExpandString
        try {
            if ($envKey.GetValueNames() -contains 'Path') {
                $existingKind = $envKey.GetValueKind('Path')
                if ($existingKind -eq [Microsoft.Win32.RegistryValueKind]::String -or $existingKind -eq [Microsoft.Win32.RegistryValueKind]::ExpandString) {
                    $kind = $existingKind
                }
            }
        } catch {}
        if ($Remove) {
            $res = Remove-AgentLinkBinFromPathString -CurrentPath $rawCurrent -BinDir $target
        } else {
            $res = Add-AgentLinkBinToPathString -CurrentPath $rawCurrent -BinDir $target
        }
        if ($res.Changed) {
            if ($res.Value.Contains('%')) {
                $kind = [Microsoft.Win32.RegistryValueKind]::ExpandString
            }
            $envKey.SetValue('Path', $res.Value, $kind)
        }
    } finally {
        $envKey.Dispose()
    }
    $procRes = if ($Remove) {
        Remove-AgentLinkBinFromPathString -CurrentPath ([Environment]::GetEnvironmentVariable('PATH', 'Process')) -BinDir $target
    } else {
        Add-AgentLinkBinToPathString -CurrentPath ([Environment]::GetEnvironmentVariable('PATH', 'Process')) -BinDir $target
    }
    if ($procRes.Changed) {
        [Environment]::SetEnvironmentVariable('PATH', $procRes.Value, 'Process')
    }
    if ($res.Changed) {
        Broadcast-AgentLinkEnvironmentChange
    }
    return [pscustomobject]@{ Changed = [bool]$res.Changed; BinDir = $target }
}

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
    param([switch]$Remove, [switch]$IncludeDesktop, [switch]$SkipPath, [switch]$SkipRuntimeRegister)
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
    if ($Remove) {
        if (-not $SkipPath) {
            $binDir = Join-Path $installRoot 'bin\team'
            $null = Update-AgentLinkUserPath -BinDir $binDir -Remove
            Write-Host "已从当前用户 PATH 清理对应目录（若存在）：$binDir"
        }
        Write-Host '已处理此安装目录对应的开始菜单与桌面入口。项目数据和登录项保持不变。'
        return
    }
    if (-not $SkipPath) {
        $binDir = Join-Path $installRoot 'bin\team'
        $null = Update-AgentLinkUserPath -BinDir $binDir
        Write-Host "已自动将命令行目录加入当前用户 PATH：$binDir（新开终端和各 Agent 会话可直接运行 agentlink）"
    }
    if (-not $SkipRuntimeRegister) {
        $regDataDir = if ($env:AGENTLINK_HOME) { $env:AGENTLINK_HOME } elseif ($env:APPDATA) { Join-Path $env:APPDATA 'AgentLink\team' } else { '' }
        $regExe = Join-Path $installRoot 'bin\team\agentlink.exe'
        [void](Update-AgentLinkRuntimeExeFile -DataDir $regDataDir -ExePath $regExe -Source 'installer')
    }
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

if ($MyInvocation.InvocationName -ne '.') { Invoke-TeamStartMenuInstallScript -Remove:$Disable -IncludeDesktop:$Desktop -SkipPath:$NoPath -SkipRuntimeRegister:$NoRuntimeRegister }
