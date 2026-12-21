<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { useDialog, useMessage } from 'naive-ui'
import { ApiError, webnoteApi } from '@/api/client'
import { apiUrl } from '@/platform'
import { useSessionStore } from '@/stores/session'
import { useLogout } from '@/composables/useLogout'
import { t } from '@/i18n'
import type { GitConflictCopy, GitStatusResponse } from '@webnote/shared-types'
import {
  AlertTriangle,
  CheckCircle2,
  DownloadCloud,
  FileWarning,
  FolderGit2,
  GitBranch,
  GitCommitHorizontal,
  Globe,
  Lock,
  LogOut,
  RefreshCw,
  UploadCloud,
  X
} from 'lucide-vue-next'

const props = defineProps<{
  show: boolean
  status: GitStatusResponse | null
  loading?: boolean
}>()

const emit = defineEmits<{
  (e: 'update:show', val: boolean): void
  (e: 'refresh-status'): void
  (e: 'synced'): void
}>()

const session = useSessionStore()
const router = useRouter()
const message = useMessage()
const dialog = useDialog()

// 可見性：private 以 isPrivate 為準；非 private 時 internal（組織內部）不可顯示為「公開」
const visibilityKind = computed<'private' | 'internal' | 'public' | 'unknown'>(() => {
  if (props.status?.isPrivate || session.workspace?.isPrivate) return 'private'
  const v = session.workspace?.visibility
  if (v === 'internal' || v === 'public' || v === 'private') return v
  return 'unknown'
})
const visibilityLabel = computed(() => {
  switch (visibilityKind.value) {
    case 'internal':
      return t('git.visibility.internal')
    case 'public':
      return t('git.visibility.public')
    default:
      return t('git.visibility.default')
  }
})

/** 遠端授權已移除或目前帳號不符時，暫停同步動作（避免誤用其他帳號的 Token）。 */
const workspaceSyncBlocked = computed(() => {
  const ws = session.workspace
  if (!ws) return false
  return ws.remoteLinked === false || ws.accountActive === false
})

const busyAction = ref<'' | 'fetch' | 'pull' | 'commit' | 'push'>('')
const commitMessage = ref('')
const autostash = ref(false)
const actionError = ref('')
const lastConflicts = ref<GitConflictCopy[]>([])

watch(
  () => props.show,
  (open) => {
    if (open) {
      actionError.value = ''
      emit('refresh-status')
    }
  }
)

