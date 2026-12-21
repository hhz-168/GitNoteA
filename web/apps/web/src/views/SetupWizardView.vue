<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useDialog, useMessage } from 'naive-ui'
import { ApiError, webnoteApi } from '@/api/client'
import { useSessionStore } from '@/stores/session'
import { consumeDoubleBackToExit, pushAndroidBackHandler } from '@/composables/useAndroidBack'
import { isMobileApp, isNative, nativeInvoke } from '@/platform'
import { t } from '@/i18n'
import type { GitConnectionInfo } from '@webnote/shared-types'
import {
  GIT_PROVIDER_PRESETS as PROVIDERS,
  patTokenPageUrl,
  presetById,
  type GitProviderPreset,
  type PatProviderType
} from '@/constants/gitProviders'
import {
  AlertTriangle,
  ArrowLeft,
  CheckCircle2,
  ExternalLink,
  GitBranch,
  Github,
  Loader2,
  Eye,
  EyeOff,
  HardDrive,
  KeyRound,
  LogIn,
  RotateCw,
  Server,
  ShieldCheck,
  Trash2
} from 'lucide-vue-next'
import BrandMark from '@/components/BrandMark.vue'
import PageShell from '@/components/PageShell.vue'

/**
 * 桌面／行動單機模式的 Git 連線／授權頁。
 *
 * 預設只有一條主要路徑：
 *  - 一鍵登入：內建 GitNoteA 官方服務（https://note.minortool.com），由服務代理 OAuth，
 *    client secret 只留在伺服器，使用者不必填任何 service 網址或 Token。
 * 進階路徑（收在「其他選項」的低調連結後）：
 *  - /setup?method=token：Personal Access Token 直連三大 Git 平台（GitLab／Gitea 可自改網址）；
 *  - /setup?method=custom：改用自建 GitNoteA 授權服務，並可一鍵切回官方預設。
 */

const session = useSessionStore()
const router = useRouter()
const route = useRoute()
const message = useMessage()
const dialog = useDialog()

/** 授權方式：預設 oauth（一鍵登入）；method=token 顯示 Access Token 表單；method=custom 設定自建授權服務 */
const authMethod = computed<'oauth' | 'token' | 'custom'>(() => {
  const method = String(route.query.method || '')
  if (method === 'token') return 'token'
  if (method === 'custom') return 'custom'
  return 'oauth'
})

const FALLBACK_OFFICIAL_SERVICE_URL = 'https://note.minortool.com'
const officialServiceUrl = computed(() =>
  (session.defaultServiceUrl || FALLBACK_OFFICIAL_SERVICE_URL).replace(/\/+$/, '')
)
const currentServiceUrl = computed(() =>
  (session.serviceUrl || officialServiceUrl.value).replace(/\/+$/, '')
)
const usingCustomService = computed(() => currentServiceUrl.value !== officialServiceUrl.value)

// --- 自建授權服務 ---
const customServiceInput = ref('')
const customServiceSaving = ref(false)
const revertingService = ref(false)
const customServiceError = ref('')

watch(
  authMethod,
  (method) => {
    if (method !== 'custom') return
    customServiceError.value = ''
    customServiceInput.value = usingCustomService.value ? currentServiceUrl.value : ''
  },
  { immediate: true }
)

/** 只接受 http/https 根網址（不夾帶帳密、路徑、查詢或片段），與後端 NormalizeServiceURL 一致。 */
function normalizeCustomServiceInput(raw: string): string | null {
  const trimmed = raw.trim()
  if (!trimmed) return null
  try {
    const url = new URL(trimmed)
    if (url.protocol !== 'http:' && url.protocol !== 'https:') return null
    if (!url.hostname || url.username || url.password || url.search || url.hash) return null
    if (url.pathname && url.pathname !== '/') return null
    return url.origin
  } catch {
    return null
  }
}

/** 切到自建授權服務設定頁（保留來源 query）。 */
function openCustomServiceSetup() {
  void router.push({ path: '/setup', query: { ...route.query, method: 'custom' } })
}

/** 離開自建授權服務設定頁：從設定頁進來就回設定頁，否則回一鍵登入頁。 */
function leaveCustomSetup() {
  if (route.query.from === 'settings') {
    void router.replace('/settings')
    return
  }
  backToOneClick()
}

