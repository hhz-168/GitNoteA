#!/usr/bin/env bash
# 把 Go 後端編成 iOS 用的 gomobile XCFramework。
#
# 產物：src-tauri/gen/apple/Externals/Mobile.xcframework（不進版控，見 gen/apple/.gitignore）
# 需要：macOS + Xcode、Go 1.24+（go.mod 已有 tool golang.org/x/mobile/cmd/gobind）。
#
# 用法：
#   bash scripts/build-mobile-xcframework.sh
#   OUT=/tmp/Mobile.xcframework bash scripts/build-mobile-xcframework.sh
set -euo pipefail

rootDir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$rootDir"

out="${OUT:-$rootDir/src-tauri/gen/apple/Externals/Mobile.xcframework}"
mkdir -p "$(dirname "$out")"
export CGO_ENABLED=1

# gomobile 會另外呼叫 gobind 執行檔，用 `go run` 會找不到，必須先 install 到 GOPATH/bin。
go install golang.org/x/mobile/cmd/gomobile golang.org/x/mobile/cmd/gobind
export PATH="$(go env GOPATH)/bin:$PATH"

# -trimpath：去掉編譯主機的絕對路徑，建置可重現。
rm -rf "$out"
gomobile bind \
  -target=ios \
  -trimpath \
  -o "$out" \
  ./cmd/mobile

ls -ld "$out"
echo "完成：$out"
