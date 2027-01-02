@echo off
setlocal EnableExtensions DisableDelayedExpansion
set "result=1"
set "gitRoot="
rem Locate Git for Windows without accidentally starting the WSL bash launcher.
for %%G in (git.exe) do set "gitDir=%%~dp$PATH:G"
if defined gitDir (
    if exist "%gitDir%..\bin\bash.exe" set "gitRoot=%gitDir%.."
    if not defined gitRoot if exist "%gitDir%..\..\bin\bash.exe" set "gitRoot=%gitDir%..\.."
)
for %%D in ("%ProgramFiles%\Git" "%ProgramW6432%\Git" "%LocalAppData%\Programs\Git") do (
    if not defined gitRoot if exist "%%~D\bin\bash.exe" set "gitRoot=%%~D"
)
if not defined gitRoot (
    echo Git Bash was not found. Install Git for Windows or add Git to PATH.
    goto done
)
pushd "%~dp0" || goto done
set "PATH=%gitRoot%\usr\bin;%PATH%"
"%gitRoot%\bin\bash.exe" --noprofile --norc ./build-desktop.sh
set "result=%errorlevel%"
popd
:done
if not "%result%"=="0" echo Desktop build failed. Exit code %result%.
if not defined CI if /i not "%~1"=="--no-pause" pause
exit /b %result%
