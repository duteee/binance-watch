@echo off
setlocal
cd /d "%~dp0"
where pythonw.exe >nul 2>&1
if errorlevel 1 (
    echo Python 3.10+ with Tk is required.
    pause
    exit /b 1
)
start "" pythonw.exe "%~dp0desktop.py"
