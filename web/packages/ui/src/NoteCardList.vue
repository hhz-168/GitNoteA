<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useEventListener, useVirtualList } from '@vueuse/core'
import { beginNoteDrag, endNoteDrag, NOTE_DRAG_MIME, type NoteSummary } from '@webnote/shared-types'
import {
  Plus,
  Search,
  Lock,
  ArrowUpDown,
  FileText,
  FolderInput,
  Share2,
  Star,
  Trash2
} from 'lucide-vue-next'
import { NDropdown, NSpin, NTooltip } from 'naive-ui'
import { isRtl, t } from '@webnote/i18n'

const props = defineProps<{
  title: string
  notes: NoteSummary[]
  total: number
  loading?: boolean
  selectedPath: string
  filterText: string
  sortBy: 'modified' | 'created' | 'title'
  sortDir: 'asc' | 'desc'
  /** 複選的筆記路徑（Ctrl/⌘ 點擊或 Shift 範圍選取） */
  checkedPaths?: string[]
  /** 從搜尋結果定位到的筆記：會高亮並捲動到可視範圍 */
  highlightPath?: string
  /** 唯讀（分享閱讀）：隱藏新增、複選刪除與拖曳 */
  readonly?: boolean
  /** 可分享目前目錄：false 時整個不渲染，避免工具列寬度跳動 */
  canShare?: boolean
  /** 分享入口停用（例如直連模式未啟用 git-note service）：按鈕仍顯示但不可點 */
  shareDisabled?: boolean
  /** 停用時滑鼠移入顯示的提示文字 */
  shareDisabledReason?: string
  /** 還有更多筆記可載入（分頁） */
  hasMore?: boolean
  /** 正在載入下一頁 */
  loadingMore?: boolean
  /** 清單身分改變（換筆記本／標籤／排序／篩選）時捲回頂端；分頁載入不應改變此值 */
  resetKey?: string
  /** 列表縮圖 URL（虛擬列渲染時才會請求；失敗時改走 assetUrlBuilder） */
  thumbnailUrlBuilder?: (notePath: string) => string
  /** 原始附件 URL（縮圖 API 失敗／尚未建好時的後備） */
  assetUrlBuilder?: (notePath: string, assetRelPath: string) => string
}>()

const emit = defineEmits<{
  (e: 'select', note: NoteSummary, mods: { ctrl: boolean; shift: boolean }): void
  (e: 'create-note'): void
  (e: 'bulk-delete'): void
  /** 複選列「移動」：父層開筆記本選擇器（行動端主路徑；桌面也可當備援） */
  (e: 'bulk-move'): void
  (e: 'clear-selection'): void
  (e: 'update:filterText', val: string): void
  /** 桌面「篩選這個清單」聚焦／輸入時通知父層，開啟限定目前分類的全文搜尋面板 */
  (e: 'filter-focus', anchor: HTMLElement | null): void
  (e: 'filter-keydown', event: KeyboardEvent): void
  (e: 'change-sort', payload: { sortBy: 'modified' | 'created' | 'title'; sortDir: 'asc' | 'desc' }): void
  /** 分享目前目錄（由父層開啟分享對話框） */
  (e: 'share'): void
  /** 載入下一頁筆記 */
  (e: 'load-more'): void
  /**
   * 長按某一列（行動端）。觸控裝置沒有 Ctrl／Shift，複選原本完全按不出來；
   * 長按是 Android／iOS 清單的慣例手勢，父層用它進入複選。
   */
  (e: 'long-press', note: NoteSummary): void
  /** 左滑露出的「刪除」被按下（父層負責確認與實際刪除） */
  (e: 'delete-note', note: NoteSummary): void
  /** 點列表上的星號（父層寫回 frontmatter） */
  (e: 'toggle-star', note: NoteSummary): void
}>()

/**
 * 固定列高（含卡片間距）。虛擬滾動與捲動定位都靠它。
 * wrap 上下各 6px 間距 + 卡片約 88px ≈ Evernote 清單的呼吸感。
 */
const ROW_HEIGHT = 100
/** 可視範圍外多渲染幾列，降低快速滾動時的白畫面 */
const OVERSCAN = 6
/** 搜尋命中不在已載入頁面時，最多自動續載多少頁 */
const MAX_HIGHLIGHT_PAGES = 20

/** 縮圖 API 失敗：path → etag（改走原始附件） */
const filterSearchRef = ref<HTMLElement | null>(null)
const thumbGenFailed = ref<Record<string, string>>({})
/** 縮圖 API＋原始附件都失敗：顯示預設圖 */
const thumbAllFailed = ref<Record<string, string>>({})

function noteEtag(note: NoteSummary): string {
  return note.etag || ''
}

function generatedThumbSrc(note: NoteSummary): string | null {
  if (!props.thumbnailUrlBuilder) return null
  if (note.thumbStatus === 'none') return null
  if (!note.thumbStatus && !note.thumbnailAsset) return null
  if (note.thumbStatus === 'pending' || note.thumbStatus === 'ready' || !!note.thumbnailAsset) {
    const base = props.thumbnailUrlBuilder(note.path)
    const sep = base.includes('?') ? '&' : '?'
    return `${base}${sep}v=${encodeURIComponent(noteEtag(note))}`
  }
  return null
}

function assetThumbSrc(note: NoteSummary): string | null {
  if (!note.thumbnailAsset || !props.assetUrlBuilder) return null
  return props.assetUrlBuilder(note.path, note.thumbnailAsset)
}

/** 優先快取縮圖；失敗後改原始附件；都沒有才 null（顯示預設圖） */
function thumbSrc(note: NoteSummary): string | null {
  const etag = noteEtag(note)
  if (thumbAllFailed.value[note.path] === etag) return null
  if (thumbGenFailed.value[note.path] !== etag) {
    const gen = generatedThumbSrc(note)
    if (gen) return gen
  }
  return assetThumbSrc(note)
}

