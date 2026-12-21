<#
.SYNOPSIS
    建置桌面版安裝檔（Windows 包裝，跨平台邏輯在 scripts/build-desktop.mjs）。

.DESCRIPTION
    1. 依主機平台編譯 sidecar（可用 -Targets 覆寫）
    2. 前端由 tauri.conf.json 的 beforeBuildCommand 建置
    3. `tauri build` 產出安裝檔；加 -Portable 會另外產生免安裝 zip（僅 Windows）

    真正流程在 scripts/build-desktop.mjs，CI 的 macOS/Linux 也用同一支。

    ⚠️ 不要主動執行。日常開發一律用 scripts/dev-desktop.ps1 的 dev 模式
    （Vite HMR ＋ Go 自動重建，存檔即生效）；只有使用者明確要求「build 安裝檔」時才產出安裝包。

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File .\scripts\build-desktop.ps1
    powershell -ExecutionPolicy Bypass -File .\scripts\build-desktop.ps1 -Targets windows-amd64
    powershell -ExecutionPolicy Bypass -File .\scripts\build-desktop.ps1 -Portable
#>
param(
    [string[]]$Targets,
    [switch]$Portable,
    [string]$Bundles,
    [string]$Config
)

$ErrorActionPreference = "Stop"
$RootDir = Split-Path -Parent $PSScriptRoot

if (-not (Get-Command "node" -ErrorAction SilentlyContinue)) {
    Write-Host "找不到 node。請先安裝 Node.js 22+。" -ForegroundColor Red
    exit 1
}

$nodeArgs = @((Join-Path $PSScriptRoot "build-desktop.mjs"))
if ($Targets) { $nodeArgs += @("--targets", ($Targets -join ",")) }
if ($Bundles) { $nodeArgs += @("--bundles", $Bundles) }
if ($Config) { $nodeArgs += @("--config", $Config) }
if ($Portable) { $nodeArgs += "--portable" }

Push-Location $RootDir
try {
    node @nodeArgs
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}
