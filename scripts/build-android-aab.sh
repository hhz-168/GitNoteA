#!/usr/bin/env bash
# 產 release AAB（上傳 Play 用）。僅供發佈／驗收，日常開發請走 dev 模式
# （AGENTS.md 第一節），改一行 UI 不需要這支。
#
# 用法：
#   bash scripts/build-android-aab.sh            # 產 AAB（arm64-v8a + x86_64）
#
# 為什麼一定要明寫 --target（這是踩過的雷，別刪）：
#
# `tauri android build` 預設會為 4 個 ABI 建置 rust 目標，並把 .so symlink 進
# `gen/android/app/src/main/jniLibs/<abi>/`。但 Go 後端（mobile.aar，見
# scripts/build-mobile-aar.sh）只有 arm64 與 x86_64 兩份——留下 armeabi-v7a／x86
# 等於向 Play 宣告支援 32 位元，Play 便會把 App 交付給那些裝置，而它們載入
# libgojni.so 會失敗（MainActivity.startBackend() 的 UnsatisfiedLinkError 被
# catch 吞掉，只留一行 log）→ 安裝成功但後端永遠不啟動，頁面卡在等 API。
#
# gradle 端擋不住，這幾種都實測無效：
# - app/build.gradle.kts 的 defaultConfig.ndk.abiFilters（會跟 flavor 取聯集）
# - android { packaging { jniLibs.excludes } }
# - gradle.properties 的 abiList／archList／targetList
# 因為 jniLibs 是 Tauri CLI 在 gradle 之前自己產生的，不是在 gradle 裡編的。
# 唯一可靠的控制點就是這裡的 --target。
set -euo pipefail

rootDir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$rootDir"

export ANDROID_HOME="${ANDROID_HOME:-/opt/android-sdk}"
export ANDROID_SDK_ROOT="$ANDROID_HOME"
export ANDROID_NDK_HOME="${ANDROID_NDK_HOME:-$ANDROID_HOME/ndk/27.3.13750724}"
export NDK_HOME="$ANDROID_NDK_HOME"
export JAVA_HOME="${JAVA_HOME:-/usr/lib/jvm/java-21-openjdk-amd64}"
export PATH="$ANDROID_HOME/platform-tools:$JAVA_HOME/bin:$HOME/.cargo/bin:/usr/local/bin:/usr/bin:/bin"

# 只有這兩個 ABI 有 Go 後端（見檔頭說明）。
ABI_TARGETS=(aarch64 x86_64)

# 舊的 32 位元 jniLibs 是 gitignore 的產物，設定改了不會自動消失；
# CLI 只會補上要建的那些，不會清掉別人留下的。
for stale in armeabi-v7a x86; do
  rm -rf "src-tauri/gen/android/app/src/main/jniLibs/$stale"
done

echo "建置 AAB，ABI：${ABI_TARGETS[*]}"
echo "版號：$(grep -oE '"versionCode": *[0-9]+' src-tauri/tauri.conf.json || true)"

corepack pnpm@12.25.1 dlx "@tauri-apps/cli@^2" android build --aab --target "${ABI_TARGETS[@]}"

aab="$rootDir/src-tauri/gen/android/app/build/outputs/bundle/universalRelease/app-universal-release.aab"
if [ -f "$aab" ]; then
  ls -lh "$aab"
  echo '內含的 ABI：'
  python3 - "$aab" <<'PY'
import sys, zipfile
z = zipfile.ZipFile(sys.argv[1])
abis = sorted({n.split('/')[2] for n in z.namelist() if n.startswith('base/lib/')})
print('  ' + ', '.join(abis))
PY
fi