function onThumbError(note: NoteSummary) {
  const etag = noteEtag(note)
  if (thumbAllFailed.value[note.path] === etag) return
  if (thumbGenFailed.value[note.path] !== etag && generatedThumbSrc(note)) {
    thumbGenFailed.value = { ...thumbGenFailed.value, [note.path]: etag }
    return
  }
  thumbAllFailed.value = { ...thumbAllFailed.value, [note.path]: etag }
}

const {
  list: virtualRows,
  containerProps,
  wrapperProps
} = useVirtualList(computed(() => props.notes), {
  itemHeight: ROW_HEIGHT,
  overscan: OVERSCAN
})

const scroller = containerProps.ref

// ── 捲動定位 ──────────────────────────────────────────────

/** 置中顯示第 index 列；改以索引計算，不依賴 DOM 是否存在 */
function scrollToIndex(index: number, smooth = true) {
  const el = scroller.value
  if (!el || index < 0) return
  const target = index * ROW_HEIGHT - (el.clientHeight - ROW_HEIGHT) / 2
  el.scrollTo({ top: Math.max(0, target), behavior: smooth ? 'smooth' : 'auto' })
}

/** 換筆記本／標籤／排序／篩選時回到頂端（分頁載入不算換清單） */
watch(
  () => props.resetKey,
  async () => {
    requestedAtLen = -1
    thumbGenFailed.value = {}
    thumbAllFailed.value = {}
    await nextTick()
    if (scroller.value) scroller.value.scrollTop = 0
  }
)

// ── 捲到底自動載入下一頁 ──────────────────────────────────

/** 距離底部多少 px 內就預先載入，讓使用者感覺不到斷點 */
const AUTO_LOAD_THRESHOLD = 200
/** 記錄「已針對哪個長度的清單請求過下一頁」，避免連續 scroll 事件重複請求 */
let requestedAtLen = -1

function requestMore(): boolean {
  if (!props.hasMore || props.loadingMore || props.loading) return false
  if (requestedAtLen === props.notes.length) return false
  requestedAtLen = props.notes.length
  emit('load-more')
  return true
}

function maybeAutoLoad() {
  const el = scroller.value
  if (!el) return
  const distance = el.scrollHeight - el.scrollTop - el.clientHeight
  if (distance > AUTO_LOAD_THRESHOLD) return
  requestMore()
}

useEventListener(scroller, 'scroll', maybeAutoLoad, { passive: true })
// 手指一滑就開始捲動：捲動中不該觸發長按
useEventListener(scroller, 'scroll', onRowPointerEnd, { passive: true })

// 清單還填不滿一屏（捲不動）時也要續載，直到撐滿可視範圍
watch(
  () => [props.notes, props.hasMore, props.loading],
  async () => {
    await nextTick()
    maybeAutoLoad()
  }
)

// ── 搜尋命中定位（需處理「命中還沒被載入」的情況）───────────

let pendingHighlight = ''
let highlightPages = 0

async function ensureHighlightVisible() {
  const path = pendingHighlight
  if (!path) return

  const idx = props.notes.findIndex((n) => n.path === path)
  if (idx >= 0) {
    await nextTick()
    scrollToIndex(idx)
    pendingHighlight = ''
    highlightPages = 0
    return
  }

  // 資料還在換頁／載入中：等下一次 notes 變動再試
  if (props.loading) return

  // 命中落在尚未載入的頁：自動續載（有上限，避免失控）
  if (highlightPages < MAX_HIGHLIGHT_PAGES) {
    highlightPages += 1
    requestMore()
    return
  }

  // 找不到就放棄（可能已被刪除、或不在目前工作區）
  pendingHighlight = ''
  highlightPages = 0
}

// 先清空再設定時也要能重新觸發，故直接監聽 highlightPath
watch(
  () => props.highlightPath,
  (path) => {
    pendingHighlight = path ?? ''
    highlightPages = 0
    void ensureHighlightVisible()
  },
  { immediate: true }
)

// 清單內容變動（載入完成／續載成功）時再嘗試定位
watch(
  () => [props.notes, props.loading],
  () => {
    void ensureHighlightVisible()
  }
)

// computed：選單在開啟時才取值，切換語系後再打開就是新語言
const sortOptions = computed(() => [
  { label: t('list.sort.modifiedDesc'), key: 'modified:desc' },
  { label: t('list.sort.modifiedAsc'), key: 'modified:asc' },
  { label: t('list.sort.createdDesc'), key: 'created:desc' },
  { label: t('list.sort.titleAsc'), key: 'title:asc' },
  { label: t('list.sort.titleDesc'), key: 'title:desc' }
])

function handleSortSelect(key: string) {
  const [by, dir] = key.split(':') as ['modified' | 'created' | 'title', 'asc' | 'desc']
  emit('change-sort', { sortBy: by, sortDir: dir })
}

function shortDate(value: string): string {
  const text = (value || '').trim()
  if (!text) return ''
  return text.slice(0, 10)
}

function isChecked(path: string): boolean {
  return (props.checkedPaths ?? []).includes(path)
}

/** 座標是否落在該列露出的刪除鈕上（WebView 在 transform 後有時會把點擊判給列） */
function isOverSwipeAction(clientX: number, clientY: number, rowEl: EventTarget | null): boolean {
  if (!(rowEl instanceof HTMLElement)) return false
  const btn = rowEl.closest('.note-row-wrap')?.querySelector('.note-row__swipe-action')
  if (!(btn instanceof HTMLElement)) return false
  const r = btn.getBoundingClientRect()
  // 略放大命中區：拇指常擦到鈕緣，WKWebView 又容易把第一次點判給平移後的列
  const pad = 10
  return (
    clientX >= r.left - pad &&
    clientX <= r.right + pad &&
    clientY >= r.top - pad &&
    clientY <= r.bottom + pad
  )
}