async function saveCustomService() {
  if (customServiceSaving.value) return
  const url = normalizeCustomServiceInput(customServiceInput.value)
  if (!url) {
    customServiceError.value = t('setup.serviceUrlInvalid')
    return
  }
  customServiceSaving.value = true
  customServiceError.value = ''
  try {
    await webnoteApi.updateAdminSystemSettings({ serviceUrl: url, serviceEnabled: true })
    await session.initSession().catch(() => undefined)
    message.success(
      t(url === officialServiceUrl.value ? 'setup.customServiceReverted' : 'setup.customServiceSaved')
    )
    leaveCustomSetup()
  } catch (err) {
    customServiceError.value = err instanceof Error && err.message ? err.message : t('setup.serviceSaveFailed')
  } finally {
    customServiceSaving.value = false
  }
}

async function revertOfficialService(leaveCustomView = false) {
  if (revertingService.value) return
  revertingService.value = true
  customServiceError.value = ''
  try {
    await webnoteApi.updateAdminSystemSettings({ serviceUrl: '', serviceEnabled: true })
    await session.initSession().catch(() => undefined)
    message.success(t('setup.customServiceReverted'))
    if (leaveCustomView) leaveCustomSetup()
  } catch (err) {
    const msg = err instanceof Error && err.message ? err.message : t('setup.serviceSaveFailed')
    if (leaveCustomView) {
      customServiceError.value = msg
    } else {
      message.error(msg)
    }
  } finally {
    revertingService.value = false
  }
}

const selectedPresetId = ref<GitProviderPreset['id']>('github')
const providerType = ref<PatProviderType>('github')
const baseUrl = ref('https://github.com')
const token = ref('')
const showToken = ref(false)
const submitting = ref(false)
const tokenError = ref('')
const startingLocal = ref(false)

// --- 一鍵 OAuth（走內建 GitNoteA 服務配對）---
const pairing = ref(false)
const pairError = ref('')
let pairSeq = 0

const currentPreset = computed(() => presetById(selectedPresetId.value))
const tokenPageUrl = computed(() => patTokenPageUrl(providerType.value, baseUrl.value))
const canSubmitToken = computed(
  () => !submitting.value && token.value.trim().length > 0 && baseUrl.value.trim().length > 0
)

// 已登錄的遠端 Git 帳號（包含其他平台／自架站；同一帳號重新輸入 Token 會覆蓋原本授權）
const gitConnections = ref<GitConnectionInfo[]>([])

async function loadGitConnections() {
  try {
    const res = await webnoteApi.listGitConnections()
    gitConnections.value = res.items ?? []
  } catch {
    // 讀取失敗不阻擋連線操作
  }
}

onMounted(loadGitConnections)

function providerIcon(type: string) {
  if (type === 'github') return Github
  if (type === 'gitlab') return GitBranch
  return Server
}

const revokingConnectionId = ref('')

async function revokeConnection(conn: GitConnectionInfo) {
  if (revokingConnectionId.value) return
  revokingConnectionId.value = conn.id
  try {
    await webnoteApi.revokeGitConnection(conn.id)
    await session.initSession().catch(() => undefined)
    await loadGitConnections()
    message.success(t('setup.revokeSuccess'))
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('setup.revokeFailed'))
  } finally {
    revokingConnectionId.value = ''
  }
}

/** 移除授權：與「選擇筆記庫」頁相同的二次確認與行為。 */
function confirmRevoke(conn: GitConnectionInfo) {
  dialog.warning({
    title: t('setup.revokeTitle'),
    content: t('setup.revokeBody', { name: conn.displayName || conn.login }),
    positiveText: t('setup.revokeOk'),
    negativeText: t('common.cancel'),
    onPositiveClick: () => revokeConnection(conn)
  })
}

function selectProvider(preset: GitProviderPreset) {
  selectedPresetId.value = preset.id
  providerType.value = preset.type
  // 切換服務商時帶入預設網址；保留使用者自行輸入的自架網址
  if (!baseUrl.value.trim() || PROVIDERS.some((p) => p.baseUrl === baseUrl.value.trim())) {
    baseUrl.value = preset.baseUrl
  }
}

