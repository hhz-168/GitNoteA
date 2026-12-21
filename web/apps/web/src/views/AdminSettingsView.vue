<script setup lang="ts">
import { computed, nextTick, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { NDropdown, useMessage, useDialog } from 'naive-ui'
import {
  ArrowLeft,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Info,
  Languages,
  LogOut,
  Plus,
  RefreshCw,
  Settings2,
  Shield,
  Trash2
} from 'lucide-vue-next'
import type {
  AdminOAuthProvider,
  AdminOAuthProviderUpsertPayload,
  ShareGroupInfo,
  ShareGroupMemberInfo
} from '@webnote/shared-types'
import { webnoteApi, ApiError } from '@/api/client'
import { serverOrigin } from '@/platform'
import { useLogout } from '@/composables/useLogout'
import {
  LOCALE_LABELS,
  LOCALE_ORDER,
  locale,
  localePreference,
  setLocalePreference,
  systemLocale,
  t,
  type LocalePreference
} from '@/i18n'
import { useSessionStore } from '@/stores/session'

const session = useSessionStore()
const router = useRouter()
const message = useMessage()
const dialog = useDialog()
const { confirmLogout: handleLogout } = useLogout(undefined, undefined, '/login/admin')

const localeDropdownOptions = computed(() => [
  {
    key: 'auto',
    label: `${localePreference.value === 'auto' ? '✓ ' : ''}${t('settings.language.auto', { locale: LOCALE_LABELS[systemLocale.value] })}`
  },
  { type: 'divider' as const, key: 'd-locale' },
  ...LOCALE_ORDER.map((value) => ({
    key: value,
    label: `${localePreference.value === value ? '✓ ' : ''}${LOCALE_LABELS[value]}`
  }))
])

function onLocaleSelect(key: string | number) {
  setLocalePreference(String(key) as LocalePreference)
}

const loading = ref(false)
const saving = ref(false)
const savingAdmin = ref(false)
const savingPublicBase = ref(false)
/** 匯入外部筆記單檔上限（MB）；只有 web 部署才看得到這張卡 */
const importMaxMbDraft = ref<number | null>(300)
const savingImportLimit = ref(false)
/** 筆記服務開關（僅 web 部署）；關閉後此站僅提供授權服務 */
const noteServiceEnabled = ref(true)
const noteServiceEnabledDraft = ref(true)
const savingNoteService = ref(false)
const items = ref<AdminOAuthProvider[]>([])
const publicBaseUrl = ref('')
const editingId = ref<string | null>(null)
const showForm = ref(false)
const formSectionRef = ref<HTMLElement | null>(null)
const copiedCallbackId = ref<string | null>(null)
/** 新增平台下拉（類型 → 雲端／自架） */
const showCreateMenu = ref(false)
/** 系統管理員區塊：預設摺疊；載入後若仍用預設帳密則展開 */
const adminExpanded = ref(false)
const systemLoaded = ref(false)
/** 窄屏分頁：全域設定｜登入平台｜群組（預設落在登入平台） */
const mobileTab = ref<'global' | 'platforms' | 'groups'>('platforms')

const groups = ref<ShareGroupInfo[]>([])
const groupsLoading = ref(false)
const groupForm = reactive({ name: '', description: '' })
const groupSaving = ref(false)
const selectedGroupId = ref<string | null>(null)
const groupMembers = ref<ShareGroupMemberInfo[]>([])
const memberLogin = ref('')
const memberAdding = ref(false)
/** 新增時：雲端預填／鎖定 Base URL；自架則必填待填 */
const baseUrlLocked = ref(false)
const baseUrlRequired = ref(false)
const hideBaseUrl = ref(false)

const adminSettings = reactive({
  username: 'admin',
  usingDefault: true,
  newUsername: 'admin',
  newPassword: '',
  confirmPassword: ''
})
// 仍用預設帳密時後端會擋下其他管理 API（ADMIN_PASSWORD_CHANGE_REQUIRED），
// 畫面只留「設定新密碼」，改完才載入其餘設定。
const mustChangePassword = computed(
  () => systemLoaded.value && session.authEnabled && adminSettings.usingDefault
)
const publicBaseDraft = ref('')

const form = reactive({
  id: '',
  type: 'gitea',
  name: '',
  baseUrl: '',
  internalUrl: '',
  clientId: '',
  clientSecret: '',
  caFile: '',
  scopes: '',
  allowAny: true,
  allowUsersText: '',
  enabled: true,
  showAdvanced: false
})

const isEditing = computed(() => editingId.value != null)
const pageTitle = computed(() =>
  isEditing.value ? t('admin.form.titleEdit') : t('admin.form.titleNew')
)
const occupiedIds = computed(() => new Set(items.value.map((i) => i.id.toLowerCase())))
const formIdConflict = computed(() => {
  if (isEditing.value) return false
  const id = form.id.trim().toLowerCase()
  return id !== '' && occupiedIds.value.has(id)
})

function isIdOccupied(id: string) {
  return occupiedIds.value.has(id.trim().toLowerCase())
}

type OAuthSetupLink = { label: string; href?: string; note?: string }

type CreateAction = {
  label: string
  hint: string
  type: 'github' | 'gitlab' | 'gitea'
  name: string
  id: string
  baseUrl: string
  /** 鎖定 Base URL（雲端預填後不可改） */
  lockBaseUrl?: boolean
  /** 自架／Enterprise：Base URL 必填且空白待填 */
  requireBaseUrl?: boolean
  /** github.com：可不顯示欄位，後端用預設 */
  hideBaseUrl?: boolean
}

type TypeOption = {
  value: 'github' | 'gitlab' | 'gitea'
  label: string
  summary: string
  setupLinks: OAuthSetupLink[]
  createActions: CreateAction[]
}

const typeOptions = computed<TypeOption[]>(() => [
  {
    value: 'github',
    label: 'GitHub',
    summary: t('admin.provider.github.summary'),
    setupLinks: [
      { label: 'GitHub.com Developer settings', href: 'https://github.com/settings/developers' },
      { label: 'GitHub Enterprise', note: t('admin.provider.github.enterpriseNote') }
    ] as OAuthSetupLink[],
    createActions: [
      {
        label: t('admin.provider.addGithubCom'),
        hint: t('admin.provider.hintCloud'),
        type: 'github',
        name: 'GitHub',
        id: 'github',
        baseUrl: '',
        lockBaseUrl: true,
        hideBaseUrl: true
      },
      {
        label: t('admin.provider.addGithubEnterprise'),
        hint: t('admin.provider.hintSelfHostedEnterprise'),
        type: 'github',
        name: 'GitHub Enterprise',
        id: 'github-enterprise',
        baseUrl: '',
        requireBaseUrl: true
      }
    ] as CreateAction[]
  },
  {
    value: 'gitlab',
    label: 'GitLab',
    summary: t('admin.provider.gitlab.summary'),
    setupLinks: [
      { label: 'GitLab.com Applications', href: 'https://gitlab.com/-/profile/applications' },
      {
        label: t('admin.provider.selfGitlabName'),
        note: t('admin.provider.gitlab.selfNote')
      }
    ] as OAuthSetupLink[],
    createActions: [
      {
        label: t('admin.provider.addGitlabCom'),
        hint: t('admin.provider.hintCloud'),
        type: 'gitlab',
        name: 'GitLab',
        id: 'gitlab',
        baseUrl: 'https://gitlab.com',
        lockBaseUrl: true
      },
      {
        label: t('admin.provider.addGitlabSelf'),
        hint: t('admin.provider.hintSelfHosted'),
        type: 'gitlab',
        name: t('admin.provider.selfGitlabName'),
        id: 'gitlab-self',
        baseUrl: '',
        requireBaseUrl: true
      }
    ] as CreateAction[]
  },
  {
    value: 'gitea',
    label: 'Gitea',
    summary: t('admin.provider.gitea.summary'),
    setupLinks: [
      { label: 'Codeberg Applications', href: 'https://codeberg.org/user/settings/applications' },
      {
        label: t('admin.provider.giteaOrForgejo'),
        note: t('admin.provider.gitea.note')
      }
    ] as OAuthSetupLink[],
    createActions: [
      {
        label: t('admin.provider.addCodeberg'),
        hint: t('admin.provider.hintCloud'),
        type: 'gitea',
        name: 'Codeberg',
        id: 'codeberg',
        baseUrl: 'https://codeberg.org',
        lockBaseUrl: true
      },
      {
        label: t('admin.provider.addGitea'),
        hint: t('admin.provider.hintSelfHosted'),
        type: 'gitea',
        name: t('admin.provider.selfGiteaName'),
        id: 'gitea-self',
        baseUrl: '',
        requireBaseUrl: true
      }
    ] as CreateAction[]
  }
])

const selectedTypeMeta = computed(
  () => typeOptions.value.find((opt) => opt.value === form.type) ?? typeOptions.value[2]
)

const resolvedPublicBase = computed(() => {
  const fromApi = publicBaseUrl.value.trim().replace(/\/+$/, '')
  if (fromApi) return fromApi
  // 桌面版的頁面 origin 是 tauri://localhost，要用 sidecar 位址才正確。
  return serverOrigin()
})

/** 表單內 Callback 預覽（依 public base + provider id） */
const formCallbackPreview = computed(() => {
  const id = form.id.trim()
  const base = resolvedPublicBase.value
  if (!base) {
    return {
      ready: false as const,
      text: t('admin.callback.unset')
    }
  }
  if (!id) {
    return {
      ready: false as const,
      text: t('admin.callback.idPlaceholder', { base })
    }
  }
  return {
    ready: true as const,
    text: `${base}/api/v1/auth/oauth/${id}/callback`
  }
})

function normalizeBaseUrl(raw: string): string {
  return raw.trim().replace(/\/+$/, '')
}

/** 依類型與表單 Base URL 產生可點的 OAuth App 設置連結（有 baseUrl 時優先動態組） */
const oauthSetupLinks = computed((): OAuthSetupLink[] => {
  const base = normalizeBaseUrl(form.baseUrl)
  const host = (() => {
    if (!base) return ''
    try {
      return new URL(base).hostname.toLowerCase()
    } catch {
      return ''
    }
  })()

  switch (form.type) {
    case 'github': {
      if (base && host && host !== 'github.com' && host !== 'www.github.com') {
        return [
          { label: t('admin.provider.enterpriseOauthApps'), href: `${base}/settings/applications` },
          {
            label: t('admin.provider.notFound'),
            note: t('admin.provider.notFoundNote')
          }
        ]
      }
      return [
        { label: 'GitHub.com Developer settings', href: 'https://github.com/settings/developers' },
        {
          label: 'New OAuth App',
          href: 'https://github.com/settings/applications/new'
        }
      ]
    }
    case 'gitlab': {
      if (base && host && host !== 'gitlab.com' && host !== 'www.gitlab.com') {
        return [
          { label: t('admin.provider.selfApplications'), href: `${base}/-/profile/applications` },
          { label: 'Admin Applications', href: `${base}/admin/applications` }
        ]
      }
      return [
        { label: 'GitLab.com Applications', href: 'https://gitlab.com/-/profile/applications' },
        { label: 'Applications', href: 'https://gitlab.com/oauth/applications' }
      ]
    }
    default: {
      if (base) {
        const isCodeberg = host === 'codeberg.org' || host.endsWith('.codeberg.org')
        return [
          {
            label: isCodeberg ? 'Codeberg Applications' : 'Applications',
            href: `${base}/user/settings/applications`
          }
        ]
      }
      return [
        { label: 'Codeberg Applications', href: 'https://codeberg.org/user/settings/applications' },
        {
          label: t('admin.provider.giteaOrForgejo'),
          note: t('admin.provider.baseUrlNote')
        }
      ]
    }
  }
})

const baseUrlHint = computed(() => {
  if (hideBaseUrl.value) {
    return t('admin.baseUrl.hintDefault')
  }
  if (baseUrlLocked.value) {
    return t('admin.baseUrl.hintLocked')
  }
  if (baseUrlRequired.value) {
    switch (form.type) {
      case 'github':
        return t('admin.baseUrl.hintRequiredGithub')
      case 'gitlab':
        return t('admin.baseUrl.hintRequiredGitlab')
      default:
        return t('admin.baseUrl.hintRequiredGitea')
    }
  }
  switch (form.type) {
    case 'github':
      return t('admin.baseUrl.hintOptionalGithub')
    case 'gitlab':
      return t('admin.baseUrl.hintOptionalGitlab')
    default:
      return t('admin.baseUrl.hintOptionalGitea')
  }
})

const baseUrlPlaceholder = computed(() => {
  if (baseUrlRequired.value) {
    switch (form.type) {
      case 'github':
        return t('admin.baseUrl.placeholderGithub')
      case 'gitlab':
        return t('admin.baseUrl.placeholderGitlab')
      default:
        return t('admin.baseUrl.placeholderGitea')
    }
  }
  switch (form.type) {
    case 'github':
      return t('admin.baseUrl.placeholderGithubOptional')
    case 'gitlab':
      return t('admin.baseUrl.placeholderGitlabOptional')
    default:
      return t('admin.baseUrl.placeholderGitea')
  }
})

const typeLabel = (type: string) => {
  const found = typeOptions.value.find((opt) => opt.value === type)
  return found?.label ?? type
}

function resetForm() {
  editingId.value = null
  showForm.value = false
  baseUrlLocked.value = false
  baseUrlRequired.value = false
  hideBaseUrl.value = false
  showCreateMenu.value = false
  form.id = ''
  form.type = 'gitea'
  form.name = ''
  form.baseUrl = ''
  form.internalUrl = ''
  form.clientId = ''
  form.clientSecret = ''
  form.caFile = ''
  form.scopes = ''
  form.allowAny = true
  form.allowUsersText = ''
  form.enabled = true
  form.showAdvanced = false
}

async function scrollToForm() {
  await nextTick()
  formSectionRef.value?.scrollIntoView({ behavior: 'smooth', block: 'start' })
}

function toggleCreateMenu() {
  showCreateMenu.value = !showCreateMenu.value
}

function openCreateWith(action: CreateAction) {
  if (isIdOccupied(action.id)) {
    message.warning(t('admin.msg.idOccupied', { id: action.id }))
    return
  }
  resetForm()
  form.type = action.type
  form.name = action.name
  form.id = action.id
  form.baseUrl = action.baseUrl
  baseUrlLocked.value = Boolean(action.lockBaseUrl)
  baseUrlRequired.value = Boolean(action.requireBaseUrl)
  hideBaseUrl.value = Boolean(action.hideBaseUrl)
  showForm.value = true
  showCreateMenu.value = false
  mobileTab.value = 'platforms'
  void scrollToForm()
}

/** 手動改類型時解除雲端鎖定，改由使用者自行填寫 */
function onTypeManualChange() {
  if (isEditing.value) return
  baseUrlLocked.value = false
  hideBaseUrl.value = false
  baseUrlRequired.value = form.type === 'gitea'
}

function openEdit(item: AdminOAuthProvider) {
  editingId.value = item.id
  showForm.value = true
  showCreateMenu.value = false
  mobileTab.value = 'platforms'
  baseUrlLocked.value = false
  baseUrlRequired.value = false
  hideBaseUrl.value = false
  form.id = item.id
  form.type = item.type
  form.name = item.name
  form.baseUrl = item.baseUrl || ''
  form.internalUrl = item.internalUrl || ''
  form.clientId = item.clientId
  form.clientSecret = ''
  form.caFile = item.caFile || ''
  form.scopes = item.scopes || ''
  form.allowAny = item.allow?.any ?? false
  form.allowUsersText = (item.allow?.users ?? []).join('\n')
  form.enabled = item.enabled
  form.showAdvanced = Boolean(item.internalUrl || item.caFile || item.scopes)
  void scrollToForm()
}

async function loadSystemSettings() {
  try {
    const res = await webnoteApi.getAdminSystemSettings()
    adminSettings.username = res.adminUsername
    adminSettings.usingDefault = res.usingDefaultCredentials
    adminSettings.newUsername = res.adminUsername
    adminSettings.newPassword = ''
    adminSettings.confirmPassword = ''
    publicBaseUrl.value = res.publicBaseUrl ?? ''
    publicBaseDraft.value = res.publicBaseUrl ?? ''
    importMaxMbDraft.value = res.importMaxMb || 300
    noteServiceEnabled.value = res.noteServiceEnabled !== false
    noteServiceEnabledDraft.value = noteServiceEnabled.value
    // 仍用預設帳密時強制展開並顯示警告
    if (res.usingDefaultCredentials) adminExpanded.value = true
    systemLoaded.value = true
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.loadSystemFailed'))
  }
}

async function loadProviders() {
  loading.value = true
  try {
    const res = await webnoteApi.listAdminProviders()
    items.value = res.items ?? []
    if (res.publicBaseUrl != null && res.publicBaseUrl !== '') {
      publicBaseUrl.value = res.publicBaseUrl
      if (!publicBaseDraft.value) publicBaseDraft.value = res.publicBaseUrl
    }
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.loadProvidersFailed'))
  } finally {
    loading.value = false
  }
}

async function loadGroups() {
  groupsLoading.value = true
  try {
    const res = await webnoteApi.listAdminGroups()
    groups.value = res.items ?? []
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.loadGroupsFailed'))
  } finally {
    groupsLoading.value = false
  }
}

async function createGroup() {
  const name = groupForm.name.trim()
  if (!name) {
    message.warning(t('admin.msg.groupNameRequired'))
    return
  }
  groupSaving.value = true
  try {
    await webnoteApi.createAdminGroup({ name, description: groupForm.description.trim() })
    groupForm.name = ''
    groupForm.description = ''
    message.success(t('admin.msg.groupCreated'))
    await loadGroups()
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.createFailed'))
  } finally {
    groupSaving.value = false
  }
}

async function removeGroup(id: string, name: string) {
  dialog.warning({
    title: t('admin.msg.deleteGroupTitle'),
    content: t('admin.msg.deleteGroupContent', { name }),
    positiveText: t('common.delete'),
    negativeText: t('common.cancel'),
    onPositiveClick: async () => {
      try {
        await webnoteApi.deleteAdminGroup(id)
        if (selectedGroupId.value === id) {
          selectedGroupId.value = null
          groupMembers.value = []
        }
        message.success(t('admin.msg.deleted'))
        await loadGroups()
      } catch (err) {
        message.error(err instanceof Error ? err.message : t('admin.msg.deleteFailed'))
      }
    }
  })
}

async function openGroupMembers(id: string) {
  selectedGroupId.value = id
  try {
    const res = await webnoteApi.listAdminGroupMembers(id)
    groupMembers.value = res.items ?? []
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.loadMembersFailed'))
  }
}

async function addGroupMember() {
  if (!selectedGroupId.value) return
  const login = memberLogin.value.trim()
  if (!login) {
    message.warning(t('admin.msg.loginRequired'))
    return
  }
  memberAdding.value = true
  try {
    await webnoteApi.addAdminGroupMember(selectedGroupId.value, { login })
    memberLogin.value = ''
    message.success(t('admin.msg.memberAdded'))
    await openGroupMembers(selectedGroupId.value)
    await loadGroups()
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.addFailed'))
  } finally {
    memberAdding.value = false
  }
}

async function removeGroupMember(userId: string) {
  if (!selectedGroupId.value) return
  try {
    await webnoteApi.removeAdminGroupMember(selectedGroupId.value, userId)
    message.success(t('admin.msg.removed'))
    await openGroupMembers(selectedGroupId.value)
    await loadGroups()
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.removeFailed'))
  }
}

async function refreshAll() {
  await loadSystemSettings()
  if (mustChangePassword.value) return
  await Promise.all([loadProviders(), loadGroups()])
}

async function saveAdminCredentials() {
  const username = adminSettings.newUsername.trim()
  if (!username) {
    message.warning(t('admin.msg.adminUserRequired'))
    return
  }
  if (adminSettings.usingDefault && !adminSettings.newPassword.trim()) {
    message.warning(t('admin.msg.setNewPassword'))
    return
  }
  if (adminSettings.newPassword && adminSettings.newPassword !== adminSettings.confirmPassword) {
    message.warning(t('admin.msg.passwordMismatch'))
    return
  }
  if (adminSettings.newPassword && adminSettings.newPassword.trim().length < 4) {
    message.warning(t('admin.msg.passwordTooShort'))
    return
  }
  if (adminSettings.newPassword.trim() === 'admin') {
    message.warning(t('admin.msg.defaultPasswordRejected'))
    return
  }
  const wasLocked = mustChangePassword.value
  savingAdmin.value = true
  try {
    const res = await webnoteApi.updateAdminSystemSettings({
      adminUsername: username,
      adminPassword: adminSettings.newPassword.trim() || undefined
    })
    adminSettings.username = res.adminUsername
    adminSettings.usingDefault = res.usingDefaultCredentials
    adminSettings.newUsername = res.adminUsername
    adminSettings.newPassword = ''
    adminSettings.confirmPassword = ''
    message.success(t('admin.msg.adminUpdated'))
    if (wasLocked && !mustChangePassword.value) {
      await Promise.all([loadSystemSettings(), loadProviders(), loadGroups()])
    }
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.adminUpdateFailed'))
  } finally {
    savingAdmin.value = false
  }
}

async function savePublicBaseUrl() {
  savingPublicBase.value = true
  try {
    const res = await webnoteApi.updateAdminSystemSettings({
      publicBaseUrl: publicBaseDraft.value.trim()
    })
    publicBaseUrl.value = res.publicBaseUrl ?? ''
    publicBaseDraft.value = res.publicBaseUrl ?? ''
    message.success(t('admin.msg.publicBaseUpdated'))
    await loadProviders()
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.publicBaseUpdateFailed'))
  } finally {
    savingPublicBase.value = false
  }
}

async function saveImportLimit() {
  const mb = Number(importMaxMbDraft.value)
  if (!Number.isInteger(mb) || mb < 1 || mb > 102400) {
    message.warning(t('admin.importLimit.invalid'))
    return
  }
  savingImportLimit.value = true
  try {
    const res = await webnoteApi.updateAdminSystemSettings({ importMaxMb: mb })
    importMaxMbDraft.value = res.importMaxMb
    message.success(t('admin.importLimit.saved'))
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.importLimit.invalid'))
  } finally {
    savingImportLimit.value = false
  }
}

function applyNoteServiceChange() {
  const next = noteServiceEnabledDraft.value
  if (next === noteServiceEnabled.value) return
  const doSave = async () => {
    savingNoteService.value = true
    try {
      const res = await webnoteApi.updateAdminSystemSettings({ noteServiceEnabled: next })
      noteServiceEnabled.value = res.noteServiceEnabled !== false
      noteServiceEnabledDraft.value = noteServiceEnabled.value
      await session.initSession().catch(() => undefined)
      message.success(
        t(noteServiceEnabled.value ? 'admin.noteService.savedOn' : 'admin.noteService.savedOff')
      )
    } catch (err) {
      noteServiceEnabledDraft.value = noteServiceEnabled.value
      message.error(err instanceof Error ? err.message : t('admin.noteService.saveFailed'))
    } finally {
      savingNoteService.value = false
    }
  }
  if (next) {
    void doSave()
    return
  }
  dialog.warning({
    title: t('admin.noteService.confirmOffTitle'),
    content: t('admin.noteService.confirmOffBody'),
    positiveText: t('admin.noteService.confirmOffOk'),
    negativeText: t('common.cancel'),
    onPositiveClick: () => {
      void doSave()
    },
    onNegativeClick: () => {
      noteServiceEnabledDraft.value = noteServiceEnabled.value
    },
    onClose: () => {
      noteServiceEnabledDraft.value = noteServiceEnabled.value
    },
    onMaskClick: () => {
      noteServiceEnabledDraft.value = noteServiceEnabled.value
    }
  })
}

function buildPayload(): AdminOAuthProviderUpsertPayload {
  const users = form.allowUsersText
    .split(/[\n,]/)
    .map((s) => s.trim())
    .filter(Boolean)
  return {
    id: form.id.trim(),
    type: form.type,
    name: form.name.trim(),
    baseUrl: form.baseUrl.trim(),
    internalUrl: form.internalUrl.trim(),
    clientId: form.clientId.trim(),
    clientSecret: form.clientSecret,
    caFile: form.caFile.trim(),
    scopes: form.scopes.trim(),
    allow: form.allowAny ? { any: true, users: [] } : { any: false, users },
    enabled: form.enabled
  }
}

async function saveForm() {
  if (!form.id.trim() || !form.clientId.trim()) {
    message.warning(t('admin.msg.idAndClientRequired'))
    return
  }
  if (formIdConflict.value) {
    message.warning(t('admin.msg.idTaken', { id: form.id.trim() }))
    return
  }
  if (!isEditing.value && !form.clientSecret.trim()) {
    message.warning(t('admin.msg.secretRequired'))
    return
  }
  if ((baseUrlRequired.value || form.type === 'gitea') && !hideBaseUrl.value && !form.baseUrl.trim()) {
    message.warning(t('admin.msg.baseUrlRequired'))
    return
  }
  if (!form.allowAny) {
    const users = form.allowUsersText
      .split(/[\n,]/)
      .map((s) => s.trim())
      .filter(Boolean)
    if (users.length === 0) {
      message.warning(t('admin.msg.whitelistRequired'))
      return
    }
  }

  saving.value = true
  try {
    const payload = buildPayload()
    if (isEditing.value && editingId.value) {
      await webnoteApi.updateAdminProvider(editingId.value, payload)
      message.success(t('admin.msg.updatedNow'))
    } else {
      await webnoteApi.createAdminProvider(payload)
      message.success(t('admin.msg.addedNow'))
    }
    resetForm()
    await loadProviders()
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.saveFailed'))
  } finally {
    saving.value = false
  }
}

async function toggleEnabled(item: AdminOAuthProvider) {
  try {
    await webnoteApi.patchAdminProvider(item.id, { enabled: !item.enabled })
    message.success(item.enabled ? t('admin.msg.disabled') : t('admin.msg.enabled'))
    await loadProviders()
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('admin.msg.updateFailed'))
  }
}

