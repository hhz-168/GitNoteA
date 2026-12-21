<#
.SYNOPSIS
    開發模式啟動桌面版（Tauri dev + Vite + Go sidecar）。

.DESCRIPTION
    ★ 這是本專案的標準開發方式（2026-12-09 起）：日常一律跑這支，改完存檔即生效，
    不需要 rebuild 或重啟 App；也**不要**主動執行 build-desktop.*（產安裝包）除非使用者明確要求。

    1. 依目前主機平台編譯 sidecar 到 src-tauri/binaries/
    2. 以 Tauri CLI 啟動 WebView（beforeDevCommand 會自動起 Vite dev server）
    3. Rust 端會 spawn sidecar、完成 PORT 握手並注入 API base

    需要 Rust 工具鏈（rustup）與 Tauri 的系統依賴：
      Windows: Visual Studio C++ Build Tools + WebView2
      macOS:   Xcode Command Line Tools
      Linux:   webkit2gtk-4.1 / libappindicator3 / librsvg2

.PARAMETER UseHubVite
    接上 `scripts/dev-hub.ps1` 已經開好的共用 Vite（0.0.0.0:5173），
    不再自己起 dev server、也不會去搶 5173。一次改動可以同時套用到
    web／Windows 桌面／WSL 的 Linux 桌面／Android。
#>
param(
    [switch]$UseHubVite
)

$ErrorActionPreference = "Stop"
$RootDir = Split-Path -Parent $PSScriptRoot

if (-not (Get-Command "cargo" -ErrorAction SilentlyContinue)) {
    Write-Host "找不到 cargo。請先安裝 Rust：" -ForegroundColor Red
    Write-Host "  winget install --id Rustlang.Rustup -e" -ForegroundColor Yellow
    Write-Host "  （或參考 https://rustup.rs）安裝後重開終端機。" -ForegroundColor Yellow
    exit 1
}

$Target = switch ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture) {
    "Arm64" {
        if ([System.Runtime.InteropServices.RuntimeInformation]::IsOSPlatform([System.Runtime.InteropServices.OSPlatform]::Windows)) {
            "windows-arm64"
        } elseif ([System.Runtime.InteropServices.RuntimeInformation]::IsOSPlatform([System.Runtime.InteropServices.OSPlatform]::OSX)) {
            "darwin-arm64"
        } else {
            "linux-arm64"
        }
    }
    default {
        if ([System.Runtime.InteropServices.RuntimeInformation]::IsOSPlatform([System.Runtime.InteropServices.OSPlatform]::Windows)) {
            "windows-amd64"
        } elseif ([System.Runtime.InteropServices.RuntimeInformation]::IsOSPlatform([System.Runtime.InteropServices.OSPlatform]::OSX)) {
            "darwin-amd64"
        } else {
            "linux-amd64"
        }
    }
}

# 先停掉既有桌面實例（正式 exe 或先前的 dev），避免 single-instance 把新視窗丟回舊 process。
$existing = Get-Process -Name "gitnotea-desktop","gitnote-desktop","houzin-webnote" -ErrorAction SilentlyContinue
if ($existing) {
    Write-Host "==> Stopping existing desktop instances..." -ForegroundColor Cyan
    $existing | ForEach-Object {
        Write-Host "    Stop PID $($_.Id) ($($_.ProcessName))"
        Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue
    }
    Start-Sleep -Milliseconds 600
}

