/**
 * 文件書寫方向（LTR／RTL）。
 *
 * `documentDir` 依語系決定（`ar`／`he`／`fa`／`ur` → rtl）；也可用 `setDirOverride`
 * 強制覆寫，方便在未切到 RTL 語系時驗收版面。
 */

/** 已知 RTL 語系的主語言碼（BCP-47 primary subtag）。 */
const RTL_PRIMARY = new Set(['ar', 'he', 'fa', 'ur'])

export type DocumentDir = 'rtl' | 'ltr'

/** 依語言標籤判斷書寫方向（不依賴是否已上架該 Locale）。 */
export function dirForLangTag(tag: string | undefined | null): DocumentDir {
  if (!tag) return 'ltr'
  const primary = tag.trim().toLowerCase().replace(/_/g, '-').split('-')[0] ?? ''
  return RTL_PRIMARY.has(primary) ? 'rtl' : 'ltr'
}

export function isRtlLangTag(tag: string | undefined | null): boolean {
  return dirForLangTag(tag) === 'rtl'
}
