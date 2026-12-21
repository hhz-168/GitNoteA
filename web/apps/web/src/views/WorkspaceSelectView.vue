<script setup lang="ts">
import { ref, computed, onMounted, onBeforeUnmount, h, nextTick } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useQueryClient } from '@tanstack/vue-query'
import { useDialog, useMessage, NDropdown, NModal } from 'naive-ui'
import { webnoteApi, ApiError } from '@/api/client'
import { apiUrl, isMobileApp, isNative, nativeInvoke } from '@/platform'
import { useSessionStore } from '@/stores/session'
import { useLogout } from '@/composables/useLogout'
import { presetById, presetIdFor } from '@/constants/gitProviders'
import { consumeDoubleBackToExit, pushAndroidBackHandler } from '@/composables/useAndroidBack'
import { t } from '@/i18n'
import type {
  CloneJobInfo,
  ClonedWorkspaceInfo,
  GitConnectionInfo,
  GitStatusResponse,
  RemoteRepoInfo,
  RepoBranchInfo,
  WorkspaceSummary
} from '@webnote/shared-types'
import {
  AlertTriangle,
  ArrowLeft,
  CheckCircle2,
  ChevronDown,
  FolderGit2,
  FolderOpen,
  GitBranch,
  Globe,
  HardDrive,
  KeyRound,
  Loader2,
  Lock,
  LogOut,
  Plus,
  RefreshCw,
  Search,
  Settings2,
  Trash2
} from 'lucide-vue-next'
import BrandMark from '@/components/BrandMark.vue'
import PageShell from '@/components/PageShell.vue'

const session = useSessionStore()
const router = useRouter()
const route = useRoute()
const queryClient = useQueryClient()
const message = useMessage()
const dialog = useDialog()

/** 共用文案：web 沿用 go-git 的「伺服器上的工作副本」，桌面版稱為「筆記副本」。 */
const copyTerm = computed(() => t(isNative() ? 'ws.copyTerm.desktop' : 'ws.copyTerm.web'))
const copiesHeading = computed(() =>
  t(isNative() ? 'ws.copiesHeading.desktop' : 'ws.copiesHeading.web')
)

// 桌面版已無「本機筆記庫」入口：選庫頁只呈現 Git 副本與遠端庫；本機資料夾（repos 容器）的
// 檢視／更換統一在設定頁。

const repos = ref<RemoteRepoInfo[]>([])
const clonedWorkspaces = ref<ClonedWorkspaceInfo[]>([])
const currentWorkspace = ref<WorkspaceSummary | null>(null)
const currentStatus = ref<GitStatusResponse | null>(null)
/** 本機已 Clone 區塊載入中（metaOnly 極短，約數 ms） */
const loadingLocal = ref(false)
/** 遠端可選庫／完整 git status 載入中（下方進度提示） */
const loadingRemote = ref(false)
/** 本機庫的 dirty/ahead/behind 是否已由完整回應補上（避免 metaOnly 誤顯「乾淨」） */
const clonedStatusReady = ref(false)
const creatingRepo = ref(false)
/** 避免連續 refresh 時舊遠端回應覆寫新結果 */
let reposLoadSeq = 0

// --- clone 背景任務狀態 ---
// 任務在伺服器端背景執行（不受頁面刷新 / 關閉影響）；本頁以 SSE 訂閱進度，並以輪詢作為保底。
const cloneJob = ref<CloneJobInfo | null>(null)
const startingClone = ref(false) // POST /workspace/select 送出中
const startingRepo = ref('')
const handledJobIds = new Set<string>()
let stopEvents: (() => void) | null = null
let pollTimer: ReturnType<typeof setInterval> | null = null
let disposed = false

function isJobRunning(job: CloneJobInfo | null): boolean {
  return Boolean(job) && job!.status !== 'done' && job!.status !== 'failed'
}
const cloneRunning = computed(() => isJobRunning(cloneJob.value))
/** 任何 clone / 切換進行中（含請求送出中）時為 true，用來禁用所有 Clone / 切換按鈕 */
const cloneBusy = computed(() => cloneRunning.value || startingClone.value)
/** 目前正在處理的儲存庫全名（沒有則為空字串） */
const cloningRepo = computed(() =>
  cloneRunning.value ? cloneJob.value!.repoFullName : startingClone.value ? startingRepo.value : ''
)
const busyReason = computed(() =>
  cloneBusy.value ? t('select.busyReason', { repo: cloningRepo.value }) : ''
)

const cloneStatusText = computed(() => {
  const job = cloneJob.value
  if (!job) return ''
  switch (job.status) {
    case 'preparing':
      return t('ws.preparing')
    case 'cloning':
      return job.detail
        ? t('select.downloadingDetail', { percent: job.percent, detail: job.detail })
        : t('ws.downloading', { percent: job.percent })
    case 'switching':
      return t('ws.switching')
    case 'done':
      return t('select.done')
    default:
      return t('ws.switchFailed', {}) + ': ' + (job.error || t('select.unknownError'))
  }
})
const cloneBarWidth = computed(() => {
  const job = cloneJob.value
  if (!job) return '0%'
  if (job.status === 'preparing') return '4%'
  if (job.status === 'switching' || job.status === 'done' || job.status === 'failed') return '100%'
  return `${Math.max(4, Math.min(100, job.percent))}%`
})
const cloneBarPulse = computed(
  () => cloneJob.value?.status === 'preparing' || cloneJob.value?.status === 'switching'
)

/** 儲存庫可見性：後端未提供 visibility 時以 private 欄位推導（舊版相容） */
function repoVisibility(repo: RemoteRepoInfo): 'public' | 'internal' | 'private' {
  if (repo.visibility) return repo.visibility
  return repo.private ? 'private' : 'public'
}

/** 依系統政策（allow_public_repos）被禁止選擇 / Clone / 連結；目前使用中的庫仍可進入工作台 */
function isRepoBlocked(repo: RemoteRepoInfo): boolean {
  if (!repo.blockedReason) return false
  return !(repo.isActive || activeRepoName.value === repo.fullName)
}

/** 已 Clone 工作區對應的遠端儲存庫若被政策禁止（public / internal），回傳原因 */
function clonedBlockedReason(cw: ClonedWorkspaceInfo): string {
  const r = repos.value.find((x) => x.fullName.toLowerCase() === cw.repoFullName.toLowerCase())
  return r?.blockedReason ?? ''
}

/**
 * 選庫按鈕的文字。
 *
 * 只有兩個詞：**Open**（這個庫已經在本機，打開就有筆記）與 **Clone**（本機沒有，
 * 要先抓下來）。「目前使用中」與「其他本機副本」不各給一個動詞——兩者都是「進到
 * 那個庫的筆記」，差別只在成本（瞬間／重新載入），而「目前使用中」徽章已經講了
 * 是哪一個；用兩個動詞描述同一個操作，反而讓人以為行為不同。
 *
 * 保留英文是沿用本專案既有的界線：Git 動作名詞用英文（Fetch／Pull／Push／Commit
 * 與卡片上的「已 Clone」徽章），其餘介面文案用中文。
 * 刻意不用 Enter（中文介面裡會被讀成鍵盤鍵）與 Switch（`git switch` 是切分支）。
 *
 * 進行中沿用動名詞（Cloning／Opening），進度％才看得出還在動。
 */
function repoButtonLabel(repo: RemoteRepoInfo): string {
  if (cloningRepo.value === repo.fullName) {
    const job = cloneJob.value
    if (job?.status === 'cloning') return t('select.cloning', { percent: job.percent })
    if (job?.status === 'switching') return t('select.opening')
    return repo.clonedLocally ? t('select.opening') : t('select.cloningEllipsis')
  }
  if (repo.isActive || activeRepoName.value === repo.fullName) return t('select.open')
  return repo.clonedLocally ? t('select.open') : t('select.clone')
}

/**
 * 「選庫」按鈕的語意分色。兩份清單（筆記副本／遠端儲存庫）共用同一組對應，
 * 否則同一個動作在兩處會是兩種顏色，使用者得重新辨識。
 *
 * 文字只有 Open／Clone，重複的同時靠顏色分輕重：
 * - enter  ：目前使用中的庫、Open → 實心綠（主動作：回到正在編輯的筆記）
 * - switch ：本機已有副本、Open → 空心綠（同字但輕一階；瞬間完成、不碰網路）
 * - clone  ：本機沒有副本、Clone → 實心藍（性質不同：要連網、要等，也可能佔磁碟）
 * - busy   ：進行中（Cloning％／Opening…）→ 中性灰，不與可點擊的動作搶視覺
 */
type SelectActionState = 'enter' | 'switch' | 'clone' | 'busy'

function selectActionClass(state: SelectActionState): string {
  const tone =
    state === 'enter'
      ? 'btn-primary'
      : state === 'switch'
        ? 'btn-outline-primary'
        : state === 'clone'
          ? 'btn-info'
          : 'btn-secondary'
  return `btn ${tone} btn-sm`
}

function repoActionState(repo: RemoteRepoInfo): SelectActionState {
  if (cloningRepo.value === repo.fullName) return 'busy'
  if (repo.isActive || activeRepoName.value === repo.fullName) return 'enter'
  return repo.clonedLocally ? 'switch' : 'clone'
}

function clonedActionState(cw: ClonedWorkspaceInfo): SelectActionState {
  if (cloningRepo.value === cw.repoFullName) return 'busy'
  return cw.isActive ? 'enter' : 'switch'
}

/** 筆記副本清單的文字：本機一定有副本，所以只會是 Open／進行中（動詞與遠端清單共用一套） */
function clonedButtonLabel(cw: ClonedWorkspaceInfo): string {
  if (cloningRepo.value !== cw.repoFullName) return t('select.open')
  return cloneJob.value?.status === 'cloning'
    ? t('select.cloning', { percent: cloneJob.value.percent })
    : t('select.opening')
}
const searchText = ref('')
const errorMsg = ref('')
const remoteError = ref('')

/** 主要分頁：筆記副本 / 選擇遠端儲存庫。預設看已有的副本；剛完成授權時（?tab=remote）改開遠端。 */
const selectTab = ref<'cloned' | 'remote'>('cloned')

const newRepoName = ref('')
const newRepoDesc = ref('')
/** 從本機筆記「連結遠端」或「同步」進來時，建立遠端庫後把本機筆記搬進去、commit、push；成功後本機筆記退場。 */
const publishLocalOnCreate = ref(false)
/** 要發佈到遠端 Git 的本機副本 id（空字串＝目前啟用的本機副本）。 */
const publishWorkspaceId = ref('')
/** 「建立新私人筆記庫」對話框：表單從右欄搬進 modal，清單就能用滿整個寬度 */
const showCreateRepo = ref(false)
/**
 * 建立／連結失敗的訊息。**必須顯示在對話框內**：對話框開著時頁面上的 `errorMsg`
 * 橫幅會被遮罩蓋住（使用者只看到「錯誤顯示在背景」），所以這裡獨立一份。
 */
