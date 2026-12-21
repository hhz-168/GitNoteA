#!/usr/bin/env node
/**
 * 建置桌面版安裝檔（Tauri bundle），跨平台入口。
 *
 * 1. 依主機平台編譯 Go sidecar（`scripts/build-sidecar.mjs`）
 * 2. 前端由 tauri.conf.json 的 beforeBuildCommand 建置
 * 3. `tauri build` 產出安裝檔；Windows 可加 `--portable` 產生免安裝 zip
 *
 * 用法：
 *   node scripts/build-desktop.mjs
 *   node scripts/build-desktop.mjs --targets windows-amd64 --portable
 *   node scripts/build-desktop.mjs --bundles nsis,msi --config src-tauri/tauri.ci.json
 *
 * ⚠️ 不要主動執行這支腳本。
 * 專案開發原則：日常一律用 `scripts/dev-desktop.ps1` 的 dev 模式（Vite HMR ＋ Go 自動重建），
 * 改完存檔即生效，不需要重建或重啟。只有使用者明確要求「build 安裝檔」時才產出安裝包。
 */
import { spawnSync } from "node:child_process";
import { existsSync, readdirSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const rootDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const isWindows = process.platform === "win32";

function parseArgs(argv) {
  const options = { targets: [], bundles: "", config: "", portable: false, passthrough: [] };
  const knownWithValue = new Set(["--targets", "--bundles", "--config"]);

  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "--portable") {
      options.portable = true;
    } else if (knownWithValue.has(arg)) {
      const value = argv[i + 1];
      if (!value) throw new Error(`${arg} 需要一個值`);
      if (arg === "--targets") options.targets.push(...value.split(",").map((s) => s.trim()).filter(Boolean));
      if (arg === "--bundles") options.bundles = value;
      if (arg === "--config") options.config = value;
      i += 1;
    } else if (arg.startsWith("--targets=") || arg.startsWith("--bundles=") || arg.startsWith("--config=")) {
      const [key, ...rest] = arg.split("=");
      const value = rest.join("=");
      if (key === "--targets") options.targets.push(...value.split(",").map((s) => s.trim()).filter(Boolean));
      if (key === "--bundles") options.bundles = value;
      if (key === "--config") options.config = value;
    } else if (arg === "--help" || arg === "-h") {
      console.log(
        "用法：node scripts/build-desktop.mjs [--targets windows-amd64] [--bundles nsis] [--config path] [--portable]",
      );
      process.exit(0);
    } else {
      options.passthrough.push(arg);
    }
  }
  return options;
}

function hostTarget() {
  const arch = process.arch === "arm64" ? "arm64" : "amd64";
  if (process.platform === "win32") return `windows-${arch}`;
  if (process.platform === "darwin") return `darwin-${arch}`;
  return `linux-${arch}`;
}

/**
 * 執行外部指令。
 *
 * 不經 cmd.exe：Node 在 Windows 上會把含引號的參數再轉義一次，PowerShell 的
 * `-File "..."` 會變成字面上的引號（「識別字串不被接受」）。直接 spawn 可讓
 * Windows 自行解析 PATH 與 `.exe` 後綴；只有 corepack 是 `.cmd` shim，改由 node 執行。
 */
function run(command, args, options = {}) {
  if (isWindows && command === "corepack") {
    // 經 cmd.exe 傳 `@tauri-apps/cli@^2` 時 `^` 會被當成轉義字元吃掉，
    // pnpm 收到壞掉的相依名稱（ERR_PNPM_INVALID_DEPENDENCY_NAME）。
    const corepackJs = path.join(
      path.dirname(process.execPath),
      "node_modules",
      "corepack",
      "dist",
      "corepack.js",
    );
    return spawnSync(process.execPath, [corepackJs, ...args], { stdio: "inherit", ...options });
  }
  return spawnSync(command, args, { stdio: "inherit", ...options });
}

