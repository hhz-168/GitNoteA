# 把 WSA-Next 的 Android App 視窗調成手機尺寸。
#
# 為什麼需要：WSA 的每個 Android App 都是獨立的 Windows 視窗，WebView 的大小等於
# **該視窗的 client area**，與 Android 虛擬螢幕無關——`adb shell wm size` /
# `wm density` 對它完全無效（只換虛擬螢幕，還會讓比例變怪）。而 WSA 重啟後視窗
# 尺寸會回到預設，所以每次重啟都要重跑一次。
#
# 用法（不需要管理員）：
#   powershell -ExecutionPolicy Bypass -File .\scripts\android\wsa-phone.ps1
#   powershell -ExecutionPolicy Bypass -File .\scripts\android\wsa-phone.ps1 -List
#   powershell -ExecutionPolicy Bypass -File .\scripts\android\wsa-phone.ps1 -Title GitNoteA
#   powershell -ExecutionPolicy Bypass -File .\scripts\android\wsa-phone.ps1 -Width 411 -Height 915 -X 10 -Y 10
#
# 預設 411×915 是 Pixel 6 的 dp 尺寸；實測 client 411×915 對應 WebView 411×884
# （差額是 WsaClient 自繪的標題列）、devicePixelRatio = 1。
param(
    [string]$Title = "GitNoteA",
    [int]$Width = 411,
    [int]$Height = 915,
    [int]$X = 10,
    [int]$Y = 10,
    [switch]$List
)

Add-Type @"
using System;
using System.Text;
using System.Collections.Generic;
using System.Runtime.InteropServices;
public class WsaWindow {
  [DllImport("user32.dll")] public static extern bool EnumWindows(EnumProc cb, IntPtr p);
  public delegate bool EnumProc(IntPtr h, IntPtr p);
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
  [DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern int GetWindowTextW(IntPtr h, StringBuilder s, int n);
  [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr h);
  [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
  [DllImport("user32.dll")] public static extern bool GetClientRect(IntPtr h, out RECT r);
  [DllImport("user32.dll")] public static extern bool MoveWindow(IntPtr h, int x, int y, int w, int hh, bool repaint);
  [StructLayout(LayoutKind.Sequential)] public struct RECT { public int L,T,R,B; }

  public string Handle; public string Title; public int X; public int Y; public int W; public int H;

  public static List<WsaWindow> Of(HashSet<uint> pids) {
    var res = new List<WsaWindow>();
    EnumWindows((h,p) => {
      uint pid; GetWindowThreadProcessId(h, out pid);
      if (!pids.Contains(pid) || !IsWindowVisible(h)) return true;
      var sb = new StringBuilder(512); GetWindowTextW(h, sb, 512);
      RECT r; GetWindowRect(h, out r);
      res.Add(new WsaWindow { Handle = h.ToInt64().ToString(), Title = sb.ToString(), X = r.L, Y = r.T, W = r.R - r.L, H = r.B - r.T });
      return true;
    }, IntPtr.Zero);
    return res;
  }
}
"@

$pids = New-Object 'System.Collections.Generic.HashSet[uint32]'
$procs = Get-Process WsaClient -ErrorAction SilentlyContinue
if (-not $procs) {
    Write-Error "找不到 WsaClient（WSA 沒在跑？先執行 WSA-Next.exe launch）"
    exit 1
}
$procs | ForEach-Object { [void]$pids.Add([uint32]$_.Id) }

$windows = [WsaWindow]::Of($pids)

if ($List -or -not $Title) {
    if (-not $windows) { Write-Host "沒有可見的 WSA 視窗" }
    $windows | ForEach-Object { "{0}  {1,-24} {2,5}x{3,-5} @ {4},{5}" -f $_.Handle, ("`"" + $_.Title + "`""), $_.W, $_.H, $_.X, $_.Y }
    exit 0
}

$target = $windows | Where-Object { $_.Title -eq $Title } | Select-Object -First 1
if (-not $target) {
    Write-Host "找不到標題為 `"$Title`" 的視窗。目前的視窗："
    $windows | ForEach-Object { "  {0,-24} {1,5}x{2}" -f ("`"" + $_.Title + "`""), $_.W, $_.H }
    exit 1
}

$h = [IntPtr][int64]$target.Handle
$wr = New-Object 'WsaWindow+RECT'
$cr = New-Object 'WsaWindow+RECT'
[void][WsaWindow]::GetWindowRect($h, [ref]$wr)
[void][WsaWindow]::GetClientRect($h, [ref]$cr)

# MoveWindow 指定的是「含邊框」的尺寸，要先把非 client 的部分補回去。
$frameW = ($wr.R - $wr.L) - ($cr.R - $cr.L)
$frameH = ($wr.B - $wr.T) - ($cr.B - $cr.T)

$ok = [WsaWindow]::MoveWindow($h, $X, $Y, $Width + $frameW, $Height + $frameH, $true)
if (-not $ok) { Write-Error "MoveWindow 失敗（handle=$($target.Handle)）"; exit 1 }

Start-Sleep -Milliseconds 400
[void][WsaWindow]::GetClientRect($h, [ref]$cr)
"`"$Title`" client = {0}x{1}（目標 {2}x{3}，邊框 +{4}x+{5}）" -f ($cr.R - $cr.L), ($cr.B - $cr.T), $Width, $Height, $frameW, $frameH