# 停掉占用 5173 的殘留 Vite：Tauri dev 會自己起一個，兩者搶埠會導致載到錯誤頁面。
# 接 hub 時反過來——那個 5173 是我們要用的，不能殺。
if ($UseHubVite) {
    $hub = Get-NetTCPConnection -LocalPort 5173 -State Listen -ErrorAction SilentlyContinue
    if (-not $hub) {
        throw "找不到 5173 上的共用 Vite。請先跑 scripts/dev-hub.ps1，或不要加 -UseHubVite。"
    }
} else {
    $portOwners = Get-NetTCPConnection -LocalPort 5173 -State Listen -ErrorAction SilentlyContinue |
        Select-Object -ExpandProperty OwningProcess -Unique
    foreach ($ownerPid in $portOwners) {
        if (-not $ownerPid) { continue }
        $proc = Get-Process -Id $ownerPid -ErrorAction SilentlyContinue
        if ($proc -and $proc.ProcessName -eq "node") {
            Write-Host "==> Releasing port 5173 (Stop node PID $ownerPid)" -ForegroundColor Cyan
            Stop-Process -Id $ownerPid -Force -ErrorAction SilentlyContinue
            Start-Sleep -Milliseconds 400
        }
    }
}

Write-Host "==> Building sidecar for $Target..." -ForegroundColor Cyan
& (Join-Path $PSScriptRoot "build-sidecar.ps1") -Targets $Target
if ($LASTEXITCODE -ne 0) { throw "sidecar build failed" }

# 先建一份 dev-sidecar 副本，Rust 殼層優先從這裡啟動；後續 Go 熱重載只更新這份。
$triple = switch ($Target) {
    "windows-amd64" { "x86_64-pc-windows-msvc" }
    "windows-arm64" { "aarch64-pc-windows-msvc" }
    "linux-amd64"   { "x86_64-unknown-linux-gnu" }
    "linux-arm64"   { "aarch64-unknown-linux-gnu" }
    "darwin-arm64"  { "aarch64-apple-darwin" }
    "darwin-amd64"  { "x86_64-apple-darwin" }
}
$ext = if ($triple -like "*windows*") { ".exe" } else { "" }
$devSidecarDir = Join-Path $RootDir "src-tauri\target\debug\dev-sidecar"
New-Item -ItemType Directory -Force -Path $devSidecarDir | Out-Null
Copy-Item -Force `
    (Join-Path $RootDir "src-tauri\binaries\houzin-webnote-$triple$ext") `
    (Join-Path $devSidecarDir "houzin-webnote-$triple$ext")

Write-Host "==> Starting Go sidecar watcher (auto-rebuild on .go changes)..." -ForegroundColor Cyan
$watcher = Start-Process -FilePath "node" `
    -ArgumentList @((Join-Path $PSScriptRoot "dev-sidecar-watch.mjs"), "--target", $Target) `
    -WorkingDirectory $RootDir -NoNewWindow -PassThru

Write-Host "==> Launching Tauri dev (Vue/TS hot reload + Go auto-rebuild)..." -ForegroundColor Cyan
Push-Location $RootDir
try {
    if ($UseHubVite) {
        # devUrl 仍是 tauri.conf.json 的 http://localhost:5173 → 直接接上 hub 那台。
        # 用 --config 清空 beforeDevCommand：否則它會再起一台 Vite 撞 strictPort
        # （`--no-dev-server` 是關掉「靜態檔內建伺服器」，不是關 beforeDevCommand）。
        Write-Host "    使用共用 Vite（不另起 dev server）" -ForegroundColor DarkGray
        # --config 走檔案而不是內嵌 JSON：PowerShell 傳給原生程式的引號會被吃掉。
        $cfgDir = Join-Path $env:TEMP 'dev-hub'
        New-Item -ItemType Directory -Force -Path $cfgDir | Out-Null
        $cfgFile = Join-Path $cfgDir 'tauri-attach.json'
        [System.IO.File]::WriteAllText($cfgFile, '{"build":{"beforeDevCommand":""}}', (New-Object System.Text.UTF8Encoding($false)))
        corepack pnpm dlx "@tauri-apps/cli@^2" dev -c $cfgFile
    } else {
        corepack pnpm dlx "@tauri-apps/cli@^2" dev
    }
} finally {
    Pop-Location
    if ($watcher -and -not $watcher.HasExited) {
        Write-Host "==> Stopping Go sidecar watcher..." -ForegroundColor Cyan
        Stop-Process -Id $watcher.Id -Force -ErrorAction SilentlyContinue
    }
}
