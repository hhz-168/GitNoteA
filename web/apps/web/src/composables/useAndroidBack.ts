/**
 * 行動端「系統返回」語意堆疊（Android 實體／手勢返回；iOS 左邊緣右滑）。
 *
 * 預設 Tauri／WebView 會走瀏覽歷史（`canGoBack` → `goBack`），但行動端的
 * 「筆記詳情／側欄抽屜／對話框」都不在 URL 歷史裡——硬體返回會直接跳出工作台，
 * 或退到 `/setup`、`/settings` 等不該出現的頁面。
 *
 * 作法：原生攔截 → 呼叫 `window.__WEBNOTE_ANDROID_BACK__()` → 前端依「畫面上誰蓋在誰上面」
 * 由外往內拆一層（Naive 浮層 → 頁面覆蓋層 → 抽屜 → 詳情 → 次級路由）。
 * Android 回 `false` 時 `finish()`；iOS 棧底吞掉（不離開 App，見 `consumeDoubleBackToExit`）。
 */

export type AndroidBackHandler = () => boolean

const handlers: AndroidBackHandler[] = []

/** 註冊一層返回處理；回傳解除函式。後註冊的優先（LIFO）。 */
export function pushAndroidBackHandler(handler: AndroidBackHandler): () => void {
  handlers.push(handler)
  return () => {
    const i = handlers.lastIndexOf(handler)
    if (i >= 0) handlers.splice(i, 1)
  }
}

/** 由最上層往下試；任一層回 `true` 表示已消化這次返回。 */
export function runAndroidBackHandlers(): boolean {
  /*
   * 浮層永遠先關：對話框、下拉選單、彈出面板都掛在 body 最上層，
   * 但它們既不在 URL 歷史、也不在頁面的 ref 裡，只能靠呼叫端各自記得處理。
   * 實測（WSA）：開著主題選單按返回，會把背後的筆記關掉、選單還留著開。
   * 放在最前面，任何一層 handler 都不必再重複這條規則。
   */
  if (closeOpenOverlay()) return true
  for (let i = handlers.length - 1; i >= 0; i -= 1) {
    try {
      if (handlers[i]?.()) return true
    } catch {
      // 單層失敗不應讓返回整條掛掉
    }
  }
  return false
}

function isShown(el: Element | null): boolean {
  if (!el) return false
  const rect = el.getBoundingClientRect()
  if (rect.width <= 0 || rect.height <= 0) return false
  const style = getComputedStyle(el)
  return style.display !== 'none' && style.visibility !== 'hidden'
}

/**
 * 送出一次「Escape」。
 *
 * 一定要從「目前焦點所在的元素」出發，不能只打 window：
 * - Naive UI 的對話框把 keydown 綁在對話框節點上（焦點也在裡面），
 *   `window.dispatchEvent` 只會通知 window 的監聽者，到不了它；
 * - 附件燈箱綁在 `document` 上，window 也到不了。
 * 從元素發出會沿著冒泡路徑經過 document 再到 window，三種寫法都收得到。
 */
export function pressEscape(): void {
  const active = document.activeElement
  const target =
    (active instanceof HTMLElement ? active : null) ?? document.body ?? document.documentElement
  target.dispatchEvent(
    new KeyboardEvent('keydown', { key: 'Escape', code: 'Escape', bubbles: true, cancelable: true })
  )
}

/**
 * Naive 的浮層容器關閉後仍留在 DOM（`display: none`），而且是**多個**，
 * 所以不能只問 `querySelector` 抓到的第一個——要逐一看有沒有顯示中的。
 *
 * 另外必須同時認 `.n-modal`：`NModal`／`NDialog` 的 `.n-modal-container`
 * 外框實測是 0×0（尺寸由內層卡片決定），只看外框會漏掉整個對話框。
 */
function hasShownModal(): boolean {
  return [...document.querySelectorAll('.n-modal-container, .n-modal, .n-dialog')].some(isShown)
}

function hasShownFollower(): boolean {
  return [...document.querySelectorAll('.v-binder-follower-content > *')].some(isShown)
}

/**
 * 關掉最上層的 Naive 浮層，回傳是否有東西被關。
 *
 * 兩類浮層的關閉方式不同，不能一招打天下（都實測過）：
 * - 對話框／modal：Escape（要從焦點所在元素發出，見 `pressEscape`）。
 * - 下拉／彈出／Select：**Escape 完全無效**（NDropdown 不監聽），
 *   只有「點在自己外面」才會收；所以對 body 送一次完整的點擊事件序列。
 */
export function closeOpenOverlay(): boolean {
  if (hasShownModal()) {
    pressEscape()
    return true
  }
  if (!hasShownFollower()) return false
  const init = { bubbles: true, cancelable: true, view: window, button: 0 }
  for (const type of ['pointerdown', 'mousedown', 'mouseup', 'click']) {
    document.body.dispatchEvent(new MouseEvent(type, init))
  }
  return true
}

const EXIT_WINDOW_MS = 2000
let lastExitPromptAt = 0
let exitPromptHandler: ((message: string) => void) | null = null

/** 由 App 注入提示函式（naive-ui message），避免 composable 依賴 UI 套件。 */
export function setAndroidExitPrompt(handler: ((message: string) => void) | null): void {
  exitPromptHandler = handler
}

function isIosShell(): boolean {
  if (typeof window === 'undefined') return false
  if (window.__WEBNOTE_IOS__ === true) return true
  // 與 platform.ts 的 isIosApp 對齊：瀏覽器不要誤判。
  const native = Boolean(
    window.__WEBNOTE_NATIVE__ || window.__TAURI_INTERNALS__ || window.__TAURI__
  )
  if (!native) return false
  return /iPhone|iPad|iPod/i.test(window.navigator?.userAgent ?? '')
}

/**
 * 「再按一次離開」：兩秒內第二次回 `false`（交給 Android 原生 finish）；
 * 第一次回 `true` 並顯示提示。
 *
 * iOS 沒有「系統返回離開 App」的慣例（HIG 是 Home／上滑），邊緣滑回在棧底
 * 直接吞掉，不提示、不結束行程。
 */
export function consumeDoubleBackToExit(prompt: string): boolean {
  if (isIosShell()) return true
  const now = Date.now()
  if (now - lastExitPromptAt < EXIT_WINDOW_MS) {
    lastExitPromptAt = 0
    return false
  }
  lastExitPromptAt = now
  exitPromptHandler?.(prompt)
  return true
}

/** 有意義的導航發生時清掉「再按一次」計時，避免誤觸。 */
export function resetDoubleBackToExit(): void {
  lastExitPromptAt = 0
}

declare global {
  interface Window {
    /** 原生（MainActivity）evaluateJavascript 呼叫；回 true＝已處理，false＝離開 App */
    __WEBNOTE_ANDROID_BACK__?: () => boolean
  }
}

/** 把堆疊掛到 window，供 Kotlin 端呼叫。可重入。 */
export function installAndroidBackBridge(): void {
  window.__WEBNOTE_ANDROID_BACK__ = () => runAndroidBackHandlers()
}