function confirmDelete(item: AdminOAuthProvider) {
  dialog.warning({
    title: t('admin.msg.deleteProviderTitle'),
    content: t('admin.msg.deleteProviderContent', { name: item.name || item.id }),
    positiveText: t('common.delete'),
    negativeText: t('common.cancel'),
    onPositiveClick: async () => {
      try {
        await webnoteApi.deleteAdminProvider(item.id)
        message.success(t('admin.msg.deleted'))
        if (editingId.value === item.id) resetForm()
        await loadProviders()
      } catch (err) {
        message.error(err instanceof Error ? err.message : t('admin.msg.deleteFailed'))
        if (err instanceof ApiError) return false
      }
    }
  })
}

async function copyCallback(url: string, id: string) {
  try {
    await navigator.clipboard.writeText(url)
    copiedCallbackId.value = id
    message.success(t('admin.msg.callbackCopied'))
    window.setTimeout(() => {
      if (copiedCallbackId.value === id) copiedCallbackId.value = null
    }, 1500)
  } catch {
    message.error(t('admin.msg.copyFailed'))
  }
}

function copyFormCallback() {
  if (!formCallbackPreview.value.ready) {
    message.warning(t('admin.msg.idFirstToCopy'))
    return
  }
  void copyCallback(formCallbackPreview.value.text, `form:${form.id.trim() || 'draft'}`)
}

