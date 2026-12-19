$ErrorActionPreference = 'Stop'
if ($PSVersionTable.PSEdition -eq 'Core') {
    & powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $PSCommandPath
    if ($LASTEXITCODE -ne 0) { throw 'Claude launch tests failed in Windows PowerShell.' }
    return
}
$root = Join-Path ([IO.Path]::GetTempPath()) ('AgentLink Claude launch test ' + [Guid]::NewGuid().ToString('N'))
$oldPath = $env:PATH; $oldHome = $env:AGENTLINK_HOME; $oldCapture = $env:AGENTLINK_TEST_CAPTURE
try {
    $bin = Join-Path $root 'mock client'; $homePath = Join-Path $root 'team home'
    [void][IO.Directory]::CreateDirectory($bin); [void][IO.Directory]::CreateDirectory($homePath)
    $capture = Join-Path $root 'argv.txt'; $env:AGENTLINK_TEST_CAPTURE = $capture; $env:AGENTLINK_HOME = $homePath
    $env:PATH = $bin + ';' + (Join-Path $env:SystemRoot 'System32')
    $mock = @"
using System; using System.IO;
public static class MockClaude { public static int Main(string[] args) { File.WriteAllLines(Environment.GetEnvironmentVariable("AGENTLINK_TEST_CAPTURE"), args); return 0; } }
"@
    Add-Type -TypeDefinition $mock -OutputAssembly (Join-Path $bin 'claude.exe') -OutputType ConsoleApplication
    $agentlink = Join-Path $root 'fake agentlink.exe'; [IO.File]::WriteAllText($agentlink, 'placeholder')
    $startScript = Join-Path $PSScriptRoot 'Start-TeamClaude.ps1'
    if ((Get-Command claude.exe -ErrorAction Stop).Source -ne (Join-Path $bin 'claude.exe')) { throw 'PATH did not resolve claude.exe to the mock.' }
    function Invoke-Launch([string]$Mode) {
        if (Test-Path -LiteralPath $capture) { Remove-Item -LiteralPath $capture -Force }
        $launch = @{ Exe = $agentlink }
        if ($Mode -eq 'resume') { $launch.Session = '123e4567-e89b-42d3-a456-426614174000' }
        if ($Mode -eq 'resume_named') { $launch.Session = '123e4567-e89b-42d3-a456-426614174000'; $launch.SessionName = '版本发布' }
        if ($Mode -eq 'new_prompt') { $launch.InitialPrompt = '自动加入测试提示' }
        if ($Mode -eq 'extra') { $launch.ExtraClaudeArgs = @('--allow-dangerously-skip-permissions','--verbose','value with spaces') }
        & $startScript @launch
        if ($LASTEXITCODE -ne 0 -or -not (Test-Path -LiteralPath $capture)) { throw "Launcher did not reach mock Claude in $Mode mode." }
        return ,([IO.File]::ReadAllLines($capture))
    }
    foreach ($mode in @('new','new_prompt','resume','resume_named','extra')) {
        $captured = Invoke-Launch $mode
        if (@($captured | Where-Object { $_ -ceq '--allow-dangerously-skip-permissions' }).Count -ne 1) { throw "$mode did not pass the allow option exactly once." }
        if (@($captured | Where-Object { $_ -ceq '--dangerously-skip-permissions' }).Count) { throw "$mode enabled permission skipping." }
        if (@($captured | Where-Object { $_ -ceq '-p' -or $_ -ceq '--print' }).Count) { throw "$mode switched to non-interactive print mode." }
        $channel = [Array]::IndexOf($captured, '--dangerously-load-development-channels')
        if ($channel -lt 0 -or $captured[$channel + 1] -cne 'server:agentlink') { throw "$mode omitted AgentLink Channel." }
        $mcpIndex = [Array]::IndexOf($captured, '--mcp-config'); $mcp = [IO.File]::ReadAllText($captured[$mcpIndex + 1]) | ConvertFrom-Json
        if ($mcp.mcpServers.agentlink.command -cne $agentlink) { throw "$mode did not use the fake AgentLink executable." }
        $sessionFlag = if ($mode -like 'resume*') { '--resume' } else { '--session-id' }
        if ([Array]::IndexOf($captured, $sessionFlag) -lt 0) { throw "$mode omitted $sessionFlag." }
        if ($mode -like 'resume*' -and $captured[[Array]::IndexOf($captured, '--resume') + 1] -cne '123e4567-e89b-42d3-a456-426614174000') { throw 'Resume used the wrong session ID.' }
        $nameIdx = [Array]::IndexOf($captured, '--name')
        if ($mode -eq 'resume' -and $nameIdx -ge 0) { throw 'Unnamed resume must omit --name so Claude keeps its registered title.' }
        if ($mode -eq 'resume_named' -and ($nameIdx -lt 0 -or $captured[$nameIdx + 1] -cne '版本发布')) { throw 'Named resume did not pass the registered session name.' }
        if ($mode -eq 'new_prompt') {
            $sepIdx = [Array]::IndexOf($captured, '--')
            if ($sepIdx -lt 0 -or $sepIdx + 1 -ge $captured.Count -or $captured[$sepIdx + 1] -cne '自动加入测试提示') { throw 'New session did not pass initial interactive prompt after --.' }
        }
        if ($mode -eq 'extra' -and ([Array]::IndexOf($captured, '--verbose') -lt 0 -or [Array]::IndexOf($captured, 'value with spaces') -lt [Array]::IndexOf($captured, '--verbose'))) { throw 'Extra arguments were lost or reordered.' }
    }
    'Claude interactive launch argument tests passed.'
} finally {
    $env:PATH = $oldPath; $env:AGENTLINK_HOME = $oldHome; $env:AGENTLINK_TEST_CAPTURE = $oldCapture
    if (Test-Path -LiteralPath $root) { Remove-Item -LiteralPath $root -Recurse -Force }
}
