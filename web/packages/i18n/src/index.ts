/**
 * 極簡 i18n：查表、`{佔位符}`、即時切換（不需要 reload）。
 *
 * 為什麼可以「不 reload」：文案表存在模組層，`locale` 是 Vue 的 `ref`。
 * 樣板裡的 `t(...)` 在渲染期間會讀到 `locale.value`，所以切換語言只是把 ref 改掉，
 * Vue 會自動重繪讀過 `t()` 的元件——跟任何響應式狀態一樣，沒有額外的訂閱機制。
 *
 * 語系判斷順序：
 * 1. 使用者在設定頁選過的語言（`localStorage`；`auto` 表示跟隨系統）；
 * 2. 作業系統／瀏覽器語系：`navigator.languages` → `navigator.language`
 *    （Android 的 WebView 會回傳系統設定，例如 `zh-TW`／`zh-Hans-CN`）；
 * 3. 都判斷不到 → 英文（國際通用，也避免顯示沒翻到的原文）。
 */
import { computed, ref, watch } from 'vue'
import {
  LOCALE_LABELS,
  LOCALE_ORDER,
  messages,
  type Locale,
  type MessageKey
} from './messages.ts'
import { pickLocale } from './detect.ts'
import { dirForLangTag, type DocumentDir } from './dir.ts'

export { LOCALE_LABELS, LOCALE_ORDER, type Locale, type MessageKey }
export { normalizeLocale, pickLocale } from './detect.ts'
export { dirForLangTag, isRtlLangTag, type DocumentDir } from './dir.ts'

/** 使用者可選的值：`auto` 代表每次啟動時重新依系統語系決定。 */
export type LocalePreference = 'auto' | Locale

const STORAGE_KEY = 'webnote.locale'
const FALLBACK_LOCALE: Locale = 'en'

/** 依作業系統／瀏覽器語系挑一個支援的語言；判斷不到回 `null`。 */
export function detectSystemLocale(): Locale | null {
  if (typeof navigator === 'undefined') return null
  const list = navigator.languages?.length ? navigator.languages : [navigator.language]
  return pickLocale(list)
}

function isLocale(value: string): value is Locale {
  return (LOCALE_ORDER as readonly string[]).includes(value)
}

function readPreference(): LocalePreference {
  try {
    const raw = window.localStorage.getItem(STORAGE_KEY)
    if (raw === 'auto' || (raw != null && isLocale(raw))) return raw
  } catch {
    // localStorage 不可用（例如隱私模式）就當成沒存過
  }
  return 'auto'
}

/** 使用者偏好（可選 `auto`）。 */
export const localePreference = ref<LocalePreference>(readPreference())

/** 系統當下判斷出來的語系；`navigator` 在 WebView 內不會變，但保底留著。 */
export const systemLocale = ref<Locale>(detectSystemLocale() ?? FALLBACK_LOCALE)

/** 實際生效的語系：偏好是 `auto` 時跟隨系統。 */
export const locale = computed<Locale>(() =>
  localePreference.value === 'auto' ? systemLocale.value : localePreference.value
)

/** 給 `<html lang>` 與 `<select>` 用的標籤（例如 `zh-TW`）。 */
export const localeTag = computed(() => locale.value)

const DIR_OVERRIDE_KEY = 'webnote.dirOverride'

/** 開發／驗收用：強制 `rtl` 或 `ltr`；`null`＝跟隨語系。 */
export type DirOverride = DocumentDir | null

function readDirOverride(): DirOverride {
  try {
    const raw = window.localStorage.getItem(DIR_OVERRIDE_KEY)
    if (raw === 'rtl' || raw === 'ltr') return raw
  } catch {
    // ignore
  }
  return null
}

export const dirOverride = ref<DirOverride>(
  typeof window !== 'undefined' ? readDirOverride() : null
)

export function setDirOverride(next: DirOverride): void {
  dirOverride.value = next
  try {
    if (next == null) window.localStorage.removeItem(DIR_OVERRIDE_KEY)
    else window.localStorage.setItem(DIR_OVERRIDE_KEY, next)
  } catch {
    // ignore
  }
}

