param(
    [Parameter(Mandatory)][guid]$Project,
    [string]$Exe = (Join-Path $PSScriptRoot '..\bin\team\agentlink.exe')
)

$ErrorActionPreference = 'Stop'
$program = [System.IO.Path]::GetFullPath((Get-Item -LiteralPath $Exe).FullName)
$quotedProgram = '"' + $program.Replace('"', '\"') + '"'
$handler = @{
    type = 'command'
    command = "$quotedProgram team agy-presence --project $($Project.ToString('D'))"
    timeout = 5
}
@{
    'agentlink-presence' = @{
        PreInvocation = @($handler)
        Stop = @($handler)
    }
} | ConvertTo-Json -Depth 6
