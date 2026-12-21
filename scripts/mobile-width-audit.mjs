#!/usr/bin/env node
/**
 * 行動端寬度溢出巡檢（透過 WebView 的 CDP）。
 *
 * 為什麼需要：頂列用 `shrink-0` 的群組在 360dp 會被擠出畫面，而 `overflow-x: hidden`
 * 讓它「看起來很正常」——只是完全點不到。這種問題用眼睛很難抓，改成量測。
 *
 * 用法：
 *   node scripts/mobile-width-audit.mjs --port 5114
 *   node scripts/mobile-width-audit.mjs --port 5114 --json
 *   node scripts/mobile-width-audit.mjs --expect 360      # 印出假設的視窗寬度，方便比對
 *   node scripts/mobile-width-audit.mjs --shot a.png      # 順便截一張（只含 WebView 可視區）
 *   node scripts/mobile-width-audit.mjs --shot-dir shots  # 依寬度存成 411px.png
 *
 * 通常由 scripts/mobile-width-audit.ps1 呼叫（它負責改 WSA 視窗尺寸與 adb forward）。
 * 有溢出時 exit code = 1。
 */

import { mkdirSync, writeFileSync } from 'node:fs'
import { dirname } from 'node:path'

const args = process.argv.slice(2)
function arg(name, fallback) {
  const i = args.indexOf(`--${name}`)
  return i >= 0 && args[i + 1] ? args[i + 1] : fallback
}
const has = (name) => args.includes(`--${name}`)

const port = Number(arg('port', process.env.CDP_PORT || 5114))
const expect = arg('expect', '')
const asJson = has('json')
const shotFile = arg('shot', '')
const shotDir = arg('shot-dir', '')

const AUDIT_JS = `(() => {
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  const vwTolerance = 1;

  /** 祖先若有橫向捲動容器，表示「刻意的橫向滑動」，不算溢出（只有候選才會呼叫，很便宜） */
  function insideHScroller(el) {
    let p = el.parentElement;
    while (p && p !== document.documentElement) {
      const st = getComputedStyle(p);
      if ((st.overflowX === 'auto' || st.overflowX === 'scroll') && p.scrollWidth > p.clientWidth + 1) return true;
      p = p.parentElement;
    }
    return false;
  }

  function pathOf(el) {
    const bits = [];
    let p = el;
    for (let i = 0; i < 3 && p && p !== document.body; i++) {
      const cls = (p.className || '').toString().trim().split(/\\s+/).slice(0, 3).join('.');
      bits.unshift(p.tagName.toLowerCase() + (cls ? '.' + cls : ''));
      p = p.parentElement;
    }
    return bits.join(' > ');
  }

  // 先用 rect 粗篩（數千個節點也只做一次 layout 計算），再看樣式，避免整頁 getComputedStyle
  const cands = [];
  for (const el of document.querySelectorAll('body *')) {
    const r = el.getBoundingClientRect();
    if (r.width <= 0 || r.height <= 0) continue;
    if (r.right - vw <= vwTolerance) continue;
    cands.push({ el, r });
  }

  const offenders = [];
  for (const { el, r } of cands) {
    const st = getComputedStyle(el);
    if (st.visibility === 'hidden' || st.display === 'none' || Number(st.opacity) === 0) continue;
    if (insideHScroller(el)) continue;
    offenders.push({
      over: Math.round(r.right - vw),
      left: Math.round(r.left),
      width: Math.round(r.width),
      tag: el.tagName.toLowerCase(),
      sel: pathOf(el),
      text: (el.textContent || '').trim().replace(/\\s+/g, ' ').slice(0, 24)
    });
  }

  offenders.sort((a, b) => b.over - a.over || a.left - b.left);

  return {
    href: location.href,
    viewport: { w: vw, h: vh, dpr: window.devicePixelRatio },
    docOverflowX: document.documentElement.scrollWidth - document.documentElement.clientWidth,
    offenders: offenders.slice(0, 20),
    offenderCount: offenders.length
  };
})()`

async function listPages() {
  const res = await fetch(`http://127.0.0.1:${port}/json/list`)
  if (!res.ok) throw new Error(`CDP /json/list 失敗：HTTP ${res.status}`)
  return res.json()
}

/** 選「主 App 頁面」：排除 PDF 分享用的離屏 WebView（baseURL 是 package://print/） */
function pickAppPage(pages) {
  const candidates = pages.filter((p) => p.type === 'page' && p.webSocketDebuggerUrl)
  const app = candidates.find((p) => /tauri\.localhost|localhost|127\.0\.0\.1|^file:|^https?:\/\/[^/]*$/.test(p.url) && !/print/.test(p.url))
  return app || candidates.find((p) => !/print/.test(p.url)) || candidates[0]
}

