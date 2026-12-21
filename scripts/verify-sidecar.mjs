// 桌面 sidecar 的啟動／握手／關閉冒煙測試（不需要 Rust 或 Tauri）。
//
// 驗證 Tauri 端依賴的三件事：
//   1. `--headless --port=0` 會把 `PORT=<n>` 印在 stdout（握手協定）；
//   2. 關閉 stdin（Tauri 關窗時的做法）能讓 sidecar 優雅結束、SQLite WAL 正常收尾；
//   3. 同一資料目錄可重新啟動（沒有殘留 lock），且行程被強殺後也能恢復。
//
// 用法：node scripts/verify-sidecar.mjs [sidecar.exe 路徑]
import { spawn } from 'node:child_process'
import { createRequire } from 'node:module'
import { existsSync, mkdtempSync, readFileSync, rmSync, statSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { createInterface } from 'node:readline'

const here = dirname(fileURLToPath(import.meta.url))
const root = resolve(here, '..')
const triple = process.env.GITNOTEA_TRIPLE ?? defaultTriple()
const defaultBinary = join(
  root,
  'src-tauri',
  'binaries',
  `houzin-webnote-${triple}${process.platform === 'win32' ? '.exe' : ''}`
)
const binary = resolve(process.argv[2] ?? defaultBinary)

function defaultTriple() {
  if (process.platform === 'win32') return 'x86_64-pc-windows-msvc'
  if (process.platform === 'darwin') return process.arch === 'arm64' ? 'aarch64-apple-darwin' : 'x86_64-apple-darwin'
  return 'x86_64-unknown-linux-gnu'
}

function fail(message) {
  console.error(`✗ ${message}`)
  process.exit(1)
}

function ok(message) {
  console.log(`✓ ${message}`)
}

/** 啟動 sidecar，等到 PORT= 握手後回傳 { child, port, dataDir, stop(reason) }。 */
function startSidecar(dataDir) {
  const child = spawn(
    binary,
    ['--headless', '--port=0', '--shutdown-on-stdin', '--standalone', '--data-dir', dataDir],
    {
      // 與 Tauri 端一致：cwd 設在資料目錄，避免讀到 repo 的 config.yaml（auth 已啟用的設定）。
      cwd: dataDir,
      stdio: ['pipe', 'pipe', 'pipe']
    }
  )

  const stderr = []
  child.stderr.on('data', (chunk) => stderr.push(chunk.toString()))

  return new Promise((resolvePromise, reject) => {
    const timer = setTimeout(() => {
      child.kill()
      reject(new Error(`等待 PORT= 逾時；stderr:\n${stderr.join('')}`))
    }, 20_000)

    const rl = createInterface({ input: child.stdout })
    const stdoutLines = []
    rl.on('line', (line) => {
      const match = /^PORT=(\d+)$/.exec(line.trim())
      if (!match) {
        stdoutLines.push(line)
        return
      }
      clearTimeout(timer)
      resolvePromise({
        child,
        port: Number(match[1]),
        stderr,
        stdoutLines,
        /** 關閉 stdin（等同 Tauri 關窗），等待行程結束。 */
        stop: (timeoutMs = 10_000) =>
          new Promise((done) => {
            const killTimer = setTimeout(() => {
              child.kill()
            }, timeoutMs)
            child.once('exit', (code, signal) => {
              clearTimeout(killTimer)
              done({ code, signal })
            })
            child.stdin.end()
          })
      })
    })
    child.once('exit', (code) => {
      clearTimeout(timer)
      reject(new Error(`sidecar 在握手前結束（exit=${code}）；stderr:\n${stderr.join('')}`))
    })
  })
}

async function httpGet(port, path) {
  const resp = await fetch(`http://127.0.0.1:${port}${path}`)
  return { status: resp.status, body: await resp.text() }
}

function fileState(dataDir, name) {
  const file = join(dataDir, name)
  if (!existsSync(file)) return 'absent'
  return `${statSync(file).size}B`
}

async function main() {
  if (!existsSync(binary)) fail(`找不到 sidecar：${binary}\n請先執行 scripts/build-sidecar.ps1`)
  ok(`sidecar: ${binary}`)

  const dataDir = mkdtempSync(join(tmpdir(), 'gitnotea-sidecar-'))

  try {
    // --- 1. 握手 + 服務可用 ---
    const first = await startSidecar(dataDir)
    ok(`handshake PORT=${first.port}`)

    const health = await httpGet(first.port, '/api/v1/auth/check')
    if (health.status !== 200) fail(`/api/v1/auth/check 回應 ${health.status}：${health.body}`)
    const parsed = JSON.parse(health.body)
    if (parsed.mode !== 'local') fail(`預期單機模式，得到 ${parsed.mode}`)
    ok('GET /api/v1/auth/check → 200（單機模式）')

    if (!existsSync(join(dataDir, 'token.key'))) fail('未生成 token.key（桌面主金鑰）')
    ok('token.key 已生成（OS 安全儲存保護）')

    // --- 2. 關閉 stdin → 優雅關閉 ---
    const exitInfo = await first.stop()
    if (exitInfo.code !== 0) fail(`關閉 stdin 後結束碼為 ${exitInfo.code}（signal=${exitInfo.signal}）`)
    ok('關閉 stdin 後 sidecar 於時限內以 exit 0 結束')

    const wal = fileState(dataDir, 'app.db-wal')
    const shm = fileState(dataDir, 'app.db-shm')
    ok(`關閉後 app.db-wal: ${wal}, app.db-shm: ${shm}`)
    const tail = first.stdoutLines.slice(-8).join('\n')
    if (process.env.VERBOSE) console.log(`--- sidecar stdout tail ---\n${tail}\n---------------------------`)
    if (shm !== 'absent') fail('關閉後仍有 app.db-shm：有資料庫連線沒有釋放（殘留 lock）')

    // --- 3. 同目錄可重新啟動（無殘留 lock） ---
    const second = await startSidecar(dataDir)
    const health2 = await httpGet(second.port, '/api/v1/auth/check')
    if (health2.status !== 200) fail(`重啟後 /auth/check 回應 ${health2.status}`)
    ok(`同一資料目錄可重新啟動（PORT=${second.port}）`)

    // --- 4. 強殺後也能恢復（模擬 sidecar 崩潰） ---
    second.child.kill()
    await new Promise((done) => second.child.once('exit', done))
    ok('sidecar 被強制終止（模擬崩潰）')

    const third = await startSidecar(dataDir)
    const health3 = await httpGet(third.port, '/api/v1/auth/check')
    if (health3.status !== 200) fail(`強殺後重啟 /auth/check 回應 ${health3.status}`)
    ok('強殺後重新啟動成功（SQLite 自動恢復 WAL）')

    const finalExit = await third.stop()
    if (finalExit.code !== 0) fail(`最後一次關閉結束碼 ${finalExit.code}`)
    ok('最後一次關閉同樣為 exit 0')

    console.log('\nsidecar 握手與關閉流程驗證通過。')
  } finally {
    rmSync(dataDir, { recursive: true, force: true })
  }
}

main().catch((err) => fail(err.stack ?? String(err)))
