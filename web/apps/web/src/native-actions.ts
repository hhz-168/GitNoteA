/**
 * 桌面殼層的原生整合（只在 native 模式安裝）：
 * - 外部 http(s) 連結交給系統瀏覽器（WebView 內不導航、不開新視窗）；
 * - 附件「下載」改用原生另存新檔，直接寫入使用者選定的位置；
 * - `window.open` 也改走系統瀏覽器，避免 Tauri 開出不受控的新視窗。
 *
 * 全部以事件攔截實作，Vue 元件不需要知道目前跑在 web 還是桌面版。
 */
import { apiBaseUrl, isIosApp, isNative, nativeInvoke } from './platform'
import { locale, t, type MessageKey } from './i18n'
import { PDF_SHARE_DRIVER } from './pdf-share-driver'
import { watch } from 'vue'

const INSTALL_FLAG = '__WEBNOTE_NATIVE_ACTIONS__'

function isHttpUrl(url: string): boolean {
  return /^https?:\/\//i.test(url)
}

function isSidecarUrl(url: string): boolean {
  const base = apiBaseUrl()
  return Boolean(base) && url.startsWith(`${base}/`)
}

/** 從錨點或網址推導檔名（優先 `download` 屬性、其次 asset 的 `file` 參數）。 */
function guessFileName(anchor: HTMLAnchorElement, url: string): string {
  const explicit = anchor.getAttribute('download')
  if (explicit && explicit.trim()) return explicit.trim()
  try {
    const parsed = new URL(url)
    const file = parsed.searchParams.get('file')
    if (file) return file.split(/[\\/]/).pop() || 'download'
    const last = parsed.pathname.split('/').filter(Boolean).pop()
    if (last) return decodeURIComponent(last)
  } catch {
    // ignore malformed url
  }
  return 'download'
}

function isDownloadLink(anchor: HTMLAnchorElement, url: string): boolean {
  if (anchor.hasAttribute('download')) return true
  try {
    return new URL(url).searchParams.get('download') === '1'
  } catch {
    return false
  }
}

async function openExternal(url: string): Promise<void> {
  try {
    await nativeInvoke('open_external', { url })
  } catch (err) {
    showToast(t('action.openLinkFailed', { reason: errorMessage(err) }), true)
  }
}

async function saveFromUrl(url: string, suggestedName: string): Promise<void> {
  showToast(t('action.preparingDownload'))
  try {
    const resp = await fetch(url, { credentials: 'include' })
    if (!resp.ok) throw new Error(t('action.serverResponded', { status: resp.status }))
    const bytes = new Uint8Array(await resp.arrayBuffer())
    // iOS：以 `UIDocumentPickerViewController` 匯出到「檔案」App（Rust → ObjC++）。
    if (isIosApp()) {
      const savedPath = await nativeInvoke<string | null>('ios_save_file', {
        fileName: suggestedName,
        mimeType: mimeOf(suggestedName),
        dataBase64: toBase64(bytes)
      })
      if (savedPath) showToast(t('action.savedTo', { path: savedPath }))
      else showToast(t('action.downloadCancelled'))
      return
    }
    // 行動端寫「下載」要走 MediaStore：SAF 回的是 content:// URI，`save_file` 會把它
    // 當成檔案路徑而失敗（實測留下 0 位元組空檔）。
    const bridge = filesBridge()
    if (bridge?.save) {
      const saved = bridge.save(suggestedName, mimeOf(suggestedName), toBase64(bytes))
      const path = parseSavedPath(saved)
      if (path) showToast(t('action.savedTo', { path }))
      else showToast(t('action.downloadFailed', { reason: translateNativeCode(saved) }), true)
      return
    }
    const saved = await nativeInvoke<string | null>('save_file', {
      suggestedName,
      // Tauri IPC 以 JSON 傳輸，Vec<u8> 需要數字陣列。
      data: Array.from(bytes)
    })
    if (saved) showToast(t('action.savedTo', { path: saved }))
    else showToast(t('action.downloadCancelled'))
  } catch (err) {
    showToast(t('action.downloadFailed', { reason: errorMessage(err) }), true)
  }
}

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/** 行動端 Android 的 `MainActivity.FilesBridge`（以 `addJavascriptInterface` 注入）。 */
interface FilesBridge {
  open?: (fileName: string, mimeType: string, dataBase64: string) => string
  save?: (fileName: string, mimeType: string, dataBase64: string) => string
  printPdf?: (html: string, jobName: string) => string
  sharePdf?: (html: string, jobName: string) => string
  /** 多帶分頁 driver 的版本（見 `pdf-share-driver.ts`）。舊版 APK 沒有這個方法。 */
  sharePdfWithDriver?: (html: string, jobName: string, driver: string) => string
  /** 把 App 語系同步給原生（chooser／Toast 跟前端同一套）。 */
  setUiLocale?: (tag: string) => void
}

