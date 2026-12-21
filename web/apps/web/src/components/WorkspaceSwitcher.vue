<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { useQueryClient } from '@tanstack/vue-query'
import { useMessage } from 'naive-ui'
import { ApiError, webnoteApi } from '@/api/client'
import { isNative } from '@/platform'
import { useSessionStore } from '@/stores/session'
import type {
  CloneJobInfo,
  ClonedWorkspaceInfo,
  ShareInfo,
  WorkspaceReposResponse,
  WorkspaceSummary
} from '@webnote/shared-types'
import { ArrowLeft, Check, ChevronDown, Eye, FolderGit2, HardDrive, Link2, Loader2 } from 'lucide-vue-next'
import SpaceShareList from '@/components/SpaceShareList.vue'
import { t } from '@/i18n'
import { pushAndroidBackHandler } from '@/composables/useAndroidBack'

const props = withDefaults(
  defineProps<{
    /** personal = 我的筆記庫；share = 分享閱讀（同一控件顯示目前分享範圍） */
    mode?: 'personal' | 'share'
    /** 分享空間的短標籤（例如目錄名或筆記名） */
    shareLabel?: string
    /** 分享目標完整路徑（僅作為 title 提示） */
    sharePath?: string
    /** public = 公開連結；shared = 登入後授權的分享 */
    shareKind?: 'public' | 'shared'
    /** 目前分享的 id，用於清單打勾 */
    shareId?: string
  }>(),
  { mode: 'personal', shareLabel: '', sharePath: '', shareKind: 'shared', shareId: '' }
)

const session = useSessionStore()
const router = useRouter()
const queryClient = useQueryClient()
const message = useMessage()

/** 共用文案：web 沿用 go-git 的「伺服器上的工作副本」，桌面版稱為「筆記副本」。 */
const copyTerm = computed(() => (isNative() ? t('ws.copyTerm.desktop') : t('ws.copyTerm.web')))
const copyTermPlural = computed(() =>
  isNative() ? t('ws.copyTermPlural.desktop') : t('ws.copyTermPlural.web')
)
const copiesHeading = computed(() =>
  isNative() ? t('ws.copiesHeading.desktop') : t('ws.copiesHeading.web')
)

const isShareMode = computed(() => props.mode === 'share')

const open = ref(false)
/** 本機清單尚未回傳（極短；避免大面積空白） */
const loadingLocal = ref(false)
const cloned = ref<ClonedWorkspaceInfo[]>([])
const switchError = ref('')
const cloneJob = ref<CloneJobInfo | null>(null)
const startingSwitch = ref(false)
const handledJobIds = new Set<string>()
let pollTimer: ReturnType<typeof setInterval> | null = null
let stopEvents: (() => void) | null = null
let disposed = false
/** 避免關閉再開時舊的遠端請求覆寫新結果 */
let loadSeq = 0

/** WebNote 帳號體系（OAuth 登入）才會有「分享」概念；桌面單機版沒有。 */
const isOAuthAccount = computed(() => session.mode === 'oauth')
/** 筆記工作台一律顯示切庫器（桌面單機版 PAT 直連也是同一種工作台體驗）。 */
const gitMode = computed(() => session.gitMode)
const displayName = computed(() => {
  if (!gitMode.value || !session.hasWorkspace) return t('ws.workspace')
  // 桌面版已無「本機筆記庫」：未選庫一律顯示未選擇（守衛會把使用者留在選庫頁）。
  if (session.workspace?.localOnly) return localCopyLabel(session.workspace)
  return session.workspace?.repoFullName || t('ws.noLibrary')
})

/** 預設本機筆記沿用舊名稱（local-notes），顯示在地化標籤；其他本機副本直接顯示副本名稱。 */
const DEFAULT_LOCAL_COPY_NAME = 'local-notes'
function localCopyLabel(cw: { localOnly?: boolean; repoFullName?: string }): string {
  if (!cw.localOnly) return cw.repoFullName || ''
  return (cw.repoFullName || '').toLowerCase() === DEFAULT_LOCAL_COPY_NAME
    ? t('ws.localOnly')
    : cw.repoFullName || t('ws.localOnly')
}