function evaluateViaWs(wsUrl, expression) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(wsUrl)
    const timer = setTimeout(() => {
      try { ws.close() } catch { /* noop */ }
      reject(new Error('CDP evaluate 逾時（20s；頁面可能正在重繪或卡住）'))
    }, 20000)

    ws.addEventListener('open', () => {
      ws.send(
        JSON.stringify({
          id: 1,
          method: 'Runtime.evaluate',
          params: { expression, returnByValue: true, awaitPromise: true }
        })
      )
    })
    ws.addEventListener('message', (ev) => {
      let msg
      try { msg = JSON.parse(ev.data) } catch { return }
      if (msg.id !== 1) return
      clearTimeout(timer)
      try { ws.close() } catch { /* noop */ }
      if (msg.error) return reject(new Error(msg.error.message || 'CDP 錯誤'))
      const r = msg.result
      if (r?.exceptionDetails) {
        return reject(new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text || '頁面執行錯誤'))
      }
      resolve(r?.result?.value)
    })
    ws.addEventListener('error', () => {
      clearTimeout(timer)
      reject(new Error('CDP WebSocket 連線失敗（adb forward 還在嗎？）'))
    })
  })
}

/**
 * 用 CDP 截圖，而不是 `adb exec-out screencap`／桌面 CopyFromScreen：
 *   - screencap 給的是整個 1920×1080 虛擬螢幕，App 只佔其中一小塊；
 *   - 桌面截圖在有遮蔽／遠端連線時會拿到黑畫面。
 * Page.captureScreenshot 只回傳這個 WebView 的可視區域，尺寸就等於視窗寬×高。
 */
function captureViaWs(wsUrl, file) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(wsUrl)
    let enabled = false
    const timer = setTimeout(() => {
      try { ws.close() } catch { /* noop */ }
      reject(new Error('CDP 截圖逾時（20s）'))
    }, 20000)
    const done = (fn, val) => {
      clearTimeout(timer)
      fn(val)
    }
    ws.addEventListener('open', () => ws.send(JSON.stringify({ id: 1, method: 'Page.enable' })))
    ws.addEventListener('message', (ev) => {
      let msg
      try { msg = JSON.parse(ev.data) } catch { return }
      if (msg.id === 1 && !enabled) {
        enabled = true
        return ws.send(JSON.stringify({ id: 2, method: 'Page.captureScreenshot', params: { format: 'png', fromSurface: true } }))
      }
      if (msg.id !== 2) return
      if (msg.error) return done(reject, new Error(msg.error.message || 'CDP 截圖失敗'))
      const b64 = msg.result?.data
      if (!b64) return done(reject, new Error('CDP 回傳空的截圖'))
      try {
        mkdirSync(dirname(file), { recursive: true })
        writeFileSync(file, Buffer.from(b64, 'base64'))
      } catch (err) {
        return done(reject, err)
      }
      done(resolve, file)
    })
    ws.addEventListener('error', () => done(reject, new Error('CDP WebSocket 連線失敗（adb forward 還在嗎？）')))
  })
}

(async () => {
  let pages
  try {
    pages = await listPages()
  } catch (err) {
    console.error(`✗ 連不到 CDP（127.0.0.1:${port}）：${err.message}`)
    console.error('  先確認：App 在跑、adb forward tcp:' + port + ' localabstract:webview_devtools_remote_<pid>')
    process.exit(2)
  }

  const page = pickAppPage(pages)
  if (!page) {
    console.error('✗ 找不到可檢查的 WebView 頁面')
    process.exit(2)
  }

  const report = await evaluateViaWs(page.webSocketDebuggerUrl, AUDIT_JS)
  const vw = report.viewport.w

  // 截圖（可選）：--shot <file> 存到指定路徑；--shot-dir <dir> 依寬度命名 411px.png
  const shotPath = shotFile || (shotDir ? `${shotDir}/${vw}px.png` : '')
  if (shotPath) {
    try {
      await captureViaWs(page.webSocketDebuggerUrl, shotPath)
      if (!asJson) console.log(`  📷 ${shotPath}`)
    } catch (err) {
      console.error(`  ✗ 截圖失敗：${err.message}`)
    }
  }

  if (asJson) {
    console.log(JSON.stringify(report, null, 2))
  } else {
    const expectNote = expect ? `（預期 ${expect}）` : ''
    console.log(`\n=== 視窗 ${vw}×${report.viewport.h} @${report.viewport.dpr}x ${expectNote}  ${page.url}`)
    if (report.docOverflowX > 0) {
      console.log(`  ⚠ 整頁橫向可捲動 ${report.docOverflowX}px`)
    }
    if (report.offenderCount === 0) {
      console.log('  ✓ 沒有元素超出畫面')
    } else {
      console.log(`  ✗ ${report.offenderCount} 個元素超出畫面（顯示前 ${report.offenders.length} 筆）`)
      for (const o of report.offenders) {
        console.log(
          `    +${String(o.over).padStart(4)}px  ${o.tag.padEnd(6)} w=${String(o.width).padStart(4)}  ${o.text.padEnd(24)}  ${o.sel}`
        )
      }
    }
  }

  process.exit(report.offenderCount > 0 || report.docOverflowX > 0 ? 1 : 0)
})()