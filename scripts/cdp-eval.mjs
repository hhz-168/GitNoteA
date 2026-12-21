// 以 WebView2 遠端除錯協定（CDP）在桌面版頁面內求值，供自動化驗證使用。
//
// 前置：以 `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS=--remote-debugging-port=9222` 啟動桌面版。
// 行動端（WSA）同樣可用：先 `adb forward tcp:<port> localabstract:webview_devtools_remote_<pid>`，
// 再設 `WEBVIEW2_CDP_PORT=5114`（或 `CDP_PORT`）。
// 用法：node scripts/cdp-eval.mjs "<JavaScript 運算式>"
//       node scripts/cdp-eval.mjs --file probe.js
import { readFileSync } from 'node:fs'

const port = process.env.WEBVIEW2_CDP_PORT ?? process.env.CDP_PORT ?? '9222'
const argv = process.argv.slice(2)
// --file <path>：從檔案讀運算式。PowerShell 傳含引號／換行的大段 JS 很容易被拆爛。
const fileArg = argv.indexOf('--file')
const expression =
  fileArg >= 0 && argv[fileArg + 1] ? readFileSync(argv[fileArg + 1], 'utf8') : argv.join(' ')

if (!expression) {
  console.error('用法：node scripts/cdp-eval.mjs "<JavaScript 運算式>"')
  process.exit(2)
}

const pages = await fetch(`http://127.0.0.1:${port}/json/list`).then((r) => r.json())
/** 排除 PDF 匯出用的離屏 WebView（baseURL 是 package://print/），否則會對錯頁面求值 */
const isPrint = (p) => typeof p.url === 'string' && /print/.test(p.url)
const candidates = pages.filter((p) => p.type === 'page' && p.webSocketDebuggerUrl && !isPrint(p))
const page =
  candidates.find((p) => typeof p.url === 'string' && p.url.includes('localhost:5173')) ??
  candidates[0] ??
  pages.find((p) => p.webSocketDebuggerUrl)
if (!page?.webSocketDebuggerUrl) {
  console.error('找不到可除錯的頁面，請確認桌面版已啟動且開啟遠端除錯埠')
  process.exit(1)
}

const ws = new WebSocket(page.webSocketDebuggerUrl)
await new Promise((resolve, reject) => {
  ws.onopen = resolve
  ws.onerror = (err) => reject(new Error(`WebSocket 連線失敗：${err?.message ?? err}`))
})

let seq = 0
const pending = new Map()
ws.onmessage = (event) => {
  let msg
  try {
    msg = JSON.parse(event.data)
  } catch {
    return
  }
  if (msg.id && pending.has(msg.id)) {
    const { resolve, reject } = pending.get(msg.id)
    pending.delete(msg.id)
    if (msg.error) reject(new Error(JSON.stringify(msg.error)))
    else resolve(msg.result)
  }
}

function send(method, params = {}) {
  const id = ++seq
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject })
    ws.send(JSON.stringify({ id, method, params }))
  })
}

try {
  await send('Runtime.enable')
  const result = await send('Runtime.evaluate', {
    expression,
    returnByValue: true,
    awaitPromise: false,
    userGesture: true
  })
  if (result.exceptionDetails) {
    console.error(`頁面拋出例外：${result.exceptionDetails.text}`)
    if (result.exceptionDetails.exception?.description) {
      console.error(result.exceptionDetails.exception.description)
    }
    process.exit(1)
  }
  const value = result.result?.value
  console.log(typeof value === 'string' ? value : JSON.stringify(value))
} finally {
  ws.close()
}