function onRowClick(event: MouseEvent, note: NoteSummary) {
  const overDelete =
    swipedPath.value === note.path &&
    isOverSwipeAction(event.clientX, event.clientY, event.currentTarget)
  // 長按／左滑鬆手後常會補一個合成 click。一般要吞掉，但若命中已露出的刪除區
  // 就不能吞——否則「左滑 → 點刪除」常常要點兩下才跳出確認框。
  if (suppressClickUntil > Date.now()) {
    suppressClickUntil = 0
    if (overDelete) {
      onSwipeAction(note)
      return
    }
    return
  }
  suppressClickUntil = 0
  // 這一列正露出「刪除」
  if (swipedPath.value === note.path) {
    // 點在紅鈕區卻被命中到列：當成刪除，不要收成「取消」
    if (overDelete) {
      onSwipeAction(note)
      return
    }
    // 點卡片本身＝收回，不要順手把筆記打開
    swipedPath.value = ''
    return
  }
  if (props.readonly) {
    emit('select', note, { ctrl: false, shift: false })
    return
  }
  emit('select', note, { ctrl: event.ctrlKey || event.metaKey, shift: event.shiftKey })
}

// ── 手勢：長按＝複選、左滑＝露出刪除 ─────────────────────────
/** 按住多久算長按；太短會和點擊打架，太長像卡住 */
const LONG_PRESS_MS = 450
/** 指頭移動超過這個距離就判斷成「要滑動／要捲動」，不再算長按 */
const LONG_PRESS_MOVE_TOLERANCE = 10
/** 長按後多長時間內的 click 視為「手指離開的副產品」 */
const POST_LONG_PRESS_CLICK_WINDOW_MS = 700
/** 左滑展開後，短暫吞掉「鬆手合成 click」；太長會讓很快點刪除被當成無效 */
const POST_SWIPE_OPEN_CLICK_WINDOW_MS = 280
/** 展開後多久才接受刪除（避免手指停在紅鈕上鬆手就誤開確認框） */
const SWIPE_ACTION_ARM_MS = 220
/** 左滑露出「刪除」的寬度（px） */
const SWIPE_ACTION_WIDTH = 84
/** 手勢方向判定：橫向位移要大於縱向的這個倍數，才當成左滑（避免斜著捲動時誤觸） */
const SWIPE_AXIS_RATIO = 1.4

let longPressTimer: ReturnType<typeof setTimeout> | null = null
let longPressStart = { x: 0, y: 0 }
let suppressClickUntil = 0
/** 這一列刪除鈕何時展開（0＝未展開），用來擋展開當下的誤觸 */
let swipeOpenedAt = 0

/** 目前露出「刪除」的那一列（一次只允許一列） */
const swipedPath = ref('')
/** 正在被手指拖著的列與位移；放手後歸零，改由 swipedPath 決定最終位置 */
const dragPath = ref('')
const dragDx = ref(0)

let swipeStart = { x: 0, y: 0, base: 0 }
let swipeAxis: 'none' | 'horizontal' | 'vertical' = 'none'
/** 記錄明確按下刪除鈕（或其命中區）的手勢，區分「真的點刪除」與「左滑鬆手殘留 click」 */
let swipeActionDown: { path: string; pointerId: number; x: number; y: number } | null = null
const SWIPE_TAP_MOVE_TOLERANCE = 24

/** 展開刪除鈕時列的位移：LTR 往左（負）、RTL 往右（正） */
function swipeOpenDx() {
  return isRtl.value ? SWIPE_ACTION_WIDTH : -SWIPE_ACTION_WIDTH
}

function clearLongPress() {
  if (longPressTimer) {
    clearTimeout(longPressTimer)
    longPressTimer = null
  }
}

function onRowPointerDown(event: PointerEvent, note: NoteSummary) {
  if (props.readonly || event.button !== 0) return
  // 滑動刪除只給觸控；滑鼠拖曳在部分桌機也會觸發 pointermove，會和「拖到筆記本」打架
  const touch = event.pointerType === 'touch' || event.pointerType === 'pen'
  if (!touch) return
  // 動到別列時先把上一列收回來
  if (swipedPath.value && swipedPath.value !== note.path) swipedPath.value = ''
  // 已展開且點在紅鈕區（WebKit 在 transform 後有時把命中判給列）：
  // 記下這次明確按下，放手時直接走刪除，不必賭瀏覽器會不會補發 click
  if (
    swipedPath.value === note.path &&
    isOverSwipeAction(event.clientX, event.clientY, event.currentTarget)
  ) {
    swipeActionDown = {
      path: note.path,
      pointerId: event.pointerId,
      x: event.clientX,
      y: event.clientY
    }
    return
  }
  dragPath.value = note.path
  swipeStart = {
    x: event.clientX,
    y: event.clientY,
    base: swipedPath.value === note.path ? swipeOpenDx() : 0
  }
  dragDx.value = swipeStart.base
  swipeAxis = 'none'

  longPressStart = { x: event.clientX, y: event.clientY }
  clearLongPress()
  longPressTimer = setTimeout(() => {
    longPressTimer = null
    suppressClickUntil = Date.now() + POST_LONG_PRESS_CLICK_WINDOW_MS
    // 觸覺回饋：讓使用者知道「選取了」而不是「開啟了」（Android 才有）
    navigator.vibrate?.(15)
    emit('long-press', note)
  }, LONG_PRESS_MS)

  // 抓住整段手勢：不然列被推開後手指會落在列外面，pointerup 收不到，
  // 列就卡在「滑到一半」的位置。
  try {
    ;(event.currentTarget as HTMLElement | null)?.setPointerCapture?.(event.pointerId)
  } catch {
    // 少數 WebView 會對已失效的 pointerId 拋錯，忽略即可（放手時一樣會收到 pointerup）
  }
}

