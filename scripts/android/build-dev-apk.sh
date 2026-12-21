#!/usr/bin/env bash
# 在 WSL 內產出「dev 模式」的 Android APK（前端走 Vite dev server，不內嵌資產）。
#
# 為什麼要這支：`tauri android build` 會把 web/apps/web/dist 嵌進 Rust 執行檔，
# 改一行 CSS 也得重編 Rust 並重新連結四個 ABI（實測每次 2 分鐘）。這裡改成：
#   cargo build 帶 RUSTFLAGS="--cfg dev"  → tauri 走 dev 分支，載入 build.devUrl
#   gradle        -x rustBuild*           → 只打包，不重編 Rust
# 之後改 web/ 的檔案只要存檔，Vite HMR 直接在裝置上生效（實測 1～2 秒）。
#
# 用法：bash scripts/android/build-dev-apk.sh <x86_64|arm64-v8a> [輸出目錄]
#   輸出目錄預設 /mnt/c/Users/$USER/AppData/Local/Temp（Windows 側安裝用）
set -uo pipefail

ABI="${1:-}"
OUT_DIR="${2:-}"

case "$ABI" in
  x86_64)
    TRIPLE=x86_64-linux-android
    ARCH=x86_64
    TAURI_TARGET=x86_64
    ;;
  arm64-v8a)
    TRIPLE=aarch64-linux-android
    ARCH=arm64
    TAURI_TARGET=aarch64
    ;;
  *)
    echo "用法：$0 <x86_64|arm64-v8a> [輸出目錄]" >&2
    exit 2
    ;;
esac

REPO="$HOME/projs/git-note"
[ -d "$REPO" ] || { echo "找不到 WSL clone：$REPO" >&2; exit 1; }

export PATH="/opt/android-sdk/platform-tools:$HOME/.cargo/bin:/usr/local/bin:/usr/bin:/bin"
export ANDROID_HOME=/opt/android-sdk
NDK="${ANDROID_NDK_HOME:-/opt/android-sdk/ndk/27.3.13750724}"
export ANDROID_NDK_HOME="$NDK"
export NDK_HOME="$NDK"
export JAVA_HOME=/usr/lib/jvm/java-21-openjdk-amd64

BIN="$NDK/toolchains/llvm/prebuilt/linux-x86_64/bin"
CLANG="$BIN/${TRIPLE}24-clang"
[ -x "$CLANG" ] || { echo "找不到 NDK clang：$CLANG" >&2; exit 1; }

TRIPLE_UPPER="$(echo "$TRIPLE" | tr 'a-z-' 'A-Z_')"   # cargo 要 CARGO_TARGET_X86_64_LINUX_ANDROID_LINKER
TRIPLE_UNDER="${TRIPLE//-/_}"                          # cc crate 慣例是小寫底線
export "CARGO_TARGET_${TRIPLE_UPPER}_LINKER=$CLANG"
export "CC_${TRIPLE_UNDER}=$CLANG"
export "AR_${TRIPLE_UNDER}=$BIN/llvm-ar"
export "RANLIB_${TRIPLE_UNDER}=$BIN/llvm-ranlib"

GRADLE_DIR="$REPO/src-tauri/gen/android"
if [ ! -f "$GRADLE_DIR/app/src/main/assets/tauri.conf.json" ]; then
  echo "缺少 gen/android 骨架。先跑一次：" >&2
  echo "  cd ~/projs/git-note && corepack pnpm@12.25.1 dlx '@tauri-apps/cli@^2' android dev --open" >&2
  exit 1
fi

echo "== [1/2] cargo build（dev cfg，$TRIPLE）=="
export RUSTFLAGS="--cfg dev"
( cd "$REPO/src-tauri" && cargo build --target "$TRIPLE" ) || exit 1

SO="$REPO/src-tauri/target/$TRIPLE/debug/libgitnotea_desktop_lib.so"
[ -f "$SO" ] || { echo "找不到 $SO" >&2; exit 1; }

# tauri CLI 會把每個 ABI 的 .so 連進 jniLibs；這裡只換我們要的那個 ABI。
ln -sfn "$SO" "$GRADLE_DIR/app/src/main/jniLibs/$ABI/libgitnotea_desktop_lib.so"

echo "== [2/2] gradle 打包（跳過 rustBuild*）=="
( cd "$GRADLE_DIR" && ./gradlew assembleUniversalDebug \
    -PabiList="$ABI" -ParchList="$ARCH" -PtargetList="$TAURI_TARGET" \
    -x rustBuildUniversalDebug -x "rustBuild${ARCH^}Debug" 2>&1 | tail -n 8 ) || exit 1

APK="$GRADLE_DIR/app/build/outputs/apk/universal/debug/app-universal-debug.apk"
[ -f "$APK" ] || { echo "gradle 沒有產出 APK" >&2; exit 1; }

if [ -z "$OUT_DIR" ]; then
  WINUSER=$(cmd.exe /c 'echo %USERNAME%' 2>/dev/null | tr -d '\r\n')
  OUT_DIR="/mnt/c/Users/${WINUSER:-$USER}/AppData/Local/Temp"
fi
DEST="$OUT_DIR/gitnotea-dev-$ABI.apk"
cp -f "$APK" "$DEST"
echo "APK: $DEST ($(du -h "$DEST" | cut -f1))"
