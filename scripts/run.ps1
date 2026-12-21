# 一律以專案根目錄為 cwd 啟動 dist\houzin-webnote.exe，避免在 dist/ 下執行導致讀空 DB、未載 .env。
$ErrorActionPreference = "Stop"

$RootDir = Split-Path -Parent $PSScriptRoot
$ExePath = Join-Path $RootDir "dist\houzin-webnote.exe"

if (!(Test-Path $ExePath)) {
    throw "找不到 $ExePath，請先執行 scripts\build.ps1"
}

Write-Host "==> Stopping existing houzin-webnote.exe (if any)..." -ForegroundColor Cyan
Get-Process -Name "houzin-webnote" -ErrorAction SilentlyContinue | ForEach-Object {
    Write-Host "    Stop PID $($_.Id)"
    Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue
}
Start-Sleep -Milliseconds 400

Write-Host "==> Starting from project root: $RootDir" -ForegroundColor Cyan
Start-Process -FilePath $ExePath -WorkingDirectory $RootDir
Write-Host "Started. Open http://localhost:8080" -ForegroundColor Green
