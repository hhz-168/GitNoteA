#!/usr/bin/env bash
#
# 開發模式啟動桌面版（macOS / Linux 原生 / WSL2 + WSLg）。
#
# 對應 `scripts/dev-desktop.ps1` 的 Windows 版流程：
#   1. 依主機平台建置 Go sidecar 到 src-tauri/binaries/
#   2. 複製一份到 src-tauri/target/debug/dev-sidecar/（供 Go 熱重載使用）
#   3. 以 Tauri CLI 啟動 WebView（beforeDevCommand 會自動起 Vite dev server）
#
# 需要 Rust 工具鏈（rustup）、Node 22+（含 corepack）、Go 1.26+：
#   macOS：Xcode Command Line Tools（WKWebView 由系統提供）
#   Linux：webkit2gtk-4.1 / libsoup-3.0 / libappindicator（ayatana）/ librsvg2。
#          WSL 需開啟 WSLg 才會有視窗（DISPLAY 或 WAYLAND_DISPLAY 必須存在）。
#
# 用法：
#   bash scripts/dev-desktop.sh
#
# dev hub（同時驗 web／Windows 桌面／Linux 桌面／Android）：
#   WEBNOTE_DEV_URL=http://<Windows gateway IP>:5173 bash scripts/dev-desktop.sh
#   會跳過自己的 Vite 與釋放 5173，直接接 Windows 上那台共用 Vite。
set -euo pipefail

rootDir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$rootDir"

