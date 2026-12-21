#!/usr/bin/env bash
# 把 Go 後端編成 Android 用的 gomobile AAR。
#
# 產物：src-tauri/gen/android/app/libs/mobile.aar（不進版控，見 .gitignore）
# 需要：Go 1.24+（go.mod 已有 tool golang.org/x/mobile/cmd/gobind）、NDK、JDK。
#
# 用法：
#   bash scripts/build-mobile-aar.sh                 # arm64 + x86_64（模擬器用）
#   TARGETS=android/arm64 bash scripts/build-mobile-aar.sh   # release 只留 arm64
set -euo pipefail

rootDir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$rootDir"

: "${ANDROID_HOME:=${ANDROID_SDK_ROOT:-/opt/android-sdk}}"
export ANDROID_HOME
export ANDROID_SDK_ROOT="$ANDROID_HOME"
export ANDROID_NDK_HOME="${ANDROID_NDK_HOME:-$ANDROID_HOME/ndk/27.3.13750724}"
export NDK_HOME="$ANDROID_NDK_HOME"
export CGO_ENABLED=1

# 預設兩個 ABI：arm64 給實機、x86_64 給模擬器。
TARGETS="${TARGETS:-android/arm64,android/amd64}"
out="$rootDir/src-tauri/gen/android/app/libs/mobile.aar"
mkdir -p "$(dirname "$out")"

echo "目標 ABI：$TARGETS"
echo "NDK：$ANDROID_NDK_HOME"

# Android 的 app seccomp 擋掉 legacy stat/lstat，而 modernc.org/libc（ccgo 的 musl）
# 在 amd64 會用它們 → 開 DB 就 SIGSYS。這裡在 module cache 上「修補 → 建置 → 還原」，
# repo 的 go.mod 不受影響。詳見 scripts/android/stat-shim/main.go。
go run ./scripts/android/stat-shim apply
trap 'go run ./scripts/android/stat-shim revert' EXIT

# gomobile 會另外呼叫 gobind 執行檔，用 `go run` 會找不到，必須先 install 到 GOPATH/bin。
go install golang.org/x/mobile/cmd/gomobile golang.org/x/mobile/cmd/gobind
export PATH="$(go env GOPATH)/bin:$PATH"

# Android 16 KB 分頁：NDK r27 的 linker 預設仍用 4 KB 對齊，而 16 KB 分頁的裝置
# （Android 15+ 部分機型）只接受 LOAD 段 16 KB 對齊的 .so，否則載入即
# `UnsatisfiedLinkError: invalid ELF alignment`。Google Play 對 targetSdk 35+ 也有此要求。
# Rust 端對應設定在 repo 根目錄的 `.cargo/config.toml`。
export CGO_LDFLAGS="${CGO_LDFLAGS:-} -Wl,-z,max-page-size=16384"

# -trimpath：去掉編譯主機的絕對路徑，建置可重現。
#
# 注意：**不要**指望 `-ldflags="-s -w"` 能 strip 掉 Android 的 .so。gomobile 用
# `-buildmode=c-shared` 交給 NDK clang 外部連結，`-s -w` 只作用在 Go 自己的連結
# 階段，產物仍是 `with debug_info, not stripped`（實測 AAR 前後同為 49.87 MB）。
# 也不能交給 AGP：mobile.aar 是 `implementation(files(...))` 引進的本機檔，
# AGP 的 stripDebugSymbols 只看 jniLibs 來源，AAR 內的 jni/*.so 會原封不動打包
# （release AAB 裡 Rust 那 4 支都 stripped，只有 libgojni.so 還帶 debug_info，
# 壓縮後多背約 21 MB，也讓 Play 誤報「未上傳偵錯符號檔」）。
# 因此 strip 只能自己來，見下面呼叫 scripts/android/strip-aar-jni.py。
#
# -androidapi 24 對應 Tauri Android 的 minSdk；未指定會退到 21。
gomobile bind \
  -target="$TARGETS" \
  -androidapi 24 \
  -trimpath \
  -o "$out" \
  ./cmd/mobile

# 剝掉 jni/*.so 的除錯資訊；未 strip 的一份留在 build/mobile-symbols/，
# 需要 Play 的當機堆疊反解時壓成 zip 上傳「原生除錯符號檔」即可。
# 要對 Go 端做原生除錯（ndk-stack／lldb）時用 NO_STRIP=1 重建，產物才帶符號。
stripTool="$ANDROID_NDK_HOME/toolchains/llvm/prebuilt/linux-x86_64/bin/llvm-strip"
if [ "${NO_STRIP:-0}" = "1" ]; then
  echo "NO_STRIP=1：保留除錯資訊（AAB 會多背約 20 MB）"
elif [ -x "$stripTool" ]; then
  python3 "$rootDir/scripts/android/strip-aar-jni.py" "$out" \
    --strip-tool "$stripTool" \
    --symbols-out "$rootDir/build/mobile-symbols"
else
  echo "警告：找不到 $stripTool，AAB 會多背約 20 MB 的除錯資訊" >&2
fi

ls -lh "$out"
echo "完成：$out"
