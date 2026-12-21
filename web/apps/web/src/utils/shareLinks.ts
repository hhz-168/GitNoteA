import type { ShareInfo } from '@webnote/shared-types'
import { serverOrigin } from '@/platform'
import { t } from '@/i18n'

/**
 * 公開分享的明文連結只在建立／換發當下回傳一次（DB 只存 hash），
 * 因此把連結快取在 sessionStorage，讓分享 Modal 與分享管理頁共用同一份來源。
 */
export const PUBLIC_URL_CACHE_KEY = 'gitnotea.share.publicUrls'

export function loadPublicUrlCache(): Record<string, string> {
  try {
    const raw = sessionStorage.getItem(PUBLIC_URL_CACHE_KEY)
    if (!raw) return {}
    const parsed = JSON.parse(raw) as unknown
    if (!parsed || typeof parsed !== 'object') return {}
    return parsed as Record<string, string>
  } catch {
    return {}
  }
}

function persist(map: Record<string, string>) {
  try {
    sessionStorage.setItem(PUBLIC_URL_CACHE_KEY, JSON.stringify(map))
  } catch {
    /* ignore quota / private mode */
  }
}

export function rememberPublicUrl(shareId: string, url: string) {
  persist({ ...loadPublicUrlCache(), [shareId]: url })
}

export function forgetPublicUrl(shareId: string) {
  const map = loadPublicUrlCache()
  if (!(shareId in map)) return
  delete map[shareId]
  persist(map)
}

export function absoluteUrl(pathOrUrl: string): string {
  if (/^https?:\/\//i.test(pathOrUrl)) return pathOrUrl
  const path = pathOrUrl.startsWith('/') ? pathOrUrl : `/${pathOrUrl}`
  // 桌面版頁面 origin 是 tauri://localhost，對外連結必須指向 sidecar。
  return `${serverOrigin()}${path}`
}

export function sharedReaderUrl(shareId: string): string {
  return absoluteUrl(`/shared/${encodeURIComponent(shareId)}`)
}

/** 取得此分享目前可用的閱讀網址；公開分享若明文已遺失則回 null。 */
export function resolveShareUrl(s: ShareInfo): { url: string; kind: 'public' | 'shared'; hint?: string } | null {
  if (s.access === 'public') {
    if (s.publicUrl) return { url: absoluteUrl(s.publicUrl), kind: 'public' }
    if (s.token) return { url: absoluteUrl(`/s/${encodeURIComponent(s.token)}`), kind: 'public' }
    const cached = loadPublicUrlCache()[s.id]
    if (cached) return { url: cached, kind: 'public' }
    return null
  }
  return {
    url: sharedReaderUrl(s.id),
    kind: 'shared',
    hint: t('share.hintSignedIn')
  }
}

export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    return false
  }
}