function onRowPointerMove(event: PointerEvent) {
  if (!dragPath.value) return
  const dx = event.clientX - swipeStart.x
  const dy = event.clientY - swipeStart.y

  if (swipeAxis === 'none') {
    if (Math.abs(dx) <= LONG_PRESS_MOVE_TOLERANCE && Math.abs(dy) <= LONG_PRESS_MOVE_TOLERANCE) return
    swipeAxis = Math.abs(dx) > Math.abs(dy) * SWIPE_AXIS_RATIO ? 'horizontal' : 'vertical'
    // 只要手指開始移動就不是長按了；橫向滑動更不能讓放手後的 click 開筆記
    clearLongPress()
    if (swipeAxis === 'horizontal') {
      suppressClickUntil = Date.now() + POST_LONG_PRESS_CLICK_WINDOW_MS
      navigator.vibrate?.(8)
    }
  }

  if (swipeAxis !== 'horizontal') return
  // LTR：往左拉展開；RTL：往右拉展開（刪除鈕在 inline-end）
  const next = swipeStart.base + dx
  dragDx.value = isRtl.value
    ? Math.max(0, Math.min(SWIPE_ACTION_WIDTH, next))
    : Math.min(0, Math.max(-SWIPE_ACTION_WIDTH, next))
}

function onRowPointerEnd(event?: PointerEvent, note?: NoteSummary) {
  clearLongPress()
  // 若此次手勢是在已展開列的紅鈕區按下（被 WebKit 誤判到列），放手時直接觸發刪除
  if (
    event &&
    note &&
    swipeActionDown &&
    swipeActionDown.path === note.path &&
    swipeActionDown.pointerId === event.pointerId
  ) {
    const down = swipeActionDown
    swipeActionDown = null
    if (event.type === 'pointerup' && swipedPath.value === note.path) {
      const dist = Math.hypot(event.clientX - down.x, event.clientY - down.y)
      if (dist <= SWIPE_TAP_MOVE_TOLERANCE) {
        onSwipeAction(note, true)
      }
    }
    return
  }
  const path = dragPath.value
  if (!path) return
  const opened =
    swipeAxis === 'horizontal' && Math.abs(dragDx.value) > SWIPE_ACTION_WIDTH / 2
  if (swipeAxis === 'horizontal') {
    // 拉過一半就停在展開位置，否則彈回
    swipedPath.value = opened ? path : ''
    swipeOpenedAt = opened ? Date.now() : 0
  }
  // 慢滑鬆手時手指常停在紅鈕上方：那一下合成 click 要擋掉，但窗口別太長，
  // 否則使用者立刻點刪除會被吞成「要點兩下」。
  if (opened) {
    suppressClickUntil = Date.now() + POST_SWIPE_OPEN_CLICK_WINDOW_MS
  }
  dragPath.value = ''
  dragDx.value = 0
  swipeAxis = 'none'
  if (event?.currentTarget instanceof HTMLElement && event.pointerId != null) {
    try {
      if (event.currentTarget.hasPointerCapture?.(event.pointerId)) {
        event.currentTarget.releasePointerCapture(event.pointerId)
      }
    } catch {
      // ignore
    }
  }
}

function swipeStyle(path: string): Record<string, string> | undefined {
  if (dragPath.value !== path) return undefined
  // 拖曳中即時跟手，放開後交給 .is-swiped 的 transition 做彈性收放
  return { transform: `translateX(${dragDx.value}px)`, transition: 'none' }
}

/** 避免列與紅鈕兩邊都判到時，刪除確認開兩次 */
let swipeActionLockUntil = 0

/**
 * 按下露出的「刪除」：先收回這一列再交給父層確認。
 * 確認框延後一點再開，避免同一個 touch 的後續 click 點到「取消」。
 * 紅鈕另接 pointerup 當備援（部分 WebView 在 translate 後第一次只送 pointerup、丟 click）。
 */
function onSwipeAction(note: NoteSummary, fromExplicitTap = false) {
  const now = Date.now()
  if (now < swipeActionLockUntil) return
  // 非明確點擊（例如左滑鬆手殘留的合成 click）：展開當下短時間內擋掉，避免誤開確認框
  if (!fromExplicitTap && swipeOpenedAt > 0 && now - swipeOpenedAt < SWIPE_ACTION_ARM_MS) return
  swipeActionLockUntil = now + 600
  swipeActionDown = null
  swipedPath.value = ''
  swipeOpenedAt = 0
  suppressClickUntil = 0
  window.setTimeout(() => emit('delete-note', note), 40)
}

function onSwipeActionPointerDown(event: PointerEvent, note: NoteSummary) {
  if (event.button !== 0 && event.pointerType !== 'touch' && event.pointerType !== 'pen') return
  if (swipedPath.value !== note.path) return
  swipeActionDown = {
    path: note.path,
    pointerId: event.pointerId,
    x: event.clientX,
    y: event.clientY
  }
}

function onSwipeActionTouchEnd(event: TouchEvent, note: NoteSummary) {
  const down = swipeActionDown
  swipeActionDown = null
  if (swipedPath.value !== note.path) return
  const t = event.changedTouches?.[0]
  if (down && down.path === note.path && t) {
    const dist = Math.hypot(t.clientX - down.x, t.clientY - down.y)
    if (dist > SWIPE_TAP_MOVE_TOLERANCE) return
  }
  onSwipeAction(note, true)
}

function onSwipeActionPointerUp(event: PointerEvent, note: NoteSummary) {
  if (event.button !== 0 && event.pointerType !== 'touch' && event.pointerType !== 'pen') return
  const down = swipeActionDown
  swipeActionDown = null
  if (swipedPath.value !== note.path) return
  if (down && down.path === note.path && down.pointerId === event.pointerId) {
    const dist = Math.hypot(event.clientX - down.x, event.clientY - down.y)
    if (dist > SWIPE_TAP_MOVE_TOLERANCE) return
    onSwipeAction(note, true)
    return
  }
  onSwipeAction(note)
}

function onSwipeActionPointerCancel() {
  swipeActionDown = null
}