const createError = ref('')
/**
 * 建立失敗的第二行：遠端平台自己的原話。
 *
 * 以前這裡只有一句寫死的中文（而且還寫著「GitLab 需 api」——用 Gitea 的人看到
 * 只會更困惑）。各家 API 的錯誤本文才是最精確的說明：
 * Gitea 會回 `token does not have at least one of required scope(s): write:repository`，
 * GitLab 回 `insufficient_scope`，GitHub 回 `Resource not accessible by personal access token`。
 * 原文照登，不翻譯、不改寫。
 */
const createErrorDetail = ref('')
const createNameInput = ref<HTMLInputElement | null>(null)

const CREATE_REPO_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$/
/** 名稱格式與重複的即時檢查；空字串代表沒有問題（空名稱靠按鈕 disabled 擋） */
const createNameError = computed(() => {
  const name = newRepoName.value.trim()
  if (!name) return ''
  if (!CREATE_REPO_NAME_RE.test(name)) return t('select.repoNameInvalid')
  const dup = repos.value.some((r) => (r.name || '').toLowerCase() === name.toLowerCase())
  if (dup) return t('select.repoNameDuplicate')
  return ''
})

const filteredRepos = computed(() => {
  const q = searchText.value.trim().toLowerCase()
  if (!q) return repos.value
  return repos.value.filter(
    (r) =>
      r.fullName.toLowerCase().includes(q) ||
      (r.description && r.description.toLowerCase().includes(q))
  )
})

/**
 * 篩選列只在「庫真的多到需要找」時出現。
 *
 * 個人帳號常常只有三五個庫，永久占一列只是浪費垂直空間（手機尤其貴）；
 * 但已經打了關鍵字就一定要留著，否則清單被篩掉後連輸入框都消失，會變成陷阱。
 */
const REPO_FILTER_MIN_COUNT = 8
const showRepoFilter = computed(
  () => repos.value.length >= REPO_FILTER_MIN_COUNT || searchText.value.trim() !== ''
)

/** 標題旁的數量：總數；篩選中顯示「符合 / 總數」。 */
const repoCountLabel = computed(() => {
  const total = repos.value.length
  if (total === 0) return ''
  return searchText.value.trim() ? `${filteredRepos.value.length} / ${total}` : String(total)
})

const activeRepoName = computed(
  () => currentWorkspace.value?.repoFullName || session.workspace?.repoFullName || ''
)

/**
 * 按下「返回筆記工作台」時真正會進入的副本。
 *
 * 只有 active 副本才能讓 router 守衛放行到 workbench，但使用者的 active 指標可能被清掉
 * （例如切換遠端 Git 帳號、或刪掉當時啟用的那份），此時所有副本都還在磁碟上卻進不了筆記頁。
 * 因此沒有 active 時退回「最近使用（updatedAt 最新）」的副本，一鍵重新啟用。
 */
const resumeWorkspace = computed<ClonedWorkspaceInfo | null>(() => {
  const active = clonedWorkspaces.value.find((cw) => cw.isActive)
  if (active) return active
  const sorted = [...clonedWorkspaces.value].sort((a, b) => {
    const at = a.updatedAt ? Date.parse(a.updatedAt) : 0
    const bt = b.updatedAt ? Date.parse(b.updatedAt) : 0
    return bt - at
  })
  return sorted[0] ?? null
})

/** 是否有任何可以回到筆記頁的副本（避免按鈕顯示了卻被守衛原地彈回） */
const canReturnToWorkbench = computed(() => Boolean(resumeWorkspace.value))
/** 本機副本清單尚未載入時先保留按鈕位置，避免閃動 */
const showReturnButton = computed(() => canReturnToWorkbench.value || loadingLocal.value)
const returnButtonDisabled = computed(
  () => cloneBusy.value || creatingRepo.value || (loadingLocal.value && !canReturnToWorkbench.value)
)
const returnButtonHint = computed(() => {
  if (loadingLocal.value && !canReturnToWorkbench.value) return ''
  const target = resumeWorkspace.value
  if (!target) return ''
  if (target.isActive) return t('select.returnHint', { repo: copyLabel(target) })
  return t('select.reactivateHint', { repo: copyLabel(target) })
})

/**
 * 返回筆記工作台：
 * - 已有 active 副本 → 直接進工作台；
 * - 沒有 active 但仍有副本 → 先啟用最近使用的那份，否則 router 守衛會原地彈回選庫頁。
 */
async function returnToWorkbench() {
  if (cloneBusy.value || creatingRepo.value) return
  if (session.workspace) {
    void router.replace('/')
    return
  }
  const target = resumeWorkspace.value
  if (!target) {
    errorMsg.value = t('select.noCopy', { copy: copyTerm.value })
    selectTab.value = 'remote'
    return
  }
  message.info(t('select.activating', { repo: copyLabel(target) }))
  if (target.localOnly) {
    await openLocalCopy(target)
    return
  }
  await executeSelectAndClone(target.repoFullName)
}

/**
 * 系統返回＝畫面上的「返回筆記」；沒有可回的副本時「再按一次離開」。
 * 開著的對話框／下拉已由 `runAndroidBackHandlers` 統一先關，這裡只管頁面本身。
 * 建庫／連結遠端這類浮窗例外自己收：它擋在「返回筆記」前面，關掉浮窗就該留在原頁
 * （見下方 `showCreateRepo` 判斷）。
 */
const stopAndroidBack = isMobileApp()
  ? pushAndroidBackHandler(() => {
      if (showCreateRepo.value) {
        closeCreateRepo()
        return true
      }
      if (canReturnToWorkbench.value && !returnButtonDisabled.value) {
        void returnToWorkbench()
        return true
      }
      return consumeDoubleBackToExit(t('common.pressAgainToExit'))
    })
  : undefined

/** 是否已有遠端 Git 登入（清單來源帳號） */
const remoteAccountConnected = computed(
  () => session.localConnected || Boolean(session.provider?.id)
)

// --- 已登錄的遠端 Git 帳號（桌面多帳號切換／撤銷授權） ---
const gitConnections = ref<GitConnectionInfo[]>([])
const switchingConnectionId = ref('')
const activeGitConnection = computed<GitConnectionInfo | null>(
  () => gitConnections.value.find((c) => c.isActive) ?? null
)
/** 帳號清單：包含目前帳號（標記 ✓ 並停用），其餘可直接切換。
 *  行動端選單寬度吃緊（螢幕才 280～400px），省略 baseUrl 只留帳號與平台。 */
const connectionMenuOptions = computed(() =>
  gitConnections.value.map((c) => ({
    key: c.id,
    disabled: c.isActive,
    label: `${c.isActive ? '✓ ' : ''}${c.displayName || c.login} · ${c.providerName}${
      session.isMobile || !c.baseUrl ? '' : ` · ${c.baseUrl}`
    }${c.isActive ? t('select.currentSuffix') : ''}`
  }))
)

/** 目前帳號的顯示名（行動端頁首的帳號晶片用） */
const activeConnectionLabel = computed(
  () =>
    activeGitConnection.value?.displayName ||
    activeGitConnection.value?.login ||
    session.username ||
    session.loginName ||
    ''
)

async function loadGitConnections() {
  if (!session.isDesktop) return
  try {
    const res = await webnoteApi.listGitConnections()
    gitConnections.value = res.items ?? []
  } catch {
    // 讀取失敗不阻擋其他功能
  }
}

async function refreshAfterConnectionChange() {
  await session.initSession().catch(() => undefined)
  await loadGitConnections()
  await fetchRepos()
}

async function switchGitConnection(id: string) {
  if (switchingConnectionId.value || !id) return
  if (id === activeGitConnection.value?.id) return
  switchingConnectionId.value = id
  try {
    await webnoteApi.activateGitConnection(id)
    await refreshAfterConnectionChange()
    message.success(t('select.switchedAccount'))
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('select.switchAccountFailed'))
  } finally {
    switchingConnectionId.value = ''
  }
}

function applyReposPayload(
  res: Awaited<ReturnType<typeof webnoteApi.listWorkspaceRepos>>,
  opts?: { mergeRemote?: boolean }
) {
  clonedWorkspaces.value = res.clonedWorkspaces ?? []
  currentWorkspace.value = res.currentWorkspace ?? null
  currentStatus.value = res.currentStatus ?? null
  if (res.currentWorkspace) {
    session.syncWorkspace(res.currentWorkspace)
  }
  if (opts?.mergeRemote) {
    repos.value = res.items ?? []
    remoteError.value = res.remoteError?.trim() || ''
  }
  // 頁面刷新後接續顯示伺服器端進行中的任務
  if (res.activeCloneJob) applyJob(res.activeCloneJob)
}

/** 漸進載入：與 WorkspaceSwitcher 對齊——metaOnly 本機先出，完整 repos 再補遠端與未同步標記 */
async function fetchRepos() {
  const seq = ++reposLoadSeq
  loadingLocal.value = true
  loadingRemote.value = true
  clonedStatusReady.value = false
  errorMsg.value = ''
  remoteError.value = ''

  // metaOnly：首屏只拿 DB／路徑元資料，避免每庫 git status 卡住 1～2 秒
  const localPromise = webnoteApi.listWorkspaceRepos({ localOnly: true, metaOnly: true })
  const remotePromise = webnoteApi.listWorkspaceRepos()

  try {
    const local = await localPromise
    if (seq !== reposLoadSeq) return
    applyReposPayload(local)
  } catch (err) {
    if (seq !== reposLoadSeq) return
    errorMsg.value =
      err instanceof Error ? err.message : t('ws.listFailed', { copy: copyTerm.value })
  } finally {
    if (seq === reposLoadSeq) loadingLocal.value = false
  }

  try {
    const res = await remotePromise
    if (seq !== reposLoadSeq) return
    applyReposPayload(res, { mergeRemote: true })
    clonedStatusReady.value = true
  } catch (err) {
    if (seq !== reposLoadSeq) return
    // 遠端失敗：本機列表保留，僅顯示無法連線提示；未同步 badge 暫不顯示（無完整 status）
    remoteError.value =
      err instanceof Error ? err.message : t('select.remoteListFailed', { copy: copyTerm.value })
    repos.value = []
  } finally {
    if (seq === reposLoadSeq) loadingRemote.value = false
  }
}

/** 套用伺服器回報的任務快照；進行中則確保輪詢，已結束則執行完成 / 失敗處理（每個任務只處理一次） */
function applyJob(job: CloneJobInfo) {
  const cur = cloneJob.value
  // 已在追蹤另一個進行中的任務時，忽略其他任務的事件
  if (cur && cur.id !== job.id && isJobRunning(cur)) return
  // 同一任務的進度不倒退（避免亂序事件）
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
    await enterWorkbench(job.workspace)
    return
  }

  if (job.errorCode === 'REAUTH_REQUIRED') {
    errorMsg.value = t('ws.authExpired')
  } else {
    errorMsg.value = job.error || t('select.linkFailed')
  }
  message.error(t('select.linkFailedDetail', { repo: job.repoFullName, reason: errorMsg.value }))
  await fetchRepos()
}