/** 找最新的 Windows SDK signtool（x64）。 */
function findSigntool() {
  const bases = [process.env["ProgramFiles(x86)"], process.env.ProgramFiles].filter(Boolean);
  for (const base of bases) {
    const kits = path.join(base, "Windows Kits", "10", "bin");
    if (!existsSync(kits)) continue;
    const versions = readdirSync(kits).sort((a, b) => b.localeCompare(a, undefined, { numeric: true }));
    for (const version of versions) {
      const exe = path.join(kits, version, "x64", "signtool.exe");
      if (existsSync(exe)) return exe;
    }
  }
  return null;
}

/**
 * 先簽 sidecar，再讓 bundler 簽主程式與安裝檔。
 *
 * Tauri 的 certificateThumbprint 只涵蓋它自己產出的檔案；externalBin 是既有檔案，
 * 在 Windows 上另外補簽，避免安裝後防毒／SmartScreen 對 sidecar 起疑。
 */
function signSidecar(targets) {
  if (!isWindows || targets[0] !== "windows-amd64") return;
  const thumbprint = process.env.WINDOWS_CERTIFICATE_THUMBPRINT?.trim();
  if (!thumbprint) return;

  const file = path.join(rootDir, "src-tauri", "binaries", "houzin-webnote-x86_64-pc-windows-msvc.exe");
  if (!existsSync(file)) return;

  const signtool = findSigntool();
  if (!signtool) {
    console.warn("找不到 signtool，略過 sidecar 簽章");
    return;
  }
  const timestampUrl = process.env.WINDOWS_TIMESTAMP_URL?.trim() || "http://timestamp.digicert.com";
  console.log("==> 簽署 sidecar");
  const result = run(signtool, [
    "sign",
    "/sha1", thumbprint,
    "/tr", timestampUrl,
    "/td", "sha256",
    "/fd", "sha256",
    file,
  ]);
  if (result.status !== 0) {
    throw new Error("sidecar 簽章失敗");
  }
}

function main() {
  const options = parseArgs(process.argv.slice(2));

  const cargo = run("cargo", ["--version"], { stdio: "ignore" });
  if (cargo.status !== 0) {
    console.error("找不到 cargo。請先安裝 Rust：winget install --id Rustlang.Rustup -e");
    process.exit(1);
  }

  const targets = options.targets.length > 0 ? options.targets : [hostTarget()];
  console.log(`==> 建置 sidecar（${targets.join(", ")}）`);
  const sidecar = spawnSync(
    process.execPath,
    [path.join(rootDir, "scripts", "build-sidecar.mjs"), "--targets", targets.join(",")],
    { cwd: rootDir, stdio: "inherit" },
  );
  if (sidecar.status !== 0) {
    console.error("sidecar 建置失敗");
    process.exit(sidecar.status ?? 1);
  }

  signSidecar(targets);

  const tauriArgs = ["pnpm", "dlx", "@tauri-apps/cli@^2", "build"];
  if (options.bundles) tauriArgs.push("--bundles", options.bundles);
  if (options.config) tauriArgs.push("--config", options.config);
  tauriArgs.push(...options.passthrough);

  console.log("==> 建置 Tauri bundle");
  const build = run("corepack", tauriArgs, { cwd: rootDir });
  if (build.status !== 0) {
    console.error("Tauri 建置失敗");
    process.exit(build.status ?? 1);
  }

  if (options.portable) {
    if (!isWindows) {
      console.warn("--portable 目前只支援 Windows，已略過");
    } else {
      console.log("==> 打包可攜版 zip");
      const triple = targets[0] === "windows-arm64" ? "aarch64-pc-windows-msvc" : "x86_64-pc-windows-msvc";
      const archLabel = targets[0] === "windows-arm64" ? "arm64" : "x64";
      const portable = run("powershell", [
        "-NoProfile",
        "-ExecutionPolicy", "Bypass",
        "-File", path.join(rootDir, "scripts", "package-portable.ps1"),
        "-Triple", triple,
        "-ArchLabel", archLabel,
      ]);
      if (portable.status !== 0) {
        console.error("可攜版打包失敗");
        process.exit(portable.status ?? 1);
      }
    }
  }

  console.log("\n產物位置：src-tauri/target/release/bundle/");
}

try {
  main();
} catch (err) {
  console.error(`[build-desktop] ${err.message}`);
  process.exit(1);
}