// 換清單或刪掉某一列之後，展開狀態不該指向已不存在的路徑（否則會卡在「永遠展開」）
watch(
  () => [props.resetKey, props.notes] as const,
  ([, list]) => {
    if (swipedPath.value && !list.some((n) => n.path === swipedPath.value)) {
      swipedPath.value = ''
      swipeOpenedAt = 0
    }
  }
)

watch(swipedPath, (path) => {
  if (!path) swipeOpenedAt = 0
})

/** 自訂拖曳幽靈：避免 WebView2 把整張筆記卡當預覽（Linux WebKit 預設較淡，兩邊看起來像兩套 UI） */
let dragGhostEl: HTMLElement | null = null

function clearDragGhost() {
  dragGhostEl?.remove()
  dragGhostEl = null
}

function mountDragGhost(label: string): HTMLElement {
  clearDragGhost()
  const ghost = document.createElement('div')
  ghost.textContent = label
  Object.assign(ghost.style, {
    position: 'fixed',
    top: '-1000px',
    left: '-1000px',
    zIndex: '2147483647',
    padding: '8px 14px',
    borderRadius: '10px',
    background: '#059669',
    color: '#fff',
    fontSize: '13px',
    fontWeight: '600',
    fontFamily: 'inherit',
    lineHeight: '1.2',
    boxShadow: '0 10px 28px rgba(15, 23, 42, 0.28)',
    maxWidth: '240px',
    overflow: 'hidden',
    textOverflow: 'ellipsis',
    whiteSpace: 'nowrap',
    pointerEvents: 'none'
  } as CSSStyleDeclaration)
  document.body.appendChild(ghost)
  dragGhostEl = ghost
  return ghost
}

function onDragStart(event: DragEvent, note: NoteSummary) {
  if (props.readonly || !event.dataTransfer) {
    event.preventDefault()
    return
  }
  // 拖曳的是已複選的其中一則時，整批一起移動
  const paths = isChecked(note.path) && (props.checkedPaths?.length ?? 0) > 1 ? [...(props.checkedPaths ?? [])] : [note.path]
  // 先寫記憶體：WebView2 上自訂 MIME 的 setData 常拋錯；同頁 drop 靠這份狀態
  beginNoteDrag(paths)
  event.dataTransfer.effectAllowed = 'move'
  const label = paths.length > 1 ? t('list.dragCount', { count: paths.length }) : note.title
  // 必須先成功寫入至少一種標準類型，否則 Edge／WebView2 會直接取消拖放
  try {
    event.dataTransfer.setData('text/plain', label)
  } catch {
    endNoteDrag()
    event.preventDefault()
    return
  }
  try {
    event.dataTransfer.setData(NOTE_DRAG_MIME, JSON.stringify(paths))
  } catch {
    // 自訂類型失敗可忽略；FolderTree 用 beginNoteDrag 狀態接
  }
  // 小綠標取代整卡幽靈；setDragImage 失敗就退回引擎預設
  try {
    const ghost = mountDragGhost(label)
    event.dataTransfer.setDragImage(ghost, 16, 16)
  } catch {
    clearDragGhost()
  }
}

function onDragEnd() {
  endNoteDrag()
  clearDragGhost()
}

function onRowKeydown(event: KeyboardEvent, note: NoteSummary) {
  if (event.key !== 'Enter' && event.key !== ' ') return
  event.preventDefault()
  emit('select', note, { ctrl: event.ctrlKey || event.metaKey, shift: event.shiftKey })
}

function shortNotebook(path: string): string {
  if (!path) return ''
  const parts = path.split('/')
  return parts[parts.length - 1]
}
</script>