function dismissJob() {
  if (cloneRunning.value) return
  cloneJob.value = null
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

/** 輪詢保底：SSE 事件可能因重連或緩衝滿而遺失，以查詢結果為準 */
async function pollJob() {
  const tracked = cloneJob.value
  try {
    const st = await webnoteApi.getCloneJobsState()
    if (st.active) {
      applyJob(st.active)
      return
    }
    if (tracked && isJobRunning(tracked)) {
      // 任務已不在進行中：改查該任務的最終結果
      try {
        applyJob(await webnoteApi.getCloneJob(tracked.id))
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) {
          // 伺服器可能已重啟，任務記錄遺失
          cloneJob.value = null
          stopPolling()
          await fetchRepos()
        }
      }
    }
  } catch {
    // 暫時性網路錯誤：下一輪再試
  }
}

onMounted(async () => {
  // 剛完成新增授權（精靈導回時帶 ?tab=remote）→ 直接開「選擇遠端儲存庫」；其餘情境看預設的副本分頁。
  if (route.query.tab === 'remote') {
    selectTab.value = 'remote'
  }
  if (typeof route.query.localCopy === 'string') {
    publishWorkspaceId.value = route.query.localCopy
  }
  if (route.query.create === '1') {
    selectTab.value = 'remote'
    openCreateRepo(route.query.publish === '1')
  }
  stopEvents = webnoteApi.connectEvents((msg) => {
    if (msg.type !== 'clone_progress' && msg.type !== 'clone_done' && msg.type !== 'clone_failed') {
      return
    }
    const job = msg.data as CloneJobInfo | undefined
    if (job?.id) applyJob(job)
  })
  // 先查任務狀態（不依賴遠端 Git API），再載入清單
  try {
    const st = await webnoteApi.getCloneJobsState()
    if (st.active) {
      applyJob(st.active)
    } else if (
      st.last &&
      st.last.status === 'failed' &&
      st.last.finishedAt &&
      Date.now() - new Date(st.last.finishedAt).getTime() < 2 * 60 * 1000
    ) {
      // 刷新期間剛失敗的任務：顯示原因
      cloneJob.value = st.last
      handledJobIds.add(st.last.id)
      errorMsg.value = st.last.error || t('select.linkFailed')
    }
  } catch {
    // 忽略，仍會載入清單
  }
  void fetchRepos()
  void loadGitConnections()
})

onBeforeUnmount(() => {
  stopAndroidBack?.()
  disposed = true
  stopPolling()
  stopEvents?.()
  stopEvents = null
})

/** 進入工作台：先清 Query 再換 session，軟導航進工作台（避免舊庫畫面殘留） */
function enterWorkbench(ws: WorkspaceSummary) {
  cloneJob.value = null
  stopPolling()
  if (disposed) return
  void queryClient.cancelQueries()
  queryClient.clear()
  session.setWorkspace(ws)
  void router.replace('/')
}

/** 選庫：本機可重用 → 立刻進工作台；首次 Clone → 顯示進度（SSE / 輪詢） */
async function executeSelectAndClone(repoFullName: string, branch?: string) {
  if (cloneBusy.value || creatingRepo.value) return
  startingClone.value = true
  startingRepo.value = repoFullName
  errorMsg.value = ''
  cloneJob.value = null
  try {
    const res = await webnoteApi.selectWorkspaceRepo(repoFullName, branch)
    if (res.mode === 'ready') {
      // 先清 loading，再導航——任何路徑都不可讓「切換中」卡死
      startingClone.value = false
      startingRepo.value = ''
      await enterWorkbench(res.workspace)
      return
    }
    // 202：請求已接受，改由 cloneJob / SSE 顯示進度；立刻結束 startingClone
    startingClone.value = false
    startingRepo.value = ''
    if (res.existing) {
      message.info(t('ws.jobInProgress', { repo: res.job.repoFullName }))
    }
    applyJob(res.job)
  } catch (err) {
    if (err instanceof ApiError && err.status === 409 && err.code === 'CLONE_IN_PROGRESS') {
      // 其他分頁 / 先前請求已有進行中的任務：接續顯示它
      const active = err.data?.activeJob as CloneJobInfo | undefined
      message.warning(err.message)
      if (active?.id) applyJob(active)
    } else if (err instanceof ApiError && err.code === 'REAUTH_REQUIRED') {
      errorMsg.value = t('ws.authExpired')
    } else {
      errorMsg.value = err instanceof Error ? err.message : t('select.linkFailed')
    }
  } finally {
    startingClone.value = false
    startingRepo.value = ''
  }
}

function selectAndClone(repoFullName: string, branch?: string) {
  if (cloneBusy.value || creatingRepo.value) return
  const alreadyLocal = clonedWorkspaces.value.some(
    (cw) => cw.repoFullName.toLowerCase() === repoFullName.toLowerCase()
  )
  if (remoteError.value && !alreadyLocal) {
    errorMsg.value = t('select.needNetworkFirstClone', { copy: copyTerm.value })
    return
  }
  void executeSelectAndClone(repoFullName, branch)
}

// --- 首次 Clone 前的分支選擇 ---
// 分支在 clone 時選定後就固定於該本機副本（不提供切換）；本機已有副本時直接重用、不彈此視窗。
const branchPickerOpen = ref(false)
const branchPickerRepo = ref('')
const branchItems = ref<RepoBranchInfo[]>([])
const branchSelected = ref('')
const branchLoading = ref(false)
const branchError = ref('')
let branchLoadSeq = 0

async function loadBranchOptions() {
  const repo = branchPickerRepo.value
  if (!repo) return
  const seq = ++branchLoadSeq
  branchLoading.value = true
  branchError.value = ''
  try {
    const res = await webnoteApi.listWorkspaceBranches(repo)
    if (seq !== branchLoadSeq) return
    branchItems.value = res.items
    const defaultName = res.defaultBranch || res.items.find((b) => b.isDefault)?.name || res.items[0]?.name || ''
    branchSelected.value = defaultName
  } catch (err) {
    if (seq !== branchLoadSeq) return
    branchItems.value = []
    branchSelected.value = ''
    branchError.value =
      err instanceof Error && err.message ? err.message : t('select.branchLoadFailed')
  } finally {
    if (seq === branchLoadSeq) branchLoading.value = false
  }
}

/**
 * 首次 Clone 前先查遠端分支：
 * - 只有一個分支 → 沒有東西可選，直接 Clone 該分支（不再跳出「選擇分支」視窗）
 * - 多個分支 → 開視窗讓使用者選（選定後固定於此副本）
 * - 查詢失敗 → 仍開視窗顯示錯誤與重試按鈕（維持原本行為）
 *
 * 查詢期間借用 startingClone / startingRepo，讓清單按鈕顯示「Cloning…」並鎖住重複點擊。
 */
async function openBranchPicker(repoFullName: string) {
  if (cloneBusy.value || creatingRepo.value) return
  const seq = ++branchLoadSeq
  let handedOff = false
  startingClone.value = true
  startingRepo.value = repoFullName
  try {
    const res = await webnoteApi.listWorkspaceBranches(repoFullName)
    if (seq !== branchLoadSeq) return
    const defaultName =
      res.defaultBranch || res.items.find((b) => b.isDefault)?.name || res.items[0]?.name || ''
    if (res.items.length === 1 && defaultName) {
      handedOff = true
      startingClone.value = false
      startingRepo.value = ''
      selectAndClone(repoFullName, defaultName)
      return
    }
    branchPickerRepo.value = repoFullName
    branchItems.value = res.items
    branchSelected.value = defaultName
    branchError.value = ''
    branchLoading.value = false
    branchPickerOpen.value = true
  } catch (err) {
    if (seq !== branchLoadSeq) return
    branchPickerRepo.value = repoFullName
    branchItems.value = []
    branchSelected.value = ''
    branchLoading.value = false
    branchError.value =
      err instanceof Error && err.message ? err.message : t('select.branchLoadFailed')
    branchPickerOpen.value = true
  } finally {
    if (!handedOff && seq === branchLoadSeq && startingRepo.value === repoFullName) {
      startingClone.value = false
      startingRepo.value = ''
    }
  }
}

function closeBranchPicker() {
  if (!branchPickerOpen.value) return
  branchLoadSeq++
  branchPickerOpen.value = false
  branchLoading.value = false
  branchError.value = ''
  branchItems.value = []
  branchSelected.value = ''
  branchPickerRepo.value = ''
}

function confirmBranchPicker() {
  if (branchLoading.value || !branchSelected.value || !branchPickerRepo.value) return
  const repo = branchPickerRepo.value
  const branch = branchSelected.value
  closeBranchPicker()
  selectAndClone(repo, branch)
}

function onBranchPickerShow(show: boolean) {
  if (!show) closeBranchPicker()
}

/** 預設本機筆記沿用舊名稱（local-notes），顯示在地化標籤；其他本機副本直接顯示副本名稱。 */
const DEFAULT_LOCAL_COPY_NAME = 'local-notes'
function copyLabel(cw: ClonedWorkspaceInfo) {
  if (!cw.localOnly) return cw.repoFullName
  return (cw.repoFullName || '').toLowerCase() === DEFAULT_LOCAL_COPY_NAME
    ? t('ws.localOnly')
    : cw.repoFullName
}

function isDefaultLocalCopy(cw: ClonedWorkspaceInfo): boolean {
  if (!cw.localOnly) return false
  if (cw.isDefaultLocal) return true
  // 舊版後端沒有 isDefaultLocal 欄位時的後備判斷。
  return cw.id === 'local-notebook' || (cw.repoFullName || '').toLowerCase() === DEFAULT_LOCAL_COPY_NAME
}

/** 預設本機筆記位於筆記庫根目錄，不可從清單刪除；其他本機副本各自獨立可刪。 */
function canRemoveCopy(cw: ClonedWorkspaceInfo): boolean {
  return !cw.localOnly || !isDefaultLocalCopy(cw)
}

/** 點選本機副本：切換作用中的本機副本並進工作台。 */
const startingLocalCopy = ref(false)

async function openLocalCopy(cw: ClonedWorkspaceInfo) {
  if (startingLocalCopy.value) return
  startingLocalCopy.value = true
  try {
    const res = await webnoteApi.selectLocalWorkspace(cw.id)
    if (res.workspace) {
      await enterWorkbench(res.workspace)
    } else {
      await session.initSession().catch(() => undefined)
      void queryClient.cancelQueries()
      queryClient.clear()
      await router.push('/')
    }
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('select.switchFailed', { reason: t('select.unknownError') }))
  } finally {
    startingLocalCopy.value = false
  }
}

