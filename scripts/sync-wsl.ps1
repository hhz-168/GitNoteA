<#
.SYNOPSIS
  把 Windows 工作區對齊到 WSL clone（git ff-merge + dirty 檔複製）。

.DESCRIPTION
  兩份工作區刻意分開（見 AGENTS.md）：
    * Windows：`c:\projs\my\git-note`＝日常改碼權威
    * WSL：`~/projs/git-note`＝Linux 桌面／Android 建置（ext4；不能共用
      node_modules／target／執行檔）

  Hub 的 Vite 只共用前端；Go／Rust sidecar 各自從自己那份 clone 建。
  動後端卻只重啟殼層、不同步 WSL → Linux／Android 會缺功能（實測踩過）。

  本腳本＝android-reload／dev-hub 共用的「對齊」步驟：
    1. `git fetch win-local` + ff-merge 到 Windows 目前分支 HEAD
    2. 再把 Windows 未提交的 dirty 檔複製過去

.PARAMETER Distro
  WSL 發行版名稱。

.PARAMETER SkipGitSync
  跳過 ff-merge，仍複製 dirty（WSL 已分叉、只想硬疊檔時）。

.PARAMETER SkipDirty
  只做 git 對齊，不複製 dirty。

.PARAMETER PassThru
  回傳 WslRepo／UncRepo／WinBranch／WinHead，給呼叫端接著用。

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\sync-wsl.ps1

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\scripts\sync-wsl.ps1 -SkipGitSync
#>
param(
  [string]$Distro = 'Ubuntu-26.04',
  [string]$RepoRoot = '',
  [string]$WslClone = '~/projs/git-note',
  [switch]$SkipGitSync,
  [switch]$SkipDirty,
  [switch]$PassThru
)

$ErrorActionPreference = 'Stop'
if (-not $RepoRoot) {
  $RepoRoot = Split-Path -Parent $PSScriptRoot
}

function Write-Step([string]$Text) {
  Write-Host ""
  Write-Host "=== $Text" -ForegroundColor Cyan
}

Write-Step "定位 WSL clone（$Distro）"
$wslRepo = (& wsl.exe -d $Distro -- bash -lc "cd $WslClone && pwd" 2>$null | Select-Object -First 1)
if (-not $wslRepo) {
  throw "在 $Distro 找不到 $WslClone（先照 AGENTS.md 第四節建一份）"
}
$uncRepo = '\\wsl.localhost\' + $Distro + ($wslRepo -replace '/', '\')
Write-Host "  WSL: $wslRepo"
Write-Host "  UNC: $uncRepo"

$winHead = (& git -C $RepoRoot rev-parse --short HEAD 2>$null | Select-Object -First 1)
$winBranch = (& git -C $RepoRoot rev-parse --abbrev-ref HEAD 2>$null | Select-Object -First 1)
if (-not $winHead -or -not $winBranch) { throw '讀不到 Windows 工作區的 git HEAD／分支' }
Write-Host "  Windows: $winBranch @$winHead"

