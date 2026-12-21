// 桌面版「本機筆記庫資料夾」端到端冒煙測試（不需要 Rust 或 Tauri）。
//
// 驗證：
//   1. 首次啟動（空資料夾）`/auth/check` 回傳 vaultSetupRequired，前端才會引導選資料夾；
//   2. `GET /vault/path` 回傳預設資料夾且 editable；
//   3. `POST /vault/path` 切換後索引立即指向新資料夾（舊筆記不得殘留）；
//   4. 設定寫入 app.db，重啟 sidecar 後仍使用同一個資料夾；
//   5. `--vault` 旗標優先於已儲存的設定（命令列救援）。
//
// 用法：node scripts/verify-vault-path.mjs [sidecar.exe 路徑]
import { spawn } from 'node:child_process'
import { mkdirSync, mkdtempSync, writeFileSync, rmSync, existsSync } from 'node:fs'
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

function startSidecar(dataDir, extraArgs = []) {
  const child = spawn(
    binary,
    ['--headless', '--port=0', '--shutdown-on-stdin', '--standalone', '--data-dir', dataDir, ...extraArgs],
    { cwd: dataDir, stdio: ['pipe', 'pipe', 'pipe'] }
  )
  const stderr = []
  child.stderr.on('data', (chunk) => stderr.push(chunk.toString()))
  return new Promise((resolvePromise, reject) => {
    const timer = setTimeout(() => {
      child.kill()
      reject(new Error(`等待 PORT= 逾時；stderr:\n${stderr.join('')}`))
    }, 20_000)
    const rl = createInterface({ input: child.stdout })
    rl.on('line', (line) => {
      const match = /^PORT=(\d+)$/.exec(line.trim())
      if (!match) return
      clearTimeout(timer)
      resolvePromise({
        child,
        port: Number(match[1]),
        stop: () =>
          new Promise((done) => {
            const killTimer = setTimeout(() => child.kill(), 10_000)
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

async function request(port, path, init) {
  const resp = await fetch(`http://127.0.0.1:${port}${path}`, init)
  const text = await resp.text()
  let json = null
  try {
    json = JSON.parse(text)
  } catch {
    // 可能是純文字
  }
  return { status: resp.status, json, text }
}

function writeNote(dir, rel, body) {
  const target = join(dir, rel)
  mkdirSync(dirname(target), { recursive: true })
  writeFileSync(target, body, 'utf8')
}

async function main() {
  if (!existsSync(binary)) fail(`找不到 sidecar：${binary}\n請先執行 scripts/build-sidecar.ps1`)
  ok(`sidecar: ${binary}`)

  const dataDir = mkdtempSync(join(tmpdir(), 'gitnotea-vault-'))
  const vaultA = join(dataDir, 'vault') // 預設資料夾
  const vaultB = join(dataDir, 'chosen-vault')
  writeNote(vaultB, 'beta.md', '# Beta\n\nchosen vault note')
  writeNote(vaultB, 'sub/gamma.md', '# Gamma\n\nnested note')

  let sidecar = null
  try {
    // --- 1. 首次啟動：要求引導選資料夾 ---
    sidecar = await startSidecar(dataDir)
    const first = await request(sidecar.port, '/api/v1/auth/check')
    if (first.status !== 200) fail(`auth/check 回應 ${first.status}：${first.text}`)
    if (!first.json?.vaultSetupRequired) fail('首次啟動應回報 vaultSetupRequired=true')
    ok('首次啟動 auth/check → vaultSetupRequired=true')

    const info = await request(sidecar.port, '/api/v1/vault/path')
    if (info.status !== 200) fail(`GET /vault/path 回應 ${info.status}：${info.text}`)
    if (!info.json?.editable) fail('單機模式應允許更換資料夾（editable=true）')
    if (resolve(info.json.path).toLowerCase() !== resolve(vaultA).toLowerCase()) {
      fail(`預設資料夾應為 ${vaultA}，得到 ${info.json.path}`)
    }
    ok(`GET /vault/path → ${info.json.path}`)

    // --- 2. 切換資料夾並立即重建索引 ---
    const switched = await request(sidecar.port, '/api/v1/vault/path', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path: vaultB })
    })
    if (switched.status !== 200) fail(`POST /vault/path 回應 ${switched.status}：${switched.text}`)
    if (resolve(switched.json.path).toLowerCase() !== resolve(vaultB).toLowerCase()) {
      fail(`切換後路徑不符：${switched.json.path}`)
    }
    if (switched.json.persisted !== true) fail('切換結果應回報 persisted=true')
    ok(`POST /vault/path → ${switched.json.path}（persisted）`)

    const notes = await request(sidecar.port, '/api/v1/notes')
    if (notes.status !== 200) fail(`/notes 回應 ${notes.status}：${notes.text}`)
    const titles = (notes.json?.items ?? []).map((n) => n.title).sort()
    if (titles.join(',') !== 'Beta,Gamma') fail(`索引未指向新資料夾，得到 ${JSON.stringify(titles)}`)
    ok('切換後索引立即重建（Beta、Gamma）')

    const after = await request(sidecar.port, '/api/v1/auth/check')
    if (after.json?.vaultSetupRequired) fail('已選過資料夾後不應再要求引導')
    ok('切換後 auth/check → 不再要求引導')

    // --- 3. 重啟：沿用已儲存的資料夾 ---
    const exitInfo = await sidecar.stop()
    if (exitInfo.code !== 0) fail(`關閉 stdin 後結束碼 ${exitInfo.code}`)
    sidecar = await startSidecar(dataDir)
    const reopened = await request(sidecar.port, '/api/v1/vault/path')
    if (resolve(reopened.json.path).toLowerCase() !== resolve(vaultB).toLowerCase()) {
      fail(`重啟後未沿用已儲存的資料夾：${reopened.json.path}`)
    }
    ok('重啟後沿用已儲存的資料夾')

    // --- 4. 明確 --vault 應覆蓋設定 ---
    await sidecar.stop()
    const explicit = join(dataDir, 'explicit-vault')
    writeNote(explicit, 'delta.md', '# Delta\n\nexplicit flag wins')
    sidecar = await startSidecar(dataDir, ['--vault', explicit])
    const forced = await request(sidecar.port, '/api/v1/vault/path')
    if (resolve(forced.json.path).toLowerCase() !== resolve(explicit).toLowerCase()) {
      fail(`--vault 應優先，得到 ${forced.json.path}`)
    }
    ok('--vault 旗標優先於已儲存設定')

    // --- 5. 相對路徑／空白必須被拒絕 ---
    for (const bad of ['relative/path', '   ']) {
      const res = await request(sidecar.port, '/api/v1/vault/path', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: bad })
      })
      if (res.status !== 400) fail(`路徑 ${JSON.stringify(bad)} 應被拒絕，得到 ${res.status}`)
    }
    ok('非法路徑回 400')
  } finally {
    if (sidecar) await sidecar.stop()
    rmSync(dataDir, { recursive: true, force: true })
  }

  console.log('\n本機筆記庫資料夾切換驗證通過。')
}

main().catch((err) => fail(err instanceof Error ? err.stack ?? err.message : String(err)))
