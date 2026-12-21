#!/usr/bin/env node
/**
 * 開發模式：監看 Go 原始碼，變動時自動重建 sidecar 執行檔。
 *
 * 由 `scripts/dev-desktop.ps1` 在 Tauri dev 啟動前拉起。
 *
 * 重建目標刻意放在 `src-tauri/target/debug/dev-sidecar/<triple>`，而不是 `binaries/`：
 * `binaries/` 被 `tauri-build` 以 `rerun-if-changed` 監看，覆寫會觸發 cargo 重編，
 * 且 Windows 上執行中的 exe 被鎖住、先 rename 再寫會留下「檔案暫缺」的時間窗，
 * 讓 `tauri dev` 因找不到 resource 而崩潰。
 *
 * Rust 殼層（debug build）優先從 `dev-sidecar/` 啟動 sidecar，並監看其修改時間；
 * 這裡每寫出一次就會觸發「重啟 sidecar + 重載頁面」，達成 Go 端熱重載。
 *
 * Windows 上執行檔正被 sidecar 開啟時無法直接覆寫，會先 rename 成 `.old` 再輸出新檔。
 *
 * 用法：
 *   node scripts/dev-sidecar-watch.mjs            # 監看主機平台
 *   node scripts/dev-sidecar-watch.mjs --target windows-amd64
 */
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, watch, renameSync, rmSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const rootDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
/** 與 Rust `sidecar::dev_sidecar_path` 對齊：`target/debug/dev-sidecar/`。 */
const devSidecarDir = path.join(rootDir, "src-tauri", "target", "debug", "dev-sidecar");

const TRIPLES = {
  "windows-amd64": "x86_64-pc-windows-msvc",
  "windows-arm64": "aarch64-pc-windows-msvc",
  "linux-amd64": "x86_64-unknown-linux-gnu",
  "linux-arm64": "aarch64-unknown-linux-gnu",
  "darwin-arm64": "aarch64-apple-darwin",
  "darwin-amd64": "x86_64-apple-darwin",
};

/** 監看範圍：Go 後端原始碼與 Go 模組檔。 */
const WATCH_DIRS = ["internal", "cmd", "pkg"].map((dir) => path.join(rootDir, dir));
const WATCH_FILES = ["go.mod", "go.sum"].map((file) => path.join(rootDir, file));

function hostTarget() {
  const arch = process.arch === "arm64" ? "arm64" : "amd64";
  if (process.platform === "win32") return `windows-${arch}`;
  if (process.platform === "darwin") return `darwin-${arch}`;
  return `linux-${arch}`;
}

function parseTarget(argv) {
  for (let i = 0; i < argv.length; i += 1) {
    if ((argv[i] === "--target" || argv[i] === "--targets") && argv[i + 1]) {
      return argv[i + 1].split(",")[0].trim();
    }
    if (argv[i].startsWith("--target=")) return argv[i].slice("--target=".length);
  }
  return hostTarget();
}

const target = parseTarget(process.argv.slice(2));
const triple = TRIPLES[target];
if (!triple) {
  console.error(`[watch] 未知的平台 '${target}'。可用：${Object.keys(TRIPLES).join(", ")}`);
  process.exit(1);
}
const ext = target.startsWith("windows") ? ".exe" : "";
const output = path.join(devSidecarDir, `houzin-webnote-${triple}${ext}`);

/** 重建中忽略新事件，避免一次存檔觸發多次編譯。 */
let building = false;
let pending = false;
let debounce = null;

function rebuild(reason) {
  if (building) {
    pending = true;
    return;
  }
  building = true;
  try {
    console.log(`\n[watch] ${reason} 變動，重建 sidecar…`);
    mkdirSync(devSidecarDir, { recursive: true });
    // Windows：執行中的 exe 被鎖住，先 rename 舊檔（rename 允許已開啟的檔案）。
    // 這份副本不被 cargo 監看，短暫缺檔不會讓 `tauri dev` 崩潰，Rust 端等寫回再重啟。
    if (existsSync(output)) {
      const stale = `${output}.old`;
      try {
        rmSync(stale, { force: true });
        renameSync(output, stale);
      } catch (err) {
        console.warn(`[watch] 無法改名舊執行檔（可能仍被占用）：${err.message}`);
      }
    }
    const result = spawnSync(
      process.execPath,
      [
        path.join(rootDir, "scripts", "build-sidecar.mjs"),
        "--targets",
        target,
        "--out-dir",
        devSidecarDir,
      ],
      { cwd: rootDir, stdio: "inherit" },
    );
    if (result.status !== 0) {
      console.error("[watch] 重建失敗，保留舊執行檔供除錯");
      return;
    }
    console.log("[watch] 完成，殼層將自動重啟 sidecar");
  } finally {
    building = false;
    if (pending) {
      pending = false;
      schedule("接續上次變動");
    }
  }
}

function schedule(reason) {
  if (debounce) clearTimeout(debounce);
  debounce = setTimeout(() => rebuild(reason), 350);
}

function isGoSource(filename) {
  if (!filename) return false;
  return filename.endsWith(".go") || filename.endsWith(".mod") || filename.endsWith(".sum");
}

for (const dir of WATCH_DIRS) {
  if (!existsSync(dir)) continue;
  watch(dir, { recursive: true }, (_event, filename) => {
    if (isGoSource(filename)) schedule(filename);
  });
}
for (const file of WATCH_FILES) {
  if (!existsSync(file)) continue;
  watch(file, () => schedule(path.basename(file)));
}

console.log(`[watch] 監看 Go 原始碼（${target}）→ ${path.basename(output)}`);
console.log("[watch] 變動後會自動重建；Rust 殼層偵測到新檔即重啟 sidecar 並重載頁面。");