/** 授權成功後的共同導向：重新整理 session，再依來源決定去選庫。 */
async function finishConnected() {
  await session.initSession().catch(() => undefined)
  // 從本機筆記按「連結遠端」進來：授權後去遠端清單建立新庫，並把指定的本機副本搬進去（publish=1）。
  if (route.query.from === 'link-local' || route.query.from === 'sync-local') {
    const query: Record<string, string> = { tab: 'remote', create: '1', publish: '1' }
    if (typeof route.query.localCopy === 'string' && route.query.localCopy) {
      query.localCopy = route.query.localCopy
    }
    await router.replace({ path: '/workspace/select', query })
    return
  }
  // 其餘情境（含首次啟動、已有本機筆記或既有 Git 工作區）：一律進選庫頁的
  // 「選擇遠端儲存庫」分頁，讓使用者在剛授權的帳號下挑選或建立筆記庫。
  await router.replace({ path: '/workspace/select', query: { tab: 'remote' } })
}

/** 切到 Access Token 設定頁（保留來源 query，例如 from=select）。 */
function openTokenSetup() {
  void router.push({ path: '/setup', query: { ...route.query, method: 'token' } })
}

/** 回到預設的一鍵登入頁。 */
function backToOneClick() {
  const query = { ...route.query }
  delete query.method
  void router.push({ path: '/setup', query })
}

/**
 * 一鍵 OAuth：向內建 GitNoteA 服務取得配對碼與授權頁網址 → 以系統瀏覽器開啟 →
 * 由本機 sidecar 輪詢配對結果（取回 Token 後加密存成本機連線）。
 */
async function authorizeViaService() {
  if (pairing.value || submitting.value || startingLocal.value) return
  const seq = ++pairSeq
  pairing.value = true
  pairError.value = ''
  try {
    const start = await webnoteApi.startLocalServicePair()
    if (seq !== pairSeq) return
    // 授權一律在系統瀏覽器完成；App 只負責輪詢結果。
    try {
      if (isNative()) {
        await nativeInvoke('open_external', { url: start.pairUrl })
      } else {
        window.open(start.pairUrl, '_blank', 'noopener')
      }
    } catch {
      throw new Error(t('setup.serviceOpenFailed'))
    }
    const deadline = Date.now() + Math.max(30, start.expiresInSeconds || 180) * 1000
    for (;;) {
      if (seq !== pairSeq) return
      const res = await webnoteApi.pollLocalServicePair(start.code)
      if (seq !== pairSeq) return
      if (res.status === 'ready') break
      if (res.status === 'expired') throw new Error(t('setup.serviceTimeout'))
      if (res.status === 'error') throw new Error(res.error || t('setup.serviceFailed'))
      if (Date.now() >= deadline) throw new Error(t('setup.serviceTimeout'))
      await new Promise((resolve) => window.setTimeout(resolve, 1500))
    }
    message.success(t('setup.serviceConnected'))
    await finishConnected()
  } catch (err) {
    if (seq !== pairSeq) return
    if (err instanceof ApiError) {
      if (err.code === 'SERVICE_NOT_CONFIGURED' || err.code === 'INVALID_SERVICE_URL') {
        pairError.value = t('setup.serviceFailed')
      } else {
        pairError.value = err.message
      }
    } else if (err instanceof Error && err.message === t('setup.serviceOpenFailed')) {
      pairError.value = err.message
    } else {
      pairError.value = t('setup.serviceFailed')
    }
  } finally {
    if (seq === pairSeq) pairing.value = false
  }
}

async function connectWithToken() {
  if (submitting.value) return
  const trimmed = token.value.trim()
  if (!trimmed) {
    tokenError.value = t('setup.tokenRequired')
    return
  }
  submitting.value = true
  tokenError.value = ''
  try {
    const res = await webnoteApi.connectLocalGit({
      provider: providerType.value,
      baseUrl: baseUrl.value.trim(),
      token: trimmed
    })
    token.value = ''
    showToken.value = false
    message.success(
      t('setup.connectedAs', { account: res.account?.displayName || res.account?.login || t('setup.remoteAccount') })
    )
    if (res.warning) message.warning(res.warning)
    await finishConnected()
  } catch (err) {
    if (err instanceof ApiError) {
      if (err.code === 'GIT_AUTH_FAILED') {
        tokenError.value = t('setup.tokenInvalid', {
          provider: currentPreset.value.label,
          scope: t(currentPreset.value.scopeHintKey)
        })
      } else if (err.code === 'INVALID_BASE_URL') {
        tokenError.value = t('setup.badBaseUrl')
      } else {
        tokenError.value = err.message
      }
    } else {
      tokenError.value = err instanceof Error ? err.message : t('setup.connectFailed')
    }
  } finally {
    submitting.value = false
  }
}