<template>
  <div class="note-list">
    <div class="note-list__head">
      <div class="note-list__title-row">
        <div class="min-w-0">
          <h2 class="note-list__title">{{ title }}</h2>
          <p class="note-list__count">
            <template v-if="hasMore">{{ t('list.countOf', { shown: notes.length, total }) }}</template>
            <template v-else>{{ t('list.count', { total }) }}</template>
          </p>
        </div>
        <div class="note-list__actions">
          <NTooltip v-if="canShare && !readonly" :disabled="!shareDisabled">
            <template #trigger>
              <span class="inline-flex">
                <button
                  type="button"
                  class="icon-btn"
                  :class="shareDisabled ? 'opacity-40 cursor-not-allowed' : ''"
                  :disabled="shareDisabled"
                  :title="shareDisabled ? '' : t('list.shareTip')"
                  :aria-disabled="shareDisabled ? 'true' : undefined"
                  @click="shareDisabled ? undefined : emit('share')"
                >
                  <Share2 class="w-4 h-4" />
                </button>
              </span>
            </template>
            {{ shareDisabledReason || t('list.shareUnavailable') }}
          </NTooltip>
          <NDropdown :options="sortOptions" trigger="click" @select="handleSortSelect">
            <button type="button" class="icon-btn" :title="t('list.sort')">
              <ArrowUpDown class="w-4 h-4" />
            </button>
          </NDropdown>
          <button v-if="!readonly" type="button" class="primary-btn" @click="emit('create-note')">
            <Plus class="w-3.5 h-3.5" />
            <span>{{ t('list.newNote') }}</span>
          </button>
        </div>
      </div>
      <div ref="filterSearchRef" class="note-list__search">
        <Search class="w-3.5 h-3.5" />
        <input
          :value="filterText"
          type="text"
          :placeholder="t('list.filterPlaceholder')"
          @focus="emit('filter-focus', filterSearchRef)"
          @input="
            emit('update:filterText', ($event.target as HTMLInputElement).value);
            emit('filter-focus', filterSearchRef)
          "
          @keydown="emit('filter-keydown', $event)"
        />
      </div>
    </div>

    <div v-if="!readonly && (checkedPaths?.length ?? 0) > 0" class="bulk-bar">
      <span>{{ t('list.selectedCount', { count: checkedPaths?.length ?? 0 }) }}</span>
      <div class="bulk-bar__actions">
        <button type="button" class="bulk-bar__btn" @click="emit('bulk-move')">
          <FolderInput class="w-3.5 h-3.5" />
          {{ t('list.bulkMove') }}
        </button>
        <button type="button" class="bulk-bar__btn danger" @click="emit('bulk-delete')">{{ t('list.moveToTrash') }}</button>
        <button type="button" class="bulk-bar__btn" @click="emit('clear-selection')">{{ t('list.clearSelection') }}</button>
      </div>
    </div>

    <div v-bind="containerProps" class="note-list__body" :style="{ overflowY: 'scroll' }">
      <div v-if="loading" class="note-list__empty">
        <NSpin size="medium" />
      </div>
      <div v-else-if="notes.length === 0" class="note-list__empty">
        <FileText class="w-8 h-8 opacity-40" />
        <p>{{ t('list.empty') }}</p>
      </div>

      <!-- 虛擬滾動：只渲染可視範圍 ± overscan -->
      <div v-else v-bind="wrapperProps">
        <div
          v-for="row in virtualRows"
          :key="row.data.path"
          class="note-row-wrap"
          :class="{
            'is-swiped': swipedPath === row.data.path,
            'is-dragging': dragPath === row.data.path,
            // 只有真的橫滑位移時才露出紅底，避免圓角抗鋸齒漏色／點一下閃紅
            'is-swipe-revealed':
              swipedPath === row.data.path ||
              (dragPath === row.data.path && Math.abs(dragDx) > 1)
          }"
        >
          <!-- 左滑後從右側露出；沒有包在列的按鈕裡（按鈕不可嵌套），所以是兄弟節點 -->
          <button
            v-if="!readonly"
            type="button"
            class="note-row__swipe-action"
            :aria-label="t('list.swipeDeleteAria', { title: row.data.title })"
            tabindex="-1"
            @pointerdown.stop="onSwipeActionPointerDown($event, row.data)"
            @touchend.stop.prevent="onSwipeActionTouchEnd($event, row.data)"
            @pointerup.stop="onSwipeActionPointerUp($event, row.data)"
            @pointercancel.stop="onSwipeActionPointerCancel"
            @click.stop.prevent="onSwipeAction(row.data)"
          >
            <Trash2 class="w-4 h-4" />
            <span>{{ t('list.delete') }}</span>
          </button>
          <!--
            用 div[role=button] 而非 <button>：Chromium／WebView2 對 button[draggable]
            的原生拖放支援不完整（常常拖不起來）。鍵盤仍用 Enter／Space 開啟。
          -->
          <div
            role="button"
            tabindex="0"
            class="note-row"
            :data-path="row.data.path"
            :class="{
              // 複選進行中：關掉「目前開啟」高亮，避免跟 is-checked 長得一樣，看起來像選了兩則、數字卻是 1
              'is-active': props.selectedPath === row.data.path && !(checkedPaths?.length),
              'is-checked': isChecked(row.data.path),
              'is-search-hit': !!highlightPath && highlightPath === row.data.path
            }"
            :style="swipeStyle(row.data.path)"
            :draggable="readonly ? undefined : true"
            :title="readonly ? row.data.title : t('list.rowTitleHint')"
            @click="onRowClick($event, row.data)"
            @keydown="onRowKeydown($event, row.data)"
            @pointerdown="onRowPointerDown($event, row.data)"
            @pointermove="onRowPointerMove"
            @pointerup="onRowPointerEnd($event, row.data)"
            @pointercancel="onRowPointerEnd($event, row.data)"
            @dragstart="onDragStart($event, row.data)"
            @dragend="onDragEnd"
          >
            <span class="note-row__main">
              <span class="note-row__title-row">
                <Lock v-if="row.data.isPrivate" class="note-row__lock" />
                <span class="note-row__title">{{ row.data.title }}</span>
                <button
                  v-if="!readonly"
                  type="button"
                  class="note-row__star"
                  :class="{ 'is-on': row.data.starred }"
                  :title="row.data.starred ? t('list.unstar') : t('list.star')"
                  :aria-label="row.data.starred ? t('list.unstar') : t('list.star')"
                  @click.stop="emit('toggle-star', row.data)"
                  @pointerdown.stop
                  @pointerup.stop
                >
                  <Star class="w-3.5 h-3.5" :class="row.data.starred ? 'fill-current' : ''" />
                </button>
              </span>
              <span class="note-row__excerpt">{{ row.data.excerpt || t('list.noContent') }}</span>
              <span class="note-row__meta">
                <span v-if="row.data.notebook" class="note-row__nb">{{ shortNotebook(row.data.notebook) }}</span>
                <time class="note-row__date">{{ shortDate(row.data.modified || row.data.created) }}</time>
              </span>
            </span>
            <span class="note-row__thumb" aria-hidden="true">
              <img
                v-if="thumbSrc(row.data)"
                class="note-row__thumb-img"
                :src="thumbSrc(row.data)!"
                alt=""
                draggable="false"
                loading="lazy"
                decoding="async"
                @error="onThumbError(row.data)"
              />
              <span v-else class="note-row__thumb-ph">
                <FileText class="w-5 h-5 opacity-40" />
              </span>
            </span>
          </div>
        </div>
      </div>
    </div>

    <!-- 分頁載入放在捲動區外，不干擾虛擬滾動的總高度計算 -->
    <div v-if="hasMore && !loading" class="note-list__footer">
      <button type="button" class="load-more-btn" :disabled="loadingMore" @click="requestMore()">
        <NSpin v-if="loadingMore" :size="12" />
        <span v-if="loadingMore">{{ t('common.loading') }}</span>
        <span v-else>{{ t('list.loadMoreHint', { count: Math.max(total - notes.length, 0) }) }}</span>
      </button>
    </div>
  </div>
</template>

