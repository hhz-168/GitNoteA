<#
.SYNOPSIS
    產生 Tauri externalBin 所需的 sidecar 執行檔（Windows 包裝，跨平台邏輯在 .mjs）。

.DESCRIPTION
    Tauri v2 的 `bundle.externalBin` 會依「目前編譯的 target triple」尋找
    `src-tauri/binaries/<name>-<triple>[.exe]`，因此每個平台都要有對應檔名。

    真正的建置邏輯在 scripts/build-sidecar.mjs（CI 的 macOS/Linux 也用同一支），
    這裡只負責把 PowerShell 參數轉過去。沒安裝 Go 時會自動使用 Docker。

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File .\scripts\build-sidecar.ps1
    powershell -ExecutionPolicy Bypass -File .\scripts\build-sidecar.ps1 -Targets windows-amd64
    powershell -ExecutionPolicy Bypass -File .\scripts\build-sidecar.ps1 -All
#>
param(
    [string[]]$Targets,
    [switch]$All
)

$ErrorActionPreference = "Stop"
$RootDir = Split-Path -Parent $PSScriptRoot

if (-not (Get-Command "node" -ErrorAction SilentlyContinue)) {
    Write-Host "找不到 node。請先安裝 Node.js 22+。" -ForegroundColor Red
    exit 1
}

$scriptPath = Join-Path $RootDir "scripts\build-sidecar.mjs"
$nodeArgs = @($scriptPath)
if ($All) {
    $nodeArgs += "--all"
} elseif ($Targets) {
    $nodeArgs += @("--targets", ($Targets -join ","))
}

Push-Location $RootDir
try {
    node @nodeArgs
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} finally {
    Pop-Location
}