async function startLocalNotebook() {
  if (startingLocal.value || submitting.value) return
  startingLocal.value = true
  tokenError.value = ''
  try {
    await webnoteApi.enableLocalNotebook()
    await session.initSession().catch(() => undefined)
    await router.replace('/')
  } catch (err) {
    tokenError.value = err instanceof Error ? err.message : t('setup.useLocalFailed')
    message.error(tokenError.value)
  } finally {
    startingLocal.value = false
  }
}

async function goNext() {
  // 桌面版必須有 Git 筆記庫才能進工作台：尚未選庫一律先去選庫／Clone。
  if (session.workspace) {
    await router.replace('/')
  } else {
    await router.replace({ path: '/workspace/select', query: { tab: 'remote' } })
  }
}

/**
 * 回上頁：
 * - 有上一頁歷史（非精靈本身）→ 直接回上一頁；
 * - 否則已授權/已略過 → 回設定頁（Git 授權的主入口）；
 * - 首次啟動且尚未決定 → 等同「先不連接」離開精靈。
 */
/** @returns true＝已導航；false＝卡在未連線狀態（系統返回可接「再按一次離開」） */
function navigateSetupBack(): boolean {
  if (route.query.from === 'select') {
    void router.replace({ path: '/workspace/select', query: { tab: 'remote' } })
    return true
  }
  if (route.query.from === 'link-local' || route.query.from === 'sync-local') {
    void router.replace({ path: '/workspace/select' })
    return true
  }
  if (authMethod.value === 'custom') {
    leaveCustomSetup()
    return true
  }
  if (authMethod.value === 'token') {
    backToOneClick()
    return true
  }
  const back = router.options.history.state.back
  const hasPrev =
    typeof back === 'string' && back && !back.startsWith('/setup') && !back.startsWith('/connect')
  if (hasPrev) {
    router.back()
    return true
  }
  if (session.localConnected || session.localNotebook) {
    void router.replace(session.workspace ? '/' : '/settings')
    return true
  }
  return false
}

function goBack() {
  if (navigateSetupBack()) return
  message.warning(t('setup.finishGitFirst'))
}

const stopAndroidBack = isMobileApp()
  ? pushAndroidBackHandler(() => {
      if (navigateSetupBack()) return true
      return consumeDoubleBackToExit(t('setup.pressAgainToLeave'))
    })
  : undefined
onBeforeUnmount(() => {
  pairSeq += 1 // 離開頁面即停止配對輪詢
  stopAndroidBack?.()
})
</script>