function linkLocalNotebook(cw?: ClonedWorkspaceInfo) {
  publishWorkspaceId.value = cw?.id ?? ''
  if (!session.localConnected) {
    const query: Record<string, string> = { from: 'link-local' }
    if (cw?.id) query.localCopy = cw.id
    void router.push({ name: 'setup', query })
    return
  }
  selectTab.value = 'remote'
  openCreateRepo(true)
}

const startingLocal = ref(false)

async function startLocalNotebook() {
  if (startingLocal.value) return
  startingLocal.value = true
  try {
    await webnoteApi.enableLocalNotebook()
    await session.initSession().catch(() => undefined)
    await fetchRepos()
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('setup.useLocalFailed'))
  } finally {
    startingLocal.value = false
  }
}

async function openClonedWorkspace(cw: ClonedWorkspaceInfo) {
  if (cloneBusy.value || creatingRepo.value || startingLocalCopy.value) return
  if (cw.localOnly) {
    if (cw.isActive) {
      void router.push('/')
      return
    }
    await openLocalCopy(cw)
    return
  }
  if (cw.isActive) {
    void router.push('/')
    return
  }
  // 該副本所屬帳號仍有效、但不是目前帳號 → 自動切換，避免誤用其他帳號的 Token 同步。
  if (cw.connectionId && cw.remoteLinked && cw.accountActive === false) {
    try {
      await webnoteApi.activateGitConnection(cw.connectionId)
      await session.initSession().catch(() => undefined)
      await loadGitConnections()
    } catch (err) {
      message.error(err instanceof Error ? err.message : t('select.switchRemoteAccountFailed'))
      return
    }
  }
  if (cw.remoteLinked === false) {
    dialog.warning({
      title: t('select.remoteAuthRemovedTitle'),
      content: t('select.remoteAuthRemovedBody', { repo: cw.repoFullName }),
      positiveText: t('select.stillOpen'),
      negativeText: t('common.cancel'),
      onPositiveClick: () => selectAndClone(cw.repoFullName)
    })
    return
  }
  selectAndClone(cw.repoFullName)
}

/**
 * 點選儲存庫：首次 Clone 前，依可見性跳出風險提示；其餘照原流程。
 *
 * 這原本是清單上方一行常駐的系統政策說明，但那個風險是「某個庫」的屬性，
 * 掛在整頁會一直占一行、看久了就無感；改成要 Clone 的那一刻才講，講的還是具體那個庫。
 */
function requestSelectRepo(repo: RemoteRepoInfo) {
  if (repo.isActive || activeRepoName.value === repo.fullName) {
    void router.push('/')
    return
  }
  if (!repo.clonedLocally) {
    const visibility = repoVisibility(repo)
    if (visibility === 'public') {
      dialog.warning({
        title: t('select.clonePublicTitle'),
        content: t('select.clonePublicBody', { repo: repo.fullName }),
        positiveText: t('select.cloneAnyway'),
        negativeText: t('common.cancel'),
        onPositiveClick: () => openBranchPicker(repo.fullName)
      })
      return
    }
    if (visibility === 'internal') {
      dialog.warning({
        title: t('select.cloneInternalTitle'),
        content: t('select.cloneInternalBody', { repo: repo.fullName }),
        positiveText: t('select.cloneAnyway'),
        negativeText: t('common.cancel'),
        onPositiveClick: () => openBranchPicker(repo.fullName)
      })
      return
    }
    // 首次 clone：先讓使用者選分支，選定後才開始 clone
    openBranchPicker(repo.fullName)
    return
  }
  // 本機已有副本：分支已固定，直接切換（重用），不彈分支選擇
  selectAndClone(repo.fullName)
}

// --- 移除筆記副本 ---
/** 正在刪除的庫（repoFullName）；空字串表示沒有進行中 */
const removingRepo = ref('')

/** 在系統檔案總管開啟筆記副本資料夾（僅桌面版；web 模式沒有本機路徑概念）。 */
async function openWorkspaceFolder(cw: ClonedWorkspaceInfo) {
  if (!cw.localPath) {
    message.warning(t('select.folderMissing', { copy: copyTerm.value }))
    return
  }
  try {
    await nativeInvoke('open_folder', { path: cw.localPath })
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('select.openFolderFailed'))
  }
}

function formatBytes(n: number): string {
  if (!n || n <= 0) return '0 MB'
  if (n >= 1024 ** 3) return `${(n / 1024 ** 3).toFixed(2)} GB`
  if (n >= 1024 ** 2) return `${(n / 1024 ** 2).toFixed(1)} MB`
  return `${Math.max(1, Math.round(n / 1024))} KB`
}

/** 刪除成功後：清掉遠端標記、重新載入清單，若是目前使用的庫則導回選庫頁 */
async function applyRemovalResult(cw: ClonedWorkspaceInfo, freedBytes: number, wasActive: boolean) {
  clonedWorkspaces.value = clonedWorkspaces.value.filter((x) => x.id !== cw.id)
  // 遠端清單中的「已 Clone」標記需同步清除，否則會顯示成已在本機
  const remote = repos.value.find(
    (r) => r.fullName.toLowerCase() === cw.repoFullName.toLowerCase()
  )
  if (remote) remote.clonedLocally = false
  message.success(t('select.removed', { repo: cw.repoFullName, size: formatBytes(freedBytes) }))
  if (wasActive) {
    currentWorkspace.value = null
    currentStatus.value = null
    session.hasWorkspace = false
    session.workspace = null
    errorMsg.value = t('select.removedActive', { copy: copyTerm.value })
  }
  await fetchRepos()
}

/** 有未同步變更：列出檔案讓使用者再次確認 */
function confirmDirtyRemoval(
  cw: ClonedWorkspaceInfo,
  files: { path: string; status: string }[],
  ahead: number
) {
  const shown = files.slice(0, 8)
  dialog.error({
    title: t('select.dirtyTitle', { copy: copyTerm.value }),
    content: () =>
      h('div', { class: 'space-y-2 text-sm' }, [
        h(
          'p',
          null,
          t('select.dirtyBody', {
            repo: cw.repoFullName,
            files: files.length,
            commits: ahead > 0 ? t('select.dirtyCommits', { count: ahead }) : ''
          })
        ),
        h('p', { class: 'text-rose-600 font-medium' }, t('select.dirtyUnrecoverable')),
        files.length
          ? h(
              'ul',
              { class: 'max-h-40 overflow-auto rounded-lg bg-slate-100 dark:bg-zinc-800 p-2 text-xs space-y-0.5' },
              [
                ...shown.map((f) =>
                  h(
                    'li',
                    { class: 'truncate font-mono' },
                    `${f.status === 'untracked' ? t('select.dirtyAdded') : f.status}  ${f.path}`
                  )
                ),
                files.length > shown.length
                  ? h('li', { class: 'text-slate-500' }, t('select.dirtyMore', { count: files.length - shown.length }))
                  : null
              ]
            )
          : null,
        h('p', { class: 'text-[11px] text-slate-500' }, t('select.dirtyAdvice'))
      ]),
    positiveText: t('select.stillDelete'),
    negativeText: t('common.cancel'),
    onPositiveClick: async () => {
      removingRepo.value = cw.repoFullName
      try {
        const res = await webnoteApi.workspaceRemoveLocal(cw.repoFullName, true)
        await applyRemovalResult(cw, res.freedBytes, res.wasActive)
      } catch (err) {
        message.error(err instanceof Error ? err.message : t('select.deleteFailed'))
      } finally {
        removingRepo.value = ''
      }
    }
  })
}

/** 點「移除」：所有平台一律先二次確認（本機資料夾與索引無法復原），確認後才詢問伺服器 */
function removeLocalCopy(cw: ClonedWorkspaceInfo) {
  if (cloneBusy.value || creatingRepo.value || removingRepo.value) return
  dialog.warning({
    title: t('select.removeTitle', { copy: copyTerm.value }),
    content: () =>
      h('div', { class: 'text-sm space-y-1' }, [
        h('p', null, t('select.removeBody', { repo: cw.repoFullName })),
        cw.isActive
          ? h('p', { class: 'text-amber-600' }, t('select.removeActiveBody', { copy: copyTerm.value }))
          : null
      ]),
    positiveText: t('select.delete'),
    negativeText: t('common.cancel'),
    onPositiveClick: () => performRemoveLocalCopy(cw)
  })
}

async function performRemoveLocalCopy(cw: ClonedWorkspaceInfo) {
  removingRepo.value = cw.repoFullName
  errorMsg.value = ''
  try {
    const res = await webnoteApi.workspaceRemoveLocal(cw.repoFullName, false)
    await applyRemovalResult(cw, res.freedBytes, res.wasActive)
  } catch (err) {
    if (err instanceof ApiError && err.code === 'WORKSPACE_DIRTY') {
      const files = (err.data?.changedFiles as { path: string; status: string }[] | undefined) ?? []
      const ahead = Number(err.data?.ahead ?? 0)
      confirmDirtyRemoval(cw, files, ahead)
    } else if (err instanceof ApiError && err.code === 'WORKSPACE_BUSY') {
      message.warning(t('select.copyBusy', { copy: copyTerm.value }))
    } else {
      message.error(err instanceof Error ? err.message : t('select.deleteFailed'))
    }
  } finally {
    removingRepo.value = ''
  }
}

/** 前往 Git 授權管理；返回時維持在「選擇遠端儲存庫」分頁（from=select）。 */
function goManageGitAuth() {
  void router.push({ name: 'setup', query: { from: 'select' } })
}

async function executeCreateRepo() {
  const name = newRepoName.value.trim()
  if (!name || creatingRepo.value || cloningRepo.value) return
  if (createNameError.value) return
  if (remoteError.value) {
    createError.value = t('select.createOffline')
    return
  }
  creatingRepo.value = true
  createError.value = ''
  createErrorDetail.value = ''
  try {
    const payload = {
      name,
      description: newRepoDesc.value.trim() || undefined
    }
    if (publishLocalOnCreate.value) {
      const ws = await webnoteApi.publishLocalNotebook({
        ...payload,
        workspaceId: publishWorkspaceId.value || undefined
      })
      message.success(t('select.linkedRemote', { repo: ws.repoFullName }))
      newRepoName.value = ''
      newRepoDesc.value = ''
      creatingRepo.value = false
      showCreateRepo.value = false
      publishLocalOnCreate.value = false
      publishWorkspaceId.value = ''
      await session.initSession().catch(() => undefined)
      enterWorkbench(ws)
      return
    }
    const created = await webnoteApi.createWorkspaceRepo(payload)
    message.success(t('select.created', { repo: created.fullName }))
    newRepoName.value = ''
    newRepoDesc.value = ''
    creatingRepo.value = false
    // 建立成功才關窗；失敗時留在對話框，讓使用者直接改名稱重試
    showCreateRepo.value = false
    await executeSelectAndClone(created.fullName)
  } catch (err) {
    const described = describeCreateFailure(err)
    createError.value = described.message
    createErrorDetail.value = described.detail
    creatingRepo.value = false
  }
}

