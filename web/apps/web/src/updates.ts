/**
 * 「檢查新版本」的平台分流。
 *
 * - `android`：跳到 Google Play 商品頁（https 連結由系統轉給 Play 商店 App）。
 *   Play 自己會管理更新，App 內不需要下載 APK。
 * - `ios`：跳到 App Store 商品頁。
 * - `desktop`：跟 FileMgrA 一樣，查 GitHub Releases 最新版 API 比對版本，
 *   有新版就給該 release 頁連結。
 * - `web`：由部署端更新，App 內只能提示「重新載入」。
 *
 * 行動端只做「把使用者帶到商店」：商店自己管版本，比在 App 內假裝比對更誠實
 * （Play 沒有公開 API）。桌面版有 GitHub Releases API 可查，就真的比對。
 */
import { APP_VERSION, appPlatform, type AppPlatform } from './app-info'

/** 更新由誰管理。對應到 UI 上「開啟 XXX」的文案。 */
export type UpdateChannel = 'play' | 'app-store' | 'github' | 'web'

/**
 * 各平台「去哪裡看有沒有新版」。空字串＝還沒設定，UI 會顯示
 * 「尚未接上更新來源」，而不是給一個必 404 的連結。
 */
const UPDATE_URLS: Record<UpdateChannel, string> = {
  play: 'https://play.google.com/store/apps/details?id=com.houzin.webnote',
  // iOS 上 https 的 apps.apple.com 連結會由系統直接轉給 App Store App
  'app-store': 'https://apps.apple.com/app/id6847225872',
  github: 'https://github.com/hhz-168/GitNoteA/releases',
  web: ''
}

/**
 * 帳號選單「下載其他版本」的各平台下載頁。
 * 桌面版連到 GitHub 最新 Release 頁，Windows／macOS／Linux 安裝包都在那一頁，
 * 不直連單一安裝包（檔名含版號，換版就失效）。
 */
export const APP_DOWNLOAD_URLS = {
  ios: UPDATE_URLS['app-store'],
  android: UPDATE_URLS.play,
  desktop: 'https://github.com/hhz-168/GitNoteA/releases/latest'
} as const

export type AppDownloadId = keyof typeof APP_DOWNLOAD_URLS

export function updateChannel(platform: AppPlatform = appPlatform()): UpdateChannel {
  switch (platform) {
    case 'android':
      return 'play'
    case 'ios':
      return 'app-store'
    case 'desktop':
      return 'github'
    default:
      return 'web'
  }
}

export type UpdateCheckResult =
  /** 版本由外部（商店）管理，帶使用者去那個頁面。 */
  | { status: 'manual'; channel: UpdateChannel; url: string }
  /** 桌面版查到比目前更新的 GitHub Release，附該 release 頁連結。 */
  | { status: 'available'; channel: UpdateChannel; version: string; url: string }
  /** 桌面版已是最新版本。 */
  | { status: 'upToDate'; channel: UpdateChannel }
  /** 桌面版查詢失敗（離線／API 錯誤），附 releases 頁讓使用者自己看。 */
  | { status: 'error'; channel: UpdateChannel; url: string }
  /** 這個平台還沒有可用的更新來源。 */
  | { status: 'unsupported'; channel: UpdateChannel }

const LATEST_RELEASE_API = 'https://api.github.com/repos/hhz-168/GitNoteA/releases/latest'

/** 與 FileMgrA 相同的版本比對：去掉開頭 v，逐段比數字。 */
function compareVersions(a: string, b: string): number {
  const pa = a.replace(/^v/i, '').split('.').map((n) => Number.parseInt(n, 10) || 0)
  const pb = b.replace(/^v/i, '').split('.').map((n) => Number.parseInt(n, 10) || 0)
  const len = Math.max(pa.length, pb.length)
  for (let i = 0; i < len; i++) {
    const diff = (pa[i] ?? 0) - (pb[i] ?? 0)
    if (diff !== 0) return diff
  }
  return 0
}

/**
 * 手動檢查更新。
 *
 * - 桌面版：查 GitHub Releases 最新版，與目前版本（tauri.conf.json 注入的
 *   `APP_VERSION`）比對，有新版回報版本號與 release 頁連結。
 * - Android／iOS：回報商店頁，帶使用者去確認。
 * - web：沒有更新來源。
 */
export async function checkForUpdates(): Promise<UpdateCheckResult> {
  const channel = updateChannel()
  const url = UPDATE_URLS[channel]
  if (!url) return { status: 'unsupported', channel }
  if (channel !== 'github') return { status: 'manual', channel, url }
  try {
    const res = await fetch(LATEST_RELEASE_API, {
      headers: { Accept: 'application/vnd.github+json' }
    })
    if (!res.ok) return { status: 'error', channel, url }
    const data = (await res.json()) as { tag_name?: string; html_url?: string }
    const tag = data.tag_name?.trim()
    if (!tag) return { status: 'error', channel, url }
    if (compareVersions(tag, APP_VERSION) > 0) {
      return { status: 'available', channel, version: tag, url: data.html_url || url }
    }
    return { status: 'upToDate', channel }
  } catch {
    return { status: 'error', channel, url }
  }
}