/** 原生回傳的穩定錯誤碼 → i18n；舊 APK 若仍回中文原文則原樣顯示。 */
const NATIVE_ERROR_KEYS: Record<string, MessageKey> = {
  no_app: 'action.noAppForFile',
  open_failed: 'action.openAttachmentFailed',
  create_failed: 'action.downloadCreateFailed',
  write_failed: 'action.downloadWriteFailed',
  download_failed: 'action.downloadFailedGeneric',
  print_failed: 'action.printFailed',
  share_failed: 'action.sharePdfFailed',
  pdf_failed: 'action.pdfGenerateFailed',
  share_panel: 'action.sharePanelFailed',
  driver_timeout: 'action.pdfDriverTimeout',
  timeout: 'action.pdfShareTimeout'
}

function translateNativeCode(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return t('common.unknownError')
  const code = trimmed.startsWith('error:') ? trimmed.slice(6) : trimmed
  const key = NATIVE_ERROR_KEYS[code]
  return key ? t(key) : trimmed
}

/** 成功路徑：`ok:Downloads/name`、絕對路徑、或舊版 `下載/name`。 */
function parseSavedPath(saved: string): string | null {
  if (saved.startsWith('ok:')) {
    const path = saved.slice(3)
    if (path.startsWith('Downloads/')) {
      return `${t('action.downloadsFolder')}/${path.slice('Downloads/'.length)}`
    }
    return path
  }
  // 舊 APK：MediaStore 成功回「下載/…」；App 目錄則是絕對路徑。
  if (saved.startsWith('/') || saved.startsWith('下載/')) return saved
  return null
}

function syncNativeUiLocale(tag: string): void {
  try {
    filesBridge()?.setUiLocale?.(tag)
  } catch {
    // 舊 APK 沒有此方法
  }
}

function filesBridge(): FilesBridge | undefined {
  if (typeof window === 'undefined') return undefined
  return (window as unknown as { GitNoteAFiles?: FilesBridge }).GitNoteAFiles
}

const MIME_BY_EXT: Record<string, string> = {
  pdf: 'application/pdf',
  // Office（含 LibreOffice 常見格式）
  doc: 'application/msword',
  docx: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
  xls: 'application/vnd.ms-excel',
  xlsx: 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
  ppt: 'application/vnd.ms-powerpoint',
  pptx: 'application/vnd.openxmlformats-officedocument.presentationml.presentation',
  odt: 'application/vnd.oasis.opendocument.text',
  ods: 'application/vnd.oasis.opendocument.spreadsheet',
  odp: 'application/vnd.oasis.opendocument.presentation',
  csv: 'text/csv',
  rtf: 'application/rtf',
  // 圖片
  png: 'image/png',
  jpg: 'image/jpeg',
  jpeg: 'image/jpeg',
  gif: 'image/gif',
  webp: 'image/webp',
  svg: 'image/svg+xml',
  bmp: 'image/bmp',
  // 其他常見附件
  txt: 'text/plain',
  md: 'text/plain',
  json: 'application/json',
  xml: 'application/xml',
  zip: 'application/zip',
  '7z': 'application/x-7z-compressed',
  rar: 'application/vnd.rar',
  mp3: 'audio/mpeg',
  wav: 'audio/wav',
  m4a: 'audio/mp4',
  mp4: 'video/mp4',
  mov: 'video/quicktime'
}

function mimeOf(fileName: string): string {
  const ext = fileName.split('.').pop()?.toLowerCase() ?? ''
  return MIME_BY_EXT[ext] ?? 'application/octet-stream'
}

/** 把位元組轉成 base64（分段處理，避免 `String.fromCharCode` 一次吃爆參數上限）。 */
function toBase64(bytes: Uint8Array): string {
  const CHUNK = 0x8000
  let binary = ''
  for (let i = 0; i < bytes.length; i += CHUNK) {
    binary += String.fromCharCode(...bytes.subarray(i, i + CHUNK))
  }
  return btoa(binary)
}

