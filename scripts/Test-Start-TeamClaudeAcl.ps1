$ErrorActionPreference = 'Stop'

$scriptPath = Join-Path $PSScriptRoot 'Start-TeamClaude.ps1'
$tokens = $null
$parseErrors = $null
$ast = [System.Management.Automation.Language.Parser]::ParseFile($scriptPath, [ref]$tokens, [ref]$parseErrors)
if ($parseErrors.Count -ne 0) { throw ($parseErrors | Out-String) }
$functionAst = $ast.Find({ param($node) $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Set-PrivateDirectoryAcl' }, $true)
if ($null -eq $functionAst) { throw 'Set-PrivateDirectoryAcl was not found.' }
Invoke-Expression $functionAst.Extent.Text

function Get-TestDirectoryAcl([string]$Path) {
    $sections = [System.Security.AccessControl.AccessControlSections]::Access
    if ($PSVersionTable.PSVersion.Major -ge 6) {
        return [System.IO.FileSystemAclExtensions]::GetAccessControl((New-Object System.IO.DirectoryInfo($Path)), $sections)
    }
    return [System.IO.Directory]::GetAccessControl($Path, $sections)
}

function Set-TestDirectoryAcl([string]$Path, [System.Security.AccessControl.DirectorySecurity]$Acl) {
    if ($PSVersionTable.PSVersion.Major -ge 6) {
        [System.IO.FileSystemAclExtensions]::SetAccessControl((New-Object System.IO.DirectoryInfo($Path)), $Acl)
    } else {
        [System.IO.Directory]::SetAccessControl($Path, $Acl)
    }
}

function Get-TestRuleSignature([System.Security.AccessControl.DirectorySecurity]$Acl) {
    @($Acl.GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier]) | ForEach-Object {
        '{0}|{1}|{2}|{3}|{4}|{5}' -f $_.IdentityReference.Value, $_.AccessControlType, $_.FileSystemRights, $_.InheritanceFlags, $_.PropagationFlags, $_.IsInherited
    } | Sort-Object)
}

$root = Join-Path ([System.IO.Path]::GetTempPath()) ('agentlink-acl-' + [Guid]::NewGuid().ToString('N'))
$parent = Join-Path $root 'parent'
$private = Join-Path $parent 'claude-sessions\session-test'
try {
    [void][System.IO.Directory]::CreateDirectory($parent)
    $world = New-Object System.Security.Principal.SecurityIdentifier('S-1-1-0')
    $inheritance = [System.Security.AccessControl.InheritanceFlags]::ContainerInherit -bor [System.Security.AccessControl.InheritanceFlags]::ObjectInherit
    $worldRule = New-Object System.Security.AccessControl.FileSystemAccessRule(
        $world,
        [System.Security.AccessControl.FileSystemRights]::FullControl,
        $inheritance,
        [System.Security.AccessControl.PropagationFlags]::None,
        [System.Security.AccessControl.AccessControlType]::Allow
    )
    $parentAcl = Get-TestDirectoryAcl $parent
    $parentAcl.AddAccessRule($worldRule)
    Set-TestDirectoryAcl $parent $parentAcl
    [void][System.IO.Directory]::CreateDirectory($private)

    $inherited = Get-TestDirectoryAcl $private
    if (-not @($inherited.GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier]) | Where-Object { $_.IdentityReference -eq $world -and $_.IsInherited }).Count) {
        throw 'The test child did not inherit the parent grant.'
    }

    Set-PrivateDirectoryAcl $private
    $first = Get-TestDirectoryAcl $private
    if (-not $first.AreAccessRulesProtected) { throw 'The session directory still inherits access rules.' }
    $rules = @($first.GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier]))
    if (@($rules | Where-Object IsInherited).Count -ne 0) { throw 'Inherited access rules were not removed.' }
    if (@($rules | Where-Object { $_.IdentityReference -eq $world }).Count -ne 0) { throw 'The inherited broad grant remains.' }
    $expected = @(
        [System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value,
        'S-1-5-18',
        'S-1-5-32-544'
    ) | Sort-Object -Unique
    $actual = @($rules | ForEach-Object { $_.IdentityReference.Value } | Sort-Object -Unique)
    if (Compare-Object $expected $actual) { throw "Unexpected DACL identities: $($actual -join ', ')" }

    $firstSignature = Get-TestRuleSignature $first
    Set-PrivateDirectoryAcl $private
    $secondSignature = Get-TestRuleSignature (Get-TestDirectoryAcl $private)
    if (Compare-Object $firstSignature $secondSignature) { throw 'Repeated DACL setup changed the session directory ACL.' }

    $extra = New-Object System.Security.AccessControl.FileSystemAccessRule(
        $world,
        [System.Security.AccessControl.FileSystemRights]::Read,
        [System.Security.AccessControl.AccessControlType]::Allow
    )
    $beforeExtra = Get-TestDirectoryAcl $private
    $beforeExtra.AddAccessRule($extra)
    Set-TestDirectoryAcl $private $beforeExtra
    Set-PrivateDirectoryAcl $private
    $afterExtra = Get-TestDirectoryAcl $private
    if (@($afterExtra.GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier]) | Where-Object { $_.IdentityReference -eq $world }).Count -ne 0) {
        throw 'An additional explicit grant was not removed.'
    }
    'Private session DACL tests passed.'
} finally {
    if (Test-Path -LiteralPath $root) { Remove-Item -LiteralPath $root -Recurse -Force }
}
