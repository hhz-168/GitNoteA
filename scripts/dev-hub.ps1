<#
.SYNOPSIS
  一個前端、四種殼層：用「一台 Vite」同時開發與驗證 web／Windows 桌面／
  WSL 的 Linux 桌面／Android，四邊共享同一份 HMR。

.DESCRIPTION
  為什麼這樣最快：
    * 前端的 HMR 是「一個 Vite 把更新廣播給所有連上的客戶端」。開四台 Vite
      等於同一份檔案編四次、四組 module graph，而且 5173 被 strictPort 佔住，
      後開的 Tauri dev 會直接失敗。
    * 所以本腳本只起 **一台** Vite（綁 0.0.0.0:5173），其餘三個客戶端「接上去」：
        - web      ：瀏覽器直接開 http://127.0.0.1:5173
        - Windows  ：`tauri dev` + `--config build.beforeDevCommand=""`（devUrl 仍是 localhost:5173）
        - Linux    ：WSL 內的 `tauri dev -c {beforeDevCommand:"", devUrl:"<gateway IP>:5173"}`
                     （WSL2 是 NAT，只有 gateway IP 連得到 Windows 的埠）
        - Android  ：dev APK + `adb reverse tcp:5173`，WebView 也連同一台
      改一行前端 → 存檔 → 四個視窗一起在幾十毫秒內更新，不需要同步檔案。

  注意 `--no-dev-server` 不是這個用途（那是關掉「靜態檔的內建伺服器」），
  要清 `beforeDevCommand` 才不會多起一台 Vite。另外 WSL 裡若真的起了 Vite，
  Windows 的 127.0.0.1:5173 會被 wslrelay 搶走（載到舊 clone 的畫面）。

  每個客戶端仍各自連自己的後端（互不干擾）：
        - web     ：本腳本用 sidecar 執行檔起 web 後端在 8080（Vite 代理 /api）。
                    不帶 --standalone：帳號系統開啟，讀 repo 根目錄的 config.yaml／.env，
                    與正式 web 服務同一套登入／登出流程（單機模式是桌面殼層專用）。
        - Windows ：Rust 殼層 spawn sidecar（資料在 %APPDATA%\houzin-webnote）
        - Linux   ：WSL 的殼層 spawn sidecar（資料在 ~/.local/share/houzin-webnote）
        - Android ：App 內建 Go 後端（filesDir/vault）
    這是刻意分開的：同一份筆記庫被兩個 go-git 同時寫會撞 ref 鎖。

  什麼東西「不」熱重載：Go 後端與 Rust 殼層。
        - Windows／Linux：dev-sidecar-watch 會在 .go 變動時重建並重啟 sidecar。
          Linux 那份讀的是 WSL 的 clone（~/projs/git-note），前端不用同步，
          但後端／殼層改動要讓 WSL 的 clone 跟上——開 Linux 前會跑
          `scripts/sync-wsl.ps1`（ff-merge + dirty；可用 -SkipWslSync 關掉）。
        - Android：Go 嵌在 mobile.aar，HMR 管不到。改 Go 後跑
          `android-dev-loop.ps1 -RebuildGo`（sync-wsl → aar → 重裝；慢，少改）。

.PARAMETER NoWeb
  不開 web 模式（不起 8080 的 web 後端、不印網址）。

.PARAMETER NoWindows
  不開 Windows 桌面版。

.PARAMETER NoAndroid
  不開 Android（WSA／實機）。

.PARAMETER NoLinux
  不開 WSL 的 Linux 桌面版。

.PARAMETER SkipWslSync
  開 Linux 前不跑 sync-wsl.ps1（WSL 已分叉、要手動處理時）。

.PARAMETER Stop
  收工：停掉本腳本管的 Vite、8080 後端、桌面版行程、WSL 的 Vite／桌面版，
  並對 Android 下 am force-stop。

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\dev-hub.ps1

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\dev-hub.ps1 -NoAndroid -NoLinux
    只驗 web ＋ Windows 桌面（最快，兩個視窗）。

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\dev-hub.ps1 -Stop
#>
param(
  [switch]$NoWeb,
  [switch]$NoWindows,
  [switch]$NoAndroid,
  [switch]$NoLinux,
  [switch]$SkipWslSync,
  [switch]$Stop,
  [string]$Distro = 'Ubuntu-26.04',
  [string]$Device = '127.0.0.1:58526',
  # WSL 內的 clone（ext4）。前端由 Windows 的 Vite 供應，這裡只有 Go／Rust 需要跟版。
  [string]$LinuxRepo = '',
  [string]$WebVault = '',
  [int]$VitePort = 5173,
  [int]$WebApiPort = 8080,
  [int]$WindowsCdpPort = 9222,
  [int]$LinuxCdpPort = 9224,
  [int]$AndroidCdpPort = 9333
)

