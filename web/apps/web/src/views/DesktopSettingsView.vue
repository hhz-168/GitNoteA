<script setup lang="ts">
import { computed, h, onMounted, onBeforeUnmount, ref } from 'vue'
import type { VaultSwitchJob } from '@webnote/shared-types'
import { useRouter } from 'vue-router'
import { useDialog, useMessage, NSelect } from 'naive-ui'
import { webnoteApi } from '@/api/client'
import { isNative, nativeInvoke } from '@/platform'
import { useSessionStore } from '@/stores/session'
import {
  APP_BUILD,
  APP_VERSION,
  appPlatform,
  builtAtLabel,
  versionLabel,
  type AppPlatform
} from '@/app-info'
import { checkForUpdates, type UpdateCheckResult } from '@/updates'
import PageShell from '@/components/PageShell.vue'
import ImportNotesModal from '@/components/ImportNotesModal.vue'
import {
  LOCALE_LABELS,
  LOCALE_ORDER,
  localePreference,
  setLocalePreference,
  systemLocale,
  t,
  type LocalePreference
} from '@/i18n'
import {
  ArrowLeft,
  Download,
  FileText,
  FileUp,
  FolderOpen,
  GitBranch,
  Info,
  KeyRound,
  Languages,
  Loader2,
  RotateCw,
  Search,
  Settings2
} from 'lucide-vue-next'

/**
 * 桌面單機版與行動端共用的精簡「設定」頁。
 *
 * 只放真正需要的：語言、Git 授權入口、本機筆記庫位置、重新啟動本機服務（救援用），
 * 以及版本資訊／版權。不再有 git-note service 設定（桌面版完全本機運作，不與 web 版通訊）。
 *
 * 這個頁面是 i18n 的第一個示範頁：所有文案都走 `t()`，語言在頁面上切換即時生效
 * （不 reload），介面其餘頁面之後再逐頁遷移。
 */

const session = useSessionStore()
const router = useRouter()
const message = useMessage()
const dialog = useDialog()

const vaultPath = ref('')
const reposPath = ref('')
const loadingVault = ref(true)
const restarting = ref(false)
const rebuildingIndex = ref(false)
const checkingUpdate = ref(false)
const showImportModal = ref(false)
const native = computed(() => isNative())
/** 切換本機筆記庫的背景任務（進度/階段）；非 null 且未完成時鎖住其它操作。 */
const vaultSwitchJob = ref<VaultSwitchJob | null>(null)

/**
 * 使用者在「Office 檔案開啟方式」視窗中記住的偏好。
 * 與 OfficeOpenModal 共用 `webnote.officeOpener.<ext>` 這組鍵。
 */
const OFFICE_PREF_PREFIX = 'webnote.officeOpener.'
const officePrefs = ref<{ ext: string; label: string }[]>([])

/** opener id → 顯示名稱；品牌名不翻，只有兩個通用選項跟著語系走。 */
const OPENER_LABELS: Record<string, string> = {
  'onlyoffice-desktop': 'ONLYOFFICE',
  libreoffice: 'LibreOffice',
  word: 'Microsoft Word',
  powerpoint: 'Microsoft PowerPoint',
  excel: 'Microsoft Excel',
  'wps-writer': t('settings.office.opener.wpsWriter'),
  'wps-presentation': t('settings.office.opener.wpsPresentation'),
  'wps-spreadsheets': t('settings.office.opener.wpsSpreadsheets'),
  'wps': 'WPS Office',
  chrome: 'Google Chrome',
  chromium: 'Chromium',
  edge: 'Microsoft Edge'
}

/** opener id → 顯示名稱；通用選項（系統預設／系統選擇器）跟著語系翻譯。 */
function openerLabel(id: string): string {
  if (id === 'default') return t('settings.office.openerDefault')
  if (id === 'system-chooser') return t('settings.office.openerSystemChooser')
  return OPENER_LABELS[id] ?? id
}

function loadOfficePrefs(): void {
  const out: { ext: string; label: string }[] = []
  try {
    for (let i = 0; i < window.localStorage.length; i += 1) {
      const key = window.localStorage.key(i)
      if (!key || !key.startsWith(OFFICE_PREF_PREFIX)) continue
      const ext = key.slice(OFFICE_PREF_PREFIX.length)
      const id = window.localStorage.getItem(key) ?? ''
      out.push({ ext, label: openerLabel(id) })
    }
  } catch {
    // localStorage 不可用時視為沒有偏好
  }
  officePrefs.value = out.sort((a, b) => a.ext.localeCompare(b.ext))
}

