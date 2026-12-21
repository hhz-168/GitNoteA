<#
.SYNOPSIS
  Android「改 UI 零重建」迴圈：dev 版 APK + Vite HMR（存檔 1～2 秒就在裝置上生效）。

.DESCRIPTION
  為什麼要這支：`tauri android build` 會把 web/apps/web/dist 嵌進 Rust 執行檔，
  改一行 CSS 也失效整個 crate，四個 ABI 重編重連結（實測每次約 2 分鐘）。
  這支改成「dev 模式」：Rust 只編一次（帶 `--cfg dev`，讓 tauri 載入 build.devUrl），
  之後前端由 Vite dev server 供應，改 web/ 的檔案存檔即生效。

  分工：**建置在 WSL**（Android SDK／NDK 在那）、**Vite 與安裝在 Windows**
  （工作區在 Windows，HMR 才看得到你改的檔案；WSA／實機也接 Windows 的 adb）。
  裝置用 `adb reverse tcp:5173 tcp:5173` 把 5173 接回 Windows 的 Vite。

  熱重載邊界（和 Linux 桌面不一樣）：
    * `web/` → Vite HMR，不必重跑本腳本
    * Go（`internal/`／`pkg/`／`cmd/mobile`／`go.mod`）→ **嵌在 mobile.aar**，HMR 管不到。
      加 `-RebuildGo`＝`sync-wsl` → `build-mobile-aar.sh` → 重打包／安裝。
      （實測踩過：前端已有「加星」、WSA 仍點了沒存——就是 AAR 舊了。）
    * Rust（`src-tauri/`）→ 重跑本腳本（不必 -RebuildGo）
    * 換裝置／ABI → 重跑本腳本

.PARAMETER Device
  adb 序號。預設 WSA 的 127.0.0.1:58526；實機請填 adb devices 看到的那個。

.PARAMETER Abi
  覆寫 ABI（預設讀裝置的 ro.product.cpu.abi）。目前只支援 x86_64 與 arm64-v8a。

.PARAMETER RebuildGo
  先 sync-wsl，再重出 mobile.aar，然後打包安裝（改 Go 後端時用；約多 30～60 秒）。

.PARAMETER SkipSync
  搭配 -RebuildGo 時跳過 sync-wsl（WSL 已對齊時）。

.PARAMETER SkipBuild
  跳過 WSL 建置，直接用上次的 APK 重裝。

.PARAMETER SkipInstall
  不重裝 App，只確保 reverse／Vite 就緒（App 已在跑、只是要看 HMR 時最快）。

.PARAMETER CdpPort
  同時把 WebView devtools socket forward 到本機（給 CDP 用）。預設 0＝不 forward。

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\android-dev-loop.ps1

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\android-dev-loop.ps1 -RebuildGo
    改了 Go 後端（例如加星 API）後讓 WSA 跟上。

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\android-dev-loop.ps1 -Device UBV7N18410002399 -CdpPort 9333

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\android-dev-loop.ps1 -SkipInstall -CdpPort 9333
#>
param(
  [string]$Distro = 'Ubuntu-26.04',
  [string]$Device = '127.0.0.1:58526',
  [string]$Package = 'com.houzin.webnote',
  [string]$Abi = '',
  [int]$CdpPort = 0,
  [int]$DevPort = 5173,
  [switch]$RebuildGo,
  [switch]$SkipSync,
  [switch]$SkipBuild,
  [switch]$SkipInstall
)

$ErrorActionPreference = 'Stop'
$RepoRoot = Split-Path -Parent $PSScriptRoot
$Adb = if ($env:ADB) { $env:ADB } else { Join-Path $env:LOCALAPPDATA 'Android\platform-tools\adb.exe' }
if (-not (Test-Path $Adb)) { throw "找不到 adb：$Adb（用 -Adb 或設 ADB 環境變數指定）" }

function Write-Step([string]$Text) {
  Write-Host ""
  Write-Host "=== $Text" -ForegroundColor Cyan
}

function Invoke-Adb([string[]]$AdbArgs, [switch]$AllowFail) {
  $out = & $Adb -s $Device @AdbArgs 2>&1
  if ($LASTEXITCODE -ne 0 -and -not $AllowFail) {
    throw "adb $($AdbArgs -join ' ') 失敗：$out"
  }
  return ($out | Out-String).Trim()
}