/** 行動端頂列只放得下短名；完整 owner/repo 走 title 與下拉選單標頭。 */
const displayNameShort = computed(() => {
  const full = displayName.value
  const last = full.split('/').pop() || full
  return last || full
})

const switching = computed(() => {
  const job = cloneJob.value
  return startingSwitch.value || Boolean(job && job.status !== 'done' && job.status !== 'failed')
})

const switchStatusText = computed(() => {
  const job = cloneJob.value
  if (startingSwitch.value && !job) return t('ws.switchStarting')
  if (!job) return ''
  switch (job.status) {
    case 'preparing':
      return t('ws.preparing')
    case 'cloning':
      return t('ws.downloading', { percent: job.percent })
    case 'switching':
      return t('ws.switching')
    case 'failed':
      return job.error || t('ws.switchFailed')
    default:
      return ''
  }
})

function unsyncSummary(cw: ClonedWorkspaceInfo): string {
  const parts: string[] = []
  if (cw.dirtyCount > 0) parts.push(String(cw.dirtyCount))
  if (cw.ahead > 0) parts.push(`↑${cw.ahead}`)
  if (cw.behind > 0) parts.push(`↓${cw.behind}`)
  if (parts.length === 0) return ''
  // 有未提交數時優先顯示「· N」；否則用 ahead/behind
  if (cw.dirtyCount > 0 && cw.ahead === 0 && cw.behind === 0) return `· ${cw.dirtyCount}`
  return parts.join(' ')
}

function applyLocalReposPayload(res: WorkspaceReposResponse) {
  cloned.value = res.clonedWorkspaces ?? []
  if (res.currentWorkspace) {
    session.syncWorkspace(res.currentWorkspace)
  }
}

/**
 * 浮窗只載本機副本清單，不打遠端：開窗只是為了快速切庫，切庫本身走 /workspace/select，
 * 不需要預先抓遠端庫（離線或遠端慢時只會白白等待）。metaOnly 瞬間出列表，
 * 避免每庫 git status 卡 1～2 秒。
 */
async function loadCloned() {
  const seq = ++loadSeq
  loadingLocal.value = true
  switchError.value = ''

  try {
    const local = await webnoteApi.listWorkspaceRepos({ localOnly: true, metaOnly: true })
    if (seq !== loadSeq) return
    applyLocalReposPayload(local)
  } catch (err) {
    if (seq !== loadSeq) return
    switchError.value = err instanceof Error ? err.message : t('ws.listFailed', { copy: copyTerm.value })
  } finally {
    if (seq === loadSeq) loadingLocal.value = false
  }
}

function toggleOpen() {
  if (!gitMode.value || !session.hasWorkspace) return
  if (switching.value) return
  open.value = !open.value
}

function closeMenu() {
  open.value = false
}

/*
 * 系統返回：選單開著時先收選單，而不是動到背後的頁面。
 *
 * 這個選單是自繪面板＋全螢幕遮罩（不是 Naive 浮層），既不在 URL 歷史也不在
 * 頁面的 ref 裡，所以要在「開啟時」自己註冊一層——LIFO，這樣才會排在
 * 工作台既有的 handler 之上；關閉時立刻移除，避免影響下一次返回。
 */
let stopMenuBack: (() => void) | null = null
watch(open, (isOpen) => {
  if (isOpen && !stopMenuBack) {
    stopMenuBack = pushAndroidBackHandler(() => {
      closeMenu()
      return true
    })
  } else if (!isOpen && stopMenuBack) {
    stopMenuBack()
    stopMenuBack = null
  }
})
onBeforeUnmount(() => {
  stopMenuBack?.()
  stopMenuBack = null
})

// ── 分享空間：顯示目前分享範圍，並可切回我的筆記庫／切換其他分享 ──
const receivedShares = ref<ShareInfo[]>([])
const loadingShares = ref(false)
let sharesLoaded = false

const shareDisplayLabel = computed(() => props.shareLabel.trim() || t('ws.shareContent'))
const shareTitle = computed(() => props.sharePath.trim() || shareDisplayLabel.value)

/** 只有登入後的授權分享才能列「收到的分享」；公開連結不做需要登入的請求。
 *  個人模式（OAuth 登入）也要列，否則從分享頁回到筆記庫後就沒有入口再回去。 */