function clearOfficePrefs(): void {
  try {
    const keys: string[] = []
    for (let i = 0; i < window.localStorage.length; i += 1) {
      const key = window.localStorage.key(i)
      if (key?.startsWith(OFFICE_PREF_PREFIX)) keys.push(key)
    }
    keys.forEach((k) => window.localStorage.removeItem(k))
  } catch {
    // ignore
  }
  loadOfficePrefs()
  message.success(t('settings.office.cleared'))
}
const switchingVault = computed(
  () => Boolean(vaultSwitchJob.value) && vaultSwitchJob.value!.status !== 'done' && vaultSwitchJob.value!.status !== 'failed'
)

/**
 * 行動端（Android／iOS）。
 *
 * 這個頁面是桌面與行動共用的精簡「設定」頁，但其中幾段只有桌面有意义：
 * - **Git 副本位置**：手機的筆記庫固定在 App 私有目錄（`filesDir/vault`，ext4），
 *   `pick_vault_directory` 在行動端一律回錯誤，也沒有檔案總管可開。顯示只會誤導。
 * - **Office 文件開啟方式**：那是「用本機已安裝程式開啟」的偏好，行動端是交給
 *   系統 chooser，不讀這組 localStorage。
 * - **本機服務（重新啟動）**：行動端的後端由 gomobile 在進程內啟動，殼層沒注入
 *   `__WEBNOTE_RESTART_SIDECAR__`，按了只會跳「目前環境無法重新啟動本機服務」。
 */
const mobile = computed(() => session.isMobile)

/** 切換進行中時，除了進度以外其它操作都要停用。 */
const busy = computed(
  () => switchingVault.value || rebuildingIndex.value || restarting.value
)
const switchStageLabel = computed(() => {
  const s = vaultSwitchJob.value
  if (!s) return ''
  switch (s.status) {
    case 'switching_local':
      return t('settings.vaultSwitch.preparing')
    case 'moving':
      return s.total > 0
        ? t('settings.vaultSwitch.moving', { done: s.done, total: s.total })
        : t('settings.vaultSwitch.movingOnly')
    case 'indexing':
      return t('settings.vaultSwitch.indexing')
    case 'done':
      return t('common.done')
    case 'failed':
      return t('settings.vaultSwitch.failed', { reason: s.error || s.detail })
    default:
      return s.detail
  }
})

// ── 語言 ────────────────────────────────────────────────────────────────────

const localeOptions = computed(() => [
  {
    label: t('settings.language.auto', { locale: LOCALE_LABELS[systemLocale.value] }),
    value: 'auto'
  },
  ...LOCALE_ORDER.map((value) => ({ label: LOCALE_LABELS[value], value }))
])

function onLocaleChange(value: LocalePreference): void {
  // 只改 ref：`t()` 讀的是同一個 ref，畫面會自己重繪，不需要 reload。
  setLocalePreference(value)
}

// ── 版本資訊 ────────────────────────────────────────────────────────────────

const PLATFORM_LABELS: Record<AppPlatform, string> = {
  web: 'Web',
  desktop: 'Desktop',
  android: 'Android',
  ios: 'iOS'
}

const platform = computed(() => appPlatform())
const platformLabel = computed(() => PLATFORM_LABELS[platform.value])
const versionText = computed(() =>
  versionLabel(APP_BUILD ? t('settings.version.build', { build: APP_BUILD }) : undefined)
)
const builtAt = builtAtLabel()

function channelLabel(channel: UpdateCheckResult['channel']): string {
  return t(`settings.updates.channel.${channel}`)
}

/**
 * 手動檢查更新。
 *
 * 桌面版查 GitHub Releases 比對版本（跟 FileMgrA 一樣），有新版給連結；
 * Android／iOS 帶使用者去商店。這裡只負責把結果講清楚。
 */
async function runUpdateCheck(): Promise<void> {
  if (checkingUpdate.value) return
  checkingUpdate.value = true
  try {
    const res = await checkForUpdates()
    showUpdateResult(res)
  } finally {
    checkingUpdate.value = false
  }
}

