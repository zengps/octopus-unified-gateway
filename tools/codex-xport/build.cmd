@echo off
setlocal
set "CSC=%WINDIR%\Microsoft.NET\Framework64\v4.0.30319\csc.exe"
if not exist "%CSC%" set "CSC=%WINDIR%\Microsoft.NET\Framework\v4.0.30319\csc.exe"
if not exist "%CSC%" (
  echo .NET Framework C# compiler not found. 1>&2
  exit /b 1
)
set "DEST=%~1"
if not defined DEST set "DEST=%~dp0codex_xport.exe"
"%CSC%" /nologo /target:exe /optimize+ /out:"%DEST%" "%~dp0codex_xport.cs"
exit /b %errorlevel%
