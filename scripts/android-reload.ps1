<#
.SYNOPSIS
  Android 驗證迴圈一條龍：對齊 WSL clone → 同步 dirty → 建 APK → 安裝 → 重啟 → CDP。

.DESCRIPTION
  為什麼需要這支：Android 原生（Kotlin／src-tauri/gen/android）不在 Vite HMR 範圍，
  改一行就要走完整迴圈。手動做要 4～5 條指令，而且 App 每次重啟後
  `webview_devtools_remote_<pid>` 的 socket 名字都會變——很容易 forward 到舊的、空的
  socket，之後所有 CDP 呼叫就一路 fetch failed（實測踩過）。

  兩份工作區（刻意分開，見 AGENTS.md）：
    * Windows：`c:\projs\my\git-note`＝前端／日常改碼的權威來源
    * WSL：`~/projs/git-note`＝Android／Linux 建置用（ext4；不能跟 Windows 共用
      node_modules／target／執行檔）
  對齊步驟委託 `scripts/sync-wsl.ps1`（與 dev-hub 共用）：先 ff-merge
  到 Windows 分支 HEAD，再疊 dirty。

  APK 一定在 WSL 建（Android SDK／NDK 裝在那邊）。

.PARAMETER Device
  adb 序號。預設 WSA 的 127.0.0.1:58526；實機請填 adb devices 看到的那個。

.PARAMETER CdpPort
  本機 forward 出去的 port（給 CDP 用）。預設 5114。

.PARAMETER SkipSync
  跳過「git 對齊 + dirty 複製」（只改了 WSL 那邊的東西時用）。

.PARAMETER SkipGitSync
  只跳過 git ff-merge，仍複製 dirty 檔（緊急／WSL 有分叉 commit 時）。

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\android-reload.ps1

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\android-reload.ps1 -Device UBV7N18410002399 -NoForward
#>
param(
  [string]$Distro = 'Ubuntu-26.04',
  [string]$Device = '127.0.0.1:58526',
  [string]$Package = 'com.houzin.webnote',
  [int]$CdpPort = 5114,
  [switch]$SkipSync,
  [switch]$SkipGitSync,
  [switch]$SkipBuild,
  [switch]$SkipInstall,
  [switch]$NoForward,
  [int]$ReadyTimeoutSec = 45
)

$ErrorActionPreference = 'Stop'
$RepoRoot = Split-Path -Parent $PSScriptRoot

function Write-Step([string]$Text) {
  Write-Host ""
  Write-Host "=== $Text" -ForegroundColor Cyan
}

function Invoke-Wsl([string]$Command) {
  & wsl.exe -d $Distro -- bash -lic $Command
  if ($LASTEXITCODE -ne 0) { throw "WSL 指令失敗（exit $LASTEXITCODE）：$Command" }
}

# --- 1–2. 對齊 WSL clone（git ff + dirty；與 hub 共用 sync-wsl.ps1） ----------
$syncScript = Join-Path $PSScriptRoot 'sync-wsl.ps1'
if (-not $SkipSync) {
  $sync = & $syncScript -Distro $Distro -RepoRoot $RepoRoot -SkipGitSync:$SkipGitSync -PassThru
  if (-not $sync -or -not $sync.UncRepo) { throw 'sync-wsl.ps1 沒回傳 UncRepo' }
  $uncRepo = $sync.UncRepo
} else {
  Write-Step "定位 WSL clone（$Distro；-SkipSync）"
  $wslRepo = (& wsl.exe -d $Distro -- bash -lc 'cd ~/projs/git-note && pwd' 2>$null | Select-Object -First 1)
  if (-not $wslRepo) { throw "在 $Distro 找不到 ~/projs/git-note（先照 AGENTS.md 第四節建一份）" }
  $uncRepo = '\\wsl.localhost\' + $Distro + ($wslRepo -replace '/', '\')
  Write-Host "  WSL: $wslRepo"
  Write-Host "  UNC: $uncRepo"
}