function showUpdateResult(res: UpdateCheckResult): void {
  const store = channelLabel(res.channel)
  const body =
    res.status === 'available'
      ? t('settings.version.available', { version: res.version })
      : res.status === 'upToDate'
        ? t('settings.version.upToDate')
        : res.status === 'error'
          ? t('settings.version.checkError')
          : res.status === 'manual'
            ? t('settings.version.manual', { store })
            : t('settings.version.notConfigured')
  const url = 'url' in res ? res.url : ''
  dialog.info({
    title: t('settings.version.dialogTitle'),
    content: () =>
      h('div', { style: 'display:flex;flex-direction:column;gap:8px;' }, [
        h('div', { style: 'font-size:13px;' }, t('settings.version.currentValue', { version: versionText.value })),
        h('div', { style: 'font-size:13px;opacity:.75;line-height:1.6;' }, body)
      ]),
    positiveText: url ? t('settings.version.open', { store }) : undefined,
    negativeText: url ? t('common.cancel') : undefined,
    // 外部連結在原生模式會由 native-actions 攔下來交給系統瀏覽器／商店。
    onPositiveClick: url
      ? () => {
          window.open(url, '_blank', 'noopener')
        }
      : undefined
  })
}

let stopEvents: (() => void) | null = null

function ensureEvents() {
  if (stopEvents) return
  stopEvents = webnoteApi.connectEvents((msg) => {
    if (msg.type === 'vault_switch_progress') {
      const job = msg.data as VaultSwitchJob | undefined
      if (!job) return
      vaultSwitchJob.value = job
      if (job.status === 'done') {
        // 完成：稍等讓進度條顯示 100% 再整頁重載，讓所有查詢指向新資料夾。
        window.setTimeout(() => window.location.reload(), 600)
      } else if (job.status === 'failed') {
        message.error(t('settings.vaultSwitch.failed', { reason: job.error || job.detail }))
      }
    }
  })
}

async function rebuildIndex() {
  if (rebuildingIndex.value) return
  rebuildingIndex.value = true
  try {
    const res = await webnoteApi.rebuildIndex()
    message.success(t('settings.index.done', { count: res.indexed }))
  } catch {
    message.error(t('settings.index.failed'))
  } finally {
    rebuildingIndex.value = false
  }
}

async function loadVault() {
  try {
    const info = await webnoteApi.getVaultPath()
    vaultPath.value = info.path
    reposPath.value = info.reposPath ?? ''
  } catch {
    // 非單機模式或載入失敗：靜默略過
  } finally {
    loadingVault.value = false
  }
}

async function openVaultFolder() {
  if (!vaultPath.value) return
  try {
    await nativeInvoke('open_folder', { path: vaultPath.value })
  } catch {
    message.error(t('settings.vaultSwitch.openFailed'))
  }
}

/** 啟動背景切換任務（後端整包搬移 vault 內容並重建索引；完成由 SSE 觸發重載）。 */
async function startSwitch(picked: string) {
  ensureEvents()
  vaultSwitchJob.value = { id: '', status: 'switching_local', percent: 2, detail: t('settings.vaultSwitch.preparing'), done: 0, total: 0, target: picked }
  try {
    const job = await webnoteApi.startVaultSwitch(picked)
    vaultSwitchJob.value = job
  } catch {
    vaultSwitchJob.value = null
    message.error(t('settings.vaultSwitch.startFailed'))
  }
}

