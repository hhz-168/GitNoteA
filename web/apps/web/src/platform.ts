/**
 * 平台與 API 位址解析。
 *
 * 兩種執行模式：
 * - web（Docker／NAS／Vite dev）：前端與後端同源，API base 為空字串，路徑維持相對形式。
 * - native（Tauri 桌面版）：前端由 WebView 以 `tauri://localhost` 載入，後端 sidecar
 *   監聽 `http://127.0.0.1:<OS 配發埠>`，位址由宿主注入 `window.__WEBNOTE_API_BASE__`。
 *
 * 因為 sidecar 的埠號每次啟動都不同，所有 API／資源網址都必須經過 `apiUrl()`，
 * 不可在程式碼各處硬編碼 `/api/v1`。
 *
 * 這個模組被 `node --test` 直接載入（`platform.test.ts`），所以要 import
 * 套件名 `@webnote/i18n` 而不是 app 的 `@/i18n` 別名或目錄路徑——
 * Node 的 ESM 解析不支援目錄 import，也不認得 Vite alias。
 */
import { t } from '@webnote/i18n'

declare global {
  interface Window {
    /** 宿主注入：例如 "http://127.0.0.1:63540"（native 模式必填） */
    __WEBNOTE_API_BASE__?: string
    /** 宿主注入：true 表示跑在桌面／行動殼層中 */
    __WEBNOTE_NATIVE__?: boolean
    /** 宿主注入：true 表示跑在行動殼層（iOS／Android）中 */
    __WEBNOTE_MOBILE__?: boolean
    /** 宿主注入：true 表示跑在 iOS 殼層中 */
    __WEBNOTE_IOS__?: boolean
    /** 宿主注入：sidecar 啟動失敗的原因（桌面版會直接顯示錯誤頁） */
    __WEBNOTE_BOOT_ERROR__?: string
    /** 宿主注入：sidecar 日誌檔路徑（錯誤頁顯示，方便使用者回報） */
    __WEBNOTE_SIDECAR_LOG__?: string
    /** 宿主注入：重新啟動 sidecar（失敗時會 reject） */
    __WEBNOTE_RESTART_SIDECAR__?: () => Promise<unknown>
    /** 宿主注入：呼叫 Tauri command（native 模式才有） */
    __WEBNOTE_INVOKE__?: (cmd: string, args?: Record<string, unknown>) => Promise<unknown>
    __TAURI__?: unknown
    __TAURI_INTERNALS__?: unknown
  }
}

/** 尾端斜線一律去除，避免組出 `//api/v1`。 */
function normalizeBase(raw: string | undefined | null): string {
  return (raw ?? '').trim().replace(/\/+$/, '')
}

/**
 * 目前生效的 API base（不含 `/api/v1`）。
 *
 * 優先序：宿主注入 → 開發用 `VITE_API_BASE` → 空字串（同源）。
 * 這是同步函式，供需要在當下組字串（例如 `<img src>`）的地方使用；
 * 啟動階段請改用 `ensureApiReady()` 等待位址就緒。
 */
export function apiBaseUrl(): string {
  if (typeof window === 'undefined') return ''
  const injected = normalizeBase(window.__WEBNOTE_API_BASE__)
  if (injected) return injected
  const fromEnv = normalizeBase(import.meta.env?.VITE_API_BASE)
  if (fromEnv) return fromEnv
  return ''
}

/** 是否跑在原生殼層（埠號必為動態注入）。 */
export function isNative(): boolean {
  if (typeof window === 'undefined') return false
  if (window.__WEBNOTE_NATIVE__ === true) return true
  return Boolean(window.__TAURI_INTERNALS__ ?? window.__TAURI__)
}

/**
 * 是否跑在行動端殼層（Android／iOS）。
 *
 * 行動端也是 native（`isNative()` 為 true），但桌面專屬能力——用本機已安裝的程式
 * 開啟附件、另存新檔對話框、在檔案總管開啟資料夾——在 Android／iOS 都沒有對應實作。
 * 少了這個旗標，行動端會誤走桌面流程（例如要求後端 `xdg-open` 而拿到 500）。
 *
 * 優先用殼層注入的 `__WEBNOTE_MOBILE__`；尚未注入時（舊版殼層）退回 UA 判斷。
 */