const canListShares = computed(() =>
  isShareMode.value ? props.shareKind === 'shared' : isOAuthAccount.value
)

/** 個人模式：只有在真的收到分享時才顯示該區段，避免空區塊佔位 */
const showSharesSection = computed(() =>
  isShareMode.value ? canListShares.value : canListShares.value && receivedShares.value.length > 0
)

watch(open, (v) => {
  if (!v) return
  if (!isShareMode.value) void loadCloned()
  void loadReceivedShares()
})

async function loadReceivedShares() {
  if (!canListShares.value) return
  if (sharesLoaded) return
  loadingShares.value = true
  try {
    const res = await webnoteApi.listReceivedShares()
    receivedShares.value = res.items
    sharesLoaded = true
  } catch {
    // 載入失敗不影響閱讀，靜默處理
  } finally {
    loadingShares.value = false
  }
}

function toggleShareOpen() {
  open.value = !open.value
}

function goHomeLibrary() {
  closeMenu()
  void router.push('/')
}

function goManageShares() {
  closeMenu()
  void router.push('/shares')
}

function goShare(id: string) {
  closeMenu()
  if (!id || id === props.shareId) return
  void router.push(`/shared/${encodeURIComponent(id)}`)
}

// 切換到另一個分享時重新載入清單（同一元件可能被重複使用）
watch(
  () => props.shareId,
  () => {
    sharesLoaded = false
  }
)

function goSelectOther() {
  closeMenu()
  void router.push('/workspace/select')
}

function copyLabel(cw: ClonedWorkspaceInfo) {
  return localCopyLabel(cw)
}

function confirmAndSwitch(cw: ClonedWorkspaceInfo) {
  if (
    cw.isActive ||
    (cw.localOnly
      ? session.workspace?.localOnly && cw.id === session.workspace?.id
      : cw.repoFullName === session.workspace?.repoFullName)
  ) {
    closeMenu()
    return
  }
  if (switching.value) return
  if (cw.localOnly) {
    void openLocalNotebook(cw)
    return
  }
  void executeSwitch(cw.repoFullName)
}

async function openLocalNotebook(cw: ClonedWorkspaceInfo) {
  closeMenu()
  startingSwitch.value = true
  switchError.value = ''
  try {
    const res = await webnoteApi.selectLocalWorkspace(cw.id)
    const ws = res.workspace ?? session.workspace
    if (ws) {
      // 必須先清 Query 快取並同步換 session.workspace，再刷新 session。
      // 反過來（initSession 先改 workspace）會讓仍掛載的工作台先用新的 workspaceKey
      // 發出查詢，接著 applyReadyWorkspace 的 queryClient.clear() 又把它們清掉；
      // key 已經相同不會再變，查詢就不會重抓 → 畫面上的筆記清單全空白。
      applyReadyWorkspace(ws)
    } else {
      void queryClient.cancelQueries()
      queryClient.clear()
      if (router.currentRoute.value.path !== '/') {
        void router.replace('/')
      }
    }
    await session.initSession().catch(() => undefined)
  } catch (err) {
    switchError.value = err instanceof Error ? err.message : t('ws.switchLibraryFailed')
    message.error(switchError.value)
  } finally {
    startingSwitch.value = false
  }
}

function isJobRunning(job: CloneJobInfo | null): boolean {
  return Boolean(job) && job!.status !== 'done' && job!.status !== 'failed'
}

function applyJob(job: CloneJobInfo) {
  const cur = cloneJob.value
  if (cur && cur.id !== job.id && isJobRunning(cur)) return
  if (cur && cur.id === job.id && isJobRunning(cur) && isJobRunning(job)) {
    cloneJob.value = { ...job, percent: Math.max(job.percent, cur.percent) }
  } else {
    cloneJob.value = job
  }
  if (isJobRunning(job)) {
    startPolling()
    return
  }
  stopPolling()
  void finishJob(job)
}

