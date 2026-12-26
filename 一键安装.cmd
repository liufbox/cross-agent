@echo off
setlocal
set "SCRIPT=%~dp0scripts\Install-AgentLink.ps1"
if not exist "%SCRIPT%" (
  echo Missing scripts\Install-AgentLink.ps1. Re-extract the complete portable ZIP.
  pause
  exit /b 1
)
"%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -ExecutionPolicy Bypass -File "%SCRIPT%" %*
set "result=%errorlevel%"
pause
exit /b %result%