export function isMobileApp(): boolean {
  if (typeof window === 'undefined') return false
  if (window.__WEBNOTE_MOBILE__ === true) return true
  return /Android|iPhone|iPad|iPod/i.test(window.navigator?.userAgent ?? '')
}

/**
 * 是否跑在 iOS 殼層（Tauri iOS）。
 *
 * iOS 的原生能力（附件開啟、下載、列印、分享 PDF）走 Rust command → Objective-C++，
 * 不是 Android 的同步 `GitNoteAFiles` JS 介面，因此需要單獨判斷。
 */
export function isIosApp(): boolean {
  if (typeof window === 'undefined') return false
  if (window.__WEBNOTE_IOS__ === true) return true
  // 瀏覽器（包含 iOS Safari）不要誤判成殼層；只有 Tauri native 才走原生命令。
  if (!isNative()) return false
  return /iPhone|iPad|iPod/i.test(window.navigator?.userAgent ?? '')
}

/**
 * 呼叫 Tauri command；非原生模式（或殼層沒注入 IPC）直接 reject，
 * 讓呼叫端可以分辨「不支援」與「執行失敗」。
 */
export function nativeInvoke<T = unknown>(cmd: string, args?: Record<string, unknown>): Promise<T> {
  const invoke = isNative() ? resolveInvoke() : null
  if (!invoke) {
    return Promise.reject(new Error(t('action.desktopOnly')))
  }
  return invoke(cmd, args) as Promise<T>
}

/**
 * 把 API 相對路徑（例如 `/notes`）組成正確網址。
 * web 模式回傳 `/api/v1/notes`，native 模式回傳 `http://127.0.0.1:<port>/api/v1/notes`。
 */
export function apiUrl(path: string): string {
  const p = path.startsWith('/') ? path : `/${path}`
  return `${apiBaseUrl()}/api/v1${p}`
}

/**
 * 對外可分享／可連線的伺服器 origin。
 * web 模式即頁面 origin；native 模式為 sidecar 位址（分享連結才不會指向 tauri://）。
 */
export function serverOrigin(): string {
  const base = apiBaseUrl()
  if (base) return base
  if (typeof window === 'undefined') return ''
  return window.location.origin.replace(/\/+$/, '')
}

export interface WaitForApiBaseOptions {
  /** 重試次數，預設 10 */
  attempts?: number
  /** 每次間隔毫秒，預設 500 */
  intervalMs?: number
  /** 單次健檢逾時毫秒，預設 1500 */
  probeTimeoutMs?: number
  /** 可中途取消（元件卸載、使用者按取消） */
  signal?: AbortSignal
}

export class ApiBaseUnavailableError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'ApiBaseUnavailableError'
  }
}

function delay(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new DOMException('aborted', 'AbortError'))
      return
    }
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    const onAbort = () => {
      clearTimeout(timer)
      reject(new DOMException('aborted', 'AbortError'))
    }
    signal?.addEventListener('abort', onAbort, { once: true })
  })
}

/** 用最便宜的公開端點確認 sidecar 真的已接受連線（避免只注入位址但服務還沒起來）。 */
async function probe(base: string, timeoutMs: number): Promise<boolean> {
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), timeoutMs)
  try {
    const resp = await fetch(`${base}/api/v1/auth/providers`, {
      method: 'GET',
      signal: controller.signal,
      credentials: 'include'
    })
    return resp.ok
  } catch {
    return false
  } finally {
    clearTimeout(timer)
  }
}

let readyBase: string | null = null
let pending: Promise<string> | null = null

/**
 * 取得可呼叫 Rust command 的函式。
 *
 * 桌面版由殼層另外注入 `__WEBNOTE_INVOKE__`；行動端則是頁面載入完成後才注入，
 * 因此第一次呼叫時可能只有 Tauri 自己的 `__TAURI_INTERNALS__`，這裡做退路。
 */