$ErrorActionPreference = 'Stop'
$RootDir = Split-Path -Parent $PSScriptRoot
# 摘要會用到；NoLinux 時留空。
$gw = ''
$LogDir = Join-Path $env:TEMP 'dev-hub'
New-Item -ItemType Directory -Force -Path $LogDir | Out-Null

function Write-Step([string]$Text) {
  Write-Host ''
  Write-Host "=== $Text" -ForegroundColor Cyan
}

function Test-Port([int]$Port) {
  return [bool](Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue)
}

# sidecar 執行檔比 Go 原始碼（internal／cmd／pkg 的 .go、go.mod、go.sum）舊，或檔案不存在，就回 $true。
# dev-hub 起的 web 後端不像桌面殼層有 watcher，改了 Go 不會自動重建，靠這個判斷補上。
function Test-SidecarStale([string]$ExePath) {
  if (-not (Test-Path $ExePath)) { return $true }
  $exeTime = (Get-Item $ExePath).LastWriteTime
  $srcRoots = @('internal', 'cmd', 'pkg') | ForEach-Object { Join-Path $RootDir $_ } | Where-Object { Test-Path $_ }
  $goFiles = @(Get-ChildItem -Path $srcRoots -Recurse -File -Filter *.go -ErrorAction SilentlyContinue)
  $modFiles = @('go.mod', 'go.sum') | ForEach-Object { Join-Path $RootDir $_ } | Where-Object { Test-Path $_ } | ForEach-Object { Get-Item $_ }
  $newest = @($goFiles + $modFiles) | Sort-Object LastWriteTime -Descending | Select-Object -First 1
  return [bool]($newest -and $newest.LastWriteTime -gt $exeTime)
}

function Stop-NodeOnPort([int]$Port, [string]$Why) {
  $owners = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue |
    Select-Object -ExpandProperty OwningProcess -Unique
  foreach ($ownerPid in $owners) {
    if (-not $ownerPid) { continue }
    $proc = Get-Process -Id $ownerPid -ErrorAction SilentlyContinue
    if ($proc -and $proc.ProcessName -eq 'node') {
      Write-Host "    釋放 $Port（停止 node PID $ownerPid，$Why）" -ForegroundColor DarkGray
      Stop-Process -Id $ownerPid -Force -ErrorAction SilentlyContinue
    }
  }
}

function Get-WslGateway([string]$DistroName) {
  $route = (& wsl.exe -d $DistroName -- ip route show default 2>&1) -join "`n"
  if ($route -match 'default\s+via\s+([0-9.]+)') { return $Matches[1] }
  return $null
}

# ---------------------------------------------------------------------------
# -Stop：一次收掉所有開發行程
# ---------------------------------------------------------------------------
if ($Stop) {
  Write-Step '收工：停止 dev hub 相關行程'
  Stop-NodeOnPort $VitePort 'Vite'
  Get-Process -Name 'houzin-webnote*' -ErrorAction SilentlyContinue | ForEach-Object {
    Write-Host "    停止後端 PID $($_.Id)（$($_.ProcessName)）" -ForegroundColor DarkGray
    Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue
  }
  Get-Process -Name 'gitnotea-desktop', 'gitnote-desktop', 'houzin-webnote-desktop' -ErrorAction SilentlyContinue | ForEach-Object {
    Write-Host "    停止桌面版 PID $($_.Id)（$($_.ProcessName)）" -ForegroundColor DarkGray
    Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue
  }
  # 一併關掉本腳本開出去的視窗（是 powershell -NoExit 跑 dev-desktop／android-dev-loop），
  # 否則它們會在背景重啟 App，下一次啟動就撞 single-instance。
  Get-CimInstance Win32_Process -Filter "Name='powershell.exe'" | Where-Object {
    $_.CommandLine -match 'dev-desktop\.ps1|android-dev-loop\.ps1|dev-sidecar-watch\.mjs'
  } | ForEach-Object {
    Write-Host "    停止視窗 PID $($_.ProcessId)" -ForegroundColor DarkGray
    Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue
  }
  & wsl.exe -d $Distro -- bash -lc "pkill -f 'tauri dev'; pkill -f 'scripts/dev-desktop.sh'; pkill -f gitnotea-desktop; pkill -f gitnote-desktop; for p in `$(ss -lptnH 'sport = :$VitePort' 2>/dev/null | grep -o 'pid=[0-9]*' | cut -d= -f2 | sort -u); do kill -9 `$p 2>/dev/null; done" 2>&1 | Out-Null
  $adb = Join-Path $env:LOCALAPPDATA 'Android\platform-tools\adb.exe'
  if (Test-Path $adb) {
    & $adb -s $Device shell am force-stop com.houzin.webnote 2>&1 | Out-Null
  }
  Write-Host '    完成' -ForegroundColor Green
  return
}

