import { Extension, type Editor } from '@tiptap/core'
import { Plugin, PluginKey, TextSelection } from '@tiptap/pm/state'
import { Decoration, DecorationSet, type EditorView } from '@tiptap/pm/view'
import type { Node as PMNode } from '@tiptap/pm/model'

export interface MatchRange {
  from: number
  to: number
}

/** 導覽狀態：current 為 1-based；沒有符合時 total 與 current 皆為 0 */
export interface SearchNavState {
  total: number
  current: number
}

/** 搜尋高亮的外掛狀態：所有符合處標黃，目前定位的那一處另外標成較醒目的顏色 */
interface SearchHighlightState {
  terms: string[]
  matches: MatchRange[]
  /** 目前定位的符合項索引；沒有符合時為 -1 */
  active: number
  decorations: DecorationSet
}

/** 外掛 meta：terms 代表關鍵字變更（重新比對並定位第一處）；active 代表只切換目前項 */
interface SearchHighlightMeta {
  terms?: string[]
  active?: number
}

const searchHighlightKey = new PluginKey<SearchHighlightState>('webnoteSearchHighlight')

export function normalizeSearchTerms(terms: string[]): string[] {
  return [...new Set(terms.map((t) => t.trim().toLowerCase()).filter(Boolean))]
}

function collectMatches(doc: PMNode, terms: string[]): MatchRange[] {
  const ranges: MatchRange[] = []
  if (terms.length === 0) return ranges
  // 逐段文字節點比對；跨越不同格式（粗體、連結）的字串不會被視為同一段，屬可接受的限制
  doc.descendants((node, pos) => {
    if (!node.isText || !node.text) return
    const lower = node.text.toLowerCase()
    for (const term of terms) {
      let idx = lower.indexOf(term)
      while (idx !== -1) {
        ranges.push({ from: pos + idx, to: pos + idx + term.length })
        idx = lower.indexOf(term, idx + term.length)
      }
    }
  })
  return ranges.sort((a, b) => a.from - b.from)
}

function clampActive(index: number, total: number): number {
  if (total === 0) return -1
  return Math.min(Math.max(index, 0), total - 1)
}

/**
 * 觸控為主的裝置（Android／iOS 與平板）：不要因為導覽而把游標放進編輯器，
 * 否則 WebView 會彈出軟鍵盤、遮住內容。滑鼠／觸控板裝置則維持可選取符合文字。
 */
function isTouchPrimary(): boolean {
  return (
    typeof window !== 'undefined' &&
    typeof window.matchMedia === 'function' &&
    window.matchMedia('(pointer: coarse)').matches
  )
}

/** 找出最近的可捲動祖先（找不到時回傳 null） */
function findScrollParent(el: HTMLElement): HTMLElement | null {
  let p: HTMLElement | null = el.parentElement
  while (p) {
    const overflowY = getComputedStyle(p).overflowY
    if ((overflowY === 'auto' || overflowY === 'scroll') && p.scrollHeight > p.clientHeight) return p
    p = p.parentElement
  }
  return null
}

/** 只捲動、不改選取：讓符合處落在捲動容器的中間區域附近 */
function scrollRangeIntoView(view: EditorView, pos: number, scroller: HTMLElement | null) {
  // 原始碼模式等情況下編輯器是隱藏的，座標不可靠，直接略過
  if (view.dom.getClientRects().length === 0) return
  let coords: { top: number; bottom: number }
  try {
    coords = view.coordsAtPos(pos)
  } catch {
    return
  }
  const el = scroller ?? findScrollParent(view.dom)
  if (!el) return
  const box = el.getBoundingClientRect()
  const top = coords.top - box.top
  const bottom = coords.bottom - box.top
  const margin = box.height * 0.2
  if (top < margin || bottom > box.height - margin) {
    el.scrollTop += top - box.height / 3
  }
}

/** 是否允許把 ProseMirror 的選取移到符合處（觸控裝置上只在已聚焦時才移動） */
function canMoveSelection(view: EditorView): boolean {
  return view.hasFocus() || !isTouchPrimary()
}

export const SearchHighlight = Extension.create({
  name: 'webnoteSearchHighlight',

  addProseMirrorPlugins() {
    return [
      new Plugin<SearchHighlightState>({
        key: searchHighlightKey,
        state: {
          init: () => ({ terms: [], matches: [], active: -1, decorations: DecorationSet.empty }),
          apply(tr, value, _oldState, newState) {
            const meta = tr.getMeta(searchHighlightKey) as SearchHighlightMeta | undefined
            if (meta === undefined && !tr.docChanged) return value
            const termsChanged = meta?.terms !== undefined
            const terms = meta?.terms ?? value.terms
            if (terms.length === 0) {
              return { terms, matches: [], active: -1, decorations: DecorationSet.empty }
            }
            const matches =
              termsChanged || tr.docChanged ? collectMatches(newState.doc, terms) : value.matches
            let active: number
            if (meta?.active !== undefined) active = meta.active
            else if (termsChanged) active = 0
            else active = value.active
            active = clampActive(active, matches.length)
            const decos = matches.map((r, i) =>
              Decoration.inline(r.from, r.to, {
                class: i === active ? 'webnote-search-hit webnote-search-hit-active' : 'webnote-search-hit'
              })
            )
            return { terms, matches, active, decorations: DecorationSet.create(newState.doc, decos) }
          }
        },
        props: {
          decorations(state) {
            return searchHighlightKey.getState(state)?.decorations
          }
        }
      })
    ]
  }
})

