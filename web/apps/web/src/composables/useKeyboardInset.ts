import { onBeforeUnmount, onMounted } from 'vue'
import { isIosApp } from '@/platform'

/**
 * 行動端虛擬鍵盤的「讓位」量測。
 *
 * 為什麼需要自己算：Android 的 `AndroidManifest.xml` 是
 * `android:windowSoftInputMode="adjustNothing"`——鍵盤彈出時 WebView **不會**被縮小，
 * 所以 `100%` 版面完全不知道鍵盤存在：底部工具列、底部 sheet、游標所在行都會被鍵盤蓋住，
 * 使用者打字看不到自己打了什麼。`adjustResize` 也不理想（會連頂部狀態列一起重排，
 * 打字時整個版面抖動）。
 *
 * 做法：用 `visualViewport`（它才是「使用者看得到的區域」，會隨鍵盤縮小）算出
 * 鍵盤佔掉多少高度，寫進 CSS 變數 `--app-kb-inset`；版面只要在底部讓開這個量即可。
 *
 * - **iOS 不啟用**：WKWebView 會自己把焦點捲進可視區／配合鍵盤調整；再把
 *   `visualViewport` 差值寫進 `#app` 的 padding，會跟系統讓位疊加。IME 彈出動畫期間
 *   高度一幀一幀變大，再配上 `scrollIntoView({ behavior: 'smooth' })`，看起來就像
 *   版面卡卡地一點一點往上爬。
 * - 桌面上 `--app-kb-inset` 恆為 0（沒有 `visualViewport` 變化，或變化來自縮放）。
 * - 只在行動殼層呼叫（`isMobileApp()`），避免桌面瀏覽器 Ctrl+滾輪縮放時版面亂跳。
 */

/** 小於這個高度視為誤差（網址列、捲動造成的 1–2px 抖動），不要當成鍵盤 */
const MIN_KEYBOARD_PX = 80

export function useKeyboardInset() {
  // iOS 交給系統；這套量測是為 Android adjustNothing 設計的。
  if (isIosApp()) return

  let raf = 0
  let attached = false
  let lastInset = 0

  const scrollFocusedIntoView = () => {
    const el = document.activeElement as HTMLElement | null
    if (!el || el === document.body) return
    // 不要 smooth：鍵盤動畫期間多次觸發會疊成「慢慢往上爬」。
    el.scrollIntoView({ block: 'nearest', behavior: 'instant' })
  }

  const apply = (inset: number) => {
    if (inset === lastInset) return
    const opening = lastInset === 0 && inset > 0
    lastInset = inset
    const root = document.documentElement
    root.style.setProperty('--app-kb-inset', `${inset}px`)
    root.classList.toggle('kb-open', inset > 0)
    // 只在「鍵盤剛打開」時把游標拉進可視範圍；動畫過程中的中間值不要一直捲。
    if (opening) {
      requestAnimationFrame(scrollFocusedIntoView)
    }
  }

  const measure = () => {
    const vv = window.visualViewport
    if (!vv) {
      apply(0)
      return
    }
    // offsetTop 是「視覺視窗頂端相對版面」的位移；鍵盤吃掉的高度扣掉它才是實際遮住的部分
    const covered = window.innerHeight - vv.height - vv.offsetTop
    apply(covered > MIN_KEYBOARD_PX ? Math.round(covered) : 0)
  }

  const schedule = () => {
    if (raf) return
    raf = requestAnimationFrame(() => {
      raf = 0
      measure()
    })
  }

  onMounted(() => {
    const vv = window.visualViewport
    if (!vv || attached) return
    attached = true
    vv.addEventListener('resize', schedule)
    vv.addEventListener('scroll', schedule)
    // 殼層重啟／尺寸改變時也要重算
    window.addEventListener('resize', schedule)
    measure()
  })

  onBeforeUnmount(() => {
    const vv = window.visualViewport
    if (!vv) return
    vv.removeEventListener('resize', schedule)
    vv.removeEventListener('scroll', schedule)
    window.removeEventListener('resize', schedule)
    if (raf) cancelAnimationFrame(raf)
    attached = false
    apply(0)
  })
}