function resolveInvoke(): ((cmd: string, args?: Record<string, unknown>) => Promise<unknown>) | null {
  const injected = window.__WEBNOTE_INVOKE__
  if (injected) return injected
  const internals = window.__TAURI_INTERNALS__ as
    | { invoke?: (cmd: string, args?: Record<string, unknown>) => Promise<unknown> }
    | undefined
  if (internals?.invoke) return internals.invoke.bind(internals)
  return null
}

/**
 * native 模式下向殼層取得「目前」的 sidecar 位址。
 *
 * `initialization_script` 注入的位址是「建窗當下」的埠號；若使用者按過「重新啟動服務」，
 * reload 後注入的仍是舊埠號，因此每次頁面載入都要再用 IPC 覆蓋成最新的值。
 * 沒有 IPC（例如瀏覽器直接開 dist）時保留注入值，不影響 web 模式。
 *
 * 行動端（M2）後端是 in-process 啟動，注入時機落在頁面載入之後，第一次呼叫可能還拿不到
 * 埠號，因此**不快取失敗**：每次 `waitForApiBase()` 重試都會重新問一次殼層。
 */
async function syncNativeApiBase(): Promise<void> {
  if (!isNative()) return
  const invoke = resolveInvoke()
  if (!invoke) return
  try {
    const base = await invoke('api_base')
    if (typeof base === 'string' && base.trim()) {
      window.__WEBNOTE_API_BASE__ = base.trim()
    }
  } catch {
    // 殼層的後端還沒就緒：保留既有注入值，讓後續健檢決定是否顯示錯誤頁。
  }
}

/**
 * 等待可用的 API base。
 *
 * web 模式沒有「等待」的必要，直接回傳 `''`。
 * native 模式會重試 `attempts` 次（每次間隔 `intervalMs`），
 * 直到宿主注入位址且 sidecar 回應為止；逾時則丟 `ApiBaseUnavailableError`。
 */
export async function waitForApiBase(opts: WaitForApiBaseOptions = {}): Promise<string> {
  const attempts = Math.max(1, opts.attempts ?? 10)
  const intervalMs = Math.max(0, opts.intervalMs ?? 500)
  const probeTimeoutMs = Math.max(100, opts.probeTimeoutMs ?? 1500)
  // native：先向殼層同步最新埠號（restart 後 reload 的情況）。
  await syncNativeApiBase()
  const native = isNative()

  for (let i = 0; i < attempts; i += 1) {
    if (opts.signal?.aborted) throw new DOMException('aborted', 'AbortError')
    // 行動端的後端在 in-process 啟動、埠號比頁面晚到，因此每輪都重新問一次殼層。
    if (native && i > 0) await syncNativeApiBase()

    const base = apiBaseUrl()
    if (!base) {
      // web 模式（同源）或尚未注入：同源不必等，native 才需要重試。
      if (!native) return ''
      if (i < attempts - 1) await delay(intervalMs, opts.signal)
      continue
    }

    // 有 base 且是同源（web + VITE_API_BASE 也需健檢）→ 確認後回傳。
    if (await probe(base, probeTimeoutMs)) return base
    if (i < attempts - 1) await delay(intervalMs, opts.signal)
  }

  if (!native && apiBaseUrl() === '') return ''
  throw new ApiBaseUnavailableError(
    t('boot.serviceUnavailable', { attempts })
  )
}

/**
 * 取得（並快取）可用的 API base，供所有請求入口呼叫。
 * 成功後不再重複健檢；失敗不快取，讓使用者按「重試」時能重新嘗試。
 */
export function ensureApiReady(opts: WaitForApiBaseOptions = {}): Promise<string> {
  if (readyBase !== null) return Promise.resolve(readyBase)
  if (!pending) {
    pending = waitForApiBase(opts)
      .then((base) => {
        readyBase = base
        return base
      })
      .finally(() => {
        pending = null
      })
  }
  return pending
}

/** 測試／重新連線時清掉快取。 */
export function resetApiBaseCache(): void {
  readyBase = null
  pending = null
}