/** 取得所見即所得模式目前的導覽狀態（總數與目前第幾個） */
export function getSearchNav(editor: Editor): SearchNavState {
  const st = searchHighlightKey.getState(editor.state)
  if (!st || st.matches.length === 0) return { total: 0, current: 0 }
  return { total: st.matches.length, current: st.active + 1 }
}

/**
 * 把指定符合處定位出來（必要時移動選取，並捲動到可視範圍）。
 * focusEditor 只在使用者明確按上一個／下一個時開啟：把焦點交給編輯器，
 * 符合文字的選取才會同步到 DOM，Ctrl+C 複製得到。
 * 關鍵字輸入中套用高亮（applySearchHighlight）不能搶焦點，否則沒辦法繼續打字搜尋。
 */
function revealRichMatch(
  view: EditorView,
  range: MatchRange,
  scroller: HTMLElement | null,
  focusEditor = false
) {
  if (canMoveSelection(view)) {
    const tr = view.state.tr.setSelection(TextSelection.create(view.state.doc, range.from, range.to))
    view.dispatch(tr)
    if (focusEditor && !isTouchPrimary()) view.focus()
  }
  scrollRangeIntoView(view, range.from, scroller)
}

/**
 * 套用搜尋高亮並定位到第一個符合處（所見即所得模式）。回傳符合數量。
 * 觸控裝置上只捲動、不搶焦點；桌面則會選取符合文字。
 */
export function applySearchHighlight(
  editor: Editor,
  rawTerms: string[],
  scroller: HTMLElement | null = null
): number {
  const terms = normalizeSearchTerms(rawTerms)
  const { view } = editor
  view.dispatch(view.state.tr.setMeta(searchHighlightKey, { terms } satisfies SearchHighlightMeta))
  const st = searchHighlightKey.getState(view.state)
  const first = st?.matches[0]
  if (st && first) revealRichMatch(view, first, scroller)
  return st?.matches.length ?? 0
}

/** 移到上一個／下一個符合處（會循環）。回傳更新後的導覽狀態。 */
export function stepSearchMatch(
  editor: Editor,
  delta: 1 | -1,
  scroller: HTMLElement | null = null
): SearchNavState {
  const { view } = editor
  const st = searchHighlightKey.getState(view.state)
  if (!st || st.matches.length === 0) return { total: 0, current: 0 }
  const total = st.matches.length
  const next = (st.active + delta + total) % total
  const range = st.matches[next]
  const tr = view.state.tr.setMeta(searchHighlightKey, { active: next } satisfies SearchHighlightMeta)
  view.dispatch(tr)
  revealRichMatch(view, range, scroller, true)
  return { total, current: next + 1 }
}

/** 原始碼模式（textarea）的符合清單：與所見即所得使用相同的比對規則 */
export function sourceMatchRanges(text: string, rawTerms: string[]): MatchRange[] {
  const terms = normalizeSearchTerms(rawTerms)
  if (!text || terms.length === 0) return []
  const lower = text.toLowerCase()
  const ranges: MatchRange[] = []
  for (const term of terms) {
    let idx = lower.indexOf(term)
    while (idx !== -1) {
      ranges.push({ from: idx, to: idx + term.length })
      idx = lower.indexOf(term, idx + term.length)
    }
  }
  return ranges.sort((a, b) => a.from - b.from)
}

/**
 * 原始碼模式定位到指定符合處。觸控裝置上 textarea 未聚焦時只捲動，避免彈出軟鍵盤；
 * 其餘情況會聚焦並選取符合文字。
 */
export function revealSourceMatch(el: HTMLTextAreaElement, text: string, range: MatchRange): void {
  const select = !isTouchPrimary() || document.activeElement === el
  if (select) {
    el.focus({ preventScroll: true })
    el.setSelectionRange(range.from, range.to)
  }
  // 依游標行號估算捲動位置，讓符合處落在可視範圍中間
  const lineIndex = text.slice(0, range.from).split('\n').length - 1
  const lineHeight = parseFloat(getComputedStyle(el).lineHeight) || 22
  el.scrollTop = Math.max(0, lineIndex * lineHeight - el.clientHeight / 3)
}
