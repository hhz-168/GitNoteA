#!/usr/bin/env python3
"""把 AAR 內 jni/<abi>/*.so 的除錯資訊剝掉，並另外留下一份未 strip 的符號檔。

為什麼需要這一步（兩個不能省的實測結論）：

1. `gomobile bind -ldflags="-s -w"` **不會** strip 掉 Android 的 .so。
   gomobile 以 `-buildmode=c-shared` 交給 NDK 的 clang 做外部連結，`-s -w`
   只影響 Go 自己的連結階段，最終產物仍是 `with debug_info, not stripped`
   ——實測 AAR 前後同為 49.87 MB，`.debug_info` 12 段全在。

2. AGP 也不會幫我們 strip。`mobile.aar` 是 `implementation(files(...))` 引進的
   **本機檔案**，AGP 的 `stripDebugSymbols` 只看 `jniLibs` 來源，AAR 裡的
   `jni/*.so` 被視為「廠商已處理好」而原封不動打包。release AAB 裡
   Rust 的 4 支 libgitnotea_desktop_lib.so 都是 stripped，只有 libgojni.so
   還帶 debug_info，多背約 21 MB（壓縮後）。

所以只能在 gomobile 產出 AAR 之後自己剝。

用法：
  python3 scripts/android/strip-aar-jni.py <a.aar> \
      --strip-tool <ndk>/toolchains/llvm/prebuilt/linux-x86_64/bin/llvm-strip \
      --symbols-out <dir>

--symbols-out 會產生 `<dir>/lib/<abi>/*.so`（未 strip），可直接壓成 zip 上傳
Play Console 的「原生除錯符號檔」，這樣剝掉符號不影響當機堆疊反解。
"""

import argparse
import os
import shutil
import subprocess
import sys
import tempfile
import zipfile


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument('aar')
    ap.add_argument('--strip-tool', required=True)
    ap.add_argument('--symbols-out')
    args = ap.parse_args()

    if not os.path.exists(args.aar):
        print(f'找不到 {args.aar}', file=sys.stderr)
        return 1
    if not os.path.exists(args.strip_tool):
        print(f'找不到 strip 工具 {args.strip_tool}', file=sys.stderr)
        return 1

    src = zipfile.ZipFile(args.aar)
    entries = src.infolist()
    tmp_dir = tempfile.mkdtemp(prefix='strip-aar-')
    tmp_aar = os.path.join(tmp_dir, 'out.aar')

    saved = 0
    total_before = 0
    total_after = 0

    with zipfile.ZipFile(tmp_aar, 'w', zipfile.ZIP_DEFLATED) as dst:
        for info in entries:
            data = src.read(info.filename)
            # 只處理 jni/<abi>/xxx.so，其餘（classes.jar、R.txt…）原樣搬過去。
            is_so = info.filename.startswith('jni/') and info.filename.endswith('.so')
            if is_so:
                parts = info.filename.split('/')
                abi, name = parts[1], parts[-1]

                if args.symbols_out:
                    sym_dir = os.path.join(args.symbols_out, 'lib', abi)
                    os.makedirs(sym_dir, exist_ok=True)
                    with open(os.path.join(sym_dir, name), 'wb') as f:
                        f.write(data)

                work = os.path.join(tmp_dir, f'{abi}-{name}')
                with open(work, 'wb') as f:
                    f.write(data)
                subprocess.run([args.strip_tool, '--strip-all', work], check=True)
                stripped = open(work, 'rb').read()

                total_before += len(data)
                total_after += len(stripped)
                saved += 1
                print(f'  {info.filename}: {len(data) / 1024 / 1024:.1f} MB '
                      f'-> {len(stripped) / 1024 / 1024:.1f} MB')
                data = stripped

            # 保留原本的壓縮方式；.so 用 deflate 才縮得動。
            dst.writestr(info.filename, data)

    src.close()

    shutil.move(tmp_aar, args.aar)
    shutil.rmtree(tmp_dir, ignore_errors=True)

    print(f'已 strip {saved} 支 .so：解壓 {total_before / 1024 / 1024:.1f} MB '
          f'-> {total_after / 1024 / 1024:.1f} MB')
    if args.symbols_out:
        print(f'未 strip 的符號檔已留在 {args.symbols_out}/lib/<abi>/')
    return 0


if __name__ == '__main__':
    sys.exit(main())
