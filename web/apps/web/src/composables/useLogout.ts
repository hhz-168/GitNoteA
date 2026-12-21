import { useDialog } from 'naive-ui'
import { useQueryClient } from '@tanstack/vue-query'
import { useRouter } from 'vue-router'
import type { GitStatusResponse } from '@webnote/shared-types'
import { useSessionStore } from '@/stores/session'
import { t } from '@/i18n'

/**
 * 統一的「登出」流程：確認對話框 → session.logoutAndDisconnect()（刪除伺服器 Token 並清 cookie）
 * → 清除 queryClient 快取 → 導向登入頁。不會刪除任何本地工作副本。
 *
 * 文案在**按下登出時**才用 `t()` 取，所以對話框一定跟著使用者當下的語言。
 *
 * @param getStatus 取得目前工作區 Git 狀態（可回傳 null/undefined 表示無法取得，將顯示通用提醒）
 * @param onBeforeLogout 使用者確認後、實際登出前的回呼（例如關閉面板）
 * @param redirectTo 登出後導向路徑；未指定時本機管理員 → /login/admin，其餘 → /login
 */
export function useLogout(
  getStatus?: () => GitStatusResponse | null | undefined,
  onBeforeLogout?: () => void,
  redirectTo?: string
) {
  const session = useSessionStore()
  const router = useRouter()
  const queryClient = useQueryClient()
  const dialog = useDialog()

  async function performLogout() {
    onBeforeLogout?.()
    const wasLocal = session.mode === 'local'
    await session.logoutAndDisconnect()
    queryClient.removeQueries()
    const target = redirectTo || (wasLocal ? '/login/admin' : '/login')
    await router.replace(target)
  }

  function confirmLogout() {
    // 本機帳密模式沒有 Git OAuth Token，確認文字不適用，直接登出
    if (session.mode !== 'oauth') {
      void performLogout()
      return
    }
    const status = getStatus?.()
    const confirmText = t('logout.confirmText')
    let content = confirmText
    if (status) {
      const dirty = status.changedFiles?.length ?? 0
      const ahead = status.ahead ?? 0
      if (status.dirty || dirty > 0 || ahead > 0) {
        const parts: string[] = []
        if (dirty > 0) parts.push(t('logout.dirty', { count: dirty }))
        if (ahead > 0) parts.push(t('logout.ahead', { count: ahead }))
        const detail = parts.length > 0 ? t('logout.detail', { items: parts.join('、') }) : ''
        content = `${confirmText}\n\n⚠ ${t('logout.unpushedWarning')}${detail}`
      }
    } else {
      // 無法取得變更狀態時，至少顯示通用提醒
      content = `${confirmText}\n\n${t('logout.unpushedNotice')}`
    }
    dialog.warning({
      title: t('logout.title'),
      content,
      positiveText: t('logout.confirm'),
      negativeText: t('common.cancel'),
      onPositiveClick: async () => {
        await performLogout()
      }
    })
  }

  return { confirmLogout }
}
