/**
 * 把圖片複製到系統剪貼簿（真正的圖片本體，不只是 Markdown 文字）。
 *
 * 剪貼簿同時放三種格式，各取所需：
 * - image/png：貼到聊天軟體、Word、其他筆記 App 是圖片本身；
 *   貼回 GitNote 時走既有的「貼上檔案上傳」流程，附件會匯入目前筆記，
 *   跨筆記複製圖片不會再變破圖。
 * - text/plain：Markdown 圖片語法（相對路徑），貼到 Markdown 編輯器可用。
 * - text/html：<img> 標籤，貼到富文字編輯器可用。
 *
 * text/plain 與 text/html 只放相對路徑／外部網址，絕不放帶 token 的附件 API 網址。
 */

export interface CopiedImageRepresentations {
  markdown: string
  html: string
}

/** 組 text/plain（Markdown）與 text/html 兩種文字格式；safeSrc 必須是不含 token 的網址 */
export function buildCopiedImageRepresentations(
  safeSrc: string,
  alt: string
): CopiedImageRepresentations {
  const mdAlt = alt.replace(/([\[\]\\])/g, '\\$1')
  const mdSrc = /[\s()]/.test(safeSrc) ? `<${safeSrc}>` : safeSrc
  const htmlAlt = alt.replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
  const htmlSrc = safeSrc.replace(/&/g, '&amp;').replace(/"/g, '&quot;')
  return {
    markdown: `![${mdAlt}](${mdSrc})`,
    html: `<img src="${htmlSrc}" alt="${htmlAlt}">`
  }
}

/**
 * 將 src 指向的圖片以 PNG 寫入剪貼簿。
 * 非 PNG（jpg/webp/gif/svg…）先轉成 PNG，因為 ClipboardItem 的圖片格式
 * 各瀏覽器只普遍支援 image/png；gif 會只剩第一幀。
 * 失敗時 throw，呼叫端負責提示使用者。
 */
export async function copyImageToClipboard(
  src: string,
  representations?: CopiedImageRepresentations
): Promise<void> {
  if (!navigator.clipboard?.write || typeof ClipboardItem === 'undefined') {
    throw new Error('Clipboard image write is not supported in this browser')
  }
  const pngPromise = fetchAsPngBlob(src)
  const textData: Record<string, Blob> = representations
    ? {
        'text/plain': new Blob([representations.markdown], { type: 'text/plain' }),
        'text/html': new Blob([representations.html], { type: 'text/html' })
      }
    : {}
  // 依序嘗試，任一成功即可：
  // 1. Promise<Blob> 三格式：先把寫入掛上使用者手勢再抓圖，Safari 不會因手勢過期拒絕
  // 2. 解析好的 Blob 三格式：部分 WebView 不接受 Promise 值
  // 3. 只寫 image/png：部分環境不接受圖片與文字格式混在同一個 ClipboardItem
  // 第一個 attempt 必須在使用者手勢的同步呼叫鏈內啟動 write()：
  // Safari/WKWebView 在 await 之後呼叫會以 NotAllowedError 拒絕，
  // 所以所有格式都用 Promise 值，抓圖/轉檔/內嵌在背景完成。
  // HTML 格式把圖片內嵌成 data URI，貼到 Word 等富文字程式時文字與圖都在；
  // PNG 太大時跳過內嵌（base64 會再膨脹，行動端有記憶體風險），HTML 保留相對路徑。
  const htmlPromise: Promise<Blob> | undefined =
    representations && /<img[\s>]/i.test(representations.html)
      ? pngPromise
          .then(async (png) => {
            const html =
              png.size > 8_000_000
                ? representations.html
                : await embedImageInHtml(representations.html, png)
            return new Blob([html], { type: 'text/html' })
          })
          .catch(() => new Blob([representations.html], { type: 'text/html' }))
      : undefined
  const attempts: Array<() => Promise<void>> = [
    () =>
      navigator.clipboard.write([
        new ClipboardItem({
          'image/png': pngPromise,
          ...(representations
            ? {
                'text/plain': new Blob([representations.markdown], { type: 'text/plain' }),
                'text/html': htmlPromise ?? new Blob([representations.html], { type: 'text/html' })
              }
            : {})
        })
      ]),
    async () =>
      navigator.clipboard.write([
        new ClipboardItem({ 'image/png': await pngPromise, ...textData })
      ]),
    async () =>
      navigator.clipboard.write([new ClipboardItem({ 'image/png': await pngPromise })])
  ]
  let lastError: unknown
  for (const attempt of attempts) {
    try {
      await attempt()
      return
    } catch (err) {
      lastError = err
    }
  }
  throw lastError instanceof Error ? lastError : new Error('Clipboard image write failed')
}

/**
 * 多圖複製（例如 Ctrl+A 全選）：剪貼簿的 image/png 只能放一張（放第一張），
 * 但 text/html 把每一張圖都內嵌成 data URI，貼回 GitNote 時後續圖片會被
 * 本地化成附件，貼到 Word 等富文字程式也全部都在。
 * 內嵌總量超過門檻就放棄內嵌（HTML 保留相對路徑），避免剪貼簿與記憶體爆掉。
 */
export async function copyImagesToClipboard(
  srcs: string[],
  representations: CopiedImageRepresentations
): Promise<void> {
  if (srcs.length === 1) return copyImageToClipboard(srcs[0], representations)
  if (!navigator.clipboard?.write || typeof ClipboardItem === 'undefined') {
    throw new Error('Clipboard image write is not supported in this browser')
  }
  const firstPngPromise = fetchAsPngBlob(srcs[0])
  const htmlPromise: Promise<Blob> = (async () => {
    let total = 0
    let html = representations.html
    // 依序把 HTML 裡的 <img> 換成對應圖片的 data URI
    const parts = html.split(/(<img[^>]*\ssrc=)("[^"]*"|'[^']*')/i)
    // split 後每組 img 佔 3 段：前綴、src 值、其餘；逐組替換
    let imgIndex = 0
    for (let i = 1; i < parts.length && imgIndex < srcs.length; i += 3) {
      try {
        const png = imgIndex === 0 ? await firstPngPromise : await fetchAsPngBlob(srcs[imgIndex])
        total += png.size
        if (total > 16_000_000) return new Blob([representations.html], { type: 'text/html' })
        const dataUrl = await blobToDataUrl(png)
        parts[i + 1] = `"${dataUrl}"`
      } catch (err) {
        // 單張抓不到就保留原 src，不要拖垮整個剪貼簿寫入
        console.error('copyImages embed failed for one image', err)
      }
      imgIndex += 1
    }
    html = parts.join('')
    return new Blob([html], { type: 'text/html' })
  })().catch(() => new Blob([representations.html], { type: 'text/html' }))
  const attempts: Array<() => Promise<void>> = [
    () =>
      navigator.clipboard.write([
        new ClipboardItem({
          'image/png': firstPngPromise,
          'text/plain': new Blob([representations.markdown], { type: 'text/plain' }),
          'text/html': htmlPromise
        })
      ]),
    async () =>
      navigator.clipboard.write([
        new ClipboardItem({
          'image/png': await firstPngPromise,
          'text/plain': new Blob([representations.markdown], { type: 'text/plain' }),
          'text/html': await htmlPromise
        })
      ]),
    async () =>
      navigator.clipboard.write([new ClipboardItem({ 'image/png': await firstPngPromise })])
  ]
  let lastError: unknown
  for (const attempt of attempts) {
    try {
      await attempt()
      return
    } catch (err) {
      lastError = err
    }
  }
  throw lastError instanceof Error ? lastError : new Error('Clipboard image write failed')
}

async function blobToDataUrl(blob: Blob): Promise<string> {
  return new Promise<string>((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result))
    reader.onerror = () => reject(reader.error ?? new Error('FileReader failed'))
    reader.readAsDataURL(blob)
  })
}