/**
 * 行動端：把筆記內的附件交給系統已安裝的 App 開啟。
 *
 * 桌面版的「用本機程式開啟」在行動端不存在（後端只能 exec `xdg-open`），ONLYOFFICE
 * 也不一定啟用；唯一可行的是把檔案以 `content://` 交給 Android 的 Intent chooser，
 * 由 WPS／Office／PDF 閱讀器接手。
 *
 * 位元組由這裡抓好再交給原生層寫入 cache：筆記庫在 App 私有的 Git 副本目錄裡，
 * 前端只有相對路徑，硬猜絕對路徑會隨著 vault 結構改變而壞掉。
 *
 * WSA 上沒有任何 Android 版 Office 時，原生層會退而把檔案轉交給 Windows
 * （`via: 'windows'`，檔案會落在 Windows 的下載資料夾）；這種情況算成功，
 * 不再退回下載，以免同一個檔案在手機與電腦各存一份。
 */
export type OpenAttachmentResult =
  | { ok: true; via: 'app' | 'windows' }
  | { ok: false; reason: string }

export async function openAttachmentInSystemApp(
  url: string,
  fileName: string
): Promise<OpenAttachmentResult> {
  if (typeof window === 'undefined') return { ok: false, reason: t('action.noNativeShell') }
  if (isIosApp()) {
    try {
      showToast(t('action.preparingFile'))
      const resp = await fetch(url, { credentials: 'include' })
      if (!resp.ok) return { ok: false, reason: t('action.fetchFileFailed', { status: resp.status }) }
      const bytes = new Uint8Array(await resp.arrayBuffer())
      await nativeInvoke('ios_open_attachment', {
        fileName,
        mimeType: mimeOf(fileName),
        dataBase64: toBase64(bytes)
      })
      return { ok: true, via: 'app' }
    } catch (err) {
      return { ok: false, reason: translateNativeCode(errorMessage(err)) }
    }
  }
  const bridge = filesBridge()
  if (typeof bridge?.open !== 'function') {
    return { ok: false, reason: t('action.openInOtherAppUnsupported') }
  }
  try {
    showToast(t('action.preparingFile'))
    const resp = await fetch(url, { credentials: 'include' })
    if (!resp.ok) return { ok: false, reason: t('action.fetchFileFailed', { status: resp.status }) }
    const bytes = new Uint8Array(await resp.arrayBuffer())
    const result = String(bridge.open(fileName, mimeOf(fileName), toBase64(bytes)))
    // 原生層的約定：空字串＝已交給 Android App；`windows`＝只有 WSA 的 Windows 轉交；
    // `error:…`＝穩定錯誤碼（舊 APK 可能仍回中文原文）。
    if (!result) return { ok: true, via: 'app' }
    if (result === 'windows') return { ok: true, via: 'windows' }
    return { ok: false, reason: translateNativeCode(result) }
  } catch (err) {
    return { ok: false, reason: errorMessage(err) }
  }
}

/** 下載附件到使用者選定的位置（行動端是系統的另存對話框）。 */
export function downloadAttachment(url: string, suggestedName: string): void {
  void saveFromUrl(url, suggestedName)
}

/**
 * 行動端：把列印用 HTML 交給系統的列印面板，由使用者選「另存為 PDF」。
 *
 * 桌面版走「交給瀏覽器列印」（`open_print_page`）；行動端沒有可用的瀏覽器行程，
 * 原生的 `opener.open_path` 在 Android 上會直接反序列化失敗（實測），所以改接
 * `PrintManager`。兩者都是「平台列印管線排版」，輸出是向量的。
 *
 * iOS 目前還沒有對應的 Swift 實作（`gen/apple` 尚未產生），會回不支援。
 */
export type PrintPdfResult = { ok: true } | { ok: false; reason: string }

export async function printNoteHtml(html: string, jobName: string): Promise<PrintPdfResult> {
  if (typeof window === 'undefined') return { ok: false, reason: t('action.noNativeShell') }
  if (isIosApp()) {
    try {
      await nativeInvoke('ios_print_pdf', { html, jobName })
      return { ok: true }
    } catch (err) {
      return { ok: false, reason: translateNativeCode(errorMessage(err)) }
    }
  }
  const bridge = filesBridge()
  if (typeof bridge?.printPdf !== 'function') {
    return { ok: false, reason: t('action.printUnsupported') }
  }
  try {
    const result = String(bridge.printPdf(html, jobName) ?? '')
    return result ? { ok: false, reason: translateNativeCode(result) } : { ok: true }
  } catch (err) {
    return { ok: false, reason: errorMessage(err) }
  }
}

