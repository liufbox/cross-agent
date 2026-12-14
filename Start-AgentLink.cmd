@echo off
setlocal
set "SCRIPT=%~dp0Start-AgentLink.ps1"
if not exist "%SCRIPT%" (
  echo Missing Start-AgentLink.ps1. Re-extract the complete portable ZIP.
  pause
  exit /b 1
)
"%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -ExecutionPolicy Bypass -File "%SCRIPT%"
if errorlevel 1 pause
endlocal