function statusBadgeLabel(st: string) {
  switch (st) {
    case 'modified':
      return { text: 'M', cls: 'bg-amber-500/15 text-amber-700 dark:text-amber-300' }
    case 'added':
      return { text: 'A', cls: 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300' }
    case 'deleted':
      return { text: 'D', cls: 'bg-rose-500/15 text-rose-700 dark:text-rose-300' }
    case 'renamed':
      return { text: 'R', cls: 'bg-sky-500/15 text-sky-700 dark:text-sky-300' }
    default:
      return { text: '?', cls: 'bg-slate-500/15 text-slate-600 dark:text-zinc-300' }
  }
}

function formatBytes(bytes: number) {
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

async function handleFetch() {
  busyAction.value = 'fetch'
  actionError.value = ''
  try {
    await webnoteApi.workspaceFetch()
    emit('refresh-status')
    message.success(t('git.fetch.ok'))
  } catch (err) {
    actionError.value = err instanceof Error ? err.message : t('git.fetch.failed')
  } finally {
    busyAction.value = ''
  }
}

async function handlePull() {
  busyAction.value = 'pull'
  actionError.value = ''
  lastConflicts.value = []
  try {
    const res = await webnoteApi.workspacePull(autostash.value)
    emit('refresh-status')
    emit('synced')
    if (res.conflicts && res.conflicts.length > 0) {
      lastConflicts.value = res.conflicts
      message.warning(t('git.pull.conflicts', { count: res.conflicts.length }))
    } else if (res.upToDate) {
      message.info(t('git.pull.upToDate'))
    } else {
      message.success(t('git.pull.updated', { count: res.updated?.length ?? 0 }))
    }
  } catch (err) {
    if (err instanceof ApiError && err.code === 'DIRTY_WORKTREE') {
      actionError.value = t('git.pull.dirty')
    } else {
      actionError.value = err instanceof Error ? err.message : t('git.pull.failed')
    }
  } finally {
    busyAction.value = ''
  }
}

async function executeCommit(confirmLargeFiles: boolean) {
  busyAction.value = 'commit'
  actionError.value = ''
  try {
    const res = await webnoteApi.workspaceCommit(commitMessage.value.trim(), confirmLargeFiles)
    commitMessage.value = ''
    emit('refresh-status')
    message.success(t('git.commit.ok', { sha: res.commitSha.slice(0, 7) }))
  } catch (err) {
    if (err instanceof ApiError && err.code === 'LARGE_FILE_WARNING') {
      busyAction.value = ''
      dialog.warning({
        title: t('git.commit.largeTitle'),
        content: t('git.commit.largeBody', { files: err.warnings?.join('、') ?? '' }),
        positiveText: t('git.commit.largeConfirm'),
        negativeText: t('common.cancel'),
        onPositiveClick: () => {
          void executeCommit(true)
        }
      })
      return
    }
    actionError.value = err instanceof Error ? err.message : t('git.commit.failed')
  } finally {
    busyAction.value = ''
  }
}

function handleCommit() {
  if (!commitMessage.value.trim()) {
    actionError.value = t('git.commit.needMessage')
    return
  }
  void executeCommit(false)
}

async function handlePush() {
  busyAction.value = 'push'
  actionError.value = ''
  try {
    await webnoteApi.workspacePush()
    emit('refresh-status')
    message.success(t('git.push.ok'))
  } catch (err) {
    if (err instanceof ApiError && err.code === 'PUSH_REJECTED') {
      actionError.value = t('git.push.rejected')
    } else {
      actionError.value = err instanceof Error ? err.message : t('git.push.failed')
    }
  } finally {
    busyAction.value = ''
  }
}

function goSwitchWorkspace() {
  emit('update:show', false)
  void router.push('/workspace/select')
}

// 統一的「登出」流程（與主選單相同）：確認 → 斷開 Git 授權並清 cookie → 清快取 → 導向 /login
const { confirmLogout: handleLogout } = useLogout(
  () => props.status,
  () => emit('update:show', false)
)

function handleReauth() {
  // 桌面單機版一律回到連線精靈（Token 直連或 service 授權皆在該頁）
  if (!session.authEnabled) {
    emit('update:show', false)
    void router.push('/setup')
    return
  }
  if (!session.provider?.id) return
  // 本機 PAT 直連沒有 OAuth 授權頁，改回連線精靈重新輸入 Token
  if (session.provider.id.startsWith('pat/')) {
    emit('update:show', false)
    void router.push('/setup')
    return
  }
  session.clearLocalToken()
  window.location.href = apiUrl(`/auth/oauth/${encodeURIComponent(session.provider.id)}/login`)
}
</script>

<template>
  <Teleport to="body">
    <div
      v-if="show"
      class="fixed inset-0 z-[1800] bg-black/45 flex items-center justify-center p-4"
      @mousedown.self="emit('update:show', false)"
    >
      <div class="w-full max-w-xl bg-white dark:bg-zinc-900 rounded-2xl border border-slate-200 dark:border-zinc-800 shadow-2xl overflow-hidden flex flex-col max-h-[88vh]">
        <!-- Header -->
        <div class="px-5 py-4 border-b border-slate-200 dark:border-zinc-800 flex items-center justify-between">
          <div class="flex items-center gap-2.5 min-w-0">
            <FolderGit2 class="w-5 h-5 text-emerald-600 shrink-0" />
            <div class="min-w-0">
              <div class="flex items-center gap-2 flex-wrap">
                <h3 class="text-sm font-bold text-slate-800 dark:text-zinc-100 truncate">
                  {{ status?.repoFullName || session.workspace?.repoFullName || t('git.title') }}
                </h3>
                <span class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[11px] bg-slate-100 dark:bg-zinc-800 text-slate-600 dark:text-zinc-300">
                  <GitBranch class="w-3 h-3" />
                  {{ status?.branch || session.workspace?.branch || 'main' }}
                </span>
                <span
                  v-if="visibilityKind === 'private'"
                  class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[10px] bg-emerald-500/15 text-emerald-700 dark:text-emerald-300"
                >
                  <Lock class="w-2.5 h-2.5" />
                  Private
                </span>
                <span
                  v-else
                  class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[10px] bg-amber-500/15 text-amber-700 dark:text-amber-300"
                >
                  <Globe class="w-2.5 h-2.5" />
                  {{ visibilityLabel }}
                </span>
              </div>
              <p v-if="session.workspace" class="text-[11px] text-slate-500 dark:text-zinc-400 flex flex-wrap items-center gap-x-2 gap-y-0.5">
                <span v-if="session.workspace.providerName">{{ session.workspace.providerName }}</span>
                <span v-if="session.workspace.remoteLogin">@{{ session.workspace.remoteLogin }}</span>
                <span v-if="session.workspace.remoteBaseUrl" class="text-slate-400 dark:text-zinc-500">
                  {{ session.workspace.remoteBaseUrl }}
                </span>
              </p>
              <p class="text-[11px] text-slate-400 dark:text-zinc-500">
                {{ t('git.subtitle') }}
              </p>
            </div>
          </div>

          <button
            type="button"
            class="btn btn-ghost btn-icon"
            @click="emit('update:show', false)"
          >
            <X class="w-4 h-4" />
          </button>
        </div>

        <!-- Body -->
        <div class="p-5 overflow-y-auto space-y-4">
          <div
            v-if="session.reauthRequired"
            class="p-3 rounded-xl bg-rose-500/10 border border-rose-500/25 text-rose-700 dark:text-rose-300 text-xs flex items-center justify-between gap-3"
          >
            <span>{{ t('git.reauth.text') }}</span>
            <button
              type="button"
              class="btn btn-danger btn-sm shrink-0"
              @click="handleReauth"
            >
              {{ t('git.reauth.action') }}
            </button>
          </div>

          <div
            v-if="session.workspace && session.workspace.remoteLinked === false"
            class="p-3 rounded-xl bg-rose-500/10 border border-rose-500/25 text-rose-700 dark:text-rose-300 text-xs flex items-center justify-between gap-3"
          >
            <span>{{ t('git.unlinked.text') }}</span>
            <button
              type="button"
              class="btn btn-danger btn-sm shrink-0"
              @click="handleReauth"
            >
              {{ t('git.unlinked.action') }}
            </button>
          </div>

          <div
            v-else-if="session.workspace && session.workspace.accountActive === false"
            class="p-3 rounded-xl bg-amber-500/12 border border-amber-500/30 text-amber-800 dark:text-amber-200 text-xs flex items-center justify-between gap-3"
          >
            <span>{{ t('git.otherAccount.text') }}</span>
            <button
              type="button"
              class="btn btn-warn btn-sm shrink-0"
              @click="router.push('/workspace/select')"
            >
              {{ t('git.otherAccount.action') }}
            </button>
          </div>

          <div
            v-if="status?.privateNotice"
            class="p-3 rounded-xl bg-amber-500/12 border border-amber-500/30 text-amber-800 dark:text-amber-200 text-xs flex items-start gap-2"
          >
            <AlertTriangle class="w-4 h-4 shrink-0 mt-0.5" />
            <span>{{ status.privateNotice }}</span>
          </div>

          <div
            v-if="actionError"
            class="p-3 rounded-xl bg-rose-500/10 border border-rose-500/25 text-rose-700 dark:text-rose-300 text-xs"
          >
            {{ actionError }}
          </div>

          <div
            v-if="lastConflicts.length > 0"
            class="p-3 rounded-xl bg-amber-500/12 border border-amber-500/30 text-amber-800 dark:text-amber-200 text-xs space-y-1"
          >
            <div class="font-semibold">{{ t('git.conflicts.heading') }}</div>
            <ul class="list-disc ps-4 space-y-0.5">
              <li v-for="c in lastConflicts" :key="c.conflictPath">
                <code>{{ c.originalPath }}</code> →
                <code>{{ c.conflictPath }}</code>
              </li>
            </ul>
          </div>

          <!-- Ahead / Behind / Sync Actions -->
          <div class="p-3.5 rounded-xl bg-slate-50 dark:bg-zinc-950/70 border border-slate-200 dark:border-zinc-800 space-y-3">
            <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
              <div class="flex items-center gap-2 flex-wrap">
                <span
                  v-if="status && status.ahead > 0"
                  class="px-2 py-0.5 rounded-full bg-amber-500/15 text-amber-700 dark:text-amber-300 font-medium"
                >
                  {{ t('git.ahead', { count: status.ahead }) }}
                </span>
                <span
                  v-if="status && status.behind > 0"
                  class="px-2 py-0.5 rounded-full bg-sky-500/15 text-sky-700 dark:text-sky-300 font-medium"
                >
                  {{ t('git.behind', { count: status.behind }) }}
                </span>
                <span
                  v-if="status && status.ahead === 0 && status.behind === 0 && !status.dirty"
                  class="inline-flex items-center gap-1 text-emerald-600 dark:text-emerald-400 font-medium"
                >
                  <CheckCircle2 class="w-3.5 h-3.5" />
                  {{ t('git.inSync') }}
                </span>              </div>

              <button
                type="button"
                :disabled="loading || Boolean(busyAction) || workspaceSyncBlocked"
                class="btn btn-secondary btn-sm"
                @click="handleFetch"
              >
                <RefreshCw class="w-3.5 h-3.5" :class="{ 'animate-spin': busyAction === 'fetch' || loading }" />
                <span>Fetch</span>
              </button>
            </div>

            <div class="flex flex-wrap items-center justify-between gap-3 pt-1 border-t border-slate-200/70 dark:border-zinc-800/80">
              <label class="inline-flex items-center gap-1.5 text-xs text-slate-600 dark:text-zinc-400 cursor-pointer select-none">
                <input v-model="autostash" type="checkbox" class="rounded accent-emerald-600" />
                <span>{{ t('git.autostash') }}</span>
              </label>

              <div class="flex items-center gap-2">
                <button
                  type="button"
                  :disabled="Boolean(busyAction) || workspaceSyncBlocked"
                  class="btn btn-info btn-sm"
                  @click="handlePull"
                >
                  <DownloadCloud class="w-3.5 h-3.5" />
                  <span>{{ busyAction === 'pull' ? t('git.pull.working') : 'Pull' }}</span>
                </button>

                <button
                  type="button"
                  :disabled="Boolean(busyAction) || workspaceSyncBlocked"
                  class="btn btn-primary btn-sm"
                  @click="handlePush"
                >
                  <UploadCloud class="w-3.5 h-3.5" />
                  <span>{{ busyAction === 'push' ? t('git.push.working') : 'Push' }}</span>
                </button>
              </div>
            </div>
          </div>

          <!-- Large file warnings -->
          <div
            v-if="status?.largeFiles && status.largeFiles.length > 0"
            class="p-3 rounded-xl bg-amber-500/10 border border-amber-500/25 text-amber-700 dark:text-amber-300 text-xs space-y-1"
          >
            <div class="flex items-center gap-1.5 font-semibold">
              <FileWarning class="w-4 h-4" />
              <span>{{ t('git.largeWarning') }}</span>
            </div>
            <ul class="list-disc ps-5">
              <li v-for="lf in status.largeFiles" :key="lf.path">
                {{ lf.path }} ({{ formatBytes(lf.sizeBytes) }})
              </li>
            </ul>
          </div>

          <!-- Changed Files + Commit -->
          <div class="space-y-2.5">
            <div class="flex items-center justify-between text-xs">
              <span class="font-semibold text-slate-700 dark:text-zinc-200">
                {{ t('git.changed.heading', { count: status?.changedFiles?.length ?? 0 }) }}
              </span>
            </div>

            <div
              v-if="!status || status.changedFiles.length === 0"
              class="p-4 rounded-xl border border-dashed border-slate-200 dark:border-zinc-800 text-center text-xs text-slate-400"
            >
              {{ t('git.changed.empty') }}
            </div>

            <div
              v-else
              class="max-h-44 overflow-y-auto rounded-xl border border-slate-200 dark:border-zinc-800 divide-y divide-slate-100 dark:divide-zinc-800"
            >
              <div
                v-for="cf in status.changedFiles"
                :key="cf.path"
                class="px-3 py-1.5 flex items-center gap-2 text-xs"
              >
                <span
                  class="w-5 h-5 rounded text-[10px] font-bold inline-flex items-center justify-center shrink-0"
                  :class="statusBadgeLabel(cf.status).cls"
                >
                  {{ statusBadgeLabel(cf.status).text }}
                </span>
                <span class="truncate text-slate-700 dark:text-zinc-200 font-mono text-[11px]">
                  {{ cf.path }}
                </span>
              </div>
            </div>

            <form class="flex items-center gap-2 pt-1" @submit.prevent="handleCommit">
              <input
                v-model="commitMessage"
                type="text"
                :placeholder="t('git.commit.placeholder')"
                :disabled="!status?.dirty || Boolean(busyAction)"
                class="flex-1 px-3 py-2 text-xs rounded-lg border border-slate-300 dark:border-zinc-700 bg-slate-50 dark:bg-zinc-950 outline-none focus:border-emerald-500 disabled:opacity-50"
              />
              <button
                type="submit"
                :disabled="!status?.dirty || !commitMessage.trim() || Boolean(busyAction)"
                class="btn btn-primary shrink-0"
              >
                <GitCommitHorizontal class="w-3.5 h-3.5" />
                <span>{{ busyAction === 'commit' ? t('git.commit.working') : 'Commit' }}</span>
              </button>
            </form>
          </div>
        </div>

        <!-- Footer -->
        <div class="px-5 py-3 border-t border-slate-200 dark:border-zinc-800 bg-slate-50 dark:bg-zinc-950/60 flex items-center justify-between gap-3">
          <button
            type="button"
            class="text-xs text-slate-600 dark:text-zinc-300 hover:underline cursor-pointer"
            @click="goSwitchWorkspace"
          >
            {{ t('git.switchNotebook') }}
          </button>

          <button
            type="button"
            class="btn btn-danger-ghost btn-xs"
            @click="handleLogout"
          >
            <LogOut class="w-3.5 h-3.5" />
            <span>{{ t('common.logout') }}</span>
          </button>
        </div>
      </div>
    </div>
  </Teleport>
</template>
