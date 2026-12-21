/**
 * 語系標籤的收斂規則（純函數，不碰 Vue／DOM，方便用 `node --test` 直接驗證）。
 *
 * 把作業系統給的 BCP-47 標籤壓成支援的 Locale；其他語言 → `null`（呼叫端落到英文）。
 */
import type { Locale } from './messages'

/** 把單一標籤收斂成支援的語系；不支援回 `null`。 */
export function normalizeLocale(tag: string | undefined | null): Locale | null {
  if (!tag) return null
  // `zh_TW` 這種底線寫法在某些 Android WebView 上會出現，一併正規化。
  const t = tag.trim().toLowerCase().replace(/_/g, '-')
  if (!t) return null
  if (t === 'zh-tw' || t === 'zh-hk' || t === 'zh-mo') return 'zh-TW'
  if (t.startsWith('zh-hant')) return 'zh-TW'
  if (t === 'zh-cn' || t === 'zh-sg') return 'zh-CN'
  if (t.startsWith('zh-hans')) return 'zh-CN'
  // 裸 `zh`（無地區）視為簡中較常見的預設；明確繁體已在上面處理。
  if (t === 'zh' || t.startsWith('zh')) return 'zh-CN'
  if (t === 'en' || t.startsWith('en-')) return 'en'
  if (t === 'ja' || t.startsWith('ja-')) return 'ja'
  if (t === 'ko' || t.startsWith('ko-')) return 'ko'
  if (t === 'es' || t.startsWith('es-')) return 'es'
  if (t === 'fr' || t.startsWith('fr-')) return 'fr'
  if (t === 'de' || t.startsWith('de-')) return 'de'
  // 巴西葡語優先；其餘 `pt*`（含葡萄牙）也落到 pt-BR（目前只有這一份葡語表）。
  if (t === 'pt-br' || t === 'pt' || t.startsWith('pt-')) return 'pt-BR'
  if (t === 'it' || t.startsWith('it-')) return 'it'
  if (t === 'ru' || t.startsWith('ru-')) return 'ru'
  // Android／舊 ISO 曾用 `in` 代表印尼語。
  if (t === 'id' || t.startsWith('id-') || t === 'in' || t.startsWith('in-')) return 'id'
  if (t === 'nl' || t.startsWith('nl-')) return 'nl'
  if (t === 'tr' || t.startsWith('tr-')) return 'tr'
  if (t === 'vi' || t.startsWith('vi-')) return 'vi'
  if (t === 'th' || t.startsWith('th-')) return 'th'
  if (t === 'pl' || t.startsWith('pl-')) return 'pl'
  if (t === 'ar' || t.startsWith('ar-')) return 'ar'
  return null
}

/**
 * 依序試候選標籤（`navigator.languages` 的順序），回傳第一個支援的語系。
 *
 * 全部都不支援時回 `null`，由呼叫端決定要不要用英文——這樣「沒有支援的語言」
 * 與「判斷不到語系」在資料流上是同一個出口，不會有人不小心回傳 `undefined`。
 */
export function pickLocale(tags: readonly (string | undefined | null)[]): Locale | null {
  for (const tag of tags) {
    const hit = normalizeLocale(tag)
    if (hit) return hit
  }
  return null
}