/** 選擇新的本機筆記庫資料夾並切換（整包搬：本機筆記與所有 Git 副本一起搬到新資料夾）。 */
async function pickVaultFolder() {
  if (switchingVault.value) return
  let picked: string | null = null
  try {
    picked = await nativeInvoke<string | null>('pick_vault_directory')
  } catch {
    message.error(t('settings.vaultSwitch.pickFailed'))
    return
  }
  if (!picked) return
  const target = picked
  const current = vaultPath.value
  dialog.warning({
    title: t('settings.vaultSwitch.dialogTitle'),
    content: () =>
      h('div', { style: 'display:flex;flex-direction:column;gap:8px;' }, [
        h('p', { style: 'margin:0;' }, t('settings.vaultSwitch.dialogBody')),
        current
          ? h('div', { style: 'display:flex;flex-direction:column;gap:2px;' }, [
              h('span', { style: 'font-size:12px;opacity:.6;' }, t('settings.vaultSwitch.from')),
              h('code', { style: 'font-size:12px;word-break:break-all;' }, current)
            ])
          : null,
        h('div', { style: 'display:flex;flex-direction:column;gap:2px;' }, [
          h('span', { style: 'font-size:12px;opacity:.6;' }, t('settings.vaultSwitch.to')),
          h('code', { style: 'font-size:12px;word-break:break-all;font-weight:600;' }, target)
        ])
      ]),
    positiveText: t('settings.vaultSwitch.start'),
    negativeText: t('common.cancel'),
    onPositiveClick: () => {
      void startSwitch(target)
    }
  })
}

/**
 * 「重新啟動本機服務」的中斷範圍：SSE、進行中的請求、正在搬移的副本都會斷。
 * 影響僅限進程、不動筆記檔案，所以用 warning 確認框而不是 danger。
 */
function confirmRestartService(): void {
  if (busy.value || restarting.value) return
  if (!window.__WEBNOTE_RESTART_SIDECAR__) {
    message.warning(t('settings.service.unavailable'))
    return
  }
  dialog.warning({
    title: t('settings.service.confirmTitle'),
    content: () =>
      h('p', { style: 'margin:0;line-height:1.6;' }, t('settings.service.confirmBody')),
    positiveText: t('settings.service.confirmOk'),
    negativeText: t('common.cancel'),
    onPositiveClick: () => {
      void restartService()
    }
  })
}

async function restartService() {
  const restart = window.__WEBNOTE_RESTART_SIDECAR__
  if (!restart) {
    message.warning(t('settings.service.unavailable'))
    return
  }
  restarting.value = true
  try {
    await restart()
    window.location.reload()
  } catch {
    restarting.value = false
    message.error(t('settings.service.failed'))
  }
}

function goGitAuth() {
  void router.push('/setup')
}

function goBack() {
  const back = router.options.history.state.back
  if (typeof back === 'string' && back && !back.startsWith('/settings')) {
    // replace／back：不要 push，否則歷史變成 / → /settings → /，系統返回又退回設定頁。
    void router.replace(back)
    return
  }
  void router.replace('/')
}

const copyrightYear = new Date().getFullYear()

onMounted(() => {
  // Web 版與行動端沒有本機筆記庫路徑或桌面程式開啟偏好：不必打這些請求。
  if (!native.value || mobile.value) {
    loadingVault.value = false
    return
  }
  void loadVault()
  void resumeVaultSwitch()
  loadOfficePrefs()
})

/** 若重整前有進行中的切換任務，接續顯示進度（SSE 後續會持續更新）。 */
async function resumeVaultSwitch() {
  try {
    const st = await webnoteApi.getVaultSwitchStatus()
    if (st.active && st.job) {
      ensureEvents()
      vaultSwitchJob.value = st.job
    }
  } catch {
    // 舊版 sidecar 無此端點或暫時失敗：忽略
  }
}

onBeforeUnmount(() => {
  stopEvents?.()
  stopEvents = null
})
</script>

