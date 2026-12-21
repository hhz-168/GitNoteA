import { createRouter, createWebHistory } from 'vue-router'
import { useSessionStore } from '@/stores/session'
import { isNative } from '@/platform'
import { readPairCode } from '@/api/servicePairing'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    {
      path: '/login',
      name: 'login',
      component: () => import('@/views/LoginView.vue')
    },
    {
      path: '/login/admin',
      name: 'login-admin',
      component: () => import('@/views/AdminLoginView.vue')
    },
    {
      path: '/workspace/select',
      name: 'workspace-select',
      component: () => import('@/views/WorkspaceSelectView.vue')
    },
    {
      // 已與連線精靈合併；保留舊網址轉址。
      path: '/connect',
      redirect: { name: 'setup' }
    },
    {
      path: '/setup',
      name: 'setup',
      component: () => import('@/views/SetupWizardView.vue')
    },
    {
      path: '/settings',
      name: 'desktop-settings',
      component: () => import('@/views/DesktopSettingsView.vue')
    },
    {
      path: '/desktop/pair',
      name: 'desktop-pair',
      component: () => import('@/views/DesktopPairView.vue')
    },
    {
      path: '/admin/settings',
      name: 'admin-settings',
      component: () => import('@/views/AdminSettingsView.vue')
    },
    {
      path: '/s/:tokenOrId',
      name: 'share-public',
      component: () => import('@/views/ShareReaderView.vue')
    },
    {
      path: '/shared/:tokenOrId',
      name: 'share-received',
      component: () => import('@/views/ShareReaderView.vue')
    },
    {
      path: '/shares',
      name: 'shares',
      component: () => import('@/views/SharesManageView.vue')
    },
    {
      path: '/',
      name: 'workbench',
      component: () => import('@/views/NoteWorkbenchView.vue')
    }
  ]
})

const publicAuthRoutes = new Set(['login', 'login-admin', 'share-public', 'desktop-pair'])
/** 分享閱讀不依賴瀏覽者自己的筆記庫，登入狀態下也不應被導走 */
const shareRoutes = new Set(['share-public', 'share-received'])

function resolveAdminNext(next: unknown) {
  if (typeof next === 'string' && next.trim()) {
    if (next === 'admin') {
      return { name: 'admin-settings' as const }
    }
    if (next.startsWith('/') && !next.startsWith('//')) {
      return next
    }
  }
  return { name: 'admin-settings' as const }
}

router.beforeEach(async (to) => {
  const session = useSessionStore()
  if (!session.initialized) {
    await session.initSession()
  }
  if (!session.authenticated && session.authEnabled && !publicAuthRoutes.has(String(to.name))) {
    return { name: 'login' }
  }
  if (shareRoutes.has(String(to.name))) {
    return true
  }
  // 桌面專有頁面（/setup）僅在桌面殼層提供；配對頁僅 web（service）提供。
  if (isNative()) {
    if (to.name === 'desktop-pair') {
      return { name: session.authenticated ? 'workbench' : 'login' }
    }
  } else if (to.name === 'setup') {
    return { name: session.authenticated ? 'workbench' : 'login' }
  }
  // 桌面版走精簡「設定」頁；web 管理後台（/admin/settings）只給 web。
  // 設定頁（/settings）Web 與 Desktop 皆可進入，由頁面內部依平台隱藏不適用的區塊。
  if (isNative() && to.name === 'admin-settings') {
    return { name: 'desktop-settings' }
  }
  // 授權前被導去登入時，登入完成後回到配對頁完成授權。
  if (
    session.authenticated &&
    !isNative() &&
    to.name !== 'desktop-pair' &&
    readPairCode()
  ) {
    return { name: 'desktop-pair' }
  }
  // 僅提供授權服務時：非管理員不得進入筆記相關頁面（配對頁仍可完成授權）。
  if (
    session.authEnabled &&
    !session.noteServiceEnabled &&
    session.authenticated &&
    !session.isAdmin &&
    !publicAuthRoutes.has(String(to.name)) &&
    !shareRoutes.has(String(to.name))
  ) {
    return { name: 'login' }
  }
  // 分享管理頁需要分享能力（web 恆有；桌面需啟用 git-note service）。
  if (!session.canShare && to.name === 'shares') {
    return { name: session.authenticated ? 'workbench' : 'login' }
  }
  // 桌面單機版（authEnabled=false）不再有「本機筆記」：必須有 Git 授權且選定一個 Git 筆記庫才能進工作台。
  // - 未完成 Git 授權 → /setup（連線精靈）
  // - 已授權但尚未選定任何 Git 筆記庫 → /workspace/select（選庫／Clone／建庫）
  if (isNative() && !session.authEnabled) {
    // 登入頁不存在：任何流程導向登入頁都拉回。
    if (publicAuthRoutes.has(String(to.name))) {
      if (!session.localConnected && !session.localNotebook) return { name: 'setup' }
      return { name: session.workspace ? 'workbench' : 'workspace-select' }
    }
    // 連線精靈本身不攔。
    if (to.name === 'setup') return true
    if (!session.localConnected && !session.localNotebook) {
      return { name: 'setup' }
    }
    // workbench 需要「已選定 Git 筆記庫」（session.workspace 非空）；否則回選庫頁。
    if (to.name === 'workbench' && !session.workspace) {
      return { name: 'workspace-select' }
    }
  }
  if (session.authenticated && to.name === 'admin-settings' && !session.isAdmin) {
    return { name: 'workbench' }
  }
  // 本機帳密模式暫不作筆記庫入口：管理員導向設置頁，非管理員退回登入
  if (session.authenticated && session.mode === 'local' && session.authEnabled) {
    // 分享管理頁與桌面配對頁不限制管理員
    if (to.name === 'shares' || to.name === 'desktop-pair') {
      return true
    }
    if (!session.isAdmin) {
      return { name: 'login' }
    }
    if (to.name === 'workbench' || to.name === 'workspace-select') {
      return { name: 'admin-settings' }
    }
    if (publicAuthRoutes.has(String(to.name))) {
      return resolveAdminNext(to.query.next)
    }
  }
  if (
    session.authenticated &&
    session.mode === 'oauth' &&
    !session.hasWorkspace &&
    to.name !== 'workspace-select' &&
    to.name !== 'admin-settings'
  ) {
    return { name: 'workspace-select' }
  }
  // 桌面版首次啟動：先請使用者選一個筆記庫資料夾（或沿用預設資料夾）。
  // 已經選定 Git 筆記庫（session.workspace 非空）時就不該再被這條攔住——否則從選庫頁
  // 按 Open 進工作台又會被彈回來，看起來像按鈕沒反應。
  if (
    session.vaultSetupRequired &&
    !session.workspace &&
    to.name !== 'workspace-select' &&
    to.name !== 'setup'
  ) {
    return { name: 'workspace-select' }
  }
  if (session.authenticated && publicAuthRoutes.has(String(to.name)) && to.name !== 'desktop-pair') {
    if (session.isAdmin && to.query.next === 'admin') {
      return { name: 'admin-settings' }
    }
    if (session.mode === 'oauth' && !session.hasWorkspace) {
      return { name: 'workspace-select' }
    }
    return { name: 'workbench' }
  }
  return true
})