if (-not $SkipGitSync) {
  Write-Step "對齊 WSL git → win-local/$winBranch"
  $remoteOk = (& wsl.exe -d $Distro -- bash -c "cd $WslClone && git remote get-url win-local" 2>$null | Select-Object -First 1)
  if (-not $remoteOk) {
    throw "WSL clone 沒有 win-local remote。請在 WSL 執行：git remote add win-local /mnt/c/projs/my/git-note"
  }
  # 寫成暫存 .sh：PowerShell 直接傳多行 bash -c 會被吃掉引號／$（實測踩過）。
  $syncSh = Join-Path $env:TEMP 'gitnotea-sync-wsl.sh'
  $syncBody = @(
    '#!/usr/bin/env bash'
    'set -euo pipefail'
    "cd $WslClone"
    'before=$(git rev-parse --short HEAD)'
    'if [ -n "$(git status --porcelain)" ]; then'
    '  git stash push -u -m sync-wsl-auto >/dev/null'
    '  stashed=1'
    'else'
    '  stashed=0'
    'fi'
    'git fetch win-local -q'
    "if ! git merge --ff-only ""win-local/$winBranch""; then"
    '  if [ "$stashed" = 1 ]; then git stash pop >/dev/null || true; fi'
    "  echo ""FF_FAIL before=`$before want=win-local/$winBranch"" >&2"
    '  exit 42'
    'fi'
    'after=$(git rev-parse --short HEAD)'
    'if [ "$stashed" = 1 ]; then git stash drop >/dev/null 2>&1 || true; fi'
    'echo "OK $before -> $after"'
  ) -join "`n"
  [System.IO.File]::WriteAllText($syncSh, $syncBody + "`n", (New-Object System.Text.UTF8Encoding $false))
  $syncShWsl = (& wsl.exe -d $Distro -- wslpath -a ($syncSh -replace '\\', '/')) -join ''
  $syncOut = & wsl.exe -d $Distro -- bash ($syncShWsl.Trim()) 2>&1
  $syncCode = $LASTEXITCODE
  if ($syncCode -eq 42) {
    throw @"
WSL 無法快轉到 Windows 的 $winBranch（可能兩邊已分叉）。
請到 WSL $WslClone 手動處理後再跑，或加 -SkipGitSync 僅複製 dirty。
$($syncOut | Out-String)
"@
  }
  if ($syncCode -ne 0) { throw "WSL git 對齊失敗（exit $syncCode）：$($syncOut | Out-String)" }
  Write-Host "  $($syncOut | Select-Object -Last 1)" -ForegroundColor Green
} else {
  Write-Host "  跳過 git 對齊（-SkipGitSync）" -ForegroundColor DarkGray
}

if (-not $SkipDirty) {
  Write-Step '同步 Windows dirty 檔案到 WSL'
  $status = & git -C $RepoRoot -c core.quotepath=false status --porcelain
  $copied = 0
  # UNC 寫入常不觸發 WSL inotify；記錄需 touch 的路徑讓 sidecar／cargo watcher 能重建。
  $touchRel = New-Object System.Collections.Generic.List[string]
  foreach ($line in $status) {
    if (-not $line) { continue }
    $flags = $line.Substring(0, 2)
    $path = $line.Substring(3).Trim()
    if ($path -match '^(.+) -> (.+)$') { $path = $Matches[2] }
    $path = $path.Trim('"')
    $rel = $path -replace '/', '\'
    $src = Join-Path $RepoRoot $rel
    $dst = Join-Path $uncRepo $rel
    if ($flags -match 'D') {
      if (Test-Path -LiteralPath $dst) {
        Remove-Item -LiteralPath $dst -Force
        Write-Host "  - $path"
      }
      continue
    }
    if (-not (Test-Path -LiteralPath $src)) { continue }
    $parent = Split-Path -Parent $dst
    if (-not (Test-Path -LiteralPath $parent)) {
      New-Item -ItemType Directory -Force -Path $parent | Out-Null
    }
    Copy-Item -LiteralPath $src -Destination $dst -Force
    Write-Host "  + $path"
    $copied++
    if ($path -match '\.(go|rs|toml)$') {
      $touchRel.Add(($path -replace '\\', '/'))
    }
  }
  if ($copied -eq 0) {
    Write-Host '  （沒有未提交的改動）'
  } elseif ($touchRel.Count -gt 0) {
    $touchArgs = ($touchRel | ForEach-Object { "'" + ($_ -replace "'", "'\''") + "'" }) -join ' '
    & wsl.exe -d $Distro -- bash -lc "cd $WslClone && touch $touchArgs" 2>$null | Out-Null
    Write-Host "  touch $($touchRel.Count) 個 Go／Rust 檔（觸發 WSL watcher）" -ForegroundColor DarkGray
  }
} else {
  Write-Host "  跳過 dirty 複製（-SkipDirty）" -ForegroundColor DarkGray
}

if ($PassThru) {
  [PSCustomObject]@{
    WslRepo   = "$wslRepo"
    UncRepo   = "$uncRepo"
    WinBranch = "$winBranch"
    WinHead   = "$winHead"
  }
}