# --- 3. 建 APK ---------------------------------------------------------------
$apk = Join-Path $uncRepo 'src-tauri\gen\android\app\build\outputs\apk\universal\debug\app-universal-debug.apk'
if (-not $SkipBuild) {
  Write-Step '建 APK（WSL；改 Kotlin 一定要走這步）'
  $sw = [Diagnostics.Stopwatch]::StartNew()
  Invoke-Wsl 'cd ~/projs/git-note && corepack pnpm@12.25.1 dlx "@tauri-apps/cli@^2" android build --debug --apk'
  $sw.Stop()
  Write-Host ("  編譯完成 {0:N1} 秒" -f $sw.Elapsed.TotalSeconds) -ForegroundColor Green
}
if (-not (Test-Path -LiteralPath $apk)) { throw "找不到 APK：$apk（先不要加 -SkipBuild）" }

# --- 4. 安裝並重啟 -----------------------------------------------------------
$adb = Join-Path $env:LOCALAPPDATA 'Android\platform-tools\adb.exe'
if (-not (Test-Path $adb)) { throw "找不到 adb：$adb" }
if ($Device -match ':') { & $adb connect $Device | Out-Null }
$state = (& $adb -s $Device get-state 2>$null | Select-Object -First 1)
if ($state -ne 'device') { throw "裝置 $Device 不在線（狀態：$state）" }

if (-not $SkipInstall) {
  Write-Step "安裝到 $Device"
  & $adb -s $Device install -r $apk
  if ($LASTEXITCODE -ne 0) { throw '安裝失敗' }
  Write-Step '重啟 App'
  & $adb -s $Device shell "am force-stop $Package" | Out-Null
  $out = & $adb -s $Device shell "am start -W -n $Package/.MainActivity"
  ($out | Select-String -Pattern 'TotalTime|Status' | ForEach-Object { "  $_" })
}

if ($NoForward) {
  Write-Host ""
  Write-Host "完成（-NoForward：沒有接 devtools）" -ForegroundColor Green
  exit 0
}

# --- 5. 找 WebView 的 devtools socket 並 forward ------------------------------
Write-Step '接上 WebView devtools'
$deadline = (Get-Date).AddSeconds($ReadyTimeoutSec)
$sock = $null
while ((Get-Date) -lt $deadline) {
  $raw = & $adb -s $Device shell 'cat /proc/net/unix | grep -o "webview_devtools_remote_[0-9]*"' 2>$null
  $candidate = ($raw | Where-Object { $_ } | Select-Object -Last 1)
  if ($candidate) { $sock = $candidate.Trim(); break }
  Start-Sleep -Milliseconds 500
}
if (-not $sock) { throw "等了 $ReadyTimeoutSec 秒仍找不到 webview_devtools_remote（App 沒起來？）" }
Write-Host "  socket: $sock"

& $adb -s $Device forward --remove "tcp:$CdpPort" 2>$null | Out-Null
& $adb -s $Device forward "tcp:$CdpPort" "localabstract:$sock" | Out-Null
if ($LASTEXITCODE -ne 0) { throw "forward 失敗（socket 可能是空的）" }

$pages = $null
$deadline = (Get-Date).AddSeconds($ReadyTimeoutSec)
while ((Get-Date) -lt $deadline) {
  try {
    $resp = Invoke-WebRequest -UseBasicParsing "http://127.0.0.1:$CdpPort/json/list" -TimeoutSec 3
    if ($resp.StatusCode -eq 200) { $pages = ($resp.Content | ConvertFrom-Json); break }
  } catch { }
  Start-Sleep -Milliseconds 700
}
if (-not $pages) { throw "forward 建好了但 CDP 沒回應（http://127.0.0.1:$CdpPort/json/list）" }

Write-Host ("  CDP: http://127.0.0.1:{0}/json/list（{1} 個頁面）" -f $CdpPort, @($pages).Count) -ForegroundColor Green
Write-Host ""
Write-Host "完成。之後可直接熱改分頁 driver，不必重編：" -ForegroundColor Green
Write-Host "  `$env:CDP_PORT='$CdpPort'" -ForegroundColor DarkGray
Write-Host "  GitNoteAFiles.sharePdfWithDriver(html, name, driverText)" -ForegroundColor DarkGray