/**
 * 建庫／連結遠端失敗時要顯示什麼。
 *
 * 規則：**平台的原話優先**。我們的「Token 沒有建立儲存庫的權限」只是標題，
 * 真正能照著修的資訊在平台回傳的 message 裡（缺哪個 scope、哪個權限）。
 * 標題用該平台的權限提示（`gitProvider.*.scope`），不再寫死某一家的說法。
 */
function describeCreateFailure(err: unknown): { message: string; detail: string } {
  if (!(err instanceof ApiError)) {
    return { message: err instanceof Error ? err.message : t('select.createFailed'), detail: '' }
  }
  if (err.code !== 'FORBIDDEN') {
    return { message: err.message, detail: '' }
  }
  const raw = err.data?.detail
  const detail = typeof raw === 'string' ? raw.trim() : ''
  const type = (session.provider?.type ?? '').toLowerCase()
  // 只有認得的平台才有「該開哪些 scope」的提示；其他自架平台（例如 Forgejo）就別亂套。
  if (type !== 'github' && type !== 'gitlab' && type !== 'gitea') {
    return { message: t('select.createFailed'), detail }
  }
  const preset = presetById(presetIdFor(type))
  return {
    message: t('setup.tokenInvalid', {
      provider: preset.label,
      scope: t(preset.scopeHintKey)
    }),
    detail
  }
}

/** 開啟建立對話框：清掉上一輪殘留的錯誤訊息，並把焦點放到名稱欄 */
function openCreateRepo(publishLocal = false) {
  errorMsg.value = ''
  createError.value = ''
  createErrorDetail.value = ''
  if (!publishLocal) publishWorkspaceId.value = ''
  publishLocalOnCreate.value = publishLocal
  showCreateRepo.value = true
  void nextTick(() => createNameInput.value?.focus())
}

function closeCreateRepo() {
  if (creatingRepo.value) return
  showCreateRepo.value = false
  createError.value = ''
  createErrorDetail.value = ''
  publishLocalOnCreate.value = false
  publishWorkspaceId.value = ''
}

/** 對話框被關閉（點遮罩／右上關閉）時，一併清掉「連結本機筆記」模式與錯誤訊息 */
function onCreateRepoShow(v: boolean) {
  showCreateRepo.value = v
  if (!v) {
    createError.value = ''
    createErrorDetail.value = ''
    publishLocalOnCreate.value = false
    publishWorkspaceId.value = ''
  }
}

function handleCreateRepo() {
  const name = newRepoName.value.trim()
  if (!name || creatingRepo.value || cloningRepo.value) return
  void executeCreateRepo()
}

function formatSize(kb: number) {
  if (!kb) return '< 1 KB'
  if (kb >= 1024) return `${(kb / 1024).toFixed(1)} MB`
  return `${kb} KB`
}

// 統一的「登出」流程：確認 → 斷開 Git 授權並清 cookie → 清快取 → 導向 /login
const { confirmLogout: handleLogout } = useLogout(() => currentStatus.value)

function reauth() {
  // 桌面單機版一律回到連線精靈（Token 直連或 service 授權皆在該頁）
  if (!session.authEnabled) {
    void router.push('/setup')
    return
  }
  if (!session.provider?.id) return
  // 本機 PAT 直連沒有 OAuth 授權頁，改回連線精靈重新輸入 Token
  if (session.provider.id.startsWith('pat/')) {
    void router.push('/setup')
    return
  }
  session.clearLocalToken()
  window.location.href = apiUrl(`/auth/oauth/${encodeURIComponent(session.provider.id)}/login`)
}
</script>

