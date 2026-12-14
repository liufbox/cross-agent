@echo off
setlocal
"%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -ExecutionPolicy Bypass -File "%~dp0scripts\Install-TeamStartMenu.ps1" -Pin
set "result=%errorlevel%"
pause
exit /b %result%
