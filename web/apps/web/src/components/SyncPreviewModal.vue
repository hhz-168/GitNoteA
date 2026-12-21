<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useDialog, useMessage } from 'naive-ui'
import { ApiError, webnoteApi } from '@/api/client'
import { planSyncSteps, suggestCommitMessage } from '@/utils/suggestCommitMessage'
import { t } from '@/i18n'
import type { GitChangedFile, GitConflictCopy, GitStatusResponse } from '@webnote/shared-types'
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Loader2,
  RefreshCw,
  X
} from 'lucide-vue-next'

const props = defineProps<{
  show: boolean
  status: GitStatusResponse | null
}>()

const emit = defineEmits<{
  (e: 'update:show', val: boolean): void
  (e: 'refresh-status'): void
  (e: 'synced'): void
  (e: 'open-advanced'): void
}>()

const message = useMessage()
const dialog = useDialog()

const commitMessage = ref('')
/** 上次自動填入的訊息；使用者改寫後不再覆寫 */
const lastAutoMessage = ref('')
/** 已解析的檔案內標題（path → title） */
const titleByPath = ref<Record<string, string>>({})
/** 非同步標題解析序號，避免競態覆寫 */
let titleResolveSeq = 0
const filesExpanded = ref(false)
const syncing = ref(false)
const syncStepLabel = ref('')
const actionError = ref('')
const lastConflicts = ref<GitConflictCopy[]>([])

function applySuggestedMessage(
  files: GitChangedFile[] | null | undefined,
  titles?: Record<string, string> | null
) {
  const suggested = suggestCommitMessage(files, titles ?? titleByPath.value)
  if (!commitMessage.value || commitMessage.value === lastAutoMessage.value) {
    commitMessage.value = suggested
    lastAutoMessage.value = suggested
  }
}

/**
 * 對變更中的 .md 呼叫 detail API，取得檔案內標題（frontmatter / ATX；失敗則略過該檔）。
 * 刪除檔無法讀取，保留檔名 fallback。
 */
async function resolveTitlesFromNotes(files: GitChangedFile[] | null | undefined) {
  const list = files ?? []
  const seq = ++titleResolveSeq
  const mdAlive = list.filter((f) => {
    const p = f.path.replace(/\\/g, '/')
    return /\.md$/i.test(p) && f.status !== 'deleted'
  })

  const next: Record<string, string> = { ...titleByPath.value }
  await Promise.all(
    mdAlive.map(async (f) => {
      try {
        const note = await webnoteApi.getNote(f.path)
        const title = (note.title || '').trim()
        if (title) next[f.path] = title
      } catch {
        // 單檔失敗（私密鎖定、已刪、無權限等）→ 退回檔名，不讓整批失敗
      }
    })
  )

  if (seq !== titleResolveSeq) return
  titleByPath.value = next
  if (!props.show || syncing.value) return
  applySuggestedMessage(list, next)
}

watch(
  () => props.show,
  (open) => {
    if (!open) return
    actionError.value = ''
    lastConflicts.value = []
    syncStepLabel.value = ''
    filesExpanded.value = false
    lastAutoMessage.value = ''
    commitMessage.value = ''
    titleByPath.value = {}
    titleResolveSeq += 1
    // 先以檔名快速填入，再非同步以檔案內標題更新（若使用者未手動改過）
    applySuggestedMessage(props.status?.changedFiles, {})
    void resolveTitlesFromNotes(props.status?.changedFiles)
    emit('refresh-status')
  }
)

watch(
  () => props.status?.changedFiles,
  (files) => {
    if (!props.show || syncing.value) return
    applySuggestedMessage(files)
    void resolveTitlesFromNotes(files)
  }
)

const plan = computed(() =>
  planSyncSteps({
    dirty: Boolean(props.status?.dirty || (props.status?.changedFiles?.length ?? 0) > 0),
    behind: props.status?.behind ?? 0,
    ahead: props.status?.ahead ?? 0
  })
)