# ---------------------------------------------------------------------------
# 1. 共用 Vite（唯一一台）
# ---------------------------------------------------------------------------
Write-Step "共用 Vite（0.0.0.0:$VitePort）"
$listener = Get-NetTCPConnection -LocalPort $VitePort -State Listen -ErrorAction SilentlyContinue
$alreadyHub = $listener -and ($listener.LocalAddress -contains '0.0.0.0')
if ($alreadyHub) {
  Write-Host '    已在跑（0.0.0.0），沿用' -ForegroundColor Green
} else {
  if ($listener) { Stop-NodeOnPort $VitePort '舊的 loopback-only Vite，WSL 連不到' }
  $env:WEBNOTE_VITE_HOST = '0.0.0.0'
  $env:WEBNOTE_VITE_PORT = "$VitePort"
  $env:WEBNOTE_VITE_API_TARGET = "http://127.0.0.1:$WebApiPort"
  $viteLog = Join-Path $LogDir 'vite.log'
  Start-Process -FilePath 'cmd.exe' -WindowStyle Hidden -ArgumentList '/c', "corepack pnpm --dir web --filter @webnote/web dev > `"$viteLog`" 2>&1"
  $deadline = (Get-Date).AddSeconds(45)
  do {
    Start-Sleep -Milliseconds 700
    $listener = Get-NetTCPConnection -LocalPort $VitePort -State Listen -ErrorAction SilentlyContinue
  } while (-not $listener -and (Get-Date) -lt $deadline)
  if (-not $listener) { throw "Vite 沒起來，看 $viteLog" }
  Write-Host "    已啟動（log: $viteLog）" -ForegroundColor Green
}

# ---------------------------------------------------------------------------
# 2. web 模式的後端（Vite 的 /api 代理目標）
# ---------------------------------------------------------------------------
if (-not $NoWeb) {
  Write-Step "web 後端（帳號系統開啟，127.0.0.1:$WebApiPort）"
  $exe = Join-Path $RootDir 'src-tauri\binaries\houzin-webnote-x86_64-pc-windows-msvc.exe'
  $stale = Test-SidecarStale $exe
  if (Test-Port $WebApiPort) {
    if (-not $stale) {
      Write-Host '    已在跑，沿用' -ForegroundColor Green
    } else {
      # 只停我們自己的 sidecar（執行檔路徑相同）；其他行程占用的埠只警告，不硬殺。
      $owners = Get-NetTCPConnection -LocalPort $WebApiPort -State Listen -ErrorAction SilentlyContinue |
        Select-Object -ExpandProperty OwningProcess -Unique
      $ours = @($owners | ForEach-Object { Get-Process -Id $_ -ErrorAction SilentlyContinue } | Where-Object { $_.Path -eq $exe })
      if ($ours.Count -gt 0) {
        Write-Host "    $WebApiPort 上的 sidecar 比 Go 原始碼舊，停止後重建重啟" -ForegroundColor Yellow
        $ours | Stop-Process -Force
        Start-Sleep -Milliseconds 800
      } else {
        Write-Host "    警告：$WebApiPort 被其他行程占用，且它不是最新 sidecar；請停掉該行程後重跑 dev-hub" -ForegroundColor Yellow
      }
    }
  }
  if (-not (Test-Port $WebApiPort)) {
    if ($stale -or -not (Test-Path $exe)) {
      Write-Host '    sidecar 不存在或比 Go 原始碼舊，建置中…' -ForegroundColor DarkGray
      & (Join-Path $PSScriptRoot 'build-sidecar.ps1') -Targets windows-amd64
      if ($LASTEXITCODE -ne 0) { throw 'sidecar 建置失敗' }
    }
    # 預設沿用 config.yaml 的 vault，讓瀏覽器看到的是真的筆記；桌機版仍用自己的資料目錄。
    if (-not $WebVault) {
      $conf = Join-Path $RootDir 'config.yaml'
      if (Test-Path $conf) {
        $m = Select-String -Path $conf -Pattern '^\s*path:\s*"([^"]+)"' | Select-Object -First 1
        if ($m) { $WebVault = $m.Matches[0].Groups[1].Value }
      }
    }
    $dataDir = Join-Path $RootDir ".devdata\web-$WebApiPort"
    New-Item -ItemType Directory -Force -Path $dataDir | Out-Null
    # 不要加 --standalone：那會關掉帳號系統，而瀏覽器不是桌面殼層，
    # 登出鈕被隱藏、桌面設定頁又被路由守衛擋掉，web 端會沒有任何出口。
    $argList = @('--headless', "--port=$WebApiPort", '--data-dir', $dataDir)
    if ($WebVault) { $argList += @('--vault', $WebVault) }
    Start-Process -FilePath $exe -ArgumentList $argList -WorkingDirectory $RootDir -WindowStyle Hidden `
      -RedirectStandardOutput (Join-Path $LogDir 'web-backend.log') `
      -RedirectStandardError (Join-Path $LogDir 'web-backend.err')
    $deadline = (Get-Date).AddSeconds(30)
    do {
      Start-Sleep -Milliseconds 500
    } while (-not (Test-Port $WebApiPort) -and (Get-Date) -lt $deadline)
    if (-not (Test-Port $WebApiPort)) {
      throw "8080 後端沒起來，看 $(Join-Path $LogDir 'web-backend.err')"
    }
    Write-Host "    已啟動（vault: $(if ($WebVault) { $WebVault } else { '未指定' })）" -ForegroundColor Green
  }
}

# ---------------------------------------------------------------------------
# 3. Windows 桌面版（接共用 Vite）
# ---------------------------------------------------------------------------
if (-not $NoWindows) {
  Write-Step 'Windows 桌面版（tauri dev，接共用 Vite）'
  # WebView2 的遠端偵錯埠：之後可以用 CDP 對視窗內的前端做驗證／截圖。
  $env:WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS = "--remote-debugging-port=$WindowsCdpPort"
  Start-Process -FilePath 'powershell.exe' -WorkingDirectory $RootDir `
    -ArgumentList @('-NoExit', '-ExecutionPolicy', 'Bypass', '-File', (Join-Path $PSScriptRoot 'dev-desktop.ps1'), '-UseHubVite')
  Write-Host "    另開視窗啟動中（WebView2 偵錯埠 $WindowsCdpPort）" -ForegroundColor Green
}

