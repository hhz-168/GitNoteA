import { onBeforeUnmount, onMounted } from 'vue'
import { useQueryClient } from '@tanstack/vue-query'
import { isMobileApp, resetApiBaseCache, waitForApiBase } from '@/platform'

/**
 * 行動端從背景回前景時，重新確認本機 API 仍可用。
 *
 * iOS 長時間在背景後，內嵌 Go 後端可能已死，但前端 `ensureApiReady` 仍快取著舊
 * `http://127.0.0.1:<port>`——點筆記會落到空白詳情（「從左側選擇一篇筆記」）、
 * 新增授權也會失敗。原生層會健檢／重啟並派發 `webnote:backend-resumed`；這裡負責
 * 清快取、再健檢，並讓 Vue Query 重抓資料。後端若已換埠並 reload WebView，本頁
 * 會被卸載，不必再處理。
 */
export function useForegroundResume() {
  // 呼叫端應以 `isMobileApp()` 閘門；此處仍防呆，但不在 hooks 之後 early-return。
  const queryClient = useQueryClient()
  if (!isMobileApp()) return

  let busy = false

  const revalidate = async (source: string) => {
    if (busy || document.visibilityState === 'hidden') return
    busy = true
    try {
      resetApiBaseCache()
      await waitForApiBase({ attempts: 8, intervalMs: 400, probeTimeoutMs: 1500 })
      await queryClient.invalidateQueries()
      console.info(`[webnote] 前景恢復 API 已就緒（${source}）`)
    } catch (err) {
      console.warn(`[webnote] 前景恢復 API 健檢失敗（${source}），稍後重載`, err)
      // 給原生 Stop＋Start 一點時間；仍失敗就整頁重來（與強制關閉再開等效）。
      window.setTimeout(() => {
        resetApiBaseCache()
        void waitForApiBase({ attempts: 6, intervalMs: 500, probeTimeoutMs: 1500 })
          .then(() => {
            void queryClient.invalidateQueries()
          })
          .catch(() => {
            window.location.reload()
          })
      }, 1200)
    } finally {
      busy = false
    }
  }

  const onVisibility = () => {
    if (document.visibilityState === 'visible') {
      void revalidate('visibilitychange')
    }
  }

  const onBackendResumed = () => {
    void revalidate('backend-resumed')
  }

  onMounted(() => {
    document.addEventListener('visibilitychange', onVisibility)
    window.addEventListener('webnote:backend-resumed', onBackendResumed)
  })

  onBeforeUnmount(() => {
    document.removeEventListener('visibilitychange', onVisibility)
    window.removeEventListener('webnote:backend-resumed', onBackendResumed)
  })
}