async function finishJob(job: CloneJobInfo) {
  if (handledJobIds.has(job.id)) return
  handledJobIds.add(job.id)

  if (job.status === 'done' && job.workspace) {
    await applyReadyWorkspace(job.workspace)
    return
  }

  const errText = job.error || t('ws.switchLibraryFailed')
  switchError.value = errText
  message.error(t('ws.switchJobFailed', { repo: job.repoFullName, reason: errText }))
}

function startPolling() {
  if (pollTimer || disposed) return
  pollTimer = setInterval(() => void pollJob(), 2000)
}

function stopPolling() {
  if (pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
}

async function pollJob() {
  const tracked = cloneJob.value
  try {
    const st = await webnoteApi.getCloneJobsState()
    if (st.active) {
      applyJob(st.active)
      return
    }
    if (tracked && isJobRunning(tracked)) {
      try {
        applyJob(await webnoteApi.getCloneJob(tracked.id))
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) {
          cloneJob.value = null
          stopPolling()
        }
      }
    }
  } catch {
    // 暫時性錯誤：下一輪再試
  }
}

/** 同步切庫成功：先清 Query 再換 session（避免 keepPreviousData 先畫出舊庫） */
function applyReadyWorkspace(ws: WorkspaceSummary) {
  loadSeq++
  cloneJob.value = null
  stopPolling()
  void queryClient.cancelQueries()
  queryClient.clear()
  session.setWorkspace(ws)
  if (router.currentRoute.value.path !== '/') {
    void router.replace('/')
  }
}

async function executeSwitch(repoFullName: string) {
  closeMenu()
  startingSwitch.value = true
  switchError.value = ''
  try {
    ensureEvents()
    const res = await webnoteApi.selectWorkspaceRepo(repoFullName)
    if (res.mode === 'ready') {
      // 先結束「切換中」，再導航／刷新——避免後續 await 卡住 loading
      startingSwitch.value = false
      await applyReadyWorkspace(res.workspace)
      return
    }
    // 202：改由 cloneJob 顯示進度
    startingSwitch.value = false
    if (res.existing) {
      message.info(t('ws.jobInProgress', { repo: res.job.repoFullName }))
    }
    applyJob(res.job)
  } catch (err) {
    if (err instanceof ApiError && err.status === 409 && err.code === 'CLONE_IN_PROGRESS') {
      const active = err.data?.activeJob as CloneJobInfo | undefined
      message.warning(err.message)
      if (active?.id) applyJob(active)
    } else if (err instanceof ApiError && err.code === 'REAUTH_REQUIRED') {
      switchError.value = t('ws.authExpired')
      message.error(switchError.value)
    } else {
      switchError.value = err instanceof Error ? err.message : t('ws.switchLibraryFailed')
      message.error(switchError.value)
    }
  } finally {
    startingSwitch.value = false
  }
}

function ensureEvents() {
  if (stopEvents) return
  stopEvents = webnoteApi.connectEvents((msg) => {
    if (msg.type !== 'clone_progress' && msg.type !== 'clone_done' && msg.type !== 'clone_failed') {
      return
    }
    const job = msg.data as CloneJobInfo | undefined
    if (job?.id) applyJob(job)
  })
}

onBeforeUnmount(() => {
  disposed = true
  stopPolling()
  stopEvents?.()
  stopEvents = null
})
</script>