# ---------------------------------------------------------------------------
# 4. Android（dev APK + adb reverse）
# ---------------------------------------------------------------------------
if (-not $NoAndroid) {
  Write-Step 'Android（dev APK，WebView 接 adb reverse 的 5173）'
  Start-Process -FilePath 'powershell.exe' -WorkingDirectory $RootDir `
    -ArgumentList @('-NoExit', '-ExecutionPolicy', 'Bypass', '-File', (Join-Path $PSScriptRoot 'android-dev-loop.ps1'),
      '-Device', $Device, '-DevPort', "$VitePort", '-CdpPort', "$AndroidCdpPort")
  Write-Host "    另開視窗建置／安裝中（CDP 埠 $AndroidCdpPort）" -ForegroundColor Green
}

# ---------------------------------------------------------------------------
# 5. Linux 桌面版（WSL 接 Windows 的 Vite）
# ---------------------------------------------------------------------------
if (-not $NoLinux) {
  Write-Step "Linux 桌面版（WSL $Distro，接 Windows 的 Vite）"
  $gw = Get-WslGateway $Distro
  if (-not $gw) { throw "拿不到 WSL 的 gateway IP（$Distro 沒在跑？）" }
  $linuxUrl = "http://${gw}:$VitePort"
  Write-Host "    gateway=$gw → devUrl=$linuxUrl"

  if (-not $LinuxRepo) {
    $wslHome = (& wsl.exe -d $Distro -- bash -lc 'echo $HOME') -join ''
    $LinuxRepo = "$($wslHome.Trim())/projs/git-note"
  }

  # 後端／殼層吃 WSL clone：開 Linux 前對齊 Windows（與 android-reload 共用）。
  if (-not $SkipWslSync) {
    & (Join-Path $PSScriptRoot 'sync-wsl.ps1') -Distro $Distro -RepoRoot $RootDir
  } else {
    Write-Host '    跳過 WSL 對齊（-SkipWslSync）' -ForegroundColor DarkGray
  }

  # 先從 WSL 打一次，順便確認防火牆沒擋（WSL→Windows 走 vEthernet，可能要放行）。
  $probe = & wsl.exe -d $Distro -- bash -lc "curl -fsS -m 4 '$linuxUrl/' >/dev/null && echo OK || echo BLOCKED" 2>&1
  if (($probe -join '').Trim() -notmatch 'OK') {
    Write-Host '    連不到：Windows 防火牆可能擋住 vEthernet 的入站連線。' -ForegroundColor Yellow
    Write-Host '    以管理員身分執行一次即可（只需一次）：' -ForegroundColor Yellow
    Write-Host "      New-NetFirewallRule -DisplayName 'gitnotea dev vite' -Direction Inbound -Action Allow -Protocol TCP -LocalPort $VitePort -Profile Any" -ForegroundColor Yellow
  }

  # 把所有易錯的引號問題留在檔案裡：一行 bash 腳本，透過 /mnt/c 給 WSL 執行。
  $sh = Join-Path $LogDir 'linux-desktop.sh'
  $shBody = @(
    '#!/usr/bin/env bash'
    'set -u'
    "export WEBNOTE_DEV_URL='$linuxUrl'"
    "export WEBKIT_INSPECTOR_SERVER='0.0.0.0:$LinuxCdpPort'"
    "cd '$LinuxRepo' || exit 1"
    'exec bash scripts/dev-desktop.sh'
  ) -join "`n"
  # 一定要寫成 UTF-8 無 BOM：bash 會把 BOM 當成第一行指令的一部分。
  [System.IO.File]::WriteAllText($sh, $shBody, (New-Object System.Text.UTF8Encoding($false)))
  $shWsl = (& wsl.exe -d $Distro -- wslpath -a ($sh -replace '\\', '/')) -join ''
  Start-Process -FilePath 'wsl.exe' -ArgumentList @('-d', $Distro, '--', 'bash', $shWsl.Trim())
  Write-Host "    另開視窗啟動中（WebKit inspector 0.0.0.0:$LinuxCdpPort）" -ForegroundColor Green
}

