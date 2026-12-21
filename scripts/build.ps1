$ErrorActionPreference = "Stop"

$RootDir = Split-Path -Parent $PSScriptRoot
Write-Host "==> [1/3] Building Vue 3 Monorepo (@webnote/ui + @webnote/editor + @webnote/web)..." -ForegroundColor Cyan
Push-Location "$RootDir\web"
try {
    corepack pnpm -r typecheck
    if ($LASTEXITCODE -ne 0) { throw "Frontend typecheck failed" }
    corepack pnpm --filter @webnote/web build
    if ($LASTEXITCODE -ne 0) { throw "Frontend Vite build failed" }
} finally {
    Pop-Location
}

Write-Host "==> [2/3] Syncing frontend dist into cmd/server/webdist for go:embed..." -ForegroundColor Cyan
$EmbedDir = "$RootDir\cmd\server\webdist"
if (Test-Path $EmbedDir) {
    Get-ChildItem -Path $EmbedDir -Force | Where-Object { $_.Name -ne ".gitkeep" } | Remove-Item -Recurse -Force
} else {
    New-Item -ItemType Directory -Path $EmbedDir | Out-Null
}
Copy-Item -Path "$RootDir\web\apps\web\dist\*" -Destination $EmbedDir -Recurse -Force

$DistDir = "$RootDir\dist"
if (!(Test-Path $DistDir)) {
    New-Item -ItemType Directory -Path $DistDir | Out-Null
}

Write-Host "==> [3/3] Compiling standalone Go single-binaries (Windows .exe & Linux amd64)..." -ForegroundColor Cyan
if (Get-Command "go" -ErrorAction SilentlyContinue) {
    Push-Location $RootDir
    try {
        $env:CGO_ENABLED = "0"
        $env:GOOS = "windows"
        $env:GOARCH = "amd64"
        go build -ldflags="-s -w" -o "$DistDir\houzin-webnote.exe" ./cmd/server

        $env:GOOS = "linux"
        $env:GOARCH = "amd64"
        go build -ldflags="-s -w" -o "$DistDir\houzin-webnote-linux-amd64" ./cmd/server
    } finally {
        Pop-Location
    }
} else {
    Write-Host "    (Host Go not installed; compiling via golang:1.26-alpine Docker container)" -ForegroundColor Yellow
    docker run --rm `
        -v "${RootDir}:/app" `
        -v "webnote-gomod:/go/pkg/mod" `
        -v "webnote-gocache:/root/.cache/go-build" `
        -w /app `
        golang:1.26-alpine `
        sh -c "CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags='-s -w' -o dist/houzin-webnote.exe ./cmd/server && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o dist/houzin-webnote-linux-amd64 ./cmd/server"
    if ($LASTEXITCODE -ne 0) { throw "Go cross-compilation failed" }
}

Write-Host "`nBuild succeeded!" -ForegroundColor Green
Get-ChildItem "$DistDir\houzin-webnote*" | Select-Object Name, @{Name="SizeMB";Expression={[math]::Round($_.Length / 1MB, 2)}}
Write-Host "Restart with project root as cwd: powershell -ExecutionPolicy Bypass -File .\scripts\run.ps1" -ForegroundColor Yellow
Write-Host "(Do not start the exe from inside dist\ — .env / data / config.yaml are resolved from cwd.)" -ForegroundColor Yellow
