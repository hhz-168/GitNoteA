<#
.SYNOPSIS
    產生 src-tauri/icons 的 PNG 圖示（再由 gen-icon-containers.mjs 打包成 .ico / .icns）。

.DESCRIPTION
    避免把二進位圖檔直接手寫進 repo：需要換 icon 時重跑此腳本即可。
    設計：圓角方形漸層底 + 白色「G」，在所有尺寸下都保持可辨識。
#>
$ErrorActionPreference = "Stop"
Add-Type -AssemblyName System.Drawing

$RootDir = Split-Path -Parent $PSScriptRoot
$OutDir = Join-Path $RootDir "src-tauri\icons"
New-Item -ItemType Directory -Path $OutDir -Force | Out-Null

function New-IconPng {
    param([int]$Size, [string]$Path)

    $bmp = New-Object System.Drawing.Bitmap -ArgumentList $Size, $Size
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $g.SmoothingMode = [System.Drawing.Drawing2D.SmoothingMode]::AntiAlias
    $g.TextRenderingHint = [System.Drawing.Text.TextRenderingHint]::AntiAliasGridFit
    $g.Clear([System.Drawing.Color]::Transparent)

    $pad = [Math]::Max(1, [int]($Size * 0.055))
    $rect = New-Object System.Drawing.Rectangle -ArgumentList $pad, $pad, ($Size - 2 * $pad), ($Size - 2 * $pad)
    $radius = [int]($Size * 0.23)
    $d = $radius * 2

    $shape = New-Object System.Drawing.Drawing2D.GraphicsPath
    $shape.AddArc($rect.X, $rect.Y, $d, $d, 180, 90)
    $shape.AddArc($rect.Right - $d, $rect.Y, $d, $d, 270, 90)
    $shape.AddArc($rect.Right - $d, $rect.Bottom - $d, $d, $d, 0, 90)
    $shape.AddArc($rect.X, $rect.Bottom - $d, $d, $d, 90, 90)
    $shape.CloseFigure()

    $gradient = New-Object System.Drawing.Drawing2D.LinearGradientBrush `
        -ArgumentList $rect, ([System.Drawing.Color]::FromArgb(255, 67, 56, 202)), ([System.Drawing.Color]::FromArgb(255, 3, 105, 161)), 35
    $g.FillPath($gradient, $shape)

    # 白色「G」：粗體、垂直微調讓視覺置中
    $fontSize = [float]($Size * 0.56)
    $font = New-Object System.Drawing.Font -ArgumentList "Segoe UI", $fontSize, ([System.Drawing.FontStyle]::Bold), ([System.Drawing.GraphicsUnit]::Pixel)
    $format = New-Object System.Drawing.StringFormat
    $format.Alignment = [System.Drawing.StringAlignment]::Center
    $format.LineAlignment = [System.Drawing.StringAlignment]::Center
    $layout = New-Object System.Drawing.RectangleF -ArgumentList 0, ($Size * 0.02), $Size, $Size
    $white = New-Object System.Drawing.SolidBrush -ArgumentList ([System.Drawing.Color]::White)
    $g.DrawString("G", $font, $white, $layout, $format)

    $bmp.Save($Path, [System.Drawing.Imaging.ImageFormat]::Png)

    $white.Dispose(); $format.Dispose(); $font.Dispose(); $gradient.Dispose()
    $shape.Dispose(); $g.Dispose(); $bmp.Dispose()
}

$sizes = @(16, 32, 48, 64, 128, 256, 512, 1024)
foreach ($size in $sizes) {
    $target = Join-Path $OutDir ("icon-{0}.png" -f $size)
    New-IconPng -Size $size -Path $target
}

# Tauri 期望的固定檔名
Copy-Item (Join-Path $OutDir "icon-32.png")  (Join-Path $OutDir "32x32.png") -Force
Copy-Item (Join-Path $OutDir "icon-128.png") (Join-Path $OutDir "128x128.png") -Force
Copy-Item (Join-Path $OutDir "icon-256.png") (Join-Path $OutDir "128x128@2x.png") -Force
Copy-Item (Join-Path $OutDir "icon-512.png") (Join-Path $OutDir "icon.png") -Force

Write-Host ("icons generated: {0}" -f $OutDir) -ForegroundColor Green
Get-ChildItem $OutDir -Filter "*.png" | Select-Object Name, Length

