/**
 * 「檢查新版本」的平台分流。
 *
 * - `android`：跳到 Google Play 商品頁（https 連結由系統轉給 Play 商店 App）。
 *   Play 自己會管理更新，App 內不需要下載 APK。
 * - `ios`：跳到 App Store 商品頁。
 * - `desktop`：跳 GitHub Releases 下載頁（尚未設定）。
 * - `web`：由部署端更新，App 內只能提示「重新載入」。
 *
 * 現在只做「把使用者帶到對的地方」：商店／發佈頁是自己管版本的地方，比在 App 內
 * 假裝比對版本更誠實。等真的要自動比對，再在 `checkForUpdates()` 裡加一次
 * `fetch`（Play 沒有公開 API，通常改讀 GitHub Releases 或自架 `latest.json`）。
 */
import { appPlatform, type AppPlatform } from './app-info'

/** 更新由誰管理。對應到 UI 上「開啟 XXX」的文案。 */
export type UpdateChannel = 'play' | 'app-store' | 'github' | 'web'

/**
 * 各平台「去哪裡看有沒有新版」。
 *
 * `TODO`：桌面版尚未建立 GitHub Releases，因此先留空字串；
 * 空字串＝還沒設定，UI 會顯示「尚未接上更新來源」，而不是給一個必 404 的連結。
 */
const UPDATE_URLS: Record<UpdateChannel, string> = {
  play: 'https://play.google.com/store/apps/details?id=com.houzin.webnote',
  // iOS 上 https 的 apps.apple.com 連結會由系統直接轉給 App Store App
  'app-store': 'https://apps.apple.com/app/id6847225872',
  github: '',
  web: ''
}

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
  /** 版本由外部（商店／發佈頁）管理，帶使用者去那個頁面。 */
  | { status: 'manual'; channel: UpdateChannel; url: string }
  /** 這個平台還沒有可用的更新來源。 */
  | { status: 'unsupported'; channel: UpdateChannel }

/**
 * 手動檢查更新。
 *
 * 目前**不做網路比對**：沒有可靠的版本來源前，任何「已是最新版本」都是猜的。
 * 因此一律回報「請到商店／發佈頁確認」，並附上該平台的網址。
 */
export async function checkForUpdates(): Promise<UpdateCheckResult> {
  const channel = updateChannel()
  const url = UPDATE_URLS[channel]
  if (!url) return { status: 'unsupported', channel }
  return { status: 'manual', channel, url }
}