/**
 * 實際寫進 `<html dir>` 的值。
 * 強制覆寫優先；否則依目前語系（未來 `ar` 等會自動變 rtl）。
 */
export const documentDir = computed<DocumentDir>(() => {
  if (dirOverride.value) return dirOverride.value
  return dirForLangTag(locale.value)
})

export const isRtl = computed(() => documentDir.value === 'rtl')

export function setLocalePreference(next: LocalePreference): void {
  localePreference.value = next
  try {
    window.localStorage.setItem(STORAGE_KEY, next)
  } catch {
    // 存不住就算了，本次瀏覽仍然生效
  }
}

/** 只在開發建置記錄缺字警告；套件不依賴 vite 的型別，所以用寬鬆讀取。 */
const IS_DEV = Boolean((import.meta as { env?: { DEV?: boolean } }).env?.DEV)

/** 只回報每個 key 一次，避免切換語言時 console 被洗版。 */
const warned = new Set<string>()

function lookup(l: Locale, key: MessageKey): string | undefined {
  return messages[l]?.[key]
}

/**
 * 取文案。key 由英文表推導成聯合型別，打錯字在 `vue-tsc` 就會被擋下來。
 *
 * @param key    文案鍵
 * @param params `{name}` 佔位符的值
 */
export function t(key: MessageKey, params?: Record<string, string | number>): string {
  let text = lookup(locale.value, key) ?? lookup(FALLBACK_LOCALE, key)
  if (text === undefined) {
    if (IS_DEV && !warned.has(key)) {
      warned.add(key)
      console.warn(`[i18n] 缺少文案：${key}`)
    }
    text = key
  }
  if (!params) return text
  return text.replace(/\{(\w+)\}/g, (whole, name: string) =>
    name in params ? String(params[name]) : whole
  )
}

/** `t` 的別名，讓樣板可以沿用 `$t(...)` 那種寫法（自行決定風格）。 */
export const translate = t

/**
 * 套用語系到文件上：
 * - `<html lang>`：螢幕閱讀器／斷行／字型；
 * - `<html dir>`：LTR／RTL 書寫方向（邏輯 CSS 與 flex 起點跟這個走）。
 * 同步執行（`flush: 'sync'`）是為了讓設定頁的 select 與 `<html>` 不會出現一幀不一致。
 */
export function installI18n(): void {
  if (typeof document === 'undefined') return
  watch(
    [localeTag, documentDir],
    ([tag, dir]) => {
      document.documentElement.setAttribute('lang', tag)
      // html 與 #app 同步 dir。部分 WebView 在「僅 html[dir=rtl] + 子層略溢位」
      // 時會把可視區貼到錯誤的一邊；#app 也標 dir 讓版面／:dir() 都吃得到。
      document.documentElement.setAttribute('dir', dir)
      document.getElementById('app')?.setAttribute('dir', dir)
    },
    { immediate: true, flush: 'sync' }
  )
  // 系統語系可能在啟動前就變（極少數：使用者從系統設定切換後回到前景）：
  // 只有在跟隨系統時才重新判斷，避免覆蓋使用者的明確選擇。
  if (typeof window !== 'undefined') {
    window.addEventListener('languagechange', () => {
      systemLocale.value = detectSystemLocale() ?? FALLBACK_LOCALE
    })
    // 開發建置掛驗證入口：console 執行 `__WEBNOTE_DIR__.setDirOverride('rtl')`
    // 可在不切語系時預覽 RTL 版面（正式切 `ar` 會自動設 dir）。
    if (IS_DEV) {
      ;(window as unknown as { __WEBNOTE_DIR__?: unknown }).__WEBNOTE_DIR__ = {
        setDirOverride,
        get override() {
          return dirOverride.value
        },
        get dir() {
          return documentDir.value
        },
        get isRtl() {
          return isRtl.value
        }
      }
    }
  }
}