/**
 * 行動端「分享」：把筆記產成 PDF 交給系統分享面板（`ACTION_SEND`）。
 *
 * 與桌面版對齊：桌面分享＝匯出 PDF（交瀏覽器列印），行動端分享＝產生 PDF 再分享，
 * 收件者拿到的是真正的 PDF 檔，不是連結也不是截圖。
 *
 * 注意：輸出是**點陣** PDF（文字不可選取）——Android 的列印回呼建構子是
 * package-private，App 內無法靜默走向量列印管線。要可選字的向量 PDF 得走
 * `printNoteHtml()`（系統列印 → 另存為 PDF）。
 *
 * `fallbackPrint` 為 true 表示這台裝置沒有任何 App 能接收 PDF 分享（例如 WSA 只有
 * Windows 轉交器被排除、或精簡的 Android 映像），呼叫端應退回 `printNoteHtml()`。
 */
export type SharePdfResult =
  | { ok: true; pending?: boolean }
  | { ok: false; reason: string; fallbackPrint?: boolean }

declare global {
  interface Window {
    /** 原生產生 PDF 並打開分享面板後回呼：'ok' 或 'error:…' */
    __WEBNOTE_PDF_SHARE_DONE__?: (status: string) => void
  }
}

/** 等待原生回報分享面板已開啟（或失敗）；逾時當失敗。 */
export function waitForPdfShareDone(timeoutMs = 90_000): Promise<{ ok: boolean; reason?: string }> {
  return new Promise((resolve) => {
    let settled = false
    const finish = (result: { ok: boolean; reason?: string }) => {
      if (settled) return
      settled = true
      window.clearTimeout(timer)
      if (window.__WEBNOTE_PDF_SHARE_DONE__ === onDone) {
        delete window.__WEBNOTE_PDF_SHARE_DONE__
      }
      resolve(result)
    }
    const onDone = (status: string) => {
      if (status === 'ok' || status.startsWith('ok:')) finish({ ok: true })
      else finish({ ok: false, reason: translateNativeCode(status) })
    }
    window.__WEBNOTE_PDF_SHARE_DONE__ = onDone
    const timer = window.setTimeout(() => {
      finish({ ok: false, reason: translateNativeCode('timeout') })
    }, timeoutMs)
  })
}

export function canSharePdfOnDevice(): boolean {
  if (isIosApp()) return true
  const bridge = filesBridge()
  return (
    typeof bridge?.sharePdfWithDriver === 'function' ||
    typeof bridge?.sharePdf === 'function' ||
    typeof bridge?.printPdf === 'function'
  )
}

export async function shareNotePdf(html: string, jobName: string): Promise<SharePdfResult> {
  if (typeof window === 'undefined') return { ok: false, reason: t('action.noNativeShell') }
  if (isIosApp()) {
    try {
      // iOS：Rust → ObjC++ 以 WKWebView 排版成向量 PDF，再開 UIActivityViewController。
      // 等到分享面板成功呈現才回傳（iOS 沒有 Android 的同步 JS 橋）。
      await nativeInvoke('ios_share_pdf', { html, jobName })
      return { ok: true, pending: false }
    } catch (err) {
      return {
        ok: false,
        reason: translateNativeCode(errorMessage(err)),
        fallbackPrint: true
      }
    }
  }
  const bridge = filesBridge()
  // 注意：Android 的 `@JavascriptInterface` 是「依方法名＋參數個數」派發的，多傳一個
  // 參數會直接得到 `Method not found`（實測），所以能力偵測不能用「多傳參數、舊版忽略」，
  // 只能看方法在不在。
  const share = bridge?.sharePdfWithDriver
    ? () => bridge.sharePdfWithDriver!(html, jobName, PDF_SHARE_DRIVER)
    : bridge?.sharePdf
      ? () => bridge.sharePdf!(html, jobName)
      : undefined
  if (!share) {
    // iOS 尚未提供 Swift 實作（`gen/apple` 還沒產生）：改退回列印，至少能存成 PDF。
    return {
      ok: false,
      reason: t('action.sharePdfUnsupported'),
      fallbackPrint: typeof bridge?.printPdf === 'function'
    }
  }
  try {
    const result = String(share() ?? '')
    // 空字串＝已開始非同步產生；真正成功要等 __WEBNOTE_PDF_SHARE_DONE__('ok')
    if (!result) return { ok: true, pending: true }
    if (result === 'no_target') {
      return { ok: false, reason: t('action.noPdfReceiver'), fallbackPrint: true }
    }
    return { ok: false, reason: translateNativeCode(result) }
  } catch (err) {
    return { ok: false, reason: errorMessage(err) }
  }
}

