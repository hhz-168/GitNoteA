/**
 * App 身分與版本資訊（設定頁「版本資訊」用）。
 *
 * 版本號只有一個來源：`src-tauri/tauri.conf.json` 的 `version`（與 Android 的
 * `versionCode`），由 `vite.config.ts` 在**建置時**以 `define` 注入成常數。
 * 不在前端另抄一份，就是為了避免「App 顯示 0.1.0、商店是 0.1.2」這種事。
 * 桌面、行動端與純 web 部署都跑同一份前端，所以三者會自動一致。
 */
import { isNative, isMobileApp } from './platform'

/** `__APP_VERSION__` 等常數由 `vite.config.ts` 注入；型別宣告在 `env.d.ts`。 */

export type AppPlatform = 'web' | 'desktop' | 'android' | 'ios'

export const APP_VERSION = __APP_VERSION__
/** Android 的 versionCode；其他平台為空字串。 */
export const APP_BUILD = __APP_BUILD__
export const APP_BUILT_AT = __APP_BUILT_AT__

/**
 * 目前跑在哪個平台。
 *
 * `isMobileApp()` 只說「行動殼層」，還要再分 Android／iOS：
 * 兩者的商店不同，之後「檢查新版本」要跳的頁面也不一樣。
 */
export function appPlatform(): AppPlatform {
  if (!isMobileApp()) return isNative() ? 'desktop' : 'web'
  const ua = typeof navigator === 'undefined' ? '' : navigator.userAgent
  // WSA 也是 Android；iPad 的 UA 從 iPadOS 13 起偽裝成 macOS，故一併比對觸控點數。
  if (/Android/i.test(ua)) return 'android'
  if (/iPhone|iPad|iPod/i.test(ua)) return 'ios'
  if (/Macintosh/i.test(ua) && typeof navigator !== 'undefined' && navigator.maxTouchPoints > 1) {
    return 'ios'
  }
  return 'android'
}

/** 設定頁顯示的建置字串，例如 `0.1.0 · 建置 1003`；沒有 build 就只有版本號。 */
export function versionLabel(buildLabel?: string): string {
  return APP_BUILD && buildLabel ? `${APP_VERSION} · ${buildLabel}` : APP_VERSION
}

/** 建置時間只留到分鐘，避免設定頁出現一串看不懂的 ISO 字串。 */
export function builtAtLabel(): string {
  if (!APP_BUILT_AT) return ''
  const d = new Date(APP_BUILT_AT)
  if (Number.isNaN(d.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}