<style scoped>
.note-list {
  height: 100%;
  display: flex;
  flex-direction: column;
  background: var(--ws-list);
  color: var(--ws-text);
}
.note-list__head {
  padding: 14px 14px 10px;
  border-bottom: 1px solid rgba(63, 58, 52, 0.08);
}
.note-list__title-row,
.note-list__actions,
.note-list__search {
  display: flex;
  align-items: center;
}
.note-list__title-row {
  justify-content: space-between;
  gap: 8px;
}
.note-list__title {
  font-size: 15px;
  font-weight: 650;
  letter-spacing: -0.01em;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.note-list__count {
  margin-top: 1px;
  font-size: 12px;
  color: var(--ws-muted);
}
.note-list__actions {
  gap: 6px;
  flex-shrink: 0;
}
.icon-btn,
.primary-btn {
  height: 30px;
  border-radius: 8px;
  cursor: pointer;
}
.icon-btn {
  width: 30px;
  display: grid;
  place-items: center;
  color: var(--ws-nb);
  background: transparent;
}
.icon-btn:hover {
  background: rgba(63, 58, 52, 0.06);
}
.primary-btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 0 10px;
  background: var(--ws-accent, #00a82d);
  color: white;
  font-size: 12px;
  font-weight: 600;
}
.primary-btn:hover {
  background: var(--ws-accent-hover, #008f26);
}
.note-list__search {
  margin-top: 10px;
  gap: 8px;
  height: 34px;
  padding: 0 10px;
  border-radius: 9px;
  background: var(--ws-input);
  border: 1px solid rgba(63, 58, 52, 0.08);
  color: var(--ws-muted);
}
.note-list__search input {
  width: 100%;
  border: 0;
  outline: none;
  background: transparent;
  font-size: 13px;
  color: inherit;
}
.note-list__body {
  flex: 1;
  min-height: 0;
  /* 列表左右 gutter 交給每列 wrap，這裡只留上下一點，避免雙重 padding */
  padding: 4px 0 8px;
}
.note-list__empty {
  height: 180px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  color: #8a8175;
  font-size: 13px;
}
/*
 * wrap 高度 = ROW_HEIGHT（虛擬列表硬約束）。
 * 上下／左右 padding 當卡片間距與邊距；刪除鈕要對齊同一 inset，才不會漏色。
 */
.note-row-wrap {
  position: relative;
  height: 100px;
  padding: 6px 12px;
  overflow: hidden;
  box-sizing: border-box;
}
.note-row {
  position: relative;
  z-index: 1;
  width: 100%;
  height: 100%;
  margin: 0;
  padding: 12px 14px;
  border: 0;
  border-radius: 10px;
  /*
   * 不透明底色蓋住後面的刪除鈕；hover／選取用 ::before 疊色。
   */
  background-color: var(--ws-row-active, #fff);
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.06), 0 0 0 1px rgba(0, 0, 0, 0.05);
  text-align: start;
  cursor: pointer;
  display: flex;
  flex-direction: row;
  align-items: center;
  gap: 14px;
  overflow: hidden;
  user-select: none;
  -webkit-user-drag: element;
  touch-action: pan-y;
  transition: transform 180ms ease;
  box-sizing: border-box;
  color: inherit;
  font: inherit;
  outline: none;
}
.note-row[draggable='true'] {
  cursor: grab;
}
.note-row[draggable='true']:active {
  cursor: grabbing;
}
.note-row:focus-visible {
  outline: 2px solid var(--ws-accent, #00a82d);
  outline-offset: 2px;
}
.note-row::before {
  content: '';
  position: absolute;
  inset: 0;
  z-index: -1;
  border-radius: inherit;
  pointer-events: none;
  background: transparent;
  transition: background-color 120ms ease;
}
.note-row-wrap.is-swiped .note-row {
  transform: translateX(-84px);
}
/*
 * 整段選擇器包進 :global(...)：若寫成 `:global([dir=rtl]) .note-row…`，
 * Vue scoped 編譯會丟掉後面的子孫選擇器，變成 `[dir=rtl] { transform:… }`，
 * 連 <html>／#app 都被 translateX(84px) 推歪（設定頁右側裁切就是這個）。
 */
:global([dir='rtl'] .note-row-wrap.is-swiped .note-row) {
  transform: translateX(84px);
}
.note-row__swipe-action {
  position: absolute;
  /* 與 wrap padding 對齊，紅底剛好落在卡片範圍內 */
  top: 6px;
  bottom: 6px;
  inset-inline-end: 12px;
  /* 拖曳期間在卡片底下；展開（.is-swiped）後抬到最上層避免 WebKit 命中異常 */
  z-index: 0;
  width: 84px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 2px;
  border: 0;
  border-radius: 14px;
  background: #e11d48;
  color: #fff;
  font-size: 11px;
  font-weight: 600;
  cursor: pointer;
  opacity: 0;
  visibility: hidden;
  pointer-events: none;
  /* 防止 iPhone 拇指點擊時微動被捲動器搶走變成 pointercancel */
  touch-action: none;
}
.note-row-wrap.is-swipe-revealed .note-row__swipe-action {
  opacity: 1;
  visibility: visible;
  /* 露出期間就能點：不要等 is-swiped（鬆手後下一幀才套上），否則第一次點常落空 */
  pointer-events: auto;
}
.note-row-wrap.is-swiped .note-row__swipe-action {
  z-index: 2;
}
.note-row-wrap.is-swiped .note-row {
  /* 展開後列不要蓋住紅鈕的命中測試 */
  z-index: 0;
}
.note-row__swipe-action:active {
  background: #be123c;
}
.note-row.is-search-hit::before,
.note-row.is-search-hit.is-active::before {
  background-color: rgba(250, 204, 21, 0.28);
  box-shadow: inset 3px 0 0 #f59e0b;
  animation: search-hit-pulse 1.4s ease-out 1;
}
:global([dir='rtl'] .note-row.is-search-hit::before),
:global([dir='rtl'] .note-row.is-search-hit.is-active::before) {
  box-shadow: inset -3px 0 0 #f59e0b;
}
:global(.dark) .note-row.is-search-hit::before,
:global(.dark) .note-row.is-search-hit.is-active::before {
  background-color: rgba(250, 204, 21, 0.2);
}
@keyframes search-hit-pulse {
  0% {
    background-color: rgba(250, 204, 21, 0.75);
  }
  100% {
    background-color: rgba(250, 204, 21, 0.28);
  }
}
.note-row.is-checked::before {
  background-color: color-mix(in srgb, var(--ws-accent, #00a82d) 12%, transparent);
  box-shadow: inset 3px 0 0 var(--ws-accent, #00a82d);
}
:global([dir='rtl'] .note-row.is-checked::before) {
  box-shadow: inset -3px 0 0 var(--ws-accent, #00a82d);
}
.bulk-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 14px;
  font-size: 12.5px;
  background: var(--ws-accent, #00a82d);
  color: #fff;
}
.bulk-bar__actions {
  display: flex;
  gap: 6px;
}
.bulk-bar__btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  border: 0;
  border-radius: 6px;
  padding: 3px 8px;
  background: rgba(255, 255, 255, 0.18);
  color: #fff;
  font-size: 12px;
  cursor: pointer;
}
.bulk-bar__btn:hover {
  background: rgba(255, 255, 255, 0.3);
}
.bulk-bar__btn.danger {
  background: #e11d48;
}
.note-row:hover::before {
  background-color: var(--ws-row-hover);
}
.note-row.is-active::before {
  background-color: color-mix(in srgb, var(--ws-accent, #00a82d) 10%, transparent);
  box-shadow: inset 3px 0 0 var(--ws-accent, #00a82d);
}
:global([dir='rtl'] .note-row.is-active::before) {
  box-shadow: inset -3px 0 0 var(--ws-accent, #00a82d);
}
:global(.dark) .note-row.is-active::before {
  background-color: color-mix(in srgb, var(--ws-accent, #00a82d) 22%, transparent);
}
.note-row__main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  justify-content: center;
  gap: 5px;
  padding-block: 1px;
}
.note-row__title-row,
.note-row__meta {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.note-row__lock {
  width: 14px;
  height: 14px;
  flex-shrink: 0;
  color: #d97706;
}
.note-row__title,
.note-row__excerpt {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.note-row__title {
  flex: 1;
  font-size: 15px;
  font-weight: 650;
  letter-spacing: -0.01em;
  line-height: 1.25;
  color: var(--ws-title);
}
.note-row__star {
  flex-shrink: 0;
  display: grid;
  place-items: center;
  width: 26px;
  height: 26px;
  margin-inline-end: -4px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--ws-muted, #a8a29e);
  cursor: pointer;
  /* 觸控：避免被列的 swipe／長按搶走；並略放大可點區 */
  touch-action: manipulation;
  -webkit-tap-highlight-color: transparent;
  position: relative;
  z-index: 2;
}
.note-row__star::before {
  content: '';
  position: absolute;
  inset: -8px;
}
.note-row__star.is-on {
  color: #f59e0b;
}
.note-row__star:hover {
  background: rgba(245, 158, 11, 0.12);
  color: #f59e0b;
}
.note-row__excerpt {
  font-size: 13px;
  line-height: 1.3;
  color: var(--ws-muted);
}
.note-row__meta {
  font-size: 12px;
  line-height: 1.2;
  color: var(--ws-date);
}
.note-row__nb {
  flex-shrink: 1;
  min-width: 0;
  max-width: 46%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--ws-nb);
}
.note-row__nb::after {
  content: '·';
  margin-inline: 6px;
  color: var(--ws-sep);
}
.note-row__date {
  flex-shrink: 0;
  font-variant-numeric: tabular-nums;
  color: var(--ws-date);
}
.note-row__thumb {
  flex-shrink: 0;
  width: 60px;
  height: 60px;
  border-radius: 10px;
  overflow: hidden;
  background: rgba(63, 58, 52, 0.06);
  box-shadow: inset 0 0 0 1px rgba(63, 58, 52, 0.06);
}
.note-row__thumb-img {
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
}
.note-row__thumb-ph {
  width: 100%;
  height: 100%;
  display: grid;
  place-items: center;
  color: var(--ws-muted, #8a8175);
  background: rgba(63, 58, 52, 0.04);
}
.note-list__footer {
  flex-shrink: 0;
  padding: 6px 12px;
  border-top: 1px solid rgba(63, 58, 52, 0.08);
}
.load-more-btn {
  width: 100%;
  height: 32px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--ws-muted);
  font-size: 12px;
  cursor: pointer;
}
.load-more-btn:hover:not(:disabled) {
  background: var(--ws-row-hover);
  color: var(--ws-title);
}
.load-more-btn:disabled {
  cursor: wait;
  opacity: 0.7;
}

/*
 * 行動端觸控目標：30px 的圖示鈕只有滑鼠點得準，拇指按下去常在隔壁。
 * 44px 是 iOS HIG 的最小值。
 */
@media (max-width: 639px) {
  .icon-btn {
    width: 44px;
    height: 44px;
  }
  .primary-btn {
    height: 44px;
    padding: 0 14px;
    font-size: 13px;
  }
  .note-list__head {
    padding: 12px 12px 8px;
  }
  /* 手機／窄螢幕拿掉「篩選這個清單」，統一由頂部下方的全文搜尋列負責 */
  .note-list__search {
    display: none;
  }
  .note-row-wrap {
    padding: 6px 10px;
  }
  .note-row__swipe-action {
    inset-inline-end: 10px;
  }
  .note-row {
    -webkit-user-select: none;
    user-select: none;
    -webkit-touch-callout: none;
  }
  .bulk-bar__btn {
    min-height: 36px;
    padding: 0.375rem 0.75rem;
  }
}
</style>