let toastTimer: number | null = null

/** 極簡提示（不引入額外 UI 依賴）；同一時間只保留一則。 */
function showToast(message: string, isError = false): void {
  if (typeof document === 'undefined') return
  let box = document.getElementById('__wn_native_toast')
  if (!box) {
    box = document.createElement('div')
    box.id = '__wn_native_toast'
    box.style.cssText =
      'position:fixed;left:50%;bottom:28px;transform:translateX(-50%);z-index:2147483646;' +
      'max-width:min(90vw,720px);padding:10px 16px;border-radius:10px;font-size:13px;' +
      'box-shadow:0 8px 28px rgba(15,23,42,.18);word-break:break-all;' +
      // 隱藏後仍在 DOM；沒有 pointer-events:none 會留下一塊透明區域吃掉底部觸控。
      'pointer-events:none;' +
      'font-family:system-ui,-apple-system,"Segoe UI",sans-serif;transition:opacity .2s'
    document.body.appendChild(box)
  }
  box.textContent = message
  box.style.opacity = '1'
  box.style.pointerEvents = 'none'
  box.style.background = isError ? '#fee2e2' : '#f1f5f9'
  box.style.color = isError ? '#b91c1c' : '#0f172a'
  if (toastTimer !== null) window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    if (box) box.style.opacity = '0'
    toastTimer = null
  }, isError ? 6000 : 3200)
}

function handleClick(event: MouseEvent): void {
  const target = event.target
  if (!(target instanceof Element)) return
  const anchor = target.closest('a[href]')
  if (!(anchor instanceof HTMLAnchorElement)) return
  const href = anchor.href
  if (!href || !isHttpUrl(href)) return

  // sidecar 資源（附件預覽／下載）：下載走原生儲存；其餘由頁面自己預覽。
  //
  // 絕對不能交給系統瀏覽器：sidecar 只聽 127.0.0.1（外部瀏覽器拿不到登入 cookie），
  // 而且殼層的 `open_external` 刻意封鎖 loopback 網址，結果只會是一則誤導性的錯誤提示，
  // 即使 App 內的預覽其實已經開好了。
  if (isSidecarUrl(href)) {
    event.preventDefault()
    if (isDownloadLink(anchor, href)) {
      void saveFromUrl(href, guessFileName(anchor, href))
    }
    return
  }

  // App 自己的頁面（dev server、tauri://）維持一般行為。
  const base = apiBaseUrl()
  if (base && href.startsWith(base)) return
  // 同源連結（例如 tauri.localhost 上的 RouterLink）交給 vue-router；
  // 若在此 preventDefault，RouterLink 看到 defaultPrevented 會直接放棄導航。
  if (new URL(href).origin === window.location.origin) return

  event.preventDefault()
  void openExternal(href)
}

/** 安裝一次即可；重複呼叫（例如 HMR）不會疊加監聽器。 */
export function installNativeActions(): void {
  if (typeof window === 'undefined' || !isNative()) return
  const flag = window as unknown as Record<string, unknown>
  if (flag[INSTALL_FLAG]) return
  flag[INSTALL_FLAG] = true

  document.addEventListener('click', handleClick, true)
  syncNativeUiLocale(locale.value)
  watch(locale, (tag) => syncNativeUiLocale(tag), { flush: 'sync' })

  const originalOpen = window.open?.bind(window)
  window.open = ((url?: string | URL, target?: string, features?: string) => {
    const href = typeof url === 'string' ? url : url?.toString() ?? ''
    if (href && isHttpUrl(href)) {
      void openExternal(href)
      return null
    }
    return originalOpen ? originalOpen(url as never, target, features) : null
  }) as typeof window.open
}