<template>
  <div class="relative min-w-0">
    <!-- 分享閱讀：同一位置的空間切換器，顯示目前分享範圍（唯讀） -->
    <template v-if="isShareMode">
      <button
        type="button"
        class="inline-flex items-center gap-1.5 px-2 sm:px-2.5 py-1 rounded-lg text-xs border border-emerald-500/40 bg-emerald-500/10 hover:bg-emerald-500/20 text-emerald-700 dark:text-emerald-300 transition-colors cursor-pointer whitespace-nowrap shrink max-w-[46vw] sm:max-w-none"
        :title="t('ws.readingShare', { title: shareTitle })"
        @click="toggleShareOpen"
      >
        <Eye class="w-3.5 h-3.5 shrink-0" />
        <span class="truncate font-medium max-w-[6rem] sm:max-w-[10rem]">{{ shareDisplayLabel }}</span>
        <span
          class="shrink-0 px-1.5 py-0.5 rounded bg-emerald-600/15 text-[10px] font-semibold tracking-wide hidden sm:inline"
        >
          {{ t('ws.readOnly') }}
        </span>        <ChevronDown
          class="w-3.5 h-3.5 shrink-0 text-emerald-600/70"
          :class="{ 'rotate-180': open }"
        />
      </button>

      <Teleport to="body">
        <div v-if="open" class="fixed inset-0 z-[1700]" @mousedown="closeMenu" />
      </Teleport>

      <div
        v-if="open"
        class="ws-menu z-[1701] rounded-xl border border-slate-200 dark:border-zinc-700 bg-white dark:bg-zinc-900 shadow-xl"
      >
        <div class="px-3 py-2 border-b border-slate-100 dark:border-zinc-800">
          <div class="text-[11px] font-semibold text-slate-500 dark:text-zinc-400 tracking-wide">
            {{ t('ws.myLibraries') }}
          </div>
        </div>
        <button
          type="button"
          class="w-full px-3 py-2.5 flex items-center gap-2 text-start text-xs font-medium text-emerald-700 dark:text-emerald-400 hover:bg-emerald-500/10 cursor-pointer transition-colors"
          @click="goHomeLibrary"
        >
          <ArrowLeft class="rtl:rotate-180 w-3.5 h-3.5 shrink-0" />
          <span>{{ t('ws.backToMyLibraries') }}</span>
        </button>

        <template v-if="canListShares">
          <div
            class="px-3 py-2 border-y border-slate-100 dark:border-zinc-800 flex items-center justify-between gap-2"
          >
            <span class="text-[11px] font-semibold text-slate-500 dark:text-zinc-400 tracking-wide">
              {{ t('ws.sharedWithMe') }}
            </span>
            <span
              v-if="receivedShares.length"
              class="shrink-0 px-1.5 py-0.5 rounded-full bg-slate-100 dark:bg-zinc-800 text-[10px] font-semibold text-slate-500 dark:text-zinc-400"
            >
              {{ receivedShares.length }}
            </span>
          </div>

          <SpaceShareList
            :items="receivedShares"
            :loading="loadingShares"
            :active-id="shareId"
            :empty-hint="t('ws.noOtherShares')"
            @select="goShare"
          />
        </template>

        <div class="border-t border-slate-100 dark:border-zinc-800">
          <button
            type="button"
            class="w-full px-3 py-2.5 flex items-center gap-2 text-start text-xs text-slate-600 dark:text-zinc-300 hover:bg-slate-50 dark:hover:bg-zinc-800/80 cursor-pointer"
            @click="goManageShares"
          >
            <Link2 class="w-3.5 h-3.5 shrink-0 text-slate-400" />
            <span>{{ t('ws.manageShares') }}</span>
          </button>
        </div>
      </div>
    </template>

    <!-- 非 Git 工作台殼層（本機帳密後台，無切庫） -->
    <div
      v-else-if="!gitMode"
      class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg text-xs border border-slate-200 dark:border-zinc-700 bg-slate-50 dark:bg-zinc-800/80 text-slate-600 dark:text-zinc-300 whitespace-nowrap"
      :title="t('ws.workspace')"
    >
      <HardDrive class="w-3.5 h-3.5 text-slate-500 shrink-0" />
      <span class="max-w-[160px] truncate font-medium">{{ t('ws.workspace') }}</span>
    </div>

    <!-- OAuth 尚未選庫：導向選庫頁 -->
    <button
      v-else-if="!session.hasWorkspace"
      type="button"
      class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg text-xs border border-amber-300/70 dark:border-amber-700/50 bg-amber-500/10 text-amber-800 dark:text-amber-200 cursor-pointer whitespace-nowrap"
      @click="goSelectOther"
    >
      <FolderGit2 class="w-3.5 h-3.5 shrink-0" />
      <span class="font-medium">{{ t('ws.switchOrCreate') }}</span>
    </button>

    <template v-else>
      <button
        type="button"
        :disabled="switching"
        class="inline-flex items-center gap-1.5 px-2 sm:px-2.5 py-1 rounded-lg text-xs border border-slate-200 dark:border-zinc-700 bg-slate-50 dark:bg-zinc-800/80 hover:bg-slate-100 dark:hover:bg-zinc-800 text-slate-700 dark:text-zinc-200 transition-colors cursor-pointer whitespace-nowrap min-w-0 shrink disabled:opacity-60 disabled:cursor-wait"
        :title="switching ? switchStatusText : t('ws.switchTitle', { copy: copyTerm, name: displayName })"
        @click="toggleOpen"
      >
        <Loader2 v-if="switching" class="w-3.5 h-3.5 text-emerald-600 shrink-0 animate-spin" />
        <FolderGit2 v-else class="w-3.5 h-3.5 text-emerald-600 shrink-0" />
        <!-- 手機只顯示短名（末段）；sm 以上顯示完整 owner/repo，完整路徑同時放在 title 與下拉選單標頭 -->
        <span class="truncate font-medium max-w-[5.5rem] sm:hidden">
          {{ switching && switchStatusText ? switchStatusText : displayNameShort }}
        </span>
        <span class="hidden sm:inline truncate font-medium max-w-[160px]">
          {{ switching && switchStatusText ? switchStatusText : displayName }}
        </span>
        <ChevronDown class="w-3.5 h-3.5 text-slate-400 shrink-0" :class="{ 'rotate-180': open }" />
      </button>

      <Teleport to="body">
        <div
          v-if="open"
          class="fixed inset-0 z-[1700]"
          @mousedown="closeMenu"
        />
      </Teleport>

      <div
        v-if="open"
        class="ws-menu z-[1701] rounded-xl border border-slate-200 dark:border-zinc-700 bg-white dark:bg-zinc-900 shadow-xl"
      >
        <div class="px-3 py-2 border-b border-slate-100 dark:border-zinc-800">
          <div class="text-[11px] font-semibold text-slate-500 dark:text-zinc-400 tracking-wide">
            {{ copiesHeading }}
          </div>
          <!-- 行動端頂列只顯示短名，完整路徑放這裡 -->
          <div class="mt-0.5 text-[10px] text-slate-400 dark:text-zinc-500 truncate" :title="displayName">
            {{ displayName }}
          </div>
        </div>

        <div class="max-h-64 overflow-y-auto">
          <div
            v-if="loadingLocal && cloned.length === 0"
            class="px-3 py-3 text-center text-[11px] text-slate-400"
          >
            {{ t('ws.loadingCopies', { copyPlural: copyTermPlural }) }}
          </div>
          <div
            v-else-if="switchError && cloned.length === 0"
            class="px-3 py-3 text-xs text-rose-600 dark:text-rose-400"
          >
            {{ switchError }}
          </div>
          <div
            v-else-if="!loadingLocal && cloned.length === 0"
            class="px-3 py-4 text-center text-xs text-slate-400"
          >
            {{ t('ws.noCopies', { copyPlural: copyTermPlural }) }}
          </div>
          <button
            v-for="cw in cloned"
            :key="cw.id"
            type="button"
            class="w-full px-3 py-2.5 flex items-center gap-2 text-start text-xs hover:bg-slate-50 dark:hover:bg-zinc-800/80 cursor-pointer transition-colors"
            @click="confirmAndSwitch(cw)"
          >
            <Check
              class="w-3.5 h-3.5 shrink-0"
              :class="cw.isActive ? 'text-emerald-600' : 'text-transparent'"
            />
            <div class="min-w-0 flex-1">
              <div class="truncate font-medium text-slate-800 dark:text-zinc-100">
                {{ copyLabel(cw) }}
              </div>
              <div class="text-[10px] text-slate-400 mt-0.5 flex items-center gap-1.5 flex-wrap">
                <span v-if="!cw.localOnly">{{ cw.branch || 'main' }}</span>
                <span v-else>{{ t('select.localOnlyHint') }}</span>
                <span v-if="cw.providerName">· {{ cw.providerName }}</span>
                <span v-if="cw.remoteLogin">@{{ cw.remoteLogin }}</span>
                <span v-if="cw.isActive" class="text-emerald-600 dark:text-emerald-400">· {{ t('ws.currentlyUsing') }}</span>
                <span
                  v-if="cw.localOnly"
                  class="px-1 py-0.5 rounded bg-slate-500/15 text-slate-700 dark:text-zinc-300 font-medium"
                  :title="t('ws.unlinkedHint')"
                >
                  {{ t('ws.unlinked') }}
                </span>
                <span
                  v-else-if="cw.remoteLinked === false"
                  class="px-1 py-0.5 rounded bg-rose-500/15 text-rose-700 dark:text-rose-300 font-medium"
                  :title="t('ws.authRemovedHint')"
                >
                  {{ t('ws.authRemoved') }}
                </span>
              </div>
            </div>
            <span
              v-if="unsyncSummary(cw)"
              class="shrink-0 px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-700 dark:text-amber-300 text-[10px] font-semibold"
            >
              {{ unsyncSummary(cw) }}
            </span>
          </button>
        </div>

        <div class="border-t border-slate-100 dark:border-zinc-800">
          <button
            type="button"
            class="w-full px-3 py-2.5 text-start text-xs font-medium text-emerald-700 dark:text-emerald-400 hover:bg-emerald-500/10 cursor-pointer"
            @click="goSelectOther"
          >
            {{ t('ws.switchOrCreate') }}
          </button>
        </div>

        <!-- 與我分享的內容：從分享頁回到筆記庫後，仍可由此回去 -->
        <template v-if="showSharesSection">
          <div
            class="px-3 py-2 border-t border-slate-100 dark:border-zinc-800 flex items-center justify-between gap-2"
          >
            <span class="text-[11px] font-semibold text-slate-500 dark:text-zinc-400 tracking-wide">
              {{ t('ws.sharedWithMe') }}
            </span>
            <span
              class="shrink-0 px-1.5 py-0.5 rounded-full bg-slate-100 dark:bg-zinc-800 text-[10px] font-semibold text-slate-500 dark:text-zinc-400"
            >
              {{ receivedShares.length }}
            </span>
          </div>

          <SpaceShareList
            :items="receivedShares"
            :loading="loadingShares"
            :active-id="shareId"
            :empty-hint="t('ws.noOtherShares')"
            @select="goShare"
          />
        </template>

        <div class="border-t border-slate-100 dark:border-zinc-800">
          <button
            type="button"
            class="w-full px-3 py-2.5 flex items-center gap-2 text-start text-xs text-slate-600 dark:text-zinc-300 hover:bg-slate-50 dark:hover:bg-zinc-800/80 cursor-pointer"
            @click="goManageShares"
          >
            <Link2 class="w-3.5 h-3.5 shrink-0 text-slate-400" />
            <span>{{ t('ws.manageShares') }}</span>
          </button>
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
/*
 * 浮層位置：桌機從切庫鈕下方展開，行動端改成「貼齊頂列、左右留 0.5rem」的整條面板。
 *
 * 原本一律用 `absolute start-0` + `w-[min(100vw-1.5rem,20rem)]`：切庫鈕在手機頂列靠左
 * （x≈88），20rem 的選單往右長就一定會超出螢幕右緣被裁掉（360px 寬會溢出 48px、
 * 278px 寬溢出 64px），看起來像「選單跑到畫面外」。寬度上限救不了，因為錨點在左邊。
 *
 * 用 logical property 寫，RTL 也正確；媒體查詢直接寫 CSS，避免 `start-*` 與
 * `left/right` 兩套工具類在同一個元素上互相覆蓋（誰後宣告誰贏，難以預期）。
 */
.ws-menu {
  position: fixed;
  inset-inline: 0.5rem;
  inset-block-start: calc(var(--app-inset-top, 0px) + 3.25rem);
  max-height: calc(100dvh - var(--app-inset-top, 0px) - 4.5rem);
  overflow-y: auto;
  overscroll-behavior: contain;
}

@media (min-width: 40rem) {
  .ws-menu {
    position: absolute;
    inset-inline-start: 0;
    inset-inline-end: auto;
    inset-block-start: 100%;
    margin-block-start: 0.25rem;
    width: min(100vw - 1.5rem, 20rem);
    max-height: none;
    overflow: hidden;
  }
}

/* 手指點得到：行動端每個選項至少 44px 高。 */
@media (max-width: 39.99rem) {
  .ws-menu :is(button, a) {
    min-height: 2.75rem;
  }
}
</style>