async function embedImageInHtml(html: string, png: Blob): Promise<string> {
  const dataUrl = await blobToDataUrl(png)
  return html.replace(/(<img[^>]*\ssrc=)("[^"]*"|'[^']*')/i, `$1"${dataUrl}"`)
}

async function fetchAsPngBlob(src: string): Promise<Blob> {
  const errors: string[] = []
  // 先帶 cookie 抓（同源部署），失敗再不帶（附件網址本身有 token，
  // 跨源時少了 credentials 檢查，CORS 比較容易過）。
  // 外部熱連結圖不帶 cookie，避免把本站 cookie 送給第三方圖站
  const isExternal = (() => {
    try {
      const url = new URL(src, window.location.href)
      return url.origin !== window.location.origin && !src.includes('/assets?')
    } catch {
      return false
    }
  })()
  const credentialModes = isExternal ? (['omit'] as const) : (['include', 'omit'] as const)
  for (const credentials of credentialModes) {
    try {
      const response = await fetch(src, { credentials, cache: 'no-store' })
      if (!response.ok) throw new Error(`HTTP ${response.status}`)
      const blob = await response.blob()
      if (blob.type === 'image/png') return blob
      if (!blob.type.startsWith('image/')) {
        throw new Error(`Unexpected image response type: ${blob.type || '(empty)'}`)
      }
      return await convertToPngBlob(blob)
    } catch (err) {
      errors.push(err instanceof Error ? err.message : String(err))
    }
  }
  // 最後手段：畫面上的 <img> 已經載入成功，直接畫到 canvas。
  // 跨源且無 CORS 時 canvas 會被污染而丟 SecurityError，那就真的沒辦法了。
  try {
    return await domImageToPngBlob(src)
  } catch (err) {
    errors.push(err instanceof Error ? err.message : String(err))
  }
  throw new Error(`Failed to fetch image from ${sanitizeSrcForError(src)} (${errors.join('; ')})`)
}

/** 錯誤訊息只留 origin+path，query 裡的 token 不進提示與 log */
function sanitizeSrcForError(src: string): string {
  if (src.startsWith('data:')) return 'data:…'
  try {
    const url = new URL(src, window.location.href)
    return `${url.origin}${url.pathname}`
  } catch {
    return src.slice(0, 80)
  }
}

async function domImageToPngBlob(src: string): Promise<Blob> {
  const img = Array.from(document.querySelectorAll('img')).find(
    (el) => el.getAttribute('src') === src || el.currentSrc === src
  )
  if (!img || !img.complete || img.naturalWidth === 0) {
    throw new Error('Image element not loaded')
  }
  const canvas = document.createElement('canvas')
  canvas.width = img.naturalWidth
  canvas.height = img.naturalHeight
  const ctx = canvas.getContext('2d')
  if (!ctx) throw new Error('Canvas 2D context is not available')
  ctx.drawImage(img, 0, 0)
  return new Promise<Blob>((resolve, reject) => {
    canvas.toBlob(
      (png) => (png ? resolve(png) : reject(new Error('PNG conversion failed'))),
      'image/png'
    )
  })
}

async function convertToPngBlob(blob: Blob): Promise<Blob> {
  const bitmap = await loadBitmap(blob)
  try {
    const canvas = document.createElement('canvas')
    canvas.width = Math.max(1, bitmap.width)
    canvas.height = Math.max(1, bitmap.height)
    const ctx = canvas.getContext('2d')
    if (!ctx) throw new Error('Canvas 2D context is not available')
    ctx.drawImage(bitmap.source, 0, 0, canvas.width, canvas.height)
    return await new Promise<Blob>((resolve, reject) => {
      canvas.toBlob(
        (png) => (png ? resolve(png) : reject(new Error('PNG conversion failed'))),
        'image/png'
      )
    })
  } finally {
    bitmap.close?.()
  }
}

interface LoadedBitmap {
  source: CanvasImageSource
  width: number
  height: number
  close?: () => void
}

async function loadBitmap(blob: Blob): Promise<LoadedBitmap> {
  if (typeof createImageBitmap === 'function') {
    try {
      const bitmap = await createImageBitmap(blob)
      return { source: bitmap, width: bitmap.width, height: bitmap.height, close: () => bitmap.close() }
    } catch {
      // SVG 等格式 createImageBitmap 可能不支援，落到 <img> 路徑
    }
  }
  const url = URL.createObjectURL(blob)
  try {
    const img = new Image()
    await new Promise<void>((resolve, reject) => {
      img.onload = () => resolve()
      img.onerror = () => reject(new Error('Image decode failed'))
      img.src = url
    })
    return {
      source: img,
      width: img.naturalWidth || 1024,
      height: img.naturalHeight || 1024
    }
  } finally {
    URL.revokeObjectURL(url)
  }
}