<template>
  <PageShell width="narrow" header-variant="bar" data-testid="settings-page">
    <template #header>
      <button
        type="button"
        :disabled="busy"
        class="btn btn-ghost btn-icon shrink-0"
        :title="t('common.back')"
        :aria-label="t('common.back')"
        data-testid="page-back"
        @click="goBack"
      >
        <ArrowLeft class="rtl:rotate-180 w-4 h-4" />
      </button>
      <Settings2 class="w-4 h-4 shrink-0 text-emerald-600" />
      <h1 class="min-w-0 flex-1 text-sm font-semibold truncate">{{ t('settings.title') }}</h1>
    </template>

    <div class="space-y-6">
      <!-- 切換本機筆記庫進度（進行中才顯示，並鎖住其它操作） -->
      <section
        v-if="switchingVault"
        class="bg-white dark:bg-zinc-900 rounded-2xl border border-emerald-500/40 p-5 space-y-2 shadow-sm"
      >
        <div class="flex items-center justify-between text-xs">
          <span class="font-semibold text-emerald-700 dark:text-emerald-300 flex items-center gap-1.5">
            <Loader2 class="w-3.5 h-3.5 animate-spin" />
            {{ t('settings.vaultSwitch.title') }}
          </span>
          <span class="text-slate-500 dark:text-zinc-400">{{ vaultSwitchJob?.percent ?? 0 }}%</span>
        </div>
        <div class="h-2 rounded-full bg-slate-200 dark:bg-zinc-800 overflow-hidden">
          <div
            class="h-full rounded-full bg-emerald-500 transition-all"
            :style="{ width: `${vaultSwitchJob?.percent ?? 0}%` }"
          />
        </div>
        <p class="text-[11px] text-slate-500 dark:text-zinc-400 truncate">{{ switchStageLabel }}</p>
        <p class="text-[11px] text-amber-600 dark:text-amber-400">{{ t('settings.vaultSwitch.paused') }}</p>
      </section>

      <!-- ① 一般：語言 -->
      <section class="space-y-2">
        <h2 class="group-label">{{ t('settings.group.general') }}</h2>

        <div class="surface-card p-5 space-y-3">
          <div class="flex items-start gap-2">
            <Languages class="w-4 h-4 shrink-0 mt-0.5 text-emerald-600" />
            <div class="min-w-0 space-y-1">
              <h3 class="surface-title">{{ t('settings.language.title') }}</h3>
              <p class="surface-desc">{{ t('settings.language.desc') }}</p>
            </div>
          </div>
          <NSelect
            :value="localePreference"
            :options="localeOptions"
            size="small"
            class="w-full max-w-xs"
            :aria-label="t('settings.language.title')"
            @update:value="onLocaleChange"
          />
        </div>
      </section>

      <!-- ② 資料：Git 帳號、副本位置、匯入外部筆記、搜尋索引 -->
      <section class="space-y-2">
        <h2 class="group-label">{{ t('settings.group.data') }}</h2>

        <div v-if="native" class="surface-card p-5 space-y-3">
          <div class="flex items-start gap-2">
            <GitBranch class="w-4 h-4 shrink-0 mt-0.5 text-emerald-600" />
            <div class="min-w-0 space-y-1">
              <h3 class="surface-title">{{ t('settings.git.title') }}</h3>
              <p class="surface-desc">{{ t('settings.git.desc') }}</p>
            </div>
          </div>
          <div class="text-xs text-slate-600 dark:text-zinc-300">
            <template v-if="session.localConnected">
              {{ t('settings.git.current') }}：<span class="font-medium">{{ session.loginName }}</span>
              <span v-if="session.remoteBaseUrl" class="text-slate-400 dark:text-zinc-500"> · {{ session.remoteBaseUrl }}</span>
            </template>
            <template v-else>
              {{ t('settings.git.notConnected') }}
            </template>
          </div>
          <button
            type="button"
            :disabled="busy"
            class="btn btn-primary btn-sm max-w-full whitespace-normal"
            @click="goGitAuth"
          >
            <KeyRound class="w-3.5 h-3.5 shrink-0" />
            <span class="min-w-0 text-start">{{ session.localConnected ? t('settings.git.manage') : t('settings.git.connect') }}</span>
          </button>
        </div>

        <!-- Git 副本位置（桌面專屬：行動端與 Web 版不顯示） -->
        <div v-if="native && !mobile" class="surface-card p-5 space-y-3">
          <div class="flex items-start gap-2">
            <FolderOpen class="w-4 h-4 shrink-0 mt-0.5 text-emerald-600" />
            <div class="min-w-0 space-y-1">
              <h3 class="surface-title">{{ t('settings.vault.title') }}</h3>
              <p class="surface-desc">{{ t('settings.vault.desc') }}</p>
            </div>
          </div>
          <div
            v-if="loadingVault"
            class="text-[11px] text-slate-400 dark:text-zinc-500 inline-flex items-center gap-1.5"
          >
            <Loader2 class="w-3.5 h-3.5 animate-spin" />
            <span>{{ t('common.loading') }}</span>
          </div>
          <div v-else-if="vaultPath" class="space-y-2">
            <code class="block min-w-0 truncate px-3 py-2 rounded-xl border border-slate-200 dark:border-zinc-800 bg-slate-50 dark:bg-zinc-950 text-[11px] font-mono">
              {{ vaultPath }}
            </code>
            <div class="flex items-center gap-2 flex-wrap">
              <button
                type="button"
                :disabled="busy"
                class="btn btn-secondary btn-sm shrink-0"
                @click="pickVaultFolder"
              >
                <Loader2 v-if="switchingVault" class="w-3.5 h-3.5 animate-spin" />
                <FolderOpen v-else class="w-3.5 h-3.5" />
                <span>{{ switchingVault ? t('settings.vault.picking') : t('settings.vault.pick') }}</span>
              </button>
              <button
                type="button"
                :disabled="busy"
                class="btn btn-secondary btn-sm shrink-0"
                @click="openVaultFolder"
              >
                <FolderOpen class="w-3.5 h-3.5" />
                <span>{{ t('settings.vault.open') }}</span>
              </button>
            </div>
          </div>
          <p v-if="reposPath" class="text-[11px] text-slate-400 dark:text-zinc-500">
            {{ t('settings.vault.reposLabel') }}
            <code class="font-mono break-all">{{ reposPath }}</code>
          </p>
        </div>

        <!-- 匯入外部筆記（Synology Note .nsx / Evernote .enex，Web 與 Desktop 共用） -->
        <!-- web 的本機管理員模式沒有 Git 工作區可用，匯入流程走不下去，直接隱藏 -->
        <div v-if="!mobile && (native || session.gitMode)" class="surface-card p-5 space-y-3">
          <div class="flex items-start gap-2">
            <FileUp class="w-4 h-4 shrink-0 mt-0.5 text-emerald-600" />
            <div class="min-w-0 space-y-1">
              <h3 class="surface-title">{{ t('settings.import.title') }}</h3>
              <p class="surface-desc">{{ t('settings.import.desc') }}</p>
            </div>
          </div>
          <button
            type="button"
            :disabled="busy"
            class="btn btn-secondary btn-sm max-w-full whitespace-normal"
            data-testid="open-import-notes"
            @click="showImportModal = true"
          >
            <FileUp class="w-3.5 h-3.5 shrink-0" />
            <span class="min-w-0 text-start">{{ t('settings.import.open') }}</span>
          </button>
        </div>

        <div class="surface-card p-5 space-y-3">
          <div class="flex items-start gap-2">
            <Search class="w-4 h-4 shrink-0 mt-0.5 text-emerald-600" />
            <div class="min-w-0 space-y-1">
              <h3 class="surface-title">{{ t('settings.index.title') }}</h3>
              <p class="surface-desc">{{ t('settings.index.desc') }}</p>
            </div>
          </div>
          <button
            type="button"
            :disabled="busy"
            class="btn btn-secondary btn-sm max-w-full whitespace-normal"
            @click="rebuildIndex"
          >
            <Loader2 v-if="rebuildingIndex" class="w-3.5 h-3.5 shrink-0 animate-spin" />
            <Search v-else class="w-3.5 h-3.5 shrink-0" />
            <span class="min-w-0 text-start">{{ rebuildingIndex ? t('settings.index.rebuilding') : t('settings.index.rebuild') }}</span>
          </button>
        </div>
      </section>

      <!-- ③ 系統：Office 開啟方式、本機服務（桌面專屬） -->
      <section v-if="native && !mobile" class="space-y-2">
        <h2 class="group-label">{{ t('settings.group.system') }}</h2>

        <div class="surface-card p-5 space-y-3">
          <div class="flex items-start gap-2">
            <FileText class="w-4 h-4 shrink-0 mt-0.5 text-emerald-600" />
            <div class="min-w-0 space-y-1">
              <h3 class="surface-title">{{ t('settings.office.title') }}</h3>
              <p class="surface-desc">{{ t('settings.office.desc') }}</p>
            </div>
          </div>
          <div v-if="officePrefs.length" class="space-y-1">
            <p
              v-for="pref in officePrefs"
              :key="pref.ext"
              class="text-[11px] text-slate-500 dark:text-zinc-400"
            >
              <code class="font-mono">.{{ pref.ext }}</code> → {{ pref.label }}
            </p>
          </div>
          <p v-else class="text-[11px] text-slate-400 dark:text-zinc-500">
            {{ t('settings.office.none') }}
          </p>
          <button
            v-if="officePrefs.length"
            type="button"
            class="btn btn-secondary btn-sm"
            @click="clearOfficePrefs"
          >
            <RotateCw class="w-3.5 h-3.5" />
            <span>{{ t('settings.office.clear') }}</span>
          </button>
        </div>

        <!-- 救援用：只影響本機服務進程，不動筆記檔案，因此確認框走 warning 樣式 -->
        <div class="surface-card p-5 space-y-3">
          <div class="flex items-start gap-2">
            <RotateCw class="w-4 h-4 shrink-0 mt-0.5 text-emerald-600" />
            <div class="min-w-0 space-y-1">
              <h3 class="surface-title">{{ t('settings.service.title') }}</h3>
              <p class="surface-desc">{{ t('settings.service.desc') }}</p>
            </div>
          </div>
          <button
            type="button"
            :disabled="busy"
            class="btn btn-secondary btn-sm"
            data-testid="restart-service"
            @click="confirmRestartService"
          >
            <Loader2 v-if="restarting" class="w-3.5 h-3.5 animate-spin" />
            <RotateCw v-else class="w-3.5 h-3.5" />
            <span>{{ restarting ? t('settings.service.restarting') : t('settings.service.restart') }}</span>
          </button>
        </div>
      </section>

      <!-- ④ 關於：版本 + 版權收在同一張卡，捲到底不會再看到一大段重複說明 -->
      <section class="space-y-2">
        <h2 class="group-label">{{ t('settings.group.about') }}</h2>

        <div class="surface-card p-5 space-y-3">
          <div class="flex items-start gap-2">
            <Info class="w-4 h-4 shrink-0 mt-0.5 text-emerald-600" />
            <div class="min-w-0 space-y-1">
              <h3 class="surface-title">{{ t('settings.version.title') }}</h3>
              <p class="surface-desc">{{ t('settings.version.desc') }}</p>
            </div>
          </div>
          <dl class="text-xs space-y-1 text-slate-600 dark:text-zinc-300">
            <div class="flex items-center gap-2">
              <dt class="text-slate-400 dark:text-zinc-500 shrink-0">{{ t('app.name') }}</dt>
              <dd class="font-medium" data-testid="app-version">{{ versionText }}</dd>
            </div>
            <div class="flex items-center gap-2">
              <dt class="text-slate-400 dark:text-zinc-500 shrink-0">{{ t('settings.version.platform') }}</dt>
              <dd class="font-medium" data-testid="app-platform">{{ platformLabel }}</dd>
            </div>
            <div v-if="builtAt" class="flex items-center gap-2">
              <dt class="text-slate-400 dark:text-zinc-500 shrink-0">{{ t('settings.version.builtAt') }}</dt>
              <dd class="font-mono text-[11px]">{{ builtAt }}</dd>
            </div>
          </dl>
          <button
            v-if="native"
            type="button"
            :disabled="checkingUpdate"
            class="btn btn-secondary btn-sm"
            data-testid="check-update"
            @click="runUpdateCheck"
          >
            <Loader2 v-if="checkingUpdate" class="w-3.5 h-3.5 animate-spin" />
            <Download v-else class="w-3.5 h-3.5" />
            <span>{{ checkingUpdate ? t('settings.version.checking') : t('settings.version.check') }}</span>
          </button>

          <!-- 版權：一行帶過（原本自成一張卡，價值比不上佔掉的版面） -->
          <div class="pt-3 border-t border-slate-200 dark:border-zinc-800 flex flex-wrap items-center gap-x-2 gap-y-1 text-[11px] text-slate-400 dark:text-zinc-500">
            <span>{{ t('settings.copyright.holder', { year: copyrightYear }) }}</span>
            <span aria-hidden="true">·</span>
            <!-- 原生模式由 native-actions 攔截 http 連結，交給系統瀏覽器開啟 -->
            <a
              href="https://haofutech.com/"
              target="_blank"
              rel="noopener noreferrer"
              class="font-medium text-emerald-700 dark:text-emerald-400 hover:underline"
            >
              {{ t('settings.copyright.visit') }}
            </a>
          </div>
        </div>
      </section>
    </div>

    <ImportNotesModal :show="showImportModal" @close="showImportModal = false" />
  </PageShell>
</template>
