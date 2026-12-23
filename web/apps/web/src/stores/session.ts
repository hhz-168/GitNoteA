import { defineStore } from 'pinia'
import { ref, computed, watch } from 'vue'
import { useStorage } from '@vueuse/core'
import type { OAuthProviderInfo, WorkspaceSummary } from '@webnote/shared-types'
import { webnoteApi } from '@/api/client'
import { isMobileApp, isNative } from '@/platform'
import { applyTheme, defaultThemeId, getTheme, type ThemeId } from '@/theme/themes'
import { useWorkspaceStore } from '@/stores/workspace'

export const useSessionStore = defineStore('session', () => {
  const token = useStorage<string | null>('webnote_jwt_token', null)
  const privateToken = useStorage<string | null>('webnote_private_token', null, sessionStorage)
  const privateExpiresAt = useStorage<number>('webnote_private_exp', 0, sessionStorage)
  const lastUserId = useStorage<string>('webnote_last_user_id', '')
  const lastWorkspaceKey = useStorage<string>('webnote_last_workspace_key', '')

  const initialized = ref(false)
  const authenticated = ref(false)
  const authEnabled = ref(true)
  const mode = ref<'local' | 'oauth'>('local')
  const userId = ref('')
  const username = ref('')
  const loginName = ref('')
  const avatar = ref('')
  const provider = ref<OAuthProviderInfo | null>(null)
  const hasWorkspace = ref(false)
  const workspace = ref<WorkspaceSummary | null>(null)
  // 私密區功能目前預設停用（以 /auth/check 回傳的 privateZoneEnabled 為準），避免載入前閃現鎖頭或解鎖彈窗
  const privateZoneEnabled = ref(false)
  const privatePinConfigured = ref(true)
  const gitAvailable = ref(true)
  const isAdmin = ref(false)
  const reauthRequired = ref(false)
  const showPrivateUnlockModal = ref(false)
  // 桌面版首次啟動：尚未選過本機筆記庫，router 會先導到選庫頁
  const vaultSetupRequired = ref(false)
  /** 桌面單機模式：固定 OAuth 回呼服務位址（空字串＝服務未啟動，停用授權入口） */
  const localOAuthBase = ref('')
  /** 桌面單機模式：目前是否已有可用的 Git 連線（PAT 或 OAuth） */
  const localConnected = ref(false)
  /** 使用者已選擇先把筆記存在本機，尚未連結 Git 也可以使用 */
  const localNotebook = ref(false)
  /** 本次啟動使用者選擇先跳過 Git 授權（不落地，下次啟動仍會引導） */
  const localSetupSkipped = ref(false)
  /** 桌面單機模式設定的 git-note service 網址（空白＝未設定） */
  const serviceUrl = ref('')
  /** 未自訂時使用的預設授權服務網址（官方預設） */
  const defaultServiceUrl = ref('')
  /** 桌面單機模式是否啟用 git-note service（需同時有網址） */
  const serviceEnabled = ref(false)
  /** 系統政策是否允許 public / internal 儲存庫（false＝僅能選擇私人儲存庫） */
  const allowPublicRepos = ref(true)
  /** web 部署是否開放筆記服務；false 時此站僅提供授權服務 */
  const noteServiceEnabled = ref(true)
  /** 目前 Git 連線的平台網址（顯示用；空字串＝未知或未連線） */
  const remoteBaseUrl = ref('')
  /** 是否跑在桌面殼層（web 版本身即 service） */
  const isDesktop = isNative()
  /**
   * 是否跑在行動端殼層（Android／iOS）。
   *
   * 行動端同樣是 native，但沒有桌面的原生能力（用本機程式開附件、另存新檔、
   * 檔案總管），因此凡是以 `isDesktop` 分流的桌面專屬功能都要再排除行動端。
   */
  const isMobile = isMobileApp()
  /**
   * 是否有可用的 git-note service：
   * - web 版本身即 service，恆為 true；
   * - 桌面版需設定網址並啟用。
   * 分享功能與 service OAuth 一律以此旗標判斷，不要比對平台或 mode。
   */
  const hasService = computed(
    () => !isDesktop || (serviceEnabled.value && serviceUrl.value.trim() !== '')
  )
  /** 是否可以建立／管理分享（直連模式停用入口並顯示提示） */
  const canShare = computed(() => hasService.value)
  /**
   * 是否為「Git 工作區」模式（單一遠端身分＋筆記工作台）。
   *
   * web 版：OAuth 登入才是這個模式；本機帳密（local）只是管理後台，不能進筆記工作台。
   * 桌面單機版：沒有 WebNote 帳號體系（authEnabled=false），PAT 直連後就是同樣的工作台體驗。
   * UI 一律以此旗標判斷，不要直接比對 mode，否則桌面版會退回「純本機筆記」的舊介面。
   */
  const gitMode = computed(() => !authEnabled.value || mode.value === 'oauth')

  const themeId = useStorage<ThemeId>('webnote_theme', defaultThemeId())
  /**
   * 主題 hover 預覽：只影響畫面（applyTheme + Naive 深淺），不寫入
   * localStorage。選單移出／關閉／Esc 時由呼叫端清掉，回到 themeId；
   * 點選確認時 setTheme 會先清預覽再寫入持久化主題。
   */
  const previewThemeId = ref<ThemeId | null>(null)
  const effectiveThemeId = computed(() => previewThemeId.value ?? themeId.value)
  const isDark = computed(() => getTheme(effectiveThemeId.value).dark)
  watch(effectiveThemeId, (id) => applyTheme(id), { immediate: true })

  function previewTheme(id: ThemeId | null) {
    previewThemeId.value = id
  }

  function setTheme(id: ThemeId) {
    previewThemeId.value = null
    themeId.value = id
  }

  let autoLockTimer: ReturnType<typeof setTimeout> | null = null

  const privateUnlocked = computed(() => {
    if (!privateZoneEnabled.value) return true
    if (!privateToken.value) return false
    return privateExpiresAt.value > Date.now()
  })

  function schedulePrivateAutoLock() {
    if (autoLockTimer) {
      clearTimeout(autoLockTimer)
      autoLockTimer = null
    }
    // 私密區停用時不做自動上鎖計時
    if (!privateZoneEnabled.value) return
    if (!privateToken.value || !privateExpiresAt.value) return
    const msLeft = privateExpiresAt.value - Date.now()
    if (msLeft <= 0) {
      lockPrivateZone()
      return
    }
    autoLockTimer = setTimeout(() => {
      lockPrivateZone()
    }, msLeft)
  }

  async function initSession() {
    try {
      const st = await webnoteApi.checkAuth()
      authenticated.value = st.authenticated
      authEnabled.value = st.authEnabled
      mode.value = st.mode === 'oauth' ? 'oauth' : 'local'
      userId.value = st.userId ?? ''
      username.value = st.username ?? ''
      loginName.value = st.login ?? ''
      avatar.value = st.avatar ?? ''
      provider.value = st.provider ?? null
      hasWorkspace.value = st.hasWorkspace
      workspace.value = st.workspace ?? null
      privateZoneEnabled.value = st.privateZoneEnabled
      privatePinConfigured.value = st.privatePinConfigured
      gitAvailable.value = st.gitAvailable
      isAdmin.value = Boolean(st.isAdmin)
      reauthRequired.value = false
      vaultSetupRequired.value = Boolean(st.vaultSetupRequired)
      localOAuthBase.value = st.localOAuthBase ?? ''
      localConnected.value = Boolean(st.localConnected)
      localNotebook.value = Boolean(st.localNotebook)
      serviceUrl.value = st.serviceUrl ?? ''
      defaultServiceUrl.value = st.defaultServiceUrl ?? ''
      serviceEnabled.value = Boolean(st.serviceEnabled)
      allowPublicRepos.value = st.allowPublicRepos ?? true
      noteServiceEnabled.value = st.noteServiceEnabled !== false
      remoteBaseUrl.value = st.remoteBaseUrl ?? ''

      // OAuth 模式使用 HttpOnly Cookie，或未登入時清除殘留的舊 localStorage JWT，避免干擾後續請求
      if (!st.authenticated || st.mode === 'oauth') {
        token.value = null
      }

      if (st.authenticated && st.userId && lastUserId.value && lastUserId.value !== st.userId) {
        useWorkspaceStore().resetForWorkspaceSwitch()
        lockPrivateZone()
      }
      if (st.authenticated && st.userId) {
        lastUserId.value = st.userId
      }

      const incomingWsKey = st.workspace?.id || st.workspace?.repoFullName || ''
      if (st.authenticated && incomingWsKey && lastWorkspaceKey.value && lastWorkspaceKey.value !== incomingWsKey) {
        useWorkspaceStore().resetForWorkspaceSwitch()
      }
      if (st.authenticated && incomingWsKey) {
        lastWorkspaceKey.value = incomingWsKey
      } else if (!st.authenticated) {
        lastWorkspaceKey.value = ''
      }

      if (!st.privateUnlocked && privateZoneEnabled.value) {
        lockPrivateZone()
      } else {
        schedulePrivateAutoLock()
      }
    } catch {
      authenticated.value = false
    } finally {
      initialized.value = true
    }
  }

  async function login(user: string, password: string) {
    const res = await webnoteApi.login({ username: user, password })
    token.value = res.token
    username.value = res.username
    authenticated.value = true
    authEnabled.value = res.authEnabled
    mode.value = 'local'
    userId.value = 'local'
    hasWorkspace.value = true
    privatePinConfigured.value = true
    reauthRequired.value = false
    await initSession()
  }

  async function logout() {
    try {
      await webnoteApi.logout()
    } catch {
      // ignore
    }
    resetAuthState()
  }

  async function disconnect() {
    try {
      await webnoteApi.workspaceDisconnect()
    } catch {
      // ignore
    }
    resetAuthState()
  }

  /**
   * 統一的「登出」流程（所有 UI 入口皆呼叫此函式）：
   * 1. 呼叫 /workspace/disconnect：刪除伺服器上加密保存的 Git OAuth Token、釋放記憶體工作區並清除 cookie；
   * 2. 若 disconnect 失敗（例如本機帳密模式或 session 已失效），退而呼叫 /auth/logout 至少清除 cookie；
   * 3. 清除前端本地狀態。
   * 不會刪除本地工作副本、工作區記錄或未提交內容。
   */
  async function logoutAndDisconnect() {
    try {
      await webnoteApi.workspaceDisconnect()
    } catch {
      try {
        await webnoteApi.logout()
      } catch {
        // ignore
      }
    }
    resetAuthState()
  }

  function resetAuthState() {
    token.value = null
    lockPrivateZone()
    useWorkspaceStore().resetForWorkspaceSwitch()
    lastWorkspaceKey.value = ''
    authenticated.value = false
    hasWorkspace.value = false
    workspace.value = null
    provider.value = null
    userId.value = ''
    username.value = ''
    loginName.value = ''
    avatar.value = ''
    isAdmin.value = false
    reauthRequired.value = false
    vaultSetupRequired.value = false
    localConnected.value = false
    localNotebook.value = false
    localSetupSkipped.value = false
    serviceUrl.value = ''
    defaultServiceUrl.value = ''
    serviceEnabled.value = false
    allowPublicRepos.value = true
    noteServiceEnabled.value = true
    remoteBaseUrl.value = ''
  }

  /**
   * 同步「目前工作區」狀態的唯一入口（不清 UI 狀態，例如重新載入副本清單時使用）。
   *
   * 有 Git 筆記庫就等於不需要選本機資料夾，`vaultSetupRequired` 一律在這裡清掉；
   * 漏掉的話路由守衛會把 `router.push('/')` 又彈回 /workspace/select，
   * 看起來就像選庫頁按了 Open 沒反應。
   */
  function syncWorkspace(ws: WorkspaceSummary) {
    workspace.value = ws
    hasWorkspace.value = true
    vaultSetupRequired.value = false
    lastWorkspaceKey.value = ws.id || ws.repoFullName
  }

  /** 切換到指定工作區：同步狀態並清掉上一個工作區的畫面狀態。 */
  function setWorkspace(ws: WorkspaceSummary) {
    syncWorkspace(ws)
    useWorkspaceStore().resetForWorkspaceSwitch()
  }

  async function setupPrivatePin(pin: string, currentPin?: string) {
    const res = await webnoteApi.setupPrivatePin(pin, currentPin)
    privatePinConfigured.value = true
    privateToken.value = res.privateToken
    privateExpiresAt.value = new Date(res.expiresAt).getTime()
    schedulePrivateAutoLock()
    showPrivateUnlockModal.value = false
  }

  async function unlockPrivate(pin: string) {
    const res = await webnoteApi.unlockPrivateZone(pin)
    privateToken.value = res.privateToken
    privateExpiresAt.value = new Date(res.expiresAt).getTime()
    schedulePrivateAutoLock()
    showPrivateUnlockModal.value = false
  }

  function lockPrivateZone() {
    privateToken.value = null
    privateExpiresAt.value = 0
    if (autoLockTimer) {
      clearTimeout(autoLockTimer)
      autoLockTimer = null
    }
  }

  function clearLocalToken() {
    token.value = null
  }

  function handleUnauthorized() {
    token.value = null
    authenticated.value = false
  }

  function markReauthRequired() {
    reauthRequired.value = true
  }

  return {
    token,
    privateToken,
    initialized,
    authenticated,
    authEnabled,
    mode,
    userId,
    username,
    loginName,
    avatar,
    provider,
    hasWorkspace,
    workspace,
    privateZoneEnabled,
    privatePinConfigured,
    privateUnlocked,
    gitAvailable,
    isAdmin,
    reauthRequired,
    vaultSetupRequired,
    localOAuthBase,
    localConnected,
    localNotebook,
    localSetupSkipped,
    serviceUrl,
    defaultServiceUrl,
    serviceEnabled,
    allowPublicRepos,
    noteServiceEnabled,
    remoteBaseUrl,
    isDesktop,
    isMobile,
    hasService,
    canShare,
    gitMode,
    isDark,
    themeId,
    previewThemeId,
    previewTheme,
    setTheme,
    showPrivateUnlockModal,
    initSession,
    login,
    logout,
    disconnect,
    logoutAndDisconnect,
    syncWorkspace,
    setWorkspace,
    setupPrivatePin,
    unlockPrivate,
    lockPrivateZone,
    clearLocalToken,
    handleUnauthorized,
    markReauthRequired
  }
})
