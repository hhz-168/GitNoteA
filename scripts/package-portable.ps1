<#
.SYNOPSIS
    把 Windows 版打包成免安裝 zip（可攜版）。

.DESCRIPTION
    Tauri 的 NSIS／MSI 是安裝檔；有些人只想解壓即用。可攜版目錄結構：

        GitNoteA.exe            ← 主程式
        houzin-webnote.exe     ← Go sidecar（bundle 後的檔名，不帶 triple）
        README.txt

    需要先執行 `scripts/build-desktop.ps1`（或 `tauri build --no-bundle`），
    讓 `src-tauri/target/release/gitnotea-desktop.exe` 與 sidecar 都存在。

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File .\scripts\package-portable.ps1
#>
param(
    [string]$Triple = "x86_64-pc-windows-msvc",
    [string]$ArchLabel = "x64",
    [string]$OutDir
)

$ErrorActionPreference = "Stop"
$RootDir = Split-Path -Parent $PSScriptRoot

$configPath = Join-Path $RootDir "src-tauri\tauri.conf.json"
# Windows PowerShell 5.1 的 Get-Content 會用 ANSI 讀 UTF-8，先用 .NET 明確指定編碼。
$configText = [System.IO.File]::ReadAllText($configPath, [System.Text.UTF8Encoding]::new($false))
$config = $configText | ConvertFrom-Json
$version = $config.version
if (-not $version) { throw "tauri.conf.json 缺少 version" }

$releaseDir = Join-Path $RootDir "src-tauri\target\release"
$mainExe = Join-Path $releaseDir "gitnotea-desktop.exe"
$sidecar = Join-Path $RootDir "src-tauri\binaries\houzin-webnote-$Triple.exe"

if (-not (Test-Path $mainExe)) {
    throw "找不到 $mainExe，請先執行 scripts/build-desktop.ps1。"
}
if (-not (Test-Path $sidecar)) {
    throw "找不到 $sidecar，請先執行 scripts/build-sidecar.ps1 -Targets windows-amd64。"
}

if (-not $OutDir) {
    $OutDir = Join-Path $releaseDir "bundle\portable"
}
New-Item -ItemType Directory -Path $OutDir -Force | Out-Null

$stage = Join-Path $OutDir "GitNoteA_${version}_${ArchLabel}_portable"
if (Test-Path $stage) { Remove-Item -Recurse -Force $stage }
New-Item -ItemType Directory -Path $stage -Force | Out-Null

Copy-Item $mainExe (Join-Path $stage "GitNoteA.exe")
Copy-Item $sidecar (Join-Path $stage "houzin-webnote.exe")

$readme = @"
GitNoteA ${version}（Windows ${ArchLabel} 可攜版）

使用方式
  1. 解壓到任意資料夾（不要放在需要系統管理員權限的位置）。
  2. 直接執行 GitNoteA.exe。

注意
  - 需要 Microsoft Edge WebView2 Runtime（Windows 11 內建；Windows 10 可從
    https://developer.microsoft.com/microsoft-edge/webview2/ 安裝）。
  - 筆記與設定預設放在 %APPDATA%\houzin-webnote；可攜版不會把資料寫進本資料夾。
  - houzin-webnote.exe 是本機 Go 服務，請勿刪除或改名。
"@
Set-Content -Path (Join-Path $stage "README.txt") -Value $readme -Encoding UTF8

$zipPath = Join-Path $OutDir "GitNoteA_${version}_${ArchLabel}_portable.zip"
if (Test-Path $zipPath) { Remove-Item -Force $zipPath }
Compress-Archive -Path (Join-Path $stage "*") -DestinationPath $zipPath -CompressionLevel Optimal
# 只留 zip，暫存目錄（約 40 MB）不留在產物目錄裡。
Remove-Item -Recurse -Force $stage

Write-Host "可攜版：$zipPath" -ForegroundColor Green
Get-Item $zipPath | Select-Object Name, @{Name = "SizeMB"; Expression = { [math]::Round($_.Length / 1MB, 2) } }