const planLabels = computed<string[]>(() => {
  const out = [t('sync.step.fetch')]
  if (plan.value.pull) out.push(t('sync.step.pull'))
  if (plan.value.commit) out.push(t('sync.step.commit'))
  if (plan.value.push) out.push(t('sync.step.push'))
  if (!plan.value.pull && !plan.value.commit && !plan.value.push) out.push(t('sync.step.none'))
  return out
})

const changedFiles = computed<GitChangedFile[]>(() => props.status?.changedFiles ?? [])
const needsCommit = computed(() => plan.value.commit)

function statusBadge(st: string) {
  switch (st) {
    case 'modified':
      return { text: 'M', cls: 'bg-amber-500/15 text-amber-700 dark:text-amber-300' }
    case 'added':
    case 'untracked':
      return { text: 'A', cls: 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300' }
    case 'deleted':
      return { text: 'D', cls: 'bg-rose-500/15 text-rose-700 dark:text-rose-300' }
    case 'renamed':
      return { text: 'R', cls: 'bg-sky-500/15 text-sky-700 dark:text-sky-300' }
    default:
      return { text: '?', cls: 'bg-slate-500/15 text-slate-600 dark:text-zinc-300' }
  }
}

function close() {
  if (syncing.value) return
  emit('update:show', false)
}

function openAdvanced() {
  emit('update:show', false)
  emit('open-advanced')
}

async function executeCommit(msg: string, confirmLargeFiles: boolean): Promise<boolean> {
  try {
    await webnoteApi.workspaceCommit(msg, confirmLargeFiles)
    return true
  } catch (err) {
    if (err instanceof ApiError && err.code === 'LARGE_FILE_WARNING') {
      return await new Promise<boolean>((resolve) => {
        dialog.warning({
          title: t('sync.largeTitle'),
          content: t('sync.largeBody', {
            list: err.warnings?.join(t('share.listSeparator')) ?? ''
          }),
          positiveText: t('sync.largeOk'),
          negativeText: t('common.cancel'),
          onPositiveClick: () => {
            void executeCommit(msg, true).then(resolve)
          },
          onNegativeClick: () => resolve(false),
          onClose: () => resolve(false)
        })
      })
    }
    throw err
  }
}

async function runSync() {
  if (syncing.value) return
  if (needsCommit.value && !commitMessage.value.trim()) {
    actionError.value = t('sync.needMessage')
    return
  }

  syncing.value = true
  actionError.value = ''
  lastConflicts.value = []

  try {
    // 1) Fetch
    syncStepLabel.value = t('sync.step.fetching')
    let status = await webnoteApi.workspaceFetch()
    emit('refresh-status')

    // 2) Pull（若落後）
    if (status.behind > 0) {
      syncStepLabel.value = t('sync.step.pulling')
      try {
        const pullRes = await webnoteApi.workspacePull(true)
        status = pullRes.status
        if (pullRes.conflicts?.length) {
          lastConflicts.value = pullRes.conflicts
          message.warning(t('sync.conflictsCreated', { count: pullRes.conflicts.length }))
        }
        emit('refresh-status')
        emit('synced')
      } catch (err) {
        if (err instanceof ApiError && err.code === 'DIRTY_WORKTREE') {
          throw new Error(t('sync.dirtyWorktree'))
        }
        throw err
      }
    }

    // 3) Commit（若有本機變更）
    const dirtyNow = status.dirty || (status.changedFiles?.length ?? 0) > 0
    if (dirtyNow) {
      const msg =
        commitMessage.value.trim() || suggestCommitMessage(status.changedFiles, titleByPath.value)
      syncStepLabel.value = t('sync.step.committing')
      const ok = await executeCommit(msg, false)
      if (!ok) {
        actionError.value = t('sync.commitCancelled')
        return
      }
      status = await webnoteApi.getWorkspaceStatus()
      emit('refresh-status')
    }

    // 4) Push（若有待推送）
    if (status.ahead > 0) {
      syncStepLabel.value = t('sync.step.pushing')
      try {
        status = (await webnoteApi.workspacePush()).status
        emit('refresh-status')
      } catch (err) {
        if (err instanceof ApiError && err.code === 'PUSH_REJECTED') {
          throw new Error(t('sync.pushRejected'))
        }
        throw err
      }
    }

    emit('synced')
    if (lastConflicts.value.length > 0) {
      message.success(t('sync.doneWithConflicts'))
    } else if (
      !plan.value.pull &&
      !plan.value.commit &&
      !plan.value.push &&
      status.ahead === 0 &&
      status.behind === 0 &&
      !status.dirty
    ) {
      message.info(t('sync.upToDate'))
    } else {
      message.success(t('sync.done'))
    }
    emit('update:show', false)
  } catch (err) {
    actionError.value = err instanceof Error ? err.message : t('sync.failed')
  } finally {
    syncStepLabel.value = ''
    syncing.value = false
    emit('refresh-status')
  }
}
</script>

<template>
  <Teleport to="body">
    <div
      v-if="show"
      class="fixed inset-0 z-[1800] bg-black/45 flex items-center justify-center p-4"
      @mousedown.self="close"
    >
      <div
        class="w-full max-w-lg bg-white dark:bg-zinc-900 rounded-2xl border border-slate-200 dark:border-zinc-800 shadow-2xl overflow-hidden flex flex-col max-h-[88vh]"
      >
        <div class="px-5 py-4 border-b border-slate-200 dark:border-zinc-800 flex items-center justify-between">
          <div class="min-w-0">
            <h3 class="text-sm font-bold text-slate-800 dark:text-zinc-100">{{ t('sync.title') }}</h3>
            <p class="text-[11px] text-slate-400 dark:text-zinc-500 mt-0.5 truncate">
              {{ status?.repoFullName || t('sync.vaultFallback') }} · {{ status?.branch || 'main' }}
            </p>
          </div>
          <button
            type="button"
            class="p-1.5 rounded-lg hover:bg-slate-100 dark:hover:bg-zinc-800 text-slate-500 cursor-pointer disabled:opacity-40"
            :disabled="syncing"
            @click="close"
          >
            <X class="w-4 h-4" />
          </button>
        </div>

        <div class="p-5 overflow-y-auto space-y-4">
          <div
            v-if="actionError"
            class="p-3 rounded-xl bg-rose-500/10 border border-rose-500/25 text-rose-700 dark:text-rose-300 text-xs space-y-2"
          >
            <div>{{ actionError }}</div>
            <button
              type="button"
              class="text-xs font-medium underline cursor-pointer"
              @click="openAdvanced"
            >
              {{ t('sync.openAdvanced') }}
            </button>
          </div>

          <div
            v-if="lastConflicts.length > 0"
            class="p-3 rounded-xl bg-amber-500/12 border border-amber-500/30 text-amber-800 dark:text-amber-200 text-xs space-y-1"
          >
            <div class="font-semibold flex items-center gap-1.5">
              <AlertTriangle class="w-3.5 h-3.5" />
              {{ t('sync.conflictHeading') }}
            </div>
            <ul class="list-disc ps-4">
              <li v-for="c in lastConflicts" :key="c.conflictPath">
                <code>{{ c.originalPath }}</code> → <code>{{ c.conflictPath }}</code>
              </li>
            </ul>
          </div>

          <!-- 步驟摘要 -->
          <div class="space-y-2">
            <div class="text-xs font-semibold text-slate-700 dark:text-zinc-200">{{ t('sync.stepsHeading') }}</div>
            <ol class="space-y-1.5">
              <li
                v-for="(label, i) in planLabels"
                :key="label"
                class="flex items-center gap-2 text-xs text-slate-600 dark:text-zinc-300"
              >
                <span
                  class="w-5 h-5 rounded-full bg-slate-100 dark:bg-zinc-800 inline-flex items-center justify-center text-[10px] font-bold text-slate-500"
                >
                  {{ i + 1 }}
                </span>
                <span>{{ label }}</span>
              </li>
            </ol>
            <p
              v-if="!plan.pull && !plan.commit && !plan.push"
              class="inline-flex items-center gap-1 text-xs text-emerald-600 dark:text-emerald-400"
            >
              <CheckCircle2 class="w-3.5 h-3.5" />
              {{ t('sync.looksInSync') }}
            </p>
          </div>

          <!-- 變更檔案 -->
          <div class="space-y-2">
            <button
              type="button"
              class="flex items-center gap-1 text-xs font-semibold text-slate-700 dark:text-zinc-200 cursor-pointer"
              @click="filesExpanded = !filesExpanded"
            >
              <ChevronDown v-if="filesExpanded" class="w-3.5 h-3.5" />
              <ChevronRight v-else class="rtl:rotate-180 w-3.5 h-3.5" />
              <span>{{ t('sync.filesHeading', { count: changedFiles.length }) }}</span>
            </button>

            <div
              v-if="filesExpanded"
              class="max-h-40 overflow-y-auto rounded-xl border border-slate-200 dark:border-zinc-800 divide-y divide-slate-100 dark:divide-zinc-800"
            >
              <div
                v-if="changedFiles.length === 0"
                class="px-3 py-3 text-center text-xs text-slate-400"
              >
                {{ t('sync.noChanges') }}
              </div>
              <div
                v-for="cf in changedFiles"
                :key="cf.path"
                class="px-3 py-1.5 flex items-center gap-2 text-xs"
              >
                <span
                  class="w-5 h-5 rounded text-[10px] font-bold inline-flex items-center justify-center shrink-0"
                  :class="statusBadge(cf.status).cls"
                >
                  {{ statusBadge(cf.status).text }}
                </span>
                <span class="truncate font-mono text-[11px] text-slate-700 dark:text-zinc-200">
                  {{ cf.path }}
                </span>
              </div>
            </div>
          </div>

          <!-- Commit message -->
          <div v-if="needsCommit" class="space-y-1.5">
            <label class="text-xs font-semibold text-slate-700 dark:text-zinc-200">
              {{ t('sync.commitMessage') }}
            </label>
            <input
              v-model="commitMessage"
              type="text"
              :disabled="syncing"
              class="w-full px-3 py-2 text-xs rounded-lg border border-slate-300 dark:border-zinc-700 bg-slate-50 dark:bg-zinc-950 outline-none focus:border-emerald-500 disabled:opacity-50"
              :placeholder="t('sync.commitPlaceholder')"
            />
          </div>
        </div>

        <div
          class="px-5 py-3 border-t border-slate-200 dark:border-zinc-800 bg-slate-50 dark:bg-zinc-950/60 flex items-center justify-between gap-3"
        >
          <button
            type="button"
            class="text-xs text-slate-500 hover:underline cursor-pointer disabled:opacity-40"
            :disabled="syncing"
            @click="openAdvanced"
          >
            {{ t('sync.useAdvanced') }}
          </button>
          <div class="flex items-center gap-2">
            <button
              type="button"
              class="px-3 py-1.5 rounded-lg text-xs border border-slate-300 dark:border-zinc-700 hover:bg-white dark:hover:bg-zinc-800 cursor-pointer disabled:opacity-40"
              :disabled="syncing"
              @click="close"
            >
              {{ t('common.cancel') }}
            </button>
            <button
              type="button"
              class="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg bg-emerald-600 hover:bg-emerald-500 text-white text-xs font-medium cursor-pointer disabled:opacity-50"
              :disabled="syncing || (needsCommit && !commitMessage.trim())"
              @click="runSync"
            >
              <Loader2 v-if="syncing" class="w-3.5 h-3.5 animate-spin" />
              <RefreshCw v-else class="w-3.5 h-3.5" />
              <span>{{ syncing ? syncStepLabel || t('sync.syncing') : t('sync.confirm') }}</span>
            </button>
          </div>
        </div>
      </div>
    </div>
  </Teleport>
</template>
