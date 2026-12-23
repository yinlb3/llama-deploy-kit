@echo off
rem @author yinlb, kimi-flash, deepseek-flash
chcp 65001 >nul
title Local LLM Deployment Tool
cd /d "%~dp0"

where powershell >nul 2>&1
if errorlevel 1 (
    echo [ERROR] Windows PowerShell not found.
    if "%~1"=="" pause
    exit /b 1
)

powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0deploy.ps1" %*
set "RC=%ERRORLEVEL%"
echo.
if not "%RC%"=="0" echo [Deployment] finished with exit code %RC%.
if "%~1"=="" pause
exit /b %RC%