function goBack() {
  // 桌面單機版（auth 關閉）沒有登入頁：優先回到進站前的頁面（例如 /setup 的精靈）。
  if (session.mode === 'local' && !session.authEnabled) {
    const back = router.options.history.state.back
    if (typeof back === 'string' && back && !back.startsWith('/admin')) {
      // replace：避免 push 把歷史堆成「設定↔上一頁」來回震盪。
      void router.replace(back)
      return
    }
    if (!session.localConnected && !session.localNotebook && !session.localSetupSkipped) {
      void router.replace('/setup')
      return
    }
    void router.replace(session.vaultSetupRequired ? '/workspace/select' : '/')
    return
  }
  // 本機管理員殼層沒有筆記入口，返回會被路由守衛導回本頁；改走登出。
  if (session.mode === 'local' && session.authEnabled) {
    handleLogout()
    return
  }
  if (session.mode === 'oauth' && !session.hasWorkspace) {
    void router.replace('/workspace/select')
    return
  }
  void router.replace('/')
}

onMounted(async () => {
  if (!session.isAdmin) {
    void router.replace('/')
    return
  }
  await loadSystemSettings()
  if (!mustChangePassword.value) await loadProviders()
})
</script>

<template>
  <!--
    父層 html/body/#app 為 overflow:hidden，本頁用 flex 分欄：
    header 不參與內容捲動（避免 sticky + z-index 蓋住下方按鈕導致點擊無效），
    main 獨立 overflow-y-auto。
  -->
  <div class="admin-settings-page h-dvh flex flex-col overflow-hidden bg-slate-100 dark:bg-zinc-950 text-slate-800 dark:text-zinc-100">
    <header
      class="shrink-0 border-b border-slate-200 dark:border-zinc-800 bg-white/90 dark:bg-zinc-900/90 backdrop-blur px-4 py-3 flex items-center gap-3"
    >
      <button
        v-if="session.mode !== 'local' || !session.authEnabled"
        type="button"
        class="btn btn-ghost btn-icon"
        :title="t('common.back')"
        @click="goBack"
      >
        <ArrowLeft class="rtl:rotate-180 w-4 h-4" />
      </button>
      <div class="flex items-center gap-2 min-w-0">
        <Settings2 class="w-4 h-4 text-emerald-600 shrink-0" />
        <div class="min-w-0">
          <h1 class="text-sm font-semibold truncate">{{ t('admin.title') }}</h1>
          <p class="text-[11px] text-slate-500 dark:text-zinc-400 truncate">{{ t('admin.subtitle') }}</p>
        </div>
      </div>
      <div class="ms-auto flex items-center gap-2">
        <NDropdown
          trigger="click"
          placement="bottom-end"
          :options="localeDropdownOptions"
          @select="onLocaleSelect"
        >
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            :title="t('settings.language.title')"
            :aria-label="t('settings.language.title')"
          >
            <Languages class="w-3.5 h-3.5" />
            <span class="hidden sm:inline">{{ LOCALE_LABELS[locale] }}</span>
            <ChevronDown class="w-3 h-3 opacity-60" />
          </button>
        </NDropdown>
        <button
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="loading"
          @click="refreshAll"
        >
          <RefreshCw class="w-3.5 h-3.5" :class="{ 'animate-spin': loading }" />
          {{ t('common.refresh') }}
        </button>
        <button
          v-if="session.authEnabled"
          type="button"
          class="btn btn-danger-ghost btn-sm"
          :title="t('admin.logoutAdmin')"
          @click="handleLogout"
        >
          <LogOut class="w-3.5 h-3.5" />
          {{ t('common.logout') }}
        </button>
      </div>
    </header>

    <main v-if="mustChangePassword" class="flex-1 min-h-0 overflow-y-auto overscroll-contain">
      <div class="max-w-md mx-auto p-4 sm:pt-12">
        <form
          class="rounded-xl border-2 border-amber-300/80 dark:border-amber-800/60 bg-white dark:bg-zinc-900 px-5 py-5 space-y-4"
          data-testid="force-change-password"
          @submit.prevent="saveAdminCredentials"
        >
          <div class="flex items-start gap-2">
            <Shield class="w-5 h-5 shrink-0 mt-0.5 text-amber-600" />
            <div class="min-w-0 space-y-1">
              <h2 class="text-sm font-semibold">{{ t('admin.account.forceChangeTitle') }}</h2>
              <p class="text-xs text-slate-600 dark:text-zinc-300 leading-relaxed">
                {{ t('admin.account.forceChangeDesc') }}
              </p>
            </div>
          </div>
          <div class="space-y-3 text-xs">
            <label class="block space-y-1">
              <span class="text-slate-500">{{ t('admin.account.username') }}</span>
              <input
                v-model="adminSettings.newUsername"
                autocomplete="username"
                class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
              />
            </label>
            <label class="block space-y-1">
              <span class="text-slate-500">{{ t('admin.account.newPassword') }}</span>
              <input
                v-model="adminSettings.newPassword"
                type="password"
                autocomplete="new-password"
                required
                class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
                :placeholder="t('admin.account.minChars')"
              />
            </label>
            <label class="block space-y-1">
              <span class="text-slate-500">{{ t('admin.account.confirmPassword') }}</span>
              <input
                v-model="adminSettings.confirmPassword"
                type="password"
                autocomplete="new-password"
                required
                class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
              />
            </label>
          </div>
          <p class="text-[11px] text-slate-500 dark:text-zinc-400 leading-relaxed">
            {{ t('admin.account.storageNote') }}
          </p>
          <button type="submit" class="btn btn-primary btn-sm w-full justify-center" :disabled="savingAdmin">
            {{ savingAdmin ? t('common.saving') : t('admin.account.update') }}
          </button>
        </form>
      </div>
    </main>

    <main v-else class="flex-1 min-h-0 overflow-y-auto overscroll-contain" @click="showCreateMenu = false">
      <!-- 窄屏分頁 -->
      <div
        class="md:hidden sticky top-0 z-10 shrink-0 border-b border-slate-200 dark:border-zinc-800 bg-white/95 dark:bg-zinc-900/95 backdrop-blur px-4 py-2 flex gap-1"
      >
        <button
          type="button"
          class="flex-1 px-3 py-2 rounded-lg text-xs font-medium cursor-pointer"
          :class="
            mobileTab === 'global'
              ? 'bg-slate-800 text-white dark:bg-zinc-100 dark:text-zinc-900'
              : 'text-slate-600 dark:text-zinc-300 hover:bg-slate-100 dark:hover:bg-zinc-800'
          "
          @click="mobileTab = 'global'"
        >
          {{ t('admin.tab.general') }}
        </button>
        <button
          type="button"
          class="flex-1 px-3 py-2 rounded-lg text-xs font-medium cursor-pointer"
          :class="
            mobileTab === 'platforms'
              ? 'bg-slate-800 text-white dark:bg-zinc-100 dark:text-zinc-900'
              : 'text-slate-600 dark:text-zinc-300 hover:bg-slate-100 dark:hover:bg-zinc-800'
          "
          @click="mobileTab = 'platforms'"
        >
          {{ t('admin.tab.providers') }}
        </button>
        <button
          type="button"
          class="flex-1 px-3 py-2 rounded-lg text-xs font-medium cursor-pointer"
          :class="
            mobileTab === 'groups'
              ? 'bg-slate-800 text-white dark:bg-zinc-100 dark:text-zinc-900'
              : 'text-slate-600 dark:text-zinc-300 hover:bg-slate-100 dark:hover:bg-zinc-800'
          "
          @click="mobileTab = 'groups'"
        >
          {{ t('admin.tab.groups') }}
        </button>
      </div>

      <div class="max-w-4xl mx-auto p-4 space-y-4">
      <!-- 全域設定：Public Base URL + 系統管理員 -->
      <div
        class="space-y-4"
        :class="mobileTab === 'global' ? 'block' : 'hidden md:block'"
      >
        <!-- Public Base URL（醒目常駐） -->
        <section
          class="rounded-xl border-2 border-emerald-300/80 dark:border-emerald-800/70 bg-emerald-50/70 dark:bg-emerald-950/25 px-4 py-3.5 space-y-3"
        >
          <div class="flex items-start gap-2">
            <Info class="w-4 h-4 shrink-0 mt-0.5 text-emerald-700 dark:text-emerald-400" />
            <div class="min-w-0 space-y-1">
              <h2 class="text-sm font-semibold text-emerald-900 dark:text-emerald-200">{{ t('admin.publicBase.title') }}</h2>
              <p class="text-[11px] text-emerald-800/80 dark:text-emerald-300/80 leading-relaxed">
                {{ t('admin.publicBase.desc') }}
              </p>
            </div>
          </div>
          <div class="rounded-lg border border-emerald-200/80 dark:border-emerald-900/50 bg-white/80 dark:bg-zinc-950/40 px-3 py-2">
            <div class="text-[10px] uppercase tracking-wide text-emerald-700/70 dark:text-emerald-400/70 mb-1">
              {{ t('admin.publicBase.active') }}
            </div>
            <code class="font-mono text-xs break-all text-slate-800 dark:text-zinc-100">
              {{ publicBaseUrl || t('admin.publicBase.unset') }}
            </code>
          </div>
          <div class="flex flex-col sm:flex-row gap-2">
            <input
              v-model="publicBaseDraft"
              dir="ltr"
              class="dir-ltr flex-1 rounded-lg border border-emerald-200 dark:border-emerald-900/60 bg-white dark:bg-zinc-900 px-2.5 py-2 text-xs font-mono"
              placeholder="https://note.company.com"
            />
            <button
              type="button"
              class="btn btn-primary btn-sm shrink-0"
              :disabled="savingPublicBase"
              @click="savePublicBaseUrl"
            >
              {{ savingPublicBase ? t('common.saving') : t('admin.publicBase.saveHot') }}
            </button>
          </div>
        </section>

        <!-- 筆記服務開關（僅 web 部署）：關閉後此站僅提供授權服務 -->
        <section
          v-if="!session.isDesktop"
          class="rounded-xl border border-slate-200 dark:border-zinc-800 bg-white dark:bg-zinc-900 px-4 py-3.5 space-y-3"
          data-testid="admin-note-service"
        >
          <div class="flex items-start justify-between gap-3">
            <div class="min-w-0 space-y-1">
              <h2 class="text-sm font-semibold">{{ t('admin.noteService.title') }}</h2>
              <p class="text-[11px] text-slate-500 dark:text-zinc-400 leading-relaxed">
                {{ t('admin.noteService.desc') }}
              </p>
            </div>
            <span
              class="shrink-0 mt-0.5 px-1.5 py-0.5 rounded text-[10px]"
              :class="
                noteServiceEnabled
                  ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300'
                  : 'bg-amber-500/15 text-amber-700 dark:text-amber-300'
              "
            >
              {{ noteServiceEnabled ? t('admin.noteService.stateOn') : t('admin.noteService.stateOff') }}
            </span>
          </div>
          <label class="flex items-start gap-2 text-xs text-slate-600 dark:text-zinc-300 cursor-pointer select-none">
            <input
              v-model="noteServiceEnabledDraft"
              type="checkbox"
              class="rounded mt-0.5"
              :disabled="savingNoteService"
              data-testid="admin-note-service-toggle"
              @change="applyNoteServiceChange"
            />
            <span class="min-w-0 leading-relaxed">
              <span class="font-medium">{{ t('admin.noteService.toggle') }}</span>
              <span class="block text-[11px] text-slate-400 dark:text-zinc-500">
                {{ t('admin.noteService.toggleHint') }}
              </span>
            </span>
          </label>
        </section>

        <!-- 匯入外部筆記上限（僅 web 部署；桌面版不限制） -->
        <section
          v-if="!session.isDesktop"
          class="rounded-xl border border-slate-200 dark:border-zinc-800 bg-white dark:bg-zinc-900 px-4 py-3.5 space-y-3"
          data-testid="admin-import-limit"
        >
          <div class="min-w-0 space-y-1">
            <h2 class="text-sm font-semibold">{{ t('admin.importLimit.title') }}</h2>
            <p class="text-[11px] text-slate-500 dark:text-zinc-400 leading-relaxed">{{ t('admin.importLimit.desc') }}</p>
          </div>
          <div class="flex items-center gap-2">
            <input
              v-model.number="importMaxMbDraft"
              type="number"
              min="1"
              max="102400"
              step="1"
              dir="ltr"
              class="dir-ltr w-32 rounded-lg border border-slate-200 dark:border-zinc-700 bg-white dark:bg-zinc-900 px-2.5 py-2 text-xs font-mono"
            />
            <span class="text-xs text-slate-500 dark:text-zinc-400">{{ t('admin.importLimit.unit') }}</span>
            <button
              type="button"
              class="btn btn-primary btn-sm shrink-0 ms-auto"
              :disabled="savingImportLimit"
              @click="saveImportLimit"
            >
              {{ savingImportLimit ? t('common.saving') : t('common.save') }}
            </button>
          </div>
        </section>

        <!-- 系統管理員（預設摺疊；預設帳密時展開） -->
        <section
          class="rounded-xl border border-slate-200 dark:border-zinc-800 bg-white dark:bg-zinc-900 overflow-hidden"
          :class="adminSettings.usingDefault ? 'border-amber-300/80 dark:border-amber-800/60' : ''"
        >
          <button
            type="button"
            class="w-full px-4 py-3 flex items-center gap-2 text-start cursor-pointer hover:bg-slate-50/80 dark:hover:bg-zinc-800/40"
            @click="adminExpanded = !adminExpanded"
          >
            <Shield class="w-4 h-4 shrink-0 text-amber-600" />
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-2 flex-wrap">
                <h2 class="text-sm font-semibold">{{ t('admin.account.title') }}</h2>
                <span
                  v-if="adminSettings.usingDefault"
                  class="text-[10px] px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-800 dark:text-amber-200"
                >
                  {{ t('admin.account.usingDefault') }}
                </span>
                <span v-else class="text-[11px] text-slate-400 font-mono truncate">
                  {{ adminSettings.username }}
                </span>
              </div>
              <p class="text-[11px] text-slate-500 dark:text-zinc-400 mt-0.5">
                {{ t('admin.account.usedFor') }} <code class="font-mono text-[10px]">/login/admin</code>
              </p>
            </div>
            <ChevronDown
              v-if="adminExpanded"
              class="w-4 h-4 shrink-0 text-slate-400"
            />
            <ChevronRight
              v-else
              class="rtl:rotate-180 w-4 h-4 shrink-0 text-slate-400"
            />
          </button>
          <div v-if="adminExpanded" class="px-4 pb-3.5 space-y-3 border-t border-slate-100 dark:border-zinc-800 pt-3">
            <div
              v-if="adminSettings.usingDefault"
              class="rounded-lg border border-amber-200/80 dark:border-amber-900/50 bg-amber-50/80 dark:bg-amber-950/30 px-3 py-2 text-xs text-amber-800 dark:text-amber-200"
            >
              {{ t('admin.account.defaultWarning') }}
            </div>
            <p class="text-[11px] text-slate-500 dark:text-zinc-400 leading-relaxed">
              {{ t('admin.account.storageNote') }}
            </p>
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 text-xs">
              <label class="space-y-1 sm:col-span-2">
                <span class="text-slate-500">{{ t('admin.account.username') }}</span>
                <input
                  v-model="adminSettings.newUsername"
                  autocomplete="username"
                  class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
                />
              </label>
              <label class="space-y-1">
                <span class="text-slate-500">{{ t('admin.account.newPassword') }}{{ adminSettings.usingDefault ? '' : t('admin.account.keepIfBlank') }}</span>
                <input
                  v-model="adminSettings.newPassword"
                  type="password"
                  autocomplete="new-password"
                  class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
                  :placeholder="adminSettings.usingDefault ? t('admin.account.minChars') : t('admin.account.keepOriginal')"
                />
              </label>
              <label class="space-y-1">
                <span class="text-slate-500">{{ t('admin.account.confirmPassword') }}</span>
                <input
                  v-model="adminSettings.confirmPassword"
                  type="password"
                  autocomplete="new-password"
                  class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
                />
              </label>
            </div>
            <div class="flex justify-end">
              <button
                type="button"
                class="btn btn-secondary btn-sm"
                :disabled="savingAdmin"
                @click="saveAdminCredentials"
              >
                {{ savingAdmin ? t('common.saving') : t('admin.account.update') }}
              </button>
            </div>
          </div>
        </section>
      </div>

      <!-- 分享群組 -->
      <div
        class="space-y-4"
        :class="mobileTab === 'groups' ? 'block' : 'hidden md:block'"
      >
        <section
          class="rounded-xl border border-slate-200 dark:border-zinc-800 bg-white dark:bg-zinc-900 px-4 py-3 space-y-3"
        >
          <div>
            <h2 class="text-sm font-semibold">{{ t('admin.groups.title') }}</h2>
            <p class="text-[11px] text-slate-500 dark:text-zinc-400 mt-0.5 leading-relaxed">
              {{ t('admin.groups.desc') }}
            </p>
          </div>
          <div class="flex flex-col sm:flex-row gap-2">
            <input
              v-model="groupForm.name"
              class="flex-1 rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2 text-xs"
              :placeholder="t('admin.groups.namePlaceholder')"
            />
            <input
              v-model="groupForm.description"
              class="flex-1 rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2 text-xs"
              :placeholder="t('admin.groups.descPlaceholder')"
            />
            <button
              type="button"
              class="btn btn-secondary btn-sm shrink-0"
              :disabled="groupSaving"
              @click="createGroup"
            >
              {{ groupSaving ? t('admin.groups.creating') : t('admin.groups.create') }}
            </button>
          </div>
          <div v-if="groupsLoading" class="text-xs text-slate-400">{{ t('common.loading') }}</div>
          <ul v-else class="space-y-2">
            <li
              v-for="g in groups"
              :key="g.id"
              class="rounded-lg border border-slate-200 dark:border-zinc-700 px-3 py-2"
            >
              <div class="flex items-center gap-2">
                <button
                  type="button"
                  class="flex-1 text-start min-w-0 cursor-pointer"
                  @click="openGroupMembers(g.id)"
                >
                  <div class="text-sm font-medium truncate">{{ g.name }}</div>
                  <div class="text-[11px] text-slate-500 truncate">
                    {{ g.description || t('admin.groups.noDesc') }} · {{ t('admin.groups.memberCount', { count: g.memberCount ?? 0 }) }}
                  </div>
                </button>
                <button
                  type="button"
                  class="text-xs text-rose-500 hover:underline cursor-pointer"
                  @click="removeGroup(g.id, g.name)"
                >
                  {{ t('common.delete') }}
                </button>
              </div>
              <div
                v-if="selectedGroupId === g.id"
                class="mt-2 pt-2 border-t border-slate-100 dark:border-zinc-800 space-y-2"
              >
                <div class="flex gap-2">
                  <input
                    v-model="memberLogin"
                    class="flex-1 rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-1.5 text-xs"
                    :placeholder="t('admin.groups.addPlaceholder')"
                    @keydown.enter="addGroupMember"
                  />
                  <button
                    type="button"
                    class="btn btn-primary btn-sm"
                    :disabled="memberAdding"
                    @click="addGroupMember"
                  >
                    {{ t('admin.groups.add') }}
                  </button>
                </div>
                <ul class="space-y-1">
                  <li
                    v-for="m in groupMembers"
                    :key="m.userId"
                    class="flex items-center justify-between text-xs px-1"
                  >
                    <span class="truncate">{{ m.login || m.userId }}
                      <span v-if="m.displayName" class="text-slate-400">（{{ m.displayName }}）</span>
                    </span>
                    <button
                      type="button"
                      class="text-rose-500 hover:underline cursor-pointer shrink-0"
                      @click="removeGroupMember(m.userId)"
                    >
                      {{ t('common.remove') }}
                    </button>
                  </li>
                  <li v-if="!groupMembers.length" class="text-slate-400 px-1">{{ t('admin.groups.noMembers') }}</li>
                </ul>
              </div>
            </li>
            <li v-if="!groups.length" class="text-xs text-slate-400 py-2">{{ t('admin.groups.empty') }}</li>
          </ul>
        </section>
      </div>

      <!-- 登入平台主區 -->
      <div
        class="space-y-4"
        :class="mobileTab === 'platforms' ? 'block' : 'hidden md:block'"
      >
        <!-- 標題列 + 新增平台 -->
        <section
          class="rounded-xl border border-slate-200 dark:border-zinc-800 bg-white dark:bg-zinc-900 px-4 py-3"
        >
          <div class="flex items-start justify-between gap-3 flex-wrap">
            <div class="min-w-0">
              <h2 class="text-sm font-semibold">{{ t('admin.tab.providers') }}</h2>
              <p class="text-[11px] text-slate-500 dark:text-zinc-400 mt-0.5 leading-relaxed">
                {{ t('admin.providers.desc') }}
              </p>
            </div>
            <div class="relative shrink-0" @click.stop>
              <button
                type="button"
                class="btn btn-secondary btn-sm"
                @click="toggleCreateMenu"
              >
                <Plus class="w-3.5 h-3.5" />
                {{ t('admin.form.addProvider') }}
                <ChevronDown class="w-3.5 h-3.5" :class="{ 'rotate-180': showCreateMenu }" />
              </button>
              <div
                v-if="showCreateMenu"
                class="absolute end-0 z-20 mt-1.5 w-72 max-w-[calc(100vw-2rem)] rounded-lg border border-slate-200 dark:border-zinc-700 bg-white dark:bg-zinc-900 shadow-lg overflow-hidden"
              >
                <div
                  v-for="opt in typeOptions"
                  :key="opt.value"
                  class="border-b border-slate-100 dark:border-zinc-800 last:border-b-0"
                >
                  <div class="px-3 pt-2.5 pb-1 flex items-baseline justify-between gap-2">
                    <span class="text-[11px] font-semibold text-slate-700 dark:text-zinc-200">{{ opt.label }}</span>
                    <span class="text-[10px] text-slate-400 truncate">{{ opt.summary }}</span>
                  </div>
                  <div class="px-3 pb-1.5 flex flex-wrap gap-x-2 gap-y-0.5">
                    <template v-for="(link, idx) in opt.setupLinks" :key="`${opt.value}-link-${idx}`">
                      <a
                        v-if="link.href"
                        :href="link.href"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="text-[10px] text-emerald-700 dark:text-emerald-400 hover:underline"
                      >
                        {{ link.label }}
                      </a>
                      <span v-else class="text-[10px] text-slate-400" :title="link.note">
                        {{ link.label }}
                      </span>
                    </template>
                  </div>
                  <button
                    v-for="action in opt.createActions"
                    :key="`${opt.value}-${action.label}`"
                    type="button"
                    class="w-full px-3 py-2 text-start text-[11px] flex items-center justify-between gap-2"
                    :class="
                      isIdOccupied(action.id)
                        ? 'opacity-50 cursor-not-allowed text-slate-400'
                        : 'hover:bg-slate-50 dark:hover:bg-zinc-800 cursor-pointer'
                    "
                    :disabled="isIdOccupied(action.id)"
                    :title="isIdOccupied(action.id) ? t('admin.msg.idOccupied', { id: action.id }) : undefined"
                    @click="openCreateWith(action)"
                  >
                    <span
                      class="font-medium"
                      :class="isIdOccupied(action.id) ? '' : 'text-slate-700 dark:text-zinc-200'"
                    >
                      {{ action.label }}
                    </span>
                    <span class="text-[10px] shrink-0">
                      {{ isIdOccupied(action.id) ? t('admin.form.occupied') : action.hint }}
                    </span>
                  </button>
                </div>
              </div>
            </div>
          </div>
        </section>

      <!-- 表單（開啟時才出現，在列表上方） -->
      <section
        v-if="showForm"
        ref="formSectionRef"
        class="rounded-xl border border-emerald-200/80 dark:border-emerald-900/50 bg-white dark:bg-zinc-900 p-4 space-y-4 scroll-mt-3"
      >
        <div class="flex items-start justify-between gap-3">
          <div>
            <h2 class="text-sm font-semibold">{{ pageTitle }}</h2>
            <p class="text-[11px] text-slate-500 dark:text-zinc-400 mt-0.5">
              {{ selectedTypeMeta.label }} · {{ t('admin.form.subtitleSuffix') }}
            </p>
          </div>
        </div>

        <!-- Callback 預覽 -->
        <div
          class="rounded-lg border border-slate-100 dark:border-zinc-800 bg-slate-50/80 dark:bg-zinc-950/40 px-3 py-2.5 space-y-1.5"
        >
          <div class="flex items-center justify-between gap-2">
            <span class="text-[11px] font-medium text-slate-600 dark:text-zinc-300">
              {{ t('admin.form.callbackHint') }}
            </span>
            <button
              type="button"
              class="inline-flex items-center gap-1 px-2 py-1 rounded-md text-[11px] border border-slate-200 dark:border-zinc-700 hover:bg-white dark:hover:bg-zinc-800 cursor-pointer disabled:opacity-50"
              :disabled="!formCallbackPreview.ready"
              @click="copyFormCallback"
            >
              <Check
                v-if="copiedCallbackId === `form:${form.id.trim() || 'draft'}`"
                class="w-3 h-3 text-emerald-600"
              />
              <Copy v-else class="w-3 h-3" />
              {{ t('common.copy') }}
            </button>
          </div>
          <code
            class="block font-mono text-[11px] break-all leading-relaxed"
            :class="formCallbackPreview.ready ? 'text-slate-700 dark:text-zinc-200' : 'text-slate-400 dark:text-zinc-500'"
          >
            {{ formCallbackPreview.text }}
          </code>
        </div>

        <!-- 基本設定 -->
        <div class="space-y-3">
          <h3 class="text-[11px] font-medium uppercase tracking-wide text-slate-400">{{ t('admin.form.sectionBasic') }}</h3>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 text-xs">
            <div class="space-y-1">
              <label class="space-y-1 block">
                <span class="text-slate-500">{{ t('admin.form.type') }}</span>
                <select
                  v-model="form.type"
                  class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
                  @change="onTypeManualChange"
                >
                  <option v-for="opt in typeOptions" :key="opt.value" :value="opt.value">
                    {{ opt.label }}
                  </option>
                </select>
              </label>
              <div
                class="rounded-lg border border-emerald-100 dark:border-emerald-900/40 bg-emerald-50/60 dark:bg-emerald-950/20 px-2.5 py-2 space-y-1"
              >
                <div class="text-[11px] font-medium text-emerald-800 dark:text-emerald-300">
                  {{ t('admin.form.createAppHint') }}
                </div>
                <ul class="space-y-1">
                  <li
                    v-for="(link, idx) in oauthSetupLinks"
                    :key="`form-oauth-${idx}`"
                    class="text-[11px] leading-snug"
                  >
                    <a
                      v-if="link.href"
                      :href="link.href"
                      target="_blank"
                      rel="noopener noreferrer"
                      class="text-emerald-700 dark:text-emerald-400 hover:underline break-all"
                    >
                      {{ link.label }}
                    </a>
                    <span v-else class="text-slate-500 dark:text-zinc-400">
                      <span class="font-medium text-slate-600 dark:text-zinc-300">{{ link.label }}：</span>{{ link.note }}
                    </span>
                  </li>
                </ul>
              </div>
            </div>
            <label class="space-y-1">
              <span class="text-slate-500">{{ t('admin.form.displayName') }}</span>
              <input
                v-model="form.name"
                class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
                :placeholder="t('admin.form.displayNamePlaceholder')"
              />
              <span class="block text-[11px] text-slate-400 leading-snug">{{ t('admin.form.displayNameHint') }}</span>
            </label>
            <label class="space-y-1 sm:col-span-2">
              <span class="text-slate-500">{{ t('admin.form.id') }}</span>
              <input
                v-model="form.id"
                :disabled="isEditing"
                class="w-full rounded-lg border bg-transparent px-2.5 py-2 disabled:opacity-60"
                :class="
                  formIdConflict
                    ? 'border-rose-400 dark:border-rose-700'
                    : 'border-slate-200 dark:border-zinc-700'
                "
                :placeholder="t('admin.form.idPlaceholder')"
              />
              <span v-if="formIdConflict" class="block text-[11px] text-rose-600 dark:text-rose-400 leading-snug">
                {{ t('admin.form.idConflict', { id: form.id.trim() }) }}
              </span>
            </label>
            <div v-if="hideBaseUrl" class="space-y-1 sm:col-span-2">
              <span class="text-slate-500">{{ t('admin.form.baseUrl') }}</span>
              <div
                class="w-full rounded-lg border border-dashed border-slate-200 dark:border-zinc-700 bg-slate-50/60 dark:bg-zinc-950/40 px-2.5 py-2 text-slate-500 dark:text-zinc-400"
              >
                {{ t('admin.form.baseUrlDefault') }}
              </div>
            </div>
            <label v-else class="space-y-1 sm:col-span-2">
              <span class="text-slate-500">
                {{ t('admin.form.baseUrl') }}
                <span v-if="baseUrlRequired" class="text-rose-500">{{ t('admin.form.requiredSuffix') }}</span>
              </span>
              <input
                v-model="form.baseUrl"
                :disabled="baseUrlLocked"
                dir="ltr"
                class="dir-ltr w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2 disabled:opacity-60"
                :placeholder="baseUrlPlaceholder"
              />
              <span class="block text-[11px] text-slate-400 leading-snug">{{ baseUrlHint }}</span>
            </label>
            <label class="space-y-1">
              <span class="text-slate-500">{{ t('admin.form.clientId') }}</span>
              <input
                v-model="form.clientId"
                dir="ltr"
                class="dir-ltr w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
                :placeholder="t('admin.form.clientIdPlaceholder')"
              />
            </label>
            <label class="space-y-1">
              <span class="text-slate-500">{{ isEditing ? t('admin.form.clientSecretKeep') : t('admin.form.clientSecret') }}</span>
              <input
                v-model="form.clientSecret"
                type="password"
                autocomplete="new-password"
                dir="ltr"
                class="dir-ltr w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
                :placeholder="isEditing ? t('admin.form.keepOriginalPlaceholder') : t('admin.form.clientIdPlaceholder')"
              />
            </label>
          </div>
        </div>

        <!-- 誰能登入 -->
        <div class="space-y-2">
          <h3 class="text-[11px] font-medium uppercase tracking-wide text-slate-400">{{ t('admin.form.sectionWho') }}</h3>
          <div class="rounded-lg border border-slate-100 dark:border-zinc-800 p-3 space-y-2.5 text-xs">
            <label class="flex items-start gap-2 cursor-pointer">
              <input v-model="form.allowAny" type="checkbox" class="rounded mt-0.5" />
              <span>
                <span class="font-medium">{{ t('admin.form.allowAny') }}</span>
                <span class="block text-[11px] text-slate-400 mt-0.5 leading-snug">
                  {{ t('admin.form.allowAnyHint') }}
                </span>
              </span>
            </label>
            <div v-if="!form.allowAny" class="space-y-1 ps-6">
              <span class="text-slate-500">{{ t('admin.form.whitelist') }}</span>
              <textarea
                v-model="form.allowUsersText"
                rows="3"
                class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2 font-mono"
                placeholder="alice&#10;bob"
              />
            </div>
          </div>
        </div>

        <!-- 啟用 -->
        <div class="space-y-2">
          <h3 class="text-[11px] font-medium uppercase tracking-wide text-slate-400">{{ t('admin.form.sectionVisibility') }}</h3>
          <label class="flex items-start gap-2 cursor-pointer text-xs rounded-lg border border-slate-100 dark:border-zinc-800 p-3">
            <input v-model="form.enabled" type="checkbox" class="rounded mt-0.5" />
            <span>
              <span class="font-medium">{{ t('admin.form.enableProvider') }}</span>
              <span class="block text-[11px] text-slate-400 mt-0.5 leading-snug">
                {{ t('admin.form.enableHint') }}
              </span>
            </span>
          </label>
        </div>

        <!-- 進階（摺疊） -->
        <div class="space-y-2">
          <button
            type="button"
            class="inline-flex items-center gap-1 text-[11px] font-medium uppercase tracking-wide text-slate-400 hover:text-slate-600 dark:hover:text-zinc-200 cursor-pointer"
            @click="form.showAdvanced = !form.showAdvanced"
          >
            <ChevronDown v-if="form.showAdvanced" class="w-3.5 h-3.5" />
            <ChevronRight v-else class="rtl:rotate-180 w-3.5 h-3.5" />
            {{ t('admin.form.advanced') }}
          </button>
          <div v-if="form.showAdvanced" class="grid grid-cols-1 gap-3 text-xs">
            <label class="space-y-1">
              <span class="text-slate-500">{{ t('admin.form.internalUrlOptional') }}</span>
              <input
                v-model="form.internalUrl"
                class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2"
                placeholder="http://gitea:3000"
              />
              <span class="block text-[11px] text-slate-400 leading-snug">
                {{ t('admin.form.internalUrlHint') }}
              </span>
            </label>
            <label class="space-y-1">
              <span class="text-slate-500">{{ isEditing ? t('admin.form.caFileKeep') : t('admin.form.caFile') }}</span>
              <input
                v-model="form.caFile"
                class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2 font-mono"
                placeholder="/etc/ssl/corp-ca.pem"
              />
            </label>
            <label class="space-y-1">
              <span class="text-slate-500">{{ isEditing ? t('admin.form.scopesKeep') : t('admin.form.scopes') }}</span>
              <input
                v-model="form.scopes"
                class="w-full rounded-lg border border-slate-200 dark:border-zinc-700 bg-transparent px-2.5 py-2 font-mono"
                placeholder="read:user"
              />
            </label>
          </div>
        </div>

        <div class="flex justify-end gap-2 pt-1 border-t border-slate-100 dark:border-zinc-800">
          <button
            type="button"
            class="btn btn-ghost btn-sm"
            @click="resetForm"
          >
            {{ t('common.cancel') }}
          </button>
          <button
            type="button"
            class="btn btn-primary btn-sm"
            :disabled="saving"
            @click="saveForm"
          >
            {{ saving ? t('common.saving') : t('admin.form.saveNow') }}
          </button>
        </div>
      </section>

      <!-- 列表 -->
      <section class="rounded-xl border border-slate-200 dark:border-zinc-800 bg-white dark:bg-zinc-900 overflow-hidden">
        <div class="px-4 py-3 border-b border-slate-100 dark:border-zinc-800 flex items-center justify-between gap-2">
          <div>
            <h2 class="text-sm font-semibold">{{ t('admin.form.sectionList') }}</h2>
            <p class="text-[11px] text-slate-400 mt-0.5">{{ t('admin.form.sectionListHint') }}</p>
          </div>
          <span class="text-[11px] text-slate-400 shrink-0">{{ t('admin.form.itemCount', { count: items.length }) }}</span>
        </div>

        <div v-if="loading && items.length === 0" class="p-8 text-xs text-slate-400 text-center">{{ t('common.loading') }}</div>

        <div
          v-else-if="items.length === 0"
          class="px-6 py-10 text-center space-y-3"
        >
          <div
            class="mx-auto w-10 h-10 rounded-full bg-slate-100 dark:bg-zinc-800 flex items-center justify-center text-slate-400"
          >
            <Settings2 class="w-5 h-5" />
          </div>
          <div class="space-y-1">
            <p class="text-sm font-medium text-slate-600 dark:text-zinc-300">{{ t('admin.form.emptyTitle') }}</p>
            <p class="text-xs text-slate-400 max-w-sm mx-auto leading-relaxed">
              {{ t('admin.form.emptyHint') }}
            </p>
          </div>
        </div>

        <ul v-else class="divide-y divide-slate-100 dark:divide-zinc-800">
          <li
            v-for="item in items"
            :key="item.id"
            class="px-4 py-3.5 flex flex-col sm:flex-row sm:items-start gap-3 hover:bg-slate-50/60 dark:hover:bg-zinc-800/30"
          >
            <div class="min-w-0 flex-1 space-y-1.5">
              <div class="flex items-center gap-2 flex-wrap">
                <span class="text-sm font-medium truncate">{{ item.name || item.id }}</span>
                <span class="text-[10px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-zinc-800 text-slate-500">
                  {{ typeLabel(item.type) }}
                </span>
                <span
                  class="text-[10px] px-1.5 py-0.5 rounded"
                  :class="item.enabled ? 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300' : 'bg-slate-200/70 dark:bg-zinc-700 text-slate-500'"
                >
                  {{ item.enabled ? t('admin.form.badgeVisible') : t('admin.form.badgeDisabled') }}
                </span>
                <span
                  class="text-[10px] px-1.5 py-0.5 rounded"
                  :class="item.allow?.any ? 'bg-sky-500/10 text-sky-700 dark:text-sky-300' : 'bg-violet-500/10 text-violet-700 dark:text-violet-300'"
                >
                  {{ item.allow?.any ? t('admin.form.badgeAny') : t('admin.form.badgeWhitelist', { count: item.allow?.users?.length ?? 0 }) }}
                </span>
              </div>
              <div class="text-[11px] text-slate-500 dark:text-zinc-400 font-mono truncate">
                id={{ item.id }}
                <template v-if="item.baseUrl"> · {{ item.baseUrl }}</template>
                {{ t('admin.form.secretSet') }}
              </div>
              <div
                v-if="item.callbackUrl"
                class="flex items-start gap-1.5 text-[11px] text-slate-400"
              >
                <span class="shrink-0 pt-0.5">{{ t('admin.form.callbackPrefix') }}</span>
                <code class="font-mono break-all min-w-0 flex-1" :title="item.callbackUrl">{{ item.callbackUrl }}</code>
                <button
                  type="button"
                  class="shrink-0 p-1 rounded hover:bg-slate-100 dark:hover:bg-zinc-800 text-slate-400 hover:text-slate-600 dark:hover:text-zinc-200 cursor-pointer"
                  :title="t('admin.form.copyCallback')"
                  @click="copyCallback(item.callbackUrl!, item.id)"
                >
                  <Check v-if="copiedCallbackId === item.id" class="w-3.5 h-3.5 text-emerald-600" />
                  <Copy v-else class="w-3.5 h-3.5" />
                </button>
              </div>
            </div>
            <div class="flex items-center gap-2 shrink-0 sm:pt-0.5">
              <button
                type="button"
                class="px-2.5 py-1 rounded-lg text-xs border border-slate-200 dark:border-zinc-700 hover:bg-slate-50 dark:hover:bg-zinc-800 cursor-pointer"
                @click="toggleEnabled(item)"
              >
                {{ item.enabled ? t('admin.form.disable') : t('admin.form.enable') }}
              </button>
              <button
                type="button"
                class="px-2.5 py-1 rounded-lg text-xs border border-slate-200 dark:border-zinc-700 hover:bg-slate-50 dark:hover:bg-zinc-800 cursor-pointer"
                @click="openEdit(item)"
              >
                {{ t('common.edit') }}
              </button>
              <button
                type="button"
                class="p-1.5 rounded-lg text-rose-500 hover:bg-rose-500/10 cursor-pointer"
                :title="t('common.delete')"
                @click="confirmDelete(item)"
              >
                <Trash2 class="w-3.5 h-3.5" />
              </button>
            </div>
          </li>
        </ul>
      </section>
      </div>
      </div>
    </main>
  </div>
</template>