# --- 1. 確認裝置 ---------------------------------------------------------------
Write-Step "確認裝置（$Device）"
$devices = (& $Adb devices | Out-String)
if ($devices -notmatch [regex]::Escape($Device) + '\s+device') {
  if ($Device -match '^127\.0\.0\.1:') {
    Write-Host "  adb connect $Device" -ForegroundColor DarkGray
    & $Adb connect $Device | Out-Null
    Start-Sleep -Seconds 2
    $devices = (& $Adb devices | Out-String)
  }
}
if ($devices -notmatch [regex]::Escape($Device) + '\s+device') {
  throw "裝置 $Device 不在線（adb devices 看不到）。WSA 請確認已啟動：WSA-Next.exe launch"
}
Write-Host "  在線" -ForegroundColor Green

# --- 2. 決定 ABI ---------------------------------------------------------------
$deviceAbi = (Invoke-Adb @('shell', 'getprop', 'ro.product.cpu.abi')).Trim()
if (-not $Abi) {
  $Abi = switch -Regex ($deviceAbi) {
    '^arm64' { 'arm64-v8a' }
    '^x86_64' { 'x86_64' }
    default { throw "裝置 ABI 是 '$deviceAbi'，本腳本只支援 x86_64 與 arm64-v8a" }
  }
}
Write-Host "  裝置 ABI: $deviceAbi → 打包用 $Abi"

# --- 2b. Go → mobile.aar（與 Linux sidecar 不同：不會自動重建） ----------------
# 從 WSL 比對來源與 aar 時間；過期就警告（或 -RebuildGo 直接重出）。
$staleSh = Join-Path $env:TEMP 'gitnotea-aar-stale.sh'
$staleBody = @(
  '#!/usr/bin/env bash'
  'set -euo pipefail'
  'cd ~/projs/git-note'
  'aar=src-tauri/gen/android/app/libs/mobile.aar'
  'if [ ! -f "$aar" ]; then echo MISSING; exit 0; fi'
  'aar_t=$(stat -c %Y "$aar")'
  'newest=$aar_t'
  'while IFS= read -r -d "" f; do'
  '  t=$(stat -c %Y "$f")'
  '  if [ "$t" -gt "$newest" ]; then newest=$t; fi'
  'done < <(find cmd/mobile internal pkg go.mod go.sum -type f \( -name "*.go" -o -name "go.mod" -o -name "go.sum" \) -print0 2>/dev/null)'
  'if [ "$newest" -gt "$aar_t" ]; then echo STALE; else echo OK; fi'
) -join "`n"
[System.IO.File]::WriteAllText($staleSh, $staleBody + "`n", (New-Object System.Text.UTF8Encoding $false))
$staleShWsl = (& wsl.exe -d $Distro -- wslpath -a ($staleSh -replace '\\', '/')).Trim()
$aarState = ((& wsl.exe -d $Distro -- bash $staleShWsl) | Select-Object -Last 1).Trim()

if ($RebuildGo) {
  if (-not $SkipSync) {
    & (Join-Path $PSScriptRoot 'sync-wsl.ps1') -Distro $Distro -RepoRoot $RepoRoot
  }
  Write-Step '重出 mobile.aar（Go 後端）'
  & wsl.exe -d $Distro -- bash -lc 'cd ~/projs/git-note && bash scripts/build-mobile-aar.sh'
  if ($LASTEXITCODE -ne 0) { throw "build-mobile-aar 失敗（exit $LASTEXITCODE）" }
  # AAR 換了一定要重打包／重裝
  $SkipBuild = $false
  $SkipInstall = $false
} elseif ($aarState -eq 'MISSING') {
  Write-Host '  警告：WSL 沒有 mobile.aar。Go API 不會進 App；請加 -RebuildGo 建一次。' -ForegroundColor Yellow
} elseif ($aarState -eq 'STALE') {
  Write-Host '  警告：Go 來源比 mobile.aar 新——WSA 後端可能缺功能（前端 HMR 仍會顯示 UI）。' -ForegroundColor Yellow
  Write-Host '  改過 Go 後請跑：powershell -ExecutionPolicy Bypass -File .\scripts\android-dev-loop.ps1 -RebuildGo' -ForegroundColor Yellow
}