<template>
  <PageShell width="narrow" header-variant="bar" data-testid="setup-page">
    <template #header>
      <button
        type="button"
        class="btn btn-secondary btn-icon shrink-0"
        :title="t('common.back')"
        :aria-label="t('common.back')"
        data-testid="page-back"
        @click="goBack"
      >
        <ArrowLeft class="rtl:rotate-180 w-4 h-4" />
      </button>
      <KeyRound class="w-4 h-4 shrink-0 text-emerald-600" />
      <h1 class="text-sm font-semibold truncate">{{ t('setup.title') }}</h1>
    </template>

    <div class="bg-white dark:bg-zinc-900 rounded-2xl shadow-sm border border-slate-200 dark:border-zinc-800 p-5 sm:p-7 space-y-5">
      <div class="text-center">
        <BrandMark class="w-12 h-12 mx-auto shadow-md" />
      </div>

      <!-- 一鍵登入（預設）：由內建 GitNoteA 服務代理 OAuth，使用者不需填 service 網址或 Token -->
      <template v-if="authMethod === 'oauth'">
        <section
          class="rounded-2xl border border-emerald-500/30 bg-emerald-500/[0.04] p-5 space-y-4 text-center"
          data-testid="setup-service-pair"
        >
          <div class="space-y-1.5">
            <div class="mx-auto w-10 h-10 rounded-2xl bg-emerald-500/10 text-emerald-600 flex items-center justify-center">
              <LogIn class="w-5 h-5" />
            </div>
            <h2 class="text-base font-bold">{{ t('setup.oauthHeading') }}</h2>
            <p class="text-xs text-slate-500 dark:text-zinc-400 leading-relaxed">
              {{ t('setup.oauthDesc') }}
            </p>
          </div>

          <template v-if="pairing">
            <div class="p-3 rounded-xl bg-emerald-500/10 text-emerald-700 dark:text-emerald-300 text-xs inline-flex items-center justify-center gap-2">
              <Loader2 class="w-3.5 h-3.5 animate-spin shrink-0" />
              <span>{{ t('setup.serviceWaiting') }}</span>
            </div>
            <p class="text-[11px] text-slate-500 dark:text-zinc-400">{{ t('setup.serviceWaitHint') }}</p>
          </template>
          <button
            v-else
            type="button"
            class="w-full px-4 py-3 rounded-xl text-sm font-semibold text-white bg-emerald-600 hover:bg-emerald-700 inline-flex items-center justify-center gap-2 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            :disabled="submitting || startingLocal"
            data-testid="setup-service-authorize"
            @click="authorizeViaService"
          >
            <LogIn class="w-4 h-4" />
            <span>{{ t('setup.oauthButton') }}</span>
          </button>

          <div
            v-if="pairError"
            class="p-3 rounded-lg bg-rose-500/10 border border-rose-500/20 text-rose-600 dark:text-rose-400 text-xs break-words text-start"
          >
            {{ pairError }}
          </div>

          <div
            v-if="usingCustomService"
            class="rounded-xl border border-slate-200 dark:border-zinc-800 bg-slate-50/70 dark:bg-zinc-950/40 px-3 py-2 space-y-1 text-[11px] text-slate-500 dark:text-zinc-400"
            data-testid="setup-custom-service-active"
          >
            <div class="flex items-center justify-center gap-1.5">
              <span>{{ t('setup.customServiceCurrentLabel') }}：</span>
              <code class="text-slate-600 dark:text-zinc-300 break-all">{{ currentServiceUrl }}</code>
              <span class="px-1 py-0.5 rounded bg-amber-500/15 text-amber-700 dark:text-amber-300 text-[10px] shrink-0">
                {{ t('setup.customServiceTagCustom') }}
              </span>
            </div>
            <button
              type="button"
              class="mx-auto inline-flex items-center gap-1 text-[11px] text-slate-500 hover:text-emerald-600 dark:text-zinc-400 dark:hover:text-emerald-400 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
              :disabled="pairing || revertingService || startingLocal || submitting"
              data-testid="setup-revert-official-service"
              @click="revertOfficialService(false)"
            >
              <Loader2 v-if="revertingService" class="w-3 h-3 animate-spin" />
              <RotateCw v-else class="w-3 h-3" />
              <span>{{ t('setup.revertOfficialService') }}</span>
            </button>
          </div>

          <p class="text-[11px] text-slate-500 dark:text-zinc-400 inline-flex items-center justify-center gap-1.5">
            <ShieldCheck class="w-3.5 h-3.5 text-emerald-600 shrink-0" />
            <span>{{ t('setup.oauthTrustHint') }}</span>
          </p>
        </section>

        <div class="relative">
          <div class="absolute inset-0 flex items-center" aria-hidden="true">
            <div class="w-full border-t border-slate-200 dark:border-zinc-800"></div>
          </div>
          <div class="relative flex justify-center">
            <span class="px-2 bg-white dark:bg-zinc-900 text-[11px] text-slate-400 dark:text-zinc-500">
              {{ t('setup.otherOptions') }}
            </span>
          </div>
        </div>

        <div class="flex flex-col items-center gap-2.5">
          <button
            type="button"
            class="text-xs text-slate-500 hover:text-emerald-600 dark:text-zinc-400 dark:hover:text-emerald-400 inline-flex items-center gap-1.5 cursor-pointer"
            data-testid="setup-use-token"
            @click="openTokenSetup"
          >
            <KeyRound class="w-3.5 h-3.5" />
            <span>{{ t('setup.useAccessToken') }}</span>
          </button>
          <template v-if="!session.localConnected && gitConnections.length === 0">
            <button
              type="button"
              class="text-xs text-slate-500 hover:text-emerald-600 dark:text-zinc-400 dark:hover:text-emerald-400 inline-flex items-center gap-1.5 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
              :disabled="startingLocal || submitting"
              data-testid="setup-use-local"
              @click="startLocalNotebook"
            >
              <Loader2 v-if="startingLocal" class="w-3.5 h-3.5 animate-spin" />
              <HardDrive v-else class="w-3.5 h-3.5" />
              <span>{{ startingLocal ? t('setup.useLocalWorking') : t('setup.useLocal') }}</span>
            </button>
            <p class="text-[11px] text-slate-400 dark:text-zinc-500 leading-relaxed text-center max-w-sm">
              {{ t('setup.useLocalHint') }}
            </p>
          </template>
          <button
            type="button"
            class="text-[11px] text-slate-400 hover:text-emerald-600 dark:text-zinc-500 dark:hover:text-emerald-400 inline-flex items-center gap-1.5 cursor-pointer"
            data-testid="setup-use-custom-service"
            @click="openCustomServiceSetup"
          >
            <Server class="w-3.5 h-3.5" />
            <span>{{ t('setup.useCustomService') }}</span>
          </button>
        </div>
      </template>

      <!-- 已登錄的 Git 帳號 -->
      <section v-if="gitConnections.length > 0" class="space-y-2">
        <div class="flex items-center justify-between gap-2">
          <h2 class="text-sm font-bold text-slate-700 dark:text-zinc-200">{{ t('setup.accountsHeading') }}</h2>
          <button
            v-if="session.localConnected"
            type="button"
            class="btn btn-ghost btn-xs"
            @click="goNext"
          >
            {{ t('setup.backToNotes') }}
          </button>
        </div>
        <ul class="space-y-1.5">
          <li
            v-for="conn in gitConnections"
            :key="conn.id"
            class="flex items-center justify-between gap-3 px-3 py-2 rounded-xl border border-slate-200 dark:border-zinc-800 bg-slate-50/70 dark:bg-zinc-950/40"
          >
            <div class="flex items-center gap-2 min-w-0">
              <img
                v-if="conn.avatar"
                :src="conn.avatar"
                alt="avatar"
                class="w-6 h-6 rounded-full shrink-0"
              />
              <div
                v-else
                class="w-6 h-6 rounded-full bg-slate-200 dark:bg-zinc-700 text-slate-500 dark:text-zinc-300 flex items-center justify-center shrink-0"
              >
                <component :is="providerIcon(conn.providerType)" class="w-3.5 h-3.5" />
              </div>
              <div class="min-w-0">
                <div class="flex items-center gap-1.5 flex-wrap">
                  <span class="text-xs font-medium text-slate-800 dark:text-zinc-100 truncate">
                    {{ conn.displayName || conn.login }}
                  </span>
                  <span class="px-1.5 py-0.5 rounded bg-slate-200/70 dark:bg-zinc-800 text-[10px] text-slate-600 dark:text-zinc-300">
                    {{ conn.providerName }}
                  </span>
                  <span
                    v-if="conn.isActive"
                    class="px-1.5 py-0.5 rounded bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 text-[10px] inline-flex items-center gap-0.5"
                  >
                    <CheckCircle2 class="w-2.5 h-2.5" />
                    {{ t('setup.activeAccount') }}
                  </span>
                </div>
                <p class="text-[10px] text-slate-400 dark:text-zinc-500 truncate">
                  {{ conn.login }}<span v-if="conn.baseUrl"> · {{ conn.baseUrl }}</span>
                </p>
              </div>
            </div>
            <button
              type="button"
              class="btn btn-danger-ghost btn-icon shrink-0"
              :disabled="revokingConnectionId === conn.id"
              :title="t('setup.revokeTitleAttr')"
              @click="confirmRevoke(conn)"
            >
              <Loader2 v-if="revokingConnectionId === conn.id" class="w-3.5 h-3.5 animate-spin" />
              <Trash2 v-else class="w-3.5 h-3.5" />
            </button>
          </li>
        </ul>
        <p class="text-[11px] text-amber-700 dark:text-amber-300 flex items-start gap-1.5">
          <AlertTriangle class="w-3.5 h-3.5 shrink-0 mt-0.5" />
          <span>{{ t('setup.overwriteHint') }}</span>
        </p>
      </section>

      <div
        v-if="gitConnections.length === 0 && session.localConnected"
        class="p-3 rounded-lg bg-emerald-500/10 border border-emerald-500/25 text-emerald-700 dark:text-emerald-300 text-xs flex items-center justify-between gap-3"
      >
        <span class="inline-flex items-center gap-2">
          <CheckCircle2 class="w-4 h-4 shrink-0" />
          <span>{{ t('setup.alreadyConnected') }}</span>
        </span>
        <button type="button" class="btn btn-ghost btn-xs" @click="goNext">
          {{ t('setup.backToNotes') }}
        </button>
      </div>

      <template v-if="authMethod === 'token'">
        <div>
          <button
            type="button"
            class="btn btn-ghost btn-xs -ms-2 shrink-0"
            data-testid="setup-back-oauth"
            @click="backToOneClick"
          >
            <ArrowLeft class="rtl:rotate-180 w-3.5 h-3.5" />
            <span>{{ t('setup.backToOneClick') }}</span>
          </button>
        </div>
      <section class="space-y-4">
        <div class="flex items-center gap-2">
          <KeyRound class="w-4 h-4 text-emerald-600" />
          <h2 class="text-sm font-bold">{{ t('setup.tokenHeading') }}</h2>
        </div>

        <div class="space-y-2">
          <p class="text-xs font-medium text-slate-600 dark:text-zinc-300">{{ t('setup.platform') }}</p>
          <!-- 三選一是互斥的「選一個」而不是「執行一個動作」，所以用分段控制（.seg）：
               軌道＋浮起的那格，跟下面的「連線」實心鈕一眼分得出輕重。 -->
          <div class="seg w-full" role="radiogroup" :aria-label="t('setup.platform')">
            <button
              v-for="preset in PROVIDERS"
              :key="preset.id"
              type="button"
              role="radio"
              :aria-checked="selectedPresetId === preset.id"
              class="seg-btn flex-1 min-w-0"
              :class="{ 'seg-btn-active': selectedPresetId === preset.id }"
              :data-testid="`provider-${preset.id}`"
              @click="selectProvider(preset)"
            >
              <span class="truncate">{{ preset.label }}</span>
            </button>
          </div>
        </div>

        <label class="block space-y-1.5">
          <span class="text-xs font-medium text-slate-600 dark:text-zinc-300">{{ t('setup.baseUrl') }}</span>
          <input
            v-model="baseUrl"
            type="url"
            inputmode="url"
            autocomplete="off"
            spellcheck="false"
            dir="ltr"
            class="dir-ltr w-full px-3 py-2 rounded-xl border border-slate-300 dark:border-zinc-700 bg-white dark:bg-zinc-950 text-sm outline-none focus:border-emerald-500"
            :placeholder="currentPreset.placeholder"
          />
          <span class="text-[11px] text-slate-500 dark:text-zinc-400">
            {{ t('setup.baseUrlHint') }}
          </span>
        </label>

        <label class="block space-y-1.5">
          <span class="flex items-center justify-between gap-2">
            <span class="text-xs font-medium text-slate-600 dark:text-zinc-300">{{ t('setup.tokenLabel') }}</span>
            <a
              v-if="tokenPageUrl"
              :href="tokenPageUrl"
              target="_blank"
              rel="noopener"
              class="text-[11px] text-emerald-600 hover:text-emerald-700 dark:text-emerald-400 dark:hover:text-emerald-300 inline-flex items-center gap-0.5 hover:underline"
            >
              {{ t('setup.getToken') }}
              <ExternalLink class="w-3 h-3" />
            </a>
          </span>
          <div class="relative">
            <input
              v-model="token"
              :type="showToken ? 'text' : 'password'"
              autocomplete="off"
              spellcheck="false"
              dir="ltr"
              class="dir-ltr w-full px-3 py-2 pe-10 rounded-xl border border-slate-300 dark:border-zinc-700 bg-white dark:bg-zinc-950 text-sm outline-none focus:border-emerald-500 font-mono"
              :placeholder="t('setup.tokenPlaceholder')"
              @keyup.enter="connectWithToken"
            />
            <button
              type="button"
              class="absolute end-2 top-1/2 -translate-y-1/2 p-1 rounded text-slate-500 hover:text-slate-700 dark:hover:text-zinc-200 cursor-pointer"
              :aria-label="showToken ? t('setup.hideToken') : t('setup.showToken')"
              @click="showToken = !showToken"
            >
              <EyeOff v-if="showToken" class="w-4 h-4" />
              <Eye v-else class="w-4 h-4" />
            </button>
          </div>
          <span class="text-[11px] text-slate-500 dark:text-zinc-400">{{ t(currentPreset.scopeHintKey) }}</span>
        </label>

        <div
          v-if="tokenError"
          class="p-3 rounded-lg bg-rose-500/10 border border-rose-500/20 text-rose-600 dark:text-rose-400 text-xs break-words"
        >
          {{ tokenError }}
        </div>

        <div class="flex items-center gap-2 text-[11px] text-slate-500 dark:text-zinc-400">
          <ShieldCheck class="w-3.5 h-3.5 text-emerald-600 shrink-0" />
          <span>{{ t('setup.storageHint') }}</span>
        </div>

        <button
          type="button"
          class="w-full px-4 py-2.5 rounded-xl text-sm font-semibold text-white bg-emerald-600 hover:bg-emerald-700 inline-flex items-center justify-center gap-2 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
          :disabled="!canSubmitToken"
          @click="connectWithToken"
        >
          <Loader2 v-if="submitting" class="w-4 h-4 animate-spin" />
          <KeyRound v-else class="w-4 h-4" />
          <span>{{ submitting ? t('setup.submitting') : t('setup.connect') }}</span>
        </button>
      </section>
      </template>

      <template v-if="authMethod === 'custom'">
        <div>
          <button
            type="button"
            class="btn btn-ghost btn-xs -ms-2 shrink-0"
            data-testid="setup-custom-back"
            @click="leaveCustomSetup"
          >
            <ArrowLeft class="rtl:rotate-180 w-3.5 h-3.5" />
            <span>{{ t(route.query.from === 'settings' ? 'common.back' : 'setup.backToOneClick') }}</span>
          </button>
        </div>
        <section class="space-y-4" data-testid="setup-custom-service">
          <div class="flex items-center gap-2">
            <Server class="w-4 h-4 text-emerald-600" />
            <h2 class="text-sm font-bold">{{ t('setup.customServiceHeading') }}</h2>
          </div>
          <p class="text-xs text-slate-500 dark:text-zinc-400 leading-relaxed">
            {{ t('setup.customServiceDesc') }}
          </p>

          <div class="rounded-xl border border-slate-200 dark:border-zinc-800 bg-slate-50/70 dark:bg-zinc-950/40 px-3 py-2.5 space-y-1.5">
            <div class="flex items-center justify-between gap-2">
              <span class="text-[11px] font-medium text-slate-600 dark:text-zinc-300">
                {{ t('setup.customServiceCurrentLabel') }}
              </span>
              <span
                class="px-1.5 py-0.5 rounded text-[10px] shrink-0"
                :class="
                  usingCustomService
                    ? 'bg-amber-500/15 text-amber-700 dark:text-amber-300'
                    : 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300'
                "
              >
                {{ usingCustomService ? t('setup.customServiceTagCustom') : t('setup.customServiceTagOfficial') }}
              </span>
            </div>
            <code class="block text-[11px] text-slate-700 dark:text-zinc-200 break-all">{{ currentServiceUrl }}</code>
            <button
              v-if="usingCustomService"
              type="button"
              class="btn btn-ghost btn-xs -ms-2"
              :disabled="revertingService || customServiceSaving"
              data-testid="setup-custom-revert-official"
              @click="revertOfficialService(true)"
            >
              <Loader2 v-if="revertingService" class="w-3 h-3 animate-spin" />
              <RotateCw v-else class="w-3 h-3" />
              <span>{{ t('setup.revertOfficialService') }}</span>
            </button>
          </div>

          <label class="block space-y-1.5">
            <span class="text-xs font-medium text-slate-600 dark:text-zinc-300">{{ t('setup.serviceUrlLabel') }}</span>
            <input
              v-model="customServiceInput"
              type="url"
              inputmode="url"
              autocomplete="off"
              spellcheck="false"
              dir="ltr"
              class="dir-ltr w-full px-3 py-2 rounded-xl border border-slate-300 dark:border-zinc-700 bg-white dark:bg-zinc-950 text-sm outline-none focus:border-emerald-500 font-mono"
              placeholder="https://note.example.com"
              data-testid="setup-custom-service-url"
              @keyup.enter="saveCustomService"
            />
            <span class="block text-[11px] text-slate-500 dark:text-zinc-400">{{ t('setup.serviceUrlHint') }}</span>
          </label>

          <div
            v-if="customServiceError"
            class="p-3 rounded-lg bg-rose-500/10 border border-rose-500/20 text-rose-600 dark:text-rose-400 text-xs break-words"
          >
            {{ customServiceError }}
          </div>

          <button
            type="button"
            class="w-full px-4 py-2.5 rounded-xl text-sm font-semibold text-white bg-emerald-600 hover:bg-emerald-700 inline-flex items-center justify-center gap-2 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            :disabled="customServiceSaving || revertingService || !customServiceInput.trim()"
            data-testid="setup-custom-service-save"
            @click="saveCustomService"
          >
            <Loader2 v-if="customServiceSaving" class="w-4 h-4 animate-spin" />
            <Server v-else class="w-4 h-4" />
            <span>{{ customServiceSaving ? t('setup.submitting') : t('setup.serviceSave') }}</span>
          </button>
        </section>
      </template>
    </div>
  </PageShell>
</template>