# ---------------------------------------------------------------------------
# 摘要
# ---------------------------------------------------------------------------
Write-Step '就地驗證'
Write-Host @"
  一個前端，四個殼層（前端改動只要存檔，四邊同時更新）：

    web      http://127.0.0.1:$VitePort            proxy /api → 127.0.0.1:$WebApiPort
    Windows  tauri 視窗，devUrl=localhost:$VitePort    後端＝%APPDATA%\houzin-webnote
    Linux    tauri 視窗，devUrl=${gw}:$VitePort        後端＝WSL ~/.local/share/houzin-webnote
    Android  WSA／實機，adb reverse $VitePort→$VitePort    後端＝App 內建（filesDir/vault）

  驗證工具（都已預留埠號）：
    Windows WebView2   http://127.0.0.1:$WindowsCdpPort/json
    Linux WebKit       WEBKIT_INSPECTOR_SERVER=0.0.0.0:$LinuxCdpPort（WebKitGTK 遠端 inspector）
    web（headless）     Edge --headless=new --remote-debugging-port=<任意埠> http://127.0.0.1:$VitePort

  收工：powershell -ExecutionPolicy Bypass -File .\scripts\dev-hub.ps1 -Stop

  注意：四個客戶端連的是各自的後端，筆記內容不會一樣
        （web 讀 config.yaml 的 vault，桌面版讀自己的資料目錄）。要對照同一份筆記，
        把桌機版的 vault 指到同一個目錄即可，但不要讓兩個 go-git 同時寫同一個 repo。
"@ -ForegroundColor Gray