# --- 3. 建置 dev APK（WSL） ----------------------------------------------------
$apkWin = Join-Path $env:TEMP "gitnotea-dev-$Abi.apk"
if (-not $SkipBuild) {
  Write-Step "建置 dev APK（$Distro，RUSTFLAGS=--cfg dev + gradle 只打包）"
  $scriptWsl = (& wsl.exe -d $Distro -- wslpath -a ($PSCommandPath -replace '\\', '/')).Trim()
  $shWsl = ($scriptWsl -replace 'android-dev-loop\.ps1$', 'android/build-dev-apk.sh')
  & wsl.exe -d $Distro -- bash -lc "$shWsl $Abi"
  if ($LASTEXITCODE -ne 0) { throw "WSL 建置失敗（exit $LASTEXITCODE）" }
} else {
  Write-Host "  跳過建置" -ForegroundColor DarkGray
}
if (-not (Test-Path $apkWin)) { throw "找不到 APK：$apkWin（先不要 -SkipBuild 跑一次）" }

# --- 4. 安裝 -------------------------------------------------------------------
if (-not $SkipInstall) {
  Write-Step "安裝（$(Split-Path -Leaf $apkWin)，$([math]::Round((Get-Item $apkWin).Length / 1MB)) MB）"
  $install = & $Adb -s $Device install -r $apkWin 2>&1 | Out-String
  if ($install -notmatch 'Success') { throw "安裝失敗：$install" }
  Write-Host "  Success" -ForegroundColor Green
} else {
  Write-Host "  跳過安裝" -ForegroundColor DarkGray
}

# --- 5. adb reverse（裝置的 5173 → Windows 的 Vite） ---------------------------
Write-Step "adb reverse tcp:$DevPort（裝置 → 本機 Vite）"
Invoke-Adb @('reverse', "tcp:${DevPort}", "tcp:${DevPort}") | Out-Null
Write-Host "  ok" -ForegroundColor Green

# --- 6. 啟動 Vite（Windows，指向工作區） ---------------------------------------
Write-Step "Vite dev server（Windows，port $DevPort）"
$listening = Get-NetTCPConnection -LocalPort $DevPort -State Listen -ErrorAction SilentlyContinue
if ($listening) {
  Write-Host "  已在跑，沿用" -ForegroundColor Green
} else {
  $log = Join-Path $env:TEMP 'vite-dev.log'
  Start-Process -FilePath 'cmd.exe' -WindowStyle Hidden -ArgumentList '/c', "corepack pnpm --dir web --filter @webnote/web dev > `"$log`" 2>&1"
  $deadline = (Get-Date).AddSeconds(40)
  do {
    Start-Sleep -Milliseconds 800
    $listening = Get-NetTCPConnection -LocalPort $DevPort -State Listen -ErrorAction SilentlyContinue
  } while (-not $listening -and (Get-Date) -lt $deadline)
  if (-not $listening) { throw "Vite 沒起來，看 $log" }
  Write-Host "  已啟動（log: $log）" -ForegroundColor Green
}

# --- 7. 啟動 App ---------------------------------------------------------------
if (-not $SkipInstall) {
  Write-Step "啟動 App"
  Invoke-Adb @('shell', 'am', 'force-stop', $Package) -AllowFail | Out-Null
  $start = Invoke-Adb @('shell', 'am', 'start', '-W', '-n', "$Package/.MainActivity")
  ($start -split "`n" | Where-Object { $_ -match '^(Status|LaunchState|TotalTime)' }) | ForEach-Object {
    Write-Host "  $($_.Trim())"
  }
}

# --- 8.（可選）CDP forward -----------------------------------------------------
if ($CdpPort -gt 0) {
  Write-Step "WebView devtools → 127.0.0.1:$CdpPort"
  Start-Sleep -Seconds 2
  $sock = (Invoke-Adb @('shell', 'cat /proc/net/unix') -AllowFail) -split "`n" |
    Select-String -Pattern 'webview_devtools_remote_\d+' -AllMatches |
    ForEach-Object { $_.Matches.Value } | Select-Object -Last 1
  if (-not $sock) { throw "找不到 webview_devtools_remote socket（App 沒起來？）" }
  Invoke-Adb @('forward', "tcp:$CdpPort", "localabstract:$sock") | Out-Null
  Write-Host "  $sock → http://127.0.0.1:$CdpPort/json" -ForegroundColor Green
}

Write-Step "完成"
Write-Host @"
  改 web/：存檔 1～2 秒生效（Vite HMR），不必重跑。
  改 Go：  powershell -ExecutionPolicy Bypass -File .\scripts\android-dev-loop.ps1 -RebuildGo
  改 Rust：重跑本腳本（不必 -RebuildGo）。
  注意：dev 版 APK 用 debug keystore 簽章，和 Play／release 版衝突——同一台裝置只能擇一。
"@ -ForegroundColor Yellow
