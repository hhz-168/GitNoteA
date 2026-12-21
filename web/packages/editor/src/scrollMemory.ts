/**
 * 閱讀位置記憶：把每篇筆記的捲動位置存在瀏覽器 localStorage。
 *
 * 只存前端、不上傳後端。三個設計重點：
 * 1. 存「比例」而非只看像素 —— 視窗寬度變化或圖片載入都會讓 scrollTop 失去意義。
 * 2. 用 etag（內容指紋）判斷內容是否被改過；大改就放棄舊位置，避免跳到無意義處。
 * 3. 上限 100 筆，以最近存取時間（ts）淘汰最舊的條目。
 */

const STORAGE_KEY = 'webnote_scroll_memory'

/** 最多記住多少篇筆記的閱讀位置 */
export const MAX_SCROLL_MEMORY_ENTRIES = 100

/** 內容高度變動超過這個比例，視為「內容大改」，舊位置不再有意義 */
const HEIGHT_TOLERANCE = 0.15

export interface ScrollMemoryEntry {
  /** 捲動像素位置 */
  top: number
  /** 捲動比例 0~1，主要恢復依據 */
  ratio: number
  /** 記錄當下的可捲動高度（scrollHeight），用來判斷內容是否大幅變動 */
  height: number
  /** 內容指紋；空字串代表無法判斷內容是否變動 */
  etag: string
  /** 最後存取時間，供 LRU 淘汰 */
  ts: number
}

type ScrollMemoryStore = Record<string, ScrollMemoryEntry>

/** 組合儲存鍵：作用域（工作區／分享）加筆記路徑，避免不同來源互相覆蓋 */
export function scrollMemoryKey(scope: string, notePath: string): string {
  const p = (notePath || '').trim()
  if (!p) return ''
  const s = (scope || '').trim()
  return s ? `${s}::${p}` : p
}

function isEntry(value: unknown): value is ScrollMemoryEntry {
  if (!value || typeof value !== 'object') return false
  const v = value as Record<string, unknown>
  return (
    typeof v.top === 'number' &&
    typeof v.ratio === 'number' &&
    typeof v.height === 'number' &&
    typeof v.etag === 'string' &&
    typeof v.ts === 'number'
  )
}

function readStore(): ScrollMemoryStore {
  if (typeof localStorage === 'undefined') return {}
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return {}
    const parsed = JSON.parse(raw) as unknown
    if (!parsed || typeof parsed !== 'object') return {}
    const out: ScrollMemoryStore = {}
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      if (isEntry(v)) out[k] = v
    }
    return out
  } catch {
    // 儲存內容壞掉或被停用時，視為沒有任何記憶，絕不影響編輯器運作
    return {}
  }
}

function writeStore(store: ScrollMemoryStore): void {
  if (typeof localStorage === 'undefined') return
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(store))
  } catch {
    // 配額不足或隱私模式禁止寫入：靜默失敗
  }
}

/** 依 ts 淘汰，只保留最近使用的 limit 筆 */
function prune(store: ScrollMemoryStore, limit: number): void {
  const keys = Object.keys(store)
  if (keys.length <= limit) return
  keys
    .sort((a, b) => store[a].ts - store[b].ts)
    .slice(0, keys.length - limit)
    .forEach((k) => {
      delete store[k]
    })
}

/**
 * 取得該筆記應恢復的捲動位置（像素）。
 * 回傳 null 表示「不要恢復」（沒有記錄，或內容已大改）。
 *
 * @param maxScroll 目前容器的最大可捲動距離
 * @param currentHeight 目前容器的可捲動高度
 * @param etag 目前筆記的內容指紋
 */
export function loadScrollPosition(
  key: string,
  maxScroll: number,
  currentHeight: number,
  etag: string
): number | null {
  if (!key) return null
  const entry = readStore()[key]
  if (!entry) return null

  const clamp = (v: number) => Math.max(0, Math.min(v, maxScroll))

  // 內容指紋相同：直接沿用像素位置（最精準）
  if (etag && entry.etag && entry.etag === etag) {
    return clamp(entry.top)
  }

  // 內容有變動：高度差太多就視為大改，回到頂端
  if (entry.height > 0 && currentHeight > 0) {
    const delta = Math.abs(currentHeight - entry.height) / Math.max(entry.height, currentHeight)
    if (delta > HEIGHT_TOLERANCE) return null
  }

  // 小幅變動：用比例換算，位置會落在相近的段落
  if (entry.ratio > 0 && maxScroll > 0) return clamp(entry.ratio * maxScroll)

  return clamp(entry.top)
}

/** 記錄目前的捲動位置（會順便更新 ts 並執行 LRU 淘汰） */
export function saveScrollPosition(
  key: string,
  top: number,
  maxScroll: number,
  height: number,
  etag: string
): void {
  if (!key) return
  const store = readStore()
  const ratio = maxScroll > 0 ? Math.max(0, Math.min(1, top / maxScroll)) : 0
  store[key] = { top: Math.max(0, top), ratio, height, etag, ts: Date.now() }
  prune(store, MAX_SCROLL_MEMORY_ENTRIES)
  writeStore(store)
}

/** 清除單篇的記憶（例如筆記被刪除時） */
export function clearScrollPosition(key: string): void {
  if (!key) return
  const store = readStore()
  if (!(key in store)) return
  delete store[key]
  writeStore(store)
}
