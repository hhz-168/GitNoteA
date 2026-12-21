#!/usr/bin/env node
/**
 * 產生 Tauri externalBin 所需的 Go sidecar 執行檔（跨平台版本）。
 *
 * Tauri v2 的 `bundle.externalBin` 會依「目前編譯的 target triple」尋找
 * `src-tauri/binaries/<name>-<triple>[.exe]`，因此每個平台都要有對應檔名。
 *
 * 用法：
 *   node scripts/build-sidecar.mjs                          # 只建置目前主機平台
 *   node scripts/build-sidecar.mjs --targets windows-amd64  # 指定平台（逗號分隔）
 *   node scripts/build-sidecar.mjs --all                    # 四個常見平台全建
 *
 * 沒安裝 Go 時會退回 Docker（gitnotea-dev:go1.26 或 golang:1.26-alpine），
 * 與舊版 PowerShell 腳本行為一致。
 */
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, statSync, writeFileSync, readdirSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const rootDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const defaultOutDir = path.join(rootDir, "src-tauri", "binaries");

/** Go 平台 → Rust target triple（Tauri 的命名規則）。 */
const TRIPLES = {
  "windows-amd64": "x86_64-pc-windows-msvc",
  "windows-arm64": "aarch64-pc-windows-msvc",
  "linux-amd64": "x86_64-unknown-linux-gnu",
  "linux-arm64": "aarch64-unknown-linux-gnu",
  "darwin-arm64": "aarch64-apple-darwin",
  "darwin-amd64": "x86_64-apple-darwin",
};

const ALL_TARGETS = ["windows-amd64", "linux-amd64", "darwin-arm64", "darwin-amd64"];

function parseArgs(argv) {
  const targets = [];
  let outDirOverride = null;
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "--all") {
      targets.push(...ALL_TARGETS);
    } else if (arg === "--targets" || arg === "--target") {
      const value = argv[i + 1];
      if (!value) throw new Error(`${arg} 需要一個值`);
      targets.push(...value.split(",").map((item) => item.trim()).filter(Boolean));
      i += 1;
    } else if (arg.startsWith("--targets=")) {
      targets.push(...arg.slice("--targets=".length).split(",").map((item) => item.trim()).filter(Boolean));
    } else if (arg === "--out-dir" || arg === "--out") {
      const value = argv[i + 1];
      if (!value) throw new Error(`${arg} 需要一個值`);
      outDirOverride = path.resolve(value);
      i += 1;
    } else if (arg.startsWith("--out-dir=")) {
      outDirOverride = path.resolve(arg.slice("--out-dir=".length));
    } else if (arg === "--help" || arg === "-h") {
      console.log("用法：node scripts/build-sidecar.mjs [--all] [--targets windows-amd64,linux-amd64] [--out-dir <目錄>]");
      process.exit(0);
    } else {
      throw new Error(`未知的參數：${arg}`);
    }
  }
  if (targets.length === 0) {
    targets.push(hostTarget());
  }
  return { targets: [...new Set(targets)], outDirOverride };
}

function hostTarget() {
  const arch = process.arch === "arm64" ? "arm64" : "amd64";
  if (process.platform === "win32") return `windows-${arch}`;
  if (process.platform === "darwin") return `darwin-${arch}`;
  return `linux-${arch}`;
}

function ensureEmbedDir() {
  // go:embed 需要 webdist 至少有一個檔案；桌面版由 Tauri 供應前端，這裡只確保編譯不會失敗。
  const embedDir = path.join(rootDir, "cmd", "server", "webdist");
  mkdirSync(embedDir, { recursive: true });
  const entries = readdirSync(embedDir).filter((name) => name !== ".gitkeep");
  if (entries.length === 0) {
    writeFileSync(path.join(embedDir, ".gitkeep"), "");
  }
}

function hasGo() {
  const probe = spawnSync("go", ["version"], { stdio: "ignore" });
  return probe.status === 0;
}

function hasDocker() {
  const probe = spawnSync("docker", ["image", "inspect", "gitnotea-dev:go1.26"], { stdio: "ignore" });
  return probe.status === 0;
}

function toPosix(p) {
  return p.replaceAll(path.sep, "/");
}

function buildWithGo(os, arch, output) {
  const env = { ...process.env, CGO_ENABLED: "0", GOOS: os, GOARCH: arch };
  // 不經 shell：Windows 的 cmd 會把 `-ldflags "-s -w"` 拆成兩個參數，導致 go build 失敗。
  const result = spawnSync(
    "go",
    ["build", "-trimpath", "-ldflags", "-s -w", "-o", output, "./cmd/server"],
    { cwd: rootDir, env, stdio: "inherit" },
  );
  if (result.status !== 0) throw new Error(`go build 失敗（${os}/${arch}）`);
}

function buildWithDocker(os, arch, output) {
  const image = hasDocker() ? "gitnotea-dev:go1.26" : "golang:1.26-alpine";
  const relativeOut = toPosix(path.relative(rootDir, output));
  const result = spawnSync(
    "docker",
    [
      "run", "--rm",
      "-v", `${toPosix(rootDir)}:/app`,
      "-v", "webnote-gomod:/go/pkg/mod",
      "-v", "webnote-gocache:/root/.cache/go-build",
      "-w", "/app",
      "-e", "CGO_ENABLED=0",
      "-e", `GOOS=${os}`,
      "-e", `GOARCH=${arch}`,
      image,
      "go", "build", "-trimpath", "-ldflags", "-s -w", "-o", relativeOut, "./cmd/server",
    ],
    { cwd: rootDir, stdio: "inherit" },
  );
  if (result.status !== 0) throw new Error(`go build 失敗（${os}/${arch}，docker）`);
}

function main() {
  const { targets, outDirOverride } = parseArgs(process.argv.slice(2));
  const outDir = outDirOverride ?? defaultOutDir;
  for (const target of targets) {
    if (!TRIPLES[target]) {
      throw new Error(`未知的平台 '${target}'。可用：${Object.keys(TRIPLES).join(", ")}`);
    }
  }

  ensureEmbedDir();
  mkdirSync(outDir, { recursive: true });

  const useDockerFallback = !hasGo();
  if (useDockerFallback) {
    console.warn("[build-sidecar] 找不到 Go，改用 Docker 建置");
  }

  console.log(`==> 建置 Go sidecar：${targets.join(", ")}`);
  const built = [];
  for (const target of targets) {
    const [os, arch] = target.split("-", 2);
    const triple = TRIPLES[target];
    const ext = os === "windows" ? ".exe" : "";
    const output = path.join(outDir, `houzin-webnote-${triple}${ext}`);

    console.log(`    ${target} -> ${path.basename(output)}`);
    if (useDockerFallback) {
      buildWithDocker(os, arch, output);
    } else {
      buildWithGo(os, arch, output);
    }
    if (!existsSync(output)) throw new Error(`建置後找不到 ${output}`);
    built.push(output);
  }

  console.log(`\nSidecar 已就緒：${outDir}`);
  for (const file of built) {
    console.log(`  ${path.basename(file)}  ${(statSync(file).size / 1024 / 1024).toFixed(2)} MB`);
  }
}

try {
  main();
} catch (err) {
  console.error(`[build-sidecar] ${err.message}`);
  process.exit(1);
}