# WSL 從 /mnt/c 執行會把 target/ 建在 drvfs 上：慢到像壞掉，而且跟 Windows 那份
# 共用同一個 target/debug（兩個 host 的產物互相作廢），每次都得整鍋重編。擋掉。
if [ -n "${WSL_DISTRO_NAME:-}" ]; then
  case "$rootDir" in
    /mnt/*)
      echo "不要在 /mnt/c 下執行（這份 clone 是 Windows 的）：" >&2
      echo "  $rootDir" >&2
      echo "請改在 WSL 自己的 clone 執行，例如：cd ~/projs/git-note && bash scripts/dev-desktop.sh" >&2
      echo "（dev hub 會自動用對的路徑；要手動跑就從 repo 根目錄用相對路徑。）" >&2
      exit 1
      ;;
  esac
fi

# 非空＝接既有 dev server（dev hub 模式）；空＝自己起一台 Vite。
attachUrl="${WEBNOTE_DEV_URL:-}"

# rustup 安裝的 cargo 不一定在非互動 shell 的 PATH 裡（WSL / CI 常見）。
if ! command -v cargo >/dev/null 2>&1 && [ -x "$HOME/.cargo/bin/cargo" ]; then
  export PATH="$HOME/.cargo/bin:$PATH"
fi

command -v cargo >/dev/null 2>&1 || {
  echo "找不到 cargo。請先安裝 Rust：https://rustup.rs" >&2
  echo "  （或執行：curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh）" >&2
  exit 1
}
command -v node >/dev/null 2>&1 || {
  echo "找不到 node。請安裝 Node.js 22+（需要 corepack）。" >&2
  exit 1
}
if ! command -v corepack >/dev/null 2>&1; then
  echo "找不到 corepack（Node 25 之後已不再內建）。請執行：npm i -g corepack" >&2
  exit 1
fi

hostOs=$(uname -s)
case "$hostOs" in
  Darwin)
    case "$(uname -m)" in
      arm64) hostTarget="darwin-arm64"; triple="aarch64-apple-darwin" ;;
      x86_64) hostTarget="darwin-amd64"; triple="x86_64-apple-darwin" ;;
      *)
        echo "不支援的架構：$(uname -m)" >&2
        exit 1
        ;;
    esac
    ;;
  Linux)
    case "$(uname -m)" in
      x86_64) hostTarget="linux-amd64"; triple="x86_64-unknown-linux-gnu" ;;
      aarch64 | arm64) hostTarget="linux-arm64"; triple="aarch64-unknown-linux-gnu" ;;
      *)
        echo "不支援的架構：$(uname -m)" >&2
        exit 1
        ;;
    esac
    if [ -z "${DISPLAY:-}" ] && [ -z "${WAYLAND_DISPLAY:-}" ]; then
      echo "警告：沒有 DISPLAY / WAYLAND_DISPLAY，視窗不會顯示。" >&2
      echo "      WSL 請確認 WSLg 可用（例如 ls /mnt/wslg）。" >&2
    fi
    ;;
  *)
    echo "不支援的作業系統：${hostOs}（支援 macOS 與 Linux）" >&2
    exit 1
    ;;
esac

# 停掉既有桌面實例，避免 single-instance 把新視窗丟回舊 process。
# 用相對片段比對：Tauri CLI 以 `cargo run` 啟動時 argv 是 `target/debug/gitnotea-desktop`，
# 不一定是絕對路徑（macOS 實測如此）。
desktopPattern="target/debug/gitnotea-desktop"
if pgrep -f "$desktopPattern" >/dev/null 2>&1; then
  echo "==> 停止既有桌面實例..."
  pkill -f "$desktopPattern" || true
  sleep 0.5
fi

# 停掉佔用 5173 的殘留 Vite；Tauri dev 會自己起一個，兩者搶埠會載到錯誤頁面。
# 接 hub 時反過來——那個 5173 在 Windows 上，是我們要用的，不能殺。
free_port() {
  local port=$1 pids pid comm
  if [ "$hostOs" = "Darwin" ] && command -v lsof >/dev/null 2>&1; then
    pids=$(lsof -nP -iTCP:"$port" -sTCP:LISTEN -t 2>/dev/null || true)
  else
    pids=$(ss -lptnH "sport = :$port" 2>/dev/null |
      grep -o 'pid=[0-9]*' | cut -d= -f2 | sort -u)
  fi
  for pid in $pids; do
    comm=$(ps -o comm= -p "$pid" 2>/dev/null || true)
    case "$(basename "$comm")" in
      node)
        echo "==> 釋放埠 ${port}（停止 node PID ${pid}）"
        kill -9 "$pid" 2>/dev/null || true
        ;;
    esac
  done
}
if [ -n "$attachUrl" ]; then
  echo "==> 共用 Vite：${attachUrl}（不另起 dev server）"
  if ! curl -fsS -m 3 "$attachUrl/" >/dev/null 2>&1; then
    echo "連不到 ${attachUrl}。請先確認 Windows 的 dev-hub 正在跑（Vite 需綁 0.0.0.0）。" >&2
    exit 1
  fi
else
  free_port 5173
fi

echo "==> 建置 Go sidecar（${hostTarget}）..."
node "$rootDir/scripts/build-sidecar.mjs" --targets "$hostTarget"

# 先建一份 dev-sidecar 副本，Rust 殼層優先從這裡啟動；後續 Go 熱重載只更新這份。
devSidecarDir="$rootDir/src-tauri/target/debug/dev-sidecar"
mkdir -p "$devSidecarDir"
install -m 0755 \
  "$rootDir/src-tauri/binaries/houzin-webnote-$triple" \
  "$devSidecarDir/houzin-webnote-$triple"

echo "==> 啟動 Go sidecar 監看（.go 變動自動重建）..."
node "$rootDir/scripts/dev-sidecar-watch.mjs" --target "$hostTarget" &
watcherPid=$!
cleanup() {
  if kill -0 "$watcherPid" 2>/dev/null; then
    echo "==> 停止 Go sidecar 監看..."
    kill "$watcherPid" 2>/dev/null || true
  fi
}
trap cleanup EXIT INT TERM

# WSL / 部分虛擬機的 WebKit 無法用 DMABUF，會出現空白視窗；關掉這個渲染路徑。
if [ -n "${WSL_DISTRO_NAME:-}" ]; then
  export WEBKIT_DISABLE_DMABUF_RENDERER=1
  # WSLg 的 GPU 是間接的（MESA/ZINK 常拿不到裝置）。留著加速合成時，整頁重載後
  # WebKit 的 Web 行程有時會卡住：畫面還在，但 HMR 的 WebSocket 不再重連，
  # 整個 dev hub 就只有 Linux 這一格不更新。走軟體合成最穩（dev 不追求畫面效能）。
  export WEBKIT_DISABLE_COMPOSITING_MODE=1
fi

echo "==> 啟動 Tauri dev（Vue/TS 熱重載 + Go 自動重建）..."
# Tauri CLI 要求 tauri.conf.json 在「目前目錄或其子目錄」，所以必須從 repo 根目錄啟動。
# 根目錄沒有 package.json，corepack 會落到最新版 pnpm，這裡釘住 web/package.json 宣告的版本。
cd "$rootDir"
if [ -n "$attachUrl" ]; then
  # 用 --config 清掉 beforeDevCommand，否則它會再起一台 Vite（`--no-dev-server`
  # 是關掉靜態檔內建伺服器，不是關 beforeDevCommand）；devUrl 覆寫成 Windows 那台。
  # 走暫存檔而不是內嵌 JSON：跨 shell／cmd 傳遞引號很容易被吃掉。
  # `mktemp --suffix` 是 GNU 專用，macOS 的 BSD mktemp 沒有；改建暫存目錄再放 .json。
  cfgDir=$(mktemp -d "${TMPDIR:-/tmp}/gitnotea-dev-hub.XXXXXX")
  cfgFile="$cfgDir/tauri-attach.json"
  printf '{"build":{"devUrl":"%s","beforeDevCommand":""}}' "$attachUrl" >"$cfgFile"
  corepack pnpm@12.25.1 dlx "@tauri-apps/cli@^2" dev -c "$cfgFile"
  rm -rf "$cfgDir"
else
  corepack pnpm@12.25.1 dlx "@tauri-apps/cli@^2" dev
fi