<template>
  <PageShell width="wide" header-variant="panel" data-testid="workspace-select-page">
    <template #header>
      <div class="space-y-2">
        <div v-if="session.isMobile && showReturnButton" class="flex items-center gap-2">
          <button
            type="button"
            :disabled="returnButtonDisabled"
            :title="returnButtonHint"
            :aria-label="t('select.backToWorkbench')"
            class="btn btn-secondary btn-icon shrink-0"
            data-testid="mobile-back"
            @click="returnToWorkbench"
          >
            <ArrowLeft class="rtl:rotate-180 w-4 h-4" />
          </button>
        </div>


        <header
          v-else
          class="flex flex-wrap items-center justify-between gap-3"
        >
          <div class="flex items-center gap-3">
            <BrandMark class="w-9 h-9" />
            <div>
              <h1 class="text-base sm:text-lg font-bold">{{ t('select.pageTitle') }}</h1>
              <div class="flex items-center gap-2 text-xs text-slate-500 dark:text-zinc-400">
                <img
                  v-if="session.avatar"
                  :src="session.avatar"
                  alt="avatar"
                  class="w-4 h-4 rounded-full"
                />
                <span>{{ session.username || session.loginName }}</span>
                <span v-if="session.provider" class="px-1.5 py-0.5 rounded bg-slate-100 dark:bg-zinc-800 text-[11px]">
                  {{ session.provider.name }}
                </span>
              </div>
            </div>
          </div>

          <div class="flex items-center gap-2">
            <button
              v-if="showReturnButton"
              type="button"
              :disabled="returnButtonDisabled"
              :title="returnButtonHint"
              class="btn btn-secondary btn-sm"
              @click="returnToWorkbench"
            >
              <ArrowLeft class="rtl:rotate-180 w-3.5 h-3.5" />
              <span>{{ t('select.backToWorkbench') }}</span>
            </button>

            <button
              v-if="session.authEnabled && session.isAdmin"
              type="button"
              class="btn btn-secondary btn-sm"
              @click="router.push('/admin/settings')"
            >
              <Settings2 class="w-3.5 h-3.5" />
              <span>{{ t('wb.menu.adminSettings') }}</span>
            </button>

            <button
              v-if="!session.authEnabled"
              type="button"
              class="btn btn-secondary btn-sm"
              @click="router.push('/settings')"
            >
              <Settings2 class="w-3.5 h-3.5" />
              <span>{{ t('wb.menu.settings') }}</span>
            </button>

            <button
              v-if="session.authEnabled"
              type="button"
              class="btn btn-danger-ghost btn-sm"
              @click="handleLogout"
            >
              <LogOut class="w-3.5 h-3.5" />
              <span>{{ t('wb.menu.logout') }}</span>
            </button>
          </div>
        </header>

        <!-- 分頁：筆記副本 / 選擇遠端儲存庫 ── 用分段控制（軌道＋浮起的那格），
             與右側的動作按鈕明確區分：分頁沒有邊框、選中時白底帶陰影。
             遠端分頁的動作鈕併在同一列；行動端只留圖示（sm: 起才顯示文字）。 -->
        <div class="flex flex-wrap items-center gap-2">
          <div class="seg min-w-0">
            <button
              type="button"
              class="seg-btn min-w-0"
              :class="{ 'seg-btn-active': selectTab === 'cloned' }"
              data-testid="tab-cloned"
              @click="selectTab = 'cloned'"
            >
              <HardDrive class="w-3.5 h-3.5 shrink-0" />
              <span class="truncate">{{ copiesHeading }}（{{ clonedWorkspaces.length }}）</span>
            </button>
            <button
              type="button"
              class="seg-btn min-w-0"
              :class="{ 'seg-btn-active': selectTab === 'remote' }"
              data-testid="tab-remote"
              @click="selectTab = 'remote'"
            >
              <FolderGit2 class="w-3.5 h-3.5 shrink-0" />
              <span class="truncate">{{ t('select.tabRemoteCount', { count: repos.length }) }}</span>
            </button>
          </div>

          <div
            v-if="selectTab === 'remote'"
            class="flex items-center gap-1.5 min-w-0 w-full sm:w-auto sm:ms-auto"
          >
            <!-- 行動端：帳號晶片放這列左側，填充分頁換行後「+／鑰匙／重整」左邊的空白；
                 也比較靠近遠端清單（清單來源就是這個帳號）。 -->
            <NDropdown
              v-if="session.isMobile && connectionMenuOptions.length > 1"
              trigger="click"
              :options="connectionMenuOptions"
              @select="switchGitConnection"
            >
              <button
                type="button"
                class="btn btn-secondary btn-sm h-9 min-h-0 px-2.5 min-w-0 flex-1 max-w-[55%]"
                :title="t('select.switchGitAccount')"
                :disabled="Boolean(switchingConnectionId)"
                data-testid="mobile-git-account"
                @click.stop
              >
                <Loader2 v-if="switchingConnectionId" class="w-3.5 h-3.5 animate-spin shrink-0" />
                <img
                  v-else-if="activeGitConnection?.avatar || session.avatar"
                  :src="activeGitConnection?.avatar || session.avatar"
                  alt="avatar"
                  class="w-4 h-4 rounded-full shrink-0"
                />
                <span class="truncate">{{ activeConnectionLabel }}</span>
                <ChevronDown v-if="!switchingConnectionId" class="w-3 h-3 shrink-0" />
              </button>
            </NDropdown>
            <div
              v-else-if="session.isMobile && activeGitConnection"
              class="flex items-center gap-1.5 min-w-0 flex-1 max-w-[55%] rounded-lg border border-slate-200 dark:border-zinc-700 bg-white dark:bg-zinc-900 px-2.5 h-9"
              :title="t('select.listSourceTitle', { name: activeConnectionLabel })"
              data-testid="mobile-git-account"
            >
              <img
                v-if="activeGitConnection.avatar || session.avatar"
                :src="activeGitConnection.avatar || session.avatar"
                alt="avatar"
                class="w-4 h-4 rounded-full shrink-0"
              />
              <span class="text-xs font-medium truncate text-slate-700 dark:text-zinc-200">
                {{ activeConnectionLabel }}
              </span>
            </div>

            <div class="flex items-center gap-1.5 shrink-0 ms-auto">
              <button
                type="button"
                class="btn btn-primary btn-sm h-9 min-h-0"
                :disabled="!session.gitAvailable || creatingRepo"
                :title="remoteError ? t('select.needNetwork') : t('select.newNotebook')"
                :aria-label="t('select.newNotebook')"
                @click="openCreateRepo()"
              >
                <Plus class="w-3.5 h-3.5" />
                <span class="hidden sm:inline">{{ t('select.newNotebook') }}</span>
              </button>
              <button
                type="button"
                class="btn btn-secondary btn-sm h-9 min-h-0"
                :title="t('select.manageGitCredential')"
                :aria-label="t('select.manageGitCredential')"
                @click="goManageGitAuth"
              >
                <KeyRound class="w-3.5 h-3.5" />
                <span class="hidden sm:inline">{{ t('select.manageGitCredential') }}</span>
              </button>
              <!-- 圖示鈕要跟同列按鈕等高：.btn-icon 在行動端被拉到 44px，會比旁邊高出一截 -->
              <button
                type="button"
                :disabled="loadingLocal || loadingRemote"
                class="btn btn-secondary btn-sm h-9 w-9 min-h-0 min-w-0 px-0"
                :title="t('select.refreshRemote')"
                :aria-label="t('select.refreshRemote')"
                data-testid="refresh-remote"
                @click="fetchRepos"
              >
                <RefreshCw
                  class="w-3.5 h-3.5"
                  :class="{ 'animate-spin': loadingLocal || loadingRemote }"
                />
              </button>
            </div>
          </div>
        </div>
      </div>
    </template>

    <div class="space-y-6">
      <div
        v-if="!session.gitAvailable"
        class="p-4 rounded-xl bg-amber-500/12 border border-amber-500/30 text-amber-800 dark:text-amber-200 text-xs flex items-center gap-2.5"
      >
        <AlertTriangle class="w-4 h-4 shrink-0" />
        <span>{{ t('select.gitUnavailable') }}</span>
      </div>

      <div
        v-if="errorMsg"
        class="p-4 rounded-xl bg-rose-500/10 border border-rose-500/25 text-rose-700 dark:text-rose-300 text-xs flex items-center justify-between gap-3"
      >
        <span>{{ errorMsg }}</span>
        <button
          v-if="session.reauthRequired && session.provider"
          type="button"
          class="btn btn-danger btn-sm shrink-0"
          @click="reauth"
        >
          {{ t('select.reauthorize') }}
        </button>
      </div>

      <!-- clone / 切換背景任務進度（伺服器端執行，重新整理頁面後會自動接續顯示） -->
      <section
        v-if="cloneJob"
        class="bg-white dark:bg-zinc-900 rounded-2xl border p-5 space-y-3 shadow-sm"
        :class="
          cloneJob.status === 'failed'
            ? 'border-rose-500/40'
            : cloneJob.status === 'done'
              ? 'border-emerald-500/40'
              : 'border-sky-500/40'
        "
        data-testid="clone-progress"
      >
        <div class="flex items-center justify-between gap-3">
          <div class="min-w-0">
            <div class="text-sm font-semibold truncate">{{ cloneJob.repoFullName }}</div>
            <div
              class="text-xs mt-0.5"
              :class="
                cloneJob.status === 'failed'
                  ? 'text-rose-600 dark:text-rose-400'
                  : 'text-slate-500 dark:text-zinc-400'
              "
            >
              {{ cloneStatusText }}
            </div>
          </div>
          <button
            v-if="!cloneRunning"
            type="button"
            class="px-3 py-1 rounded-lg text-xs border border-slate-300 dark:border-zinc-700 hover:bg-slate-50 dark:hover:bg-zinc-800 shrink-0 cursor-pointer"
            @click="dismissJob"
          >
            {{ t('common.close') }}
          </button>
        </div>
        <div class="h-2 rounded-full bg-slate-200 dark:bg-zinc-800 overflow-hidden">
          <div
            class="h-full rounded-full transition-all duration-300"
            :class="[
              cloneJob.status === 'failed' ? 'bg-rose-500' : 'bg-emerald-500',
              cloneBarPulse ? 'animate-pulse' : ''
            ]"
            :style="{ width: cloneBarWidth }"
          />
        </div>
        <p v-if="cloneRunning" class="text-[11px] text-slate-500 dark:text-zinc-400">
          {{ t('select.cloneNote') }}
        </p>
      </section>

      <template v-if="selectTab === 'cloned'">
      <div
        v-if="
          isNative() &&
          !session.authEnabled &&
          !session.localNotebook &&
          !loadingLocal &&
          clonedWorkspaces.length === 0
        "
        class="flex justify-end"
      >
        <button
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="startingLocal"
          data-testid="start-local-notebook"
          @click="startLocalNotebook"
        >
          <HardDrive class="w-3.5 h-3.5" />
          <span>{{ t('select.startLocal') }}</span>
        </button>
      </div>
      <!-- 筆記副本（本機 API 先回、不依賴遠端） -->
      <section
        v-if="loadingLocal || clonedWorkspaces.length > 0"
        class="bg-white dark:bg-zinc-900 rounded-2xl border border-slate-200 dark:border-zinc-800 p-5 space-y-3 shadow-sm"
      >
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex items-center gap-2">
            <HardDrive class="w-4 h-4 text-emerald-600" />
            <h2 class="text-sm font-semibold">{{ copiesHeading }}</h2>
            <span class="text-[11px] text-slate-400 dark:text-zinc-500">
              {{ t('select.copiesHint') }}
            </span>
          </div>
          <span v-if="loadingLocal && clonedWorkspaces.length === 0" class="text-[11px] text-slate-400">
            {{ t('ws.loadingCopies', { copyPlural: copyTerm }) }}
          </span>
        </div>

        <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div
            v-for="cw in clonedWorkspaces"
            :key="cw.id"
            class="p-3.5 rounded-xl border transition-colors flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between sm:gap-3"
            :class="
              cw.isActive
                ? 'border-sky-500/50 bg-sky-50/50 dark:bg-sky-950/20'
                : 'border-slate-200 dark:border-zinc-800 bg-slate-50/60 dark:bg-zinc-950/50'
            "
          >
            <div class="min-w-0 space-y-1.5">
              <div class="flex items-center gap-1.5 flex-wrap">
                <span class="text-sm font-semibold break-words sm:truncate" :title="copyLabel(cw)">{{ copyLabel(cw) }}</span>
                <span
                  v-if="!cw.localOnly"
                  class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[10px] bg-slate-200/70 dark:bg-zinc-800 text-slate-600 dark:text-zinc-300"
                >
                  <GitBranch class="w-2.5 h-2.5" />
                  {{ cw.branch }}
                </span>
                <span
                  v-if="cw.providerName"
                  class="px-1.5 py-0.5 rounded text-[10px] bg-slate-200/70 dark:bg-zinc-800 text-slate-600 dark:text-zinc-300"
                >
                  {{ cw.providerName }}
                </span>
                <span
                  v-if="cw.remoteLogin"
                  class="px-1.5 py-0.5 rounded text-[10px] bg-slate-200/70 dark:bg-zinc-800 text-slate-600 dark:text-zinc-300"
                >
                  @{{ cw.remoteLogin }}
                </span>
                <span
                  v-if="cw.isActive"
                  class="px-1.5 py-0.5 rounded text-[10px] font-medium bg-sky-500/15 text-sky-700 dark:text-sky-300"
                >
                  {{ t('ws.currentlyUsing') }}
                </span>
                <span
                  v-if="cw.localOnly"
                  class="px-1.5 py-0.5 rounded text-[10px] font-medium bg-slate-500/15 text-slate-700 dark:text-zinc-300"
                  :title="t('ws.unlinkedHint')"
                >
                  {{ t('ws.unlinked') }}
                </span>
                <span
                  v-else-if="cw.remoteLinked === false"
                  class="px-1.5 py-0.5 rounded text-[10px] font-medium bg-rose-500/15 text-rose-700 dark:text-rose-300"
                  :title="t('ws.authRemovedHint')"
                >
                  {{ t('ws.authRemoved') }}
                </span>
              </div>

              <p v-if="cw.remoteBaseUrl" class="text-[10px] text-slate-400 dark:text-zinc-500 truncate">
                {{ cw.remoteBaseUrl }}
              </p>

              <p v-if="cw.localOnly" class="text-[11px] text-slate-500 dark:text-zinc-400">
                {{ t('select.localOnlyHint') }}
              </p>
              <div v-else-if="clonedStatusReady" class="flex items-center gap-1.5 flex-wrap text-[11px]">
                <span
                  v-if="cw.dirtyCount > 0"
                  class="px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-700 dark:text-amber-300 font-medium"
                >
                  {{ t('select.dirtyCount', { count: cw.dirtyCount }) }}
                </span>
                <span
                  v-if="cw.ahead > 0"
                  class="px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-700 dark:text-amber-300 font-medium"
                >
                  {{ t('select.aheadCount', { count: cw.ahead }) }}
                </span>
                <span
                  v-if="cw.behind > 0"
                  class="px-1.5 py-0.5 rounded bg-sky-500/15 text-sky-700 dark:text-sky-300"
                >
                  {{ t('select.behindCount', { count: cw.behind }) }}
                </span>
                <span
                  v-if="!cw.hasUnsyncedChanges && cw.behind === 0"
                  class="inline-flex items-center gap-1 text-emerald-600 dark:text-emerald-400"
                >
                  <CheckCircle2 class="w-3 h-3" />
                  {{ t('select.clean') }}
                </span>
              </div>
              <div
                v-else-if="!cw.localOnly && loadingRemote"
                class="text-[11px] text-slate-400 dark:text-zinc-500"
              >
                {{ t('select.statusLoading') }}
              </div>
            </div>

            <div class="flex items-center gap-1.5 shrink-0 self-end sm:self-auto">
              <button
                v-if="isNative() && !session.isMobile"
                type="button"
                :disabled="!cw.localPath"
                class="p-1.5 rounded-lg border border-slate-300 dark:border-zinc-700 text-slate-500 dark:text-zinc-400 hover:text-emerald-600 hover:border-emerald-300 dark:hover:border-emerald-900 hover:bg-emerald-50 dark:hover:bg-emerald-950/30 cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
                :title="t('select.openFolder')"
                @click="openWorkspaceFolder(cw)"
              >
                <FolderOpen class="w-3.5 h-3.5" />
              </button>

              <button
                v-if="cw.localOnly"
                type="button"
                class="btn btn-secondary btn-sm"
                :title="t('setup.useLocalHint')"
                @click="linkLocalNotebook(cw)"
              >
                {{ t('select.linkRemote') }}
              </button>

              <button
                v-if="canRemoveCopy(cw)"
                type="button"
                :disabled="cloneBusy || creatingRepo || Boolean(removingRepo)"
                class="p-1.5 rounded-lg border border-slate-300 dark:border-zinc-700 text-slate-500 dark:text-zinc-400 hover:text-rose-600 hover:border-rose-300 dark:hover:border-rose-900 hover:bg-rose-50 dark:hover:bg-rose-950/30 cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
                :title="t('select.deleteCopyTitle', { copy: copyTerm })"
                @click="removeLocalCopy(cw)"
              >
                <RefreshCw v-if="removingRepo === cw.repoFullName" class="w-3.5 h-3.5 animate-spin" />
                <Trash2 v-else class="w-3.5 h-3.5" />
              </button>

              <button
                type="button"
                :disabled="!session.gitAvailable || creatingRepo || (!cw.isActive && Boolean(clonedBlockedReason(cw))) || (cloneBusy && !cw.isActive)"
                :title="!cw.isActive && clonedBlockedReason(cw) ? clonedBlockedReason(cw) : cloneBusy && !cw.isActive ? busyReason : ''"
                :class="[selectActionClass(clonedActionState(cw)), 'shrink-0']"
                @click="openClonedWorkspace(cw)"
              >
                {{ clonedButtonLabel(cw) }}
              </button>
            </div>
          </div>
        </div>
      </section>
      <div
        v-else
        class="bg-white dark:bg-zinc-900 rounded-2xl border border-slate-200 dark:border-zinc-800 p-6 text-center text-xs text-slate-400 dark:text-zinc-500 shadow-sm space-y-3"
      >
        <p>{{ t('select.emptyCopies', { copy: copyTerm }) }}</p>
        <button
          type="button"
          class="btn btn-primary btn-sm"
          @click="selectTab = 'remote'"
        >
          <FolderGit2 class="w-3.5 h-3.5" />
          <span>{{ t('select.goRemote') }}</span>
        </button>
      </div>
      </template>

      <template v-else>
      <div>
        <!-- 清單吃滿寬度：原本右欄的「建立新私人筆記庫」改成上方帳號列的按鈕＋對話框 -->
        <section class="bg-white dark:bg-zinc-900 rounded-2xl border border-slate-200 dark:border-zinc-800 p-5 space-y-4 shadow-sm">
          <!-- 卡片不設標題：「選擇遠端儲存庫」與庫數量已經在上方分頁標籤顯示，
               設定類操作（建立／管理授權／重新整理）也都在那裡，這裡只放清單本身。 -->
          <!-- 清單來源：已登錄的遠端 Git 帳號（桌面可切換／移除授權）。
               行動端不顯示這一列：帳號晶片已放在分頁列右側動作鈕左邊，避免重複。 -->
          <div
            v-if="!session.isMobile"
            class="flex flex-wrap items-center gap-2 rounded-lg bg-slate-50 dark:bg-zinc-800/60 border border-slate-200 dark:border-zinc-700 px-3 py-2"
          >
            <template v-if="session.isDesktop">
              <template v-if="activeGitConnection">
                <img
                  v-if="activeGitConnection.avatar || session.avatar"
                  :src="activeGitConnection.avatar || session.avatar"
                  alt="avatar"
                  class="w-4 h-4 rounded-full shrink-0"
                />
                <span class="text-[11px] font-medium text-slate-700 dark:text-zinc-200 truncate">
                  {{ activeGitConnection.displayName || activeGitConnection.login }}
                </span>
                <span
                  class="px-1.5 py-0.5 rounded bg-slate-200/70 dark:bg-zinc-700 text-[10px] text-slate-600 dark:text-zinc-300 shrink-0"
                >
                  {{ activeGitConnection.providerName }}
                </span>
                <span
                  v-if="activeGitConnection.baseUrl"
                  class="text-[10px] text-slate-400 dark:text-zinc-500 truncate min-w-0"
                >
                  {{ activeGitConnection.baseUrl }}
                </span>
                <span class="text-[10px] text-slate-400 dark:text-zinc-500 shrink-0">
                  · {{ t('select.listSource') }}
                </span>
                <!-- 切換帳號維持原本流程與位置；建立新庫與管理授權已上移到分頁列右側 -->
                <div class="ms-auto flex flex-wrap items-center justify-end gap-1.5">
                  <NDropdown
                    v-if="connectionMenuOptions.length > 1"
                    trigger="click"
                    :options="connectionMenuOptions"
                    @select="switchGitConnection"
                  >
                    <button
                      type="button"
                      class="btn btn-secondary btn-sm"
                      :title="t('select.switchGitAccount')"
                      :disabled="Boolean(switchingConnectionId)"
                    >
                      <Loader2 v-if="switchingConnectionId" class="w-3 h-3 animate-spin" />
                      <ChevronDown v-else class="w-3 h-3" />
                      <span class="hidden sm:inline">{{ t('select.switchAccountShort') }}</span>
                    </button>
                  </NDropdown>
                </div>
              </template>
              <template v-else>
                <span class="text-[11px] text-slate-500 dark:text-zinc-400">
                  {{ t('select.notSignedIn') }}
                </span>
                <button
                  type="button"
                  class="btn btn-primary btn-sm"
                  @click="router.push('/setup')"
                >
                  {{ t('select.goConnect') }}
                </button>
              </template>
            </template>
            <template v-else>
              <template v-if="remoteAccountConnected">
                <img
                  v-if="session.avatar"
                  :src="session.avatar"
                  alt="avatar"
                  class="w-4 h-4 rounded-full shrink-0"
                />
                <span class="text-[11px] font-medium text-slate-700 dark:text-zinc-200 truncate">
                  {{ session.loginName || session.username || t('select.signedIn') }}
                </span>
                <span
                  v-if="session.provider"
                  class="px-1.5 py-0.5 rounded bg-slate-200/70 dark:bg-zinc-700 text-[10px] text-slate-600 dark:text-zinc-300 shrink-0"
                >
                  {{ session.provider.name }}
                </span>
                <span
                  v-if="session.remoteBaseUrl"
                  class="text-[10px] text-slate-400 dark:text-zinc-500 truncate min-w-0"
                >
                  {{ session.remoteBaseUrl }}
                </span>
                <span class="text-[10px] text-slate-400 dark:text-zinc-500 shrink-0">
                  · {{ t('select.listSource') }}
                </span>
              </template>
              <template v-else>
                <span class="text-[11px] text-slate-500 dark:text-zinc-400">
                  {{ t('select.notSignedIn') }}
                </span>
              </template>
            </template>
          </div>

          <!--
            原本這裡有一行常駐的「依系統政策：公開與組織內部儲存庫皆可 Clone…」提示。
            那是對「清單中某一個庫」才成立的事，掛在整頁會一直占一行且看完就忘；
            改成按下 Clone 時依該庫可見性跳確認（見 requestSelectRepo）。
          -->

          <!--
            篩選只作用於下面這份遠端清單，所以貼著清單放最直覺。
            原本塞在卡片標題右側：輸入框沒有寬度類別（吃 <input> 預設約 170px）、
            該列又是 justify-between，360dp 時「標題 122px + 間距 + 群組 212px」約 346px
            硬是多出容器（約 288px），換行後變成貼邊的窄條，看起來像被遮住。
            <sm 吃滿寬（手機原生搜尋列的形狀）；sm: 起右對齊 256px。
          -->
          <div v-if="showRepoFilter" class="flex items-center gap-2">
            <span
              v-if="searchText.trim()"
              class="text-[11px] text-slate-400 dark:text-zinc-500 tabular-nums shrink-0"
            >
              {{ repoCountLabel }}
            </span>
            <div class="relative w-full sm:ms-auto sm:w-64">
              <Search class="w-3.5 h-3.5 text-slate-400 absolute start-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
              <input
                v-model="searchText"
                type="text"
                :placeholder="t('select.filterPlaceholderShort')"
                :aria-label="t('select.filterShort')"
                class="w-full ps-8 pe-3 py-1.5 text-xs rounded-lg border border-slate-300 dark:border-zinc-700 bg-slate-50 dark:bg-zinc-950 outline-none focus:border-emerald-500"
              />
            </div>
          </div>

          <div
            v-if="loadingRemote"
            class="flex items-center gap-2 py-2 text-[11px] text-slate-400 dark:text-zinc-500"
          >
            <div class="h-0.5 w-16 rounded-full bg-slate-200 dark:bg-zinc-800 overflow-hidden">
              <div class="h-full w-1/3 rounded-full bg-emerald-500/70 animate-pulse" />
            </div>
            <span>{{ t('select.loadingRemoteShort') }}</span>
          </div>

          <div
            v-if="loadingRemote && filteredRepos.length === 0 && !remoteError"
            class="py-8 text-center text-xs text-slate-400"
          >
            {{ t('select.loadingRemoteList') }}
          </div>

          <div
            v-else-if="!loadingRemote && filteredRepos.length === 0"
            class="py-12 text-center text-xs text-slate-400"
          >
            <template v-if="remoteError">
              {{ t('select.remoteListUnavailable', { copy: copyTerm }) }}
            </template>
            <template v-else>
              <div class="flex flex-col items-center gap-2">
                <p>{{ t('select.noWritableRepos') }}</p>
                <button
                  type="button"
                  class="btn btn-primary btn-sm"
                  :disabled="!session.gitAvailable || creatingRepo || Boolean(remoteError)"
                  @click="openCreateRepo()"
                >
                  <Plus class="w-3 h-3" />
                  <span>{{ t('select.newNotebook') }}</span>
                </button>
              </div>
            </template>
          </div>

          <div v-else class="divide-y divide-slate-100 dark:divide-zinc-800 max-h-[520px] overflow-y-auto pe-1">
            <!--
              手機上一律「內容在上、按鈕在下」堆疊：並排時按鈕（`shrink-0`）會把左側壓到只剩
              2/3 寬，長一點的 `owner/repo` 就被截成「…」，而徽章早已換行、右邊明明還空著
              （實測 360dp：可用 282px，`houzin/room-booking-service` 只需 191px 卻被壓到 173px）。
            -->
            <div
              v-for="repo in filteredRepos"
              :key="repo.id"
              class="py-3 flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between sm:gap-4"
            >
              <div class="min-w-0 space-y-1">
                <div class="flex items-center gap-2 flex-wrap">
                  <span class="text-sm font-medium break-words sm:truncate" :title="repo.fullName">{{ repo.fullName }}</span>
                  <span
                    v-if="repoVisibility(repo) === 'private'"
                    class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[10px] bg-emerald-500/12 text-emerald-700 dark:text-emerald-300"
                  >
                    <Lock class="w-2.5 h-2.5" />
                    Private
                  </span>
                  <span
                    v-else-if="repoVisibility(repo) === 'internal'"
                    class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[10px] bg-amber-500/12 text-amber-700 dark:text-amber-300"
                  >
                    <Globe class="w-2.5 h-2.5" />
                    {{ t('select.internalBadge') }}
                  </span>
                  <span
                    v-else
                    class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[10px] bg-amber-500/12 text-amber-700 dark:text-amber-300"
                  >
                    <Globe class="w-2.5 h-2.5" />
                    {{ t('select.publicBadge') }}
                  </span>
                  <span
                    v-if="repo.isActive || activeRepoName === repo.fullName"
                    class="px-1.5 py-0.5 rounded text-[10px] bg-sky-500/15 text-sky-700 dark:text-sky-300"
                  >
                    {{ t('ws.currentlyUsing') }}
                  </span>
                  <span
                    v-else-if="repo.clonedLocally"
                    class="px-1.5 py-0.5 rounded text-[10px] bg-emerald-500/12 text-emerald-700 dark:text-emerald-300"
                  >
                    {{ t('select.clonedBadge') }}
                  </span>
                  <span
                    v-if="(repo.dirtyCount ?? 0) > 0"
                    class="px-1.5 py-0.5 rounded text-[10px] bg-amber-500/15 text-amber-700 dark:text-amber-300 font-medium"
                  >
                    {{ t('select.dirtyCount', { count: repo.dirtyCount ?? 0 }) }}
                  </span>
                  <span
                    v-if="(repo.ahead ?? 0) > 0"
                    class="px-1.5 py-0.5 rounded text-[10px] bg-amber-500/15 text-amber-700 dark:text-amber-300 font-medium"
                  >
                    {{ t('select.aheadShort', { count: repo.ahead ?? 0 }) }}
                  </span>
                </div>
                <div class="text-[11px] text-slate-500 dark:text-zinc-400 flex items-center gap-3">
                  <span>{{ t('select.branchLabel', { branch: repo.defaultBranch }) }}</span>
                  <span>{{ t('select.sizeLabel', { size: formatSize(repo.sizeKb) }) }}</span>
                  <span v-if="repo.description" class="truncate max-w-xs">{{ repo.description }}</span>
                </div>
                <div
                  v-if="isRepoBlocked(repo)"
                  class="text-[11px] text-rose-600 dark:text-rose-400 flex items-start gap-1"
                >
                  <AlertTriangle class="w-3 h-3 shrink-0 mt-0.5" />
                  <span>{{ repo.blockedReason }}</span>
                </div>
                <div
                  v-else-if="repo.visibilityWarning"
                  class="text-[11px] text-amber-700 dark:text-amber-300 flex items-start gap-1"
                >
                  <AlertTriangle class="w-3 h-3 shrink-0 mt-0.5" />
                  <span>{{ repo.visibilityWarning }}</span>
                </div>
              </div>

              <button
                type="button"
                :disabled="
                  !session.gitAvailable ||
                  creatingRepo ||
                  isRepoBlocked(repo) ||
                  (Boolean(remoteError) && !repo.clonedLocally && !(repo.isActive || activeRepoName === repo.fullName)) ||
                  (cloneBusy && !(repo.isActive || activeRepoName === repo.fullName))
                "
                :title="
                  isRepoBlocked(repo)
                    ? repo.blockedReason
                    : remoteError && !repo.clonedLocally && !(repo.isActive || activeRepoName === repo.fullName)
                      ? t('select.needNetworkFirstClone')
                      : cloneBusy && !(repo.isActive || activeRepoName === repo.fullName)
                        ? busyReason
                        : ''
                "
                :class="[selectActionClass(repoActionState(repo)), 'shrink-0 self-end sm:self-auto']"
                @click="requestSelectRepo(repo)"
              >
                {{ repoButtonLabel(repo) }}
              </button>
            </div>
          </div>
        </section>

        <!-- 建立新私人筆記庫：入口在上方帳號列的「建立新筆記庫」，這裡只留對話框 -->
        <NModal
          :show="showCreateRepo"
          preset="card"
          :title="publishLocalOnCreate ? t('select.linkRemoteTitle') : t('select.createTitle')"
          style="width: min(460px, 92vw)"
          :mask-closable="!creatingRepo"
          :closable="!creatingRepo"
          @update:show="onCreateRepoShow"
        >
          <form class="space-y-3" @submit.prevent="handleCreateRepo">
            <p v-if="publishLocalOnCreate" class="text-xs text-amber-700 dark:text-amber-300 leading-relaxed">
              {{ t('select.linkRemoteHint') }}
            </p>
            <p v-else class="text-xs text-slate-500 dark:text-zinc-400 leading-relaxed">
              {{ t('select.createIntroPrefix') }} <strong>{{ t('select.createIntroPrivate') }}</strong>
              {{ t('select.createIntroSuffix') }}
            </p>

            <!-- 失敗訊息留在對話框內：頁面上的橫幅會被遮罩蓋住，等於看不到錯誤 -->
            <div
              v-if="createError"
              role="alert"
              data-testid="create-repo-error"
              class="flex items-start gap-2 p-2.5 rounded-lg bg-rose-500/10 border border-rose-500/25 text-[11px] leading-relaxed text-rose-700 dark:text-rose-300"
            >
              <AlertTriangle class="w-3.5 h-3.5 shrink-0 mt-0.5" />
              <div class="min-w-0 space-y-1">
                <p class="break-words">{{ createError }}</p>
                <!-- 平台原文照登（Gitea／GitLab／GitHub 的 message），不改寫也不翻譯 -->
                <p
                  v-if="createErrorDetail"
                  data-testid="create-repo-error-detail"
                  class="break-words font-mono text-[11px] leading-relaxed opacity-80"
                >
                  {{ createErrorDetail }}
                </p>
                <button
                  v-if="session.reauthRequired && session.provider"
                  type="button"
                  class="font-medium underline underline-offset-2"
                  @click="reauth"
                >
                  {{ t('select.reauthorize') }}
                </button>
              </div>
            </div>

            <div class="space-y-1">
              <label class="text-xs font-medium text-slate-600 dark:text-zinc-400">{{ t('select.repoName') }}</label>
              <input
                ref="createNameInput"
                v-model="newRepoName"
                type="text"
                required
                autocapitalize="off"
                autocomplete="off"
                spellcheck="false"
                :placeholder="t('select.repoNamePlaceholder')"
                class="w-full px-3 py-2 text-sm rounded-lg border bg-slate-50 dark:bg-zinc-950 outline-none focus:border-emerald-500"
                :class="
                  createNameError
                    ? 'border-rose-400 dark:border-rose-700'
                    : 'border-slate-300 dark:border-zinc-700'
                "
              />
              <p v-if="createNameError" class="text-[11px] text-rose-600 dark:text-rose-400">
                {{ createNameError }}
              </p>
              <p v-else class="text-[11px] text-slate-400 dark:text-zinc-500">
                {{ t('select.repoNameHintPrefix') }}<code>-</code>、<code>_</code>、<code>.</code>{{ t('select.repoNameHintSuffix') }}
              </p>
            </div>

            <div class="space-y-1">
              <label class="text-xs font-medium text-slate-600 dark:text-zinc-400">{{ t('select.description') }}</label>
              <input
                v-model="newRepoDesc"
                type="text"
                :placeholder="t('select.descriptionPlaceholder')"
                class="w-full px-3 py-2 text-sm rounded-lg border border-slate-300 dark:border-zinc-700 bg-slate-50 dark:bg-zinc-950 outline-none focus:border-emerald-500"
              />
            </div>

            <p v-if="remoteError" class="text-[11px] text-amber-700 dark:text-amber-300">
              {{ t('select.createOfflineHint') }}
            </p>

            <div class="flex items-center justify-end gap-2 pt-1">
              <button
                type="button"
                class="btn btn-secondary"
                :disabled="creatingRepo"
                @click="closeCreateRepo"
              >
                {{ t('common.cancel') }}
              </button>
              <button
                type="submit"
                :disabled="
                  !session.gitAvailable ||
                  !newRepoName.trim() ||
                  Boolean(createNameError) ||
                  creatingRepo ||
                  cloneBusy ||
                  Boolean(remoteError)
                "
                :title="remoteError ? t('select.needNetwork') : cloneBusy ? busyReason : ''"
                class="btn btn-primary"
              >
                <Loader2 v-if="creatingRepo" class="w-4 h-4 animate-spin" />
                <Plus v-else class="w-4 h-4" />
                <span>{{
                  creatingRepo
                    ? publishLocalOnCreate
                      ? t('select.linkRemoteWorking')
                      : t('select.creating')
                    : publishLocalOnCreate
                      ? t('select.linkRemoteSubmit')
                      : t('select.createSubmit')
                }}</span>
              </button>
            </div>
          </form>
        </NModal>

        <!-- 首次 Clone：選擇要 clone 的遠端分支（選定後固定，不可切換） -->
        <NModal
          :show="branchPickerOpen"
          preset="card"
          :title="t('select.branchPickTitle')"
          style="width: min(440px, 92vw)"
          @update:show="onBranchPickerShow"
        >
          <div class="space-y-3">
            <p class="text-xs text-slate-500 dark:text-zinc-400 leading-relaxed break-words">
              {{ t('select.branchPickBody', { repo: branchPickerRepo }) }}
            </p>

            <div
              v-if="branchLoading"
              class="flex items-center justify-center gap-2 py-6 text-xs text-slate-500 dark:text-zinc-400"
            >
              <Loader2 class="w-4 h-4 animate-spin" />
              <span>{{ t('select.branchLoading') }}</span>
            </div>

            <div
              v-else-if="branchError"
              role="alert"
              class="flex items-start gap-2 p-2.5 rounded-lg bg-rose-500/10 border border-rose-500/25 text-[11px] leading-relaxed text-rose-700 dark:text-rose-300"
            >
              <AlertTriangle class="w-3.5 h-3.5 shrink-0 mt-0.5" />
              <div class="min-w-0 space-y-1.5">
                <p class="break-words">{{ branchError }}</p>
                <button
                  type="button"
                  class="font-medium underline underline-offset-2"
                  @click="loadBranchOptions"
                >
                  {{ t('select.branchRetry') }}
                </button>
              </div>
            </div>

            <div
              v-else-if="!branchItems.length"
              class="py-4 text-center text-xs text-slate-500 dark:text-zinc-400"
            >
              {{ t('select.branchEmpty') }}
            </div>

            <div
              v-else
              class="max-h-64 overflow-y-auto rounded-lg border border-slate-200 dark:border-zinc-800 divide-y divide-slate-200 dark:divide-zinc-800"
            >
              <button
                v-for="item in branchItems"
                :key="item.name"
                type="button"
                class="w-full flex items-center gap-2 px-3 py-2 text-left text-sm transition-colors"
                :class="
                  branchSelected === item.name
                    ? 'bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                    : 'hover:bg-slate-50 dark:hover:bg-zinc-900 text-slate-700 dark:text-zinc-200'
                "
                @click="branchSelected = item.name"
              >
                <GitBranch class="w-4 h-4 shrink-0" />
                <span class="min-w-0 flex-1 truncate font-mono text-[13px]">{{ item.name }}</span>
                <span
                  v-if="item.isDefault"
                  class="shrink-0 px-1.5 py-0.5 rounded text-[10px] bg-slate-500/12 text-slate-600 dark:text-zinc-300"
                >
                  {{ t('select.branchDefault') }}
                </span>
                <CheckCircle2 v-if="branchSelected === item.name" class="w-4 h-4 shrink-0" />
              </button>
            </div>

            <p class="text-[11px] text-amber-700 dark:text-amber-300 leading-relaxed">
              {{ t('select.branchFixedHint') }}
            </p>

            <div class="flex items-center justify-end gap-2 pt-1">
              <button type="button" class="btn btn-secondary" @click="closeBranchPicker">
                {{ t('common.cancel') }}
              </button>
              <button
                type="button"
                class="btn btn-primary"
                :disabled="branchLoading || !branchSelected || Boolean(branchError)"
                @click="confirmBranchPicker"
              >
                <GitBranch class="w-4 h-4" />
                <span>{{ t('select.branchConfirm') }}</span>
              </button>
            </div>
          </div>
        </NModal>
      </div>
      </template>
    </div>
  </PageShell>
</template>
