import type { DesktopPairPollResult, OAuthProviderInfo } from '@webnote/shared-types'
import { t } from '@/i18n'

/**
 * 桌面端與 git-note service 的配對流程。
 *
 * 桌面端產生高熵配對碼 → 開瀏覽器到 service 的 /desktop/pair 授權頁 →
 * 使用者在 service 完成登入／確認 → 桌面端輪詢 service 取回憑證（一次性）。
 */

function base64Url(bytes: Uint8Array): string {
  let binary = ''
  for (const b of bytes) binary += String.fromCharCode(b)
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

/** 產生 43 字元（32 bytes）的配對碼。 */
export function newPairCode(): string {
  const bytes = new Uint8Array(32)
  crypto.getRandomValues(bytes)
  return base64Url(bytes)
}

export function normalizeServiceBase(serviceUrl: string): string {
  return serviceUrl.trim().replace(/\/+$/, '')
}

/** service 授權頁網址（配對碼放在 fragment，不進伺服器日誌）。 */
export function pairPageUrl(serviceUrl: string, code: string): string {
  return `${normalizeServiceBase(serviceUrl)}/desktop/pair#code=${encodeURIComponent(code)}`
}

const PENDING_PAIR_KEY = 'wn_pending_pair_code'
/** 待授權配對碼的保留時間：超過即視為放棄，避免登入流程反覆被導回配對頁。 */
const PENDING_PAIR_TTL_MS = 10 * 60_000

/** 暫存待授權的配對碼（登入流程會跨頁導覽，fragment 無法保留）。 */
export function rememberPairCode(code: string): void {
  try {
    sessionStorage.setItem(PENDING_PAIR_KEY, JSON.stringify({ code, ts: Date.now() }))
  } catch {
    // 無法寫入 sessionStorage 時仍可完成同一頁的授權
  }
}

export function readPairCode(): string {
  try {
    const raw = sessionStorage.getItem(PENDING_PAIR_KEY)
    if (!raw) return ''
    const parsed = JSON.parse(raw) as { code?: string; ts?: number }
    if (!parsed.code || !parsed.ts || Date.now() - parsed.ts > PENDING_PAIR_TTL_MS) {
      sessionStorage.removeItem(PENDING_PAIR_KEY)
      return ''
    }
    return parsed.code
  } catch {
    return ''
  }
}

export function forgetPairCode(): void {
  try {
    sessionStorage.removeItem(PENDING_PAIR_KEY)
  } catch {
    // ignore
  }
}

export interface ServiceProvidersInfo {
  authEnabled?: boolean
  providers: OAuthProviderInfo[]
}

/** 讀取 service 已設定的 OAuth 平台（公開端點）。 */
export async function fetchServiceProviders(serviceUrl: string): Promise<ServiceProvidersInfo> {
  const base = normalizeServiceBase(serviceUrl)
  const resp = await fetch(`${base}/api/v1/auth/providers`, { cache: 'no-store' })
  if (!resp.ok) throw new Error(t('pair.serviceResponded', { status: resp.status }))
  const data = (await resp.json()) as ServiceProvidersInfo
  return { authEnabled: data.authEnabled, providers: data.providers ?? [] }
}

/** 單次輪詢；尚未就緒時回傳 null。 */
export async function pollPairOnce(
  serviceUrl: string,
  code: string,
  signal?: AbortSignal
): Promise<DesktopPairPollResult | null> {
  const base = normalizeServiceBase(serviceUrl)
  const resp = await fetch(`${base}/api/v1/desktop/pair/${encodeURIComponent(code)}`, {
    cache: 'no-store',
    credentials: 'omit',
    signal
  })
  if (resp.status === 404) return null
  if (!resp.ok) throw new Error(t('pair.serviceResponded', { status: resp.status }))
  return (await resp.json()) as DesktopPairPollResult
}

export interface WaitForPairOptions {
  intervalMs?: number
  timeoutMs?: number
  signal?: AbortSignal
}

/** 輪詢直到授權完成；逾時丟錯。 */
export async function waitForPair(
  serviceUrl: string,
  code: string,
  opts: WaitForPairOptions = {}
): Promise<DesktopPairPollResult> {
  const intervalMs = Math.max(500, opts.intervalMs ?? 2000)
  const deadline = Date.now() + Math.max(intervalMs, opts.timeoutMs ?? 180_000)
  for (;;) {
    if (opts.signal?.aborted) throw new DOMException('aborted', 'AbortError')
    try {
      const res = await pollPairOnce(serviceUrl, code, opts.signal)
      if (res && res.status === 'ready' && res.token) return res
    } catch (err) {
      if (err instanceof DOMException && err.name === 'AbortError') throw err
      // 單次失敗（網路抖動）不中斷，繼續輪詢
    }
    if (Date.now() >= deadline) throw new Error(t('pair.authTimeout'))
    await new Promise((resolve) => setTimeout(resolve, intervalMs))
  }
}
