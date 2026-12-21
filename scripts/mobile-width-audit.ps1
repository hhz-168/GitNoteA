# 行動端版面「寬度溢出」巡檢：把 WSA 視窗依序調成常見手機寬度，逐個量測有沒有 UI 被擠出畫面。
#
# 為什麼需要：頂列的 `shrink-0` 群組在 360dp 會整個被推出畫面，而 `html, body`
# 是 `overflow-x: hidden`——畫面上看起來「很正常」，只是那些按鈕永遠點不到。
# 這種問題用眼睛幾乎發現不了，所以改成量測。
#
# 用法：
#   powershell -ExecutionPolicy Bypass -File .\scripts\mobile-width-audit.ps1
#   powershell -ExecutionPolicy Bypass -File .\scripts\mobile-width-audit.ps1 -Widths 320,360,390,411 -Height 780
#   powershell -ExecutionPolicy Bypass -File .\scripts\mobile-width-audit.ps1 -Json
#   powershell -ExecutionPolicy Bypass -File .\scripts\mobile-width-audit.ps1 -Shots -ShotDir $env:TEMP\shots
#
# 前提：WSA 已 launch。App 沒在前景時腳本會自己 `am start`；devtools socket 會重找並重設 forward。
# 有溢出時 exit code = 1。要巡檢不同頁面，先在 App 上切到那一頁再跑。
param(
    # 可寫 360,390,411（用 -File 呼叫時逗號不會被拆成陣列，這裡自己拆）
    [string[]]$Widths = @("360,390,411"),
    [int]$Height = 780,
    [int]$Port = 5114,
    [string]$Title = "GitNoteA",
    [string]$Package = "com.houzin.webnote",
    [int]$ReadyTimeoutSec = 20,
    [switch]$Json,
    # 每個寬度順便截一張（只含 WebView 可視區，不含 Windows 邊框），存成 <寬度>px.png
    [switch]$Shots,
    [string]$ShotDir = ""
)

$ErrorActionPreference = "Stop"
$adb = Join-Path $env:LOCALAPPDATA "Android\platform-tools\adb.exe"
$device = "127.0.0.1:58526"

# -File 傳進來的 "360,390,411" 會是一個字串，拆開後才是真正要巡檢的寬度清單
$widthList = @()
foreach ($entry in $Widths) {
    foreach ($part in ("$entry" -split ",")) {
        $trimmed = $part.Trim()
        if ($trimmed) { $widthList += [int]$trimmed }
    }
}
if ($widthList.Count -eq 0) {
    Write-Error "沒有可巡檢的寬度（例：-Widths 360,390,411）"
    exit 2
}
# 防止手滑（實測：把視窗調成 360390411 會直接讓 WSA 裡的 App 死掉）
foreach ($w in $widthList) {
    if ($w -lt 200 -or $w -gt 1600) {
        Write-Error "寬度 $w 不合理（允許 200–1600）"
        exit 2
    }
}

if (-not (Test-Path $adb)) {
    Write-Error "找不到 adb：$adb（先確認 Windows 版 platform-tools）"
    exit 2
}

function Connect-Device {
    $out = & $adb connect $device 2>&1
    if ($out -match "cannot|failed|refused") {
        Write-Error "adb 連不上 $device：$out"
        exit 2
    }
}

function Get-DevtoolsSocket {
    $raw = & $adb -s $device shell 'cat /proc/net/unix | grep -o "webview_devtools_remote_[0-9]*"' 2>$null
    return ($raw | Where-Object { $_ } | Select-Object -Last 1)
}

# WSA 重啟後 socket 名稱會變（webview_devtools_remote_<pid>），每次都要重找，
# 並清掉舊的 forward，否則 node 那邊會 fetch failed。
function Set-DevtoolsForward {
    $deadline = (Get-Date).AddSeconds($ReadyTimeoutSec)
    $sock = $null
    while ((Get-Date) -lt $deadline) {
        $sock = Get-DevtoolsSocket
        if ($sock) { break }
        # App 不在前景時沒有 socket：直接拉起來再等
        & $adb -s $device shell "am start -n $Package/.MainActivity" 2>&1 | Out-Null
        Start-Sleep -Milliseconds 800
    }
    if (-not $sock) {
        Write-Error "等了 $ReadyTimeoutSec 秒仍找不到 webview_devtools_remote（App 沒起來？）"
        exit 2
    }
    & $adb -s $device forward --remove "tcp:$Port" 2>&1 | Out-Null
    $fwd = & $adb -s $device forward "tcp:$Port" "localabstract:$($sock.Trim())" 2>&1
    if ($fwd -match "error|cannot") {
        Write-Error "adb forward 失敗：$fwd"
        exit 2
    }
    Write-Host "  CDP: tcp:$Port -> $($sock.Trim())"
}

Connect-Device
Set-DevtoolsForward

$failed = @()
foreach ($w in $widthList) {
    $resize = & powershell -ExecutionPolicy Bypass -File (Join-Path $PSScriptRoot "android\wsa-phone.ps1") `
        -Title $Title -Width $w -Height $Height 2>&1
    if ($LASTEXITCODE -ne 0) {
        Write-Host $resize
        Write-Error "調整視窗到 ${w}x${Height} 失敗（WSA 視窗在嗎？先跑 WSA-Next.exe launch）"
        exit 2
    }
    # 讓 WebView 完成 resize 與 reflow（沒有固定事件，只能等）
    Start-Sleep -Milliseconds 700

    $nodeArgs = @((Join-Path $PSScriptRoot "mobile-width-audit.mjs"), "--port", "$Port", "--expect", "$w")
    if ($Json) { $nodeArgs += "--json" }
    if ($Shots) {
        if (-not $ShotDir) { $ShotDir = Join-Path $env:TEMP ("mobile-shots-" + (Get-Date -Format "MMdd-HHmmss")) }
        $nodeArgs += @("--shot-dir", $ShotDir)
    }
    & node @nodeArgs
    if ($LASTEXITCODE -eq 1) { $failed += "${w}px" }
    if ($LASTEXITCODE -gt 1) { exit $LASTEXITCODE }
}

Write-Host ""
if ($failed.Count -gt 0) {
    Write-Host ("✗ 有溢出：{0}" -f ($failed -join ", ")) -ForegroundColor Red
    exit 1
}
Write-Host ("✓ 全部寬度通過：{0}" -f (($widthList | ForEach-Object { "${_}px" }) -join ", ")) -ForegroundColor Green
if ($Shots) { Write-Host "  截圖：$ShotDir" }
exit 0
