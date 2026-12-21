<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import type { ImportFormat, ImportNotesReport } from '@webnote/shared-types'
import { ApiError, webnoteApi } from '@/api/client'
import { isNative } from '@/platform'
import { t } from '@/i18n'
import { useSessionStore } from '@/stores/session'
import { AlertTriangle, CheckCircle2, Cloud, FileUp, HardDrive, Loader2, X } from 'lucide-vue-next'

type StorageMode = 'remote' | 'local'
type Step = 'form' | 'importing' | 'done'

/** 每段上傳大小；與後端 importChunkSize 一致，伺服器回報的值優先。 */
const DEFAULT_CHUNK_SIZE = 512 * 1024
const CHUNK_RETRIES = 3

const props = defineProps<{
  show: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()

const session = useSessionStore()
const router = useRouter()

const step = ref<Step>('form')
const format = ref<ImportFormat>('nsx')
const file = ref<File | null>(null)
const dragOver = ref(false)
const fileInputRef = ref<HTMLInputElement | null>(null)

const notebookName = ref('')
const storageMode = ref<StorageMode>('remote')
const skipTrash = ref(true)

/** 管理員設定的單檔上限；0＝不限制（桌面 App），null＝還沒取得或取得失敗。 */
const maxBytes = ref<number | null>(null)
/** 本次視窗已建立的遠端倉庫：匯入失敗後重試時沿用，不再重複建立。 */
const createdRepo = ref('')
/** 本機模式已建立並切到本次匯入的獨立本機副本，重試時不必再建。 */
const localReady = ref(false)
/** 本次匯入已建立的本機副本名稱（改名重試時需另建新副本）。 */
const localCopyName = ref('')
/** 已上傳完成、尚未被後端取走的上傳工作；改名重試時沿用，避免佔住上傳槽位。 */
const pendingUpload = ref<{ id: string; file: File } | null>(null)

const stageText = ref('')
const errorText = ref('')
const report = ref<ImportNotesReport | null>(null)
const showWarnings = ref(false)

/** 只有桌面單機版有「本機筆記庫」。 */
const canUseLocalOnly = computed(() => isNative() && !session.authEnabled)
const canCreateRemote = computed(() => (session.authEnabled ? session.gitMode : session.localConnected))

const acceptExt = computed(() => (format.value === 'nsx' ? '.nsx' : '.enex'))
const tooLarge = computed(() =>
  Boolean(file.value && maxBytes.value && file.value.size > maxBytes.value)
)
const limitLabel = computed(() => {
  if (maxBytes.value === null) return ''
  return t('settings.import.limitHint', { limit: maxBytes.value > 0 ? formatBytes(maxBytes.value) : '∞' })
})

const canSubmit = computed(() => {
  if (!file.value || tooLarge.value) return false
  if (!createdRepo.value && !notebookName.value.trim()) return false
  if (storageMode.value === 'remote' && !createdRepo.value && !canCreateRemote.value) return false
  return true
})

function discardPendingUpload() {
  const pending = pendingUpload.value
  pendingUpload.value = null
  if (pending) void webnoteApi.cancelImportUpload(pending.id).catch(() => undefined)
}

watch(
  () => props.show,
  (open) => {
    if (!open) {
      discardPendingUpload()
      return
    }
    discardPendingUpload()
    step.value = 'form'
    file.value = null
    notebookName.value = ''
    skipTrash.value = true
    stageText.value = ''
    errorText.value = ''
    report.value = null
    showWarnings.value = false
    createdRepo.value = ''
    localReady.value = false
    localCopyName.value = ''
    storageMode.value = canUseLocalOnly.value && !canCreateRemote.value ? 'local' : 'remote'
    maxBytes.value = null
    webnoteApi
      .getImportLimits()
      .then((res) => {
        maxBytes.value = res.maxBytes
      })
      .catch(() => {
        // 取不到就不顯示；後端建立上傳時仍會檢查上限。
        maxBytes.value = null
      })
  }
)

// 切換格式時不要清掉「同一格式」的檔案：handlePickedFile 會先改 format 再設 file，
// 無條件清除會把剛選好的檔案洗掉。只有目前檔案與新格式不符才清。
watch(format, (next) => {
  const expected = next === 'nsx' ? '.nsx' : '.enex'
  if (file.value && !file.value.name.toLowerCase().endsWith(expected)) {
    file.value = null
    discardPendingUpload()
    if (fileInputRef.value) fileInputRef.value.value = ''
  }
})

onBeforeUnmount(discardPendingUpload)

watch(storageMode, () => {
  // 倉庫名稱與資料夾名稱規則不同，切換時重新依檔名帶入預設值。
  if (file.value && !createdRepo.value) notebookName.value = defaultName(file.value.name)
})

function baseName(fileName: string): string {
  return fileName.replace(/\.(nsx|enex)$/i, '').trim()
}

function sanitizeRepoName(raw: string): string {
  const cleaned = baseName(raw)
    .replace(/[^a-zA-Z0-9._-]+/g, '-')
    .replace(/^[-.]+|[-.]+$/g, '')
  return cleaned || (format.value === 'nsx' ? 'synology-notes' : 'evernote-notes')
}

function sanitizeFolderName(raw: string): string {
  // 後端把副本名稱直接當成 locals/ 下的資料夾名稱，因此需避開 Windows 不合法字元與開頭／結尾的點。
  const cleaned = raw
    .replace(/[\\/:*?"<>|]/g, '_')
    .replace(/^[.\s]+/, '')
    .replace(/[.\s]+$/, '')
    .trim()
  return cleaned || t('settings.import.defaultFolder')
}

function defaultName(fileName: string): string {
  return storageMode.value === 'remote' ? sanitizeRepoName(fileName) : sanitizeFolderName(baseName(fileName))
}

function handlePickedFile(picked: File | null | undefined) {
  if (!picked) return
  const lower = picked.name.toLowerCase()
  if (lower.endsWith('.nsx')) {
    format.value = 'nsx'
  } else if (lower.endsWith('.enex')) {
    format.value = 'enex'
  } else {
    errorText.value = t('settings.import.fileInvalid')
    return
  }
  if (pendingUpload.value && pendingUpload.value.file !== picked) discardPendingUpload()
  file.value = picked
  errorText.value = ''
  if (!notebookName.value.trim()) notebookName.value = defaultName(picked.name)
}

function onFileChange(e: Event) {
  handlePickedFile((e.target as HTMLInputElement).files?.[0])
}

function onDrop(e: DragEvent) {
  dragOver.value = false
  handlePickedFile(e.dataTransfer?.files?.[0])
}

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let v = bytes
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i += 1
  }
  return `${v >= 10 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`
}

const sleep = (ms: number) => new Promise((r) => window.setTimeout(r, ms))

async function waitForCloneJob(jobId: string): Promise<void> {
  for (let i = 0; i < 240; i += 1) {
    const job = await webnoteApi.getCloneJob(jobId)
    if (job.status === 'done') return
    if (job.status === 'failed') throw new Error(job.error || t('settings.import.cloneFailed'))
    await sleep(500)
  }
  throw new Error(t('settings.import.cloneTimeout'))
}

/** 讓目前作用中的筆記庫變成「本次匯入要寫入的新筆記庫」。 */
async function prepareTarget(): Promise<string> {
  if (storageMode.value === 'local') {
    // 每次「暫不連結、只留本機」都建立一條獨立的本機副本，直接寫進它的根目錄；
    // 不再全部倒進同一個本機筆記庫，日後每一份也能各自刪除或發佈到 Git。
    const copyName = sanitizeFolderName(notebookName.value)
    if (!localReady.value || localCopyName.value !== copyName) {
      stageText.value = t('settings.import.stagePrepareLocal', { name: copyName })
      await webnoteApi.createLocalWorkspace(copyName)
      // 先記下本次建立的副本，後續（含 initSession）失敗時才能把它收乾淨。
      localCopyName.value = copyName
      localReady.value = true
      await session.initSession()
    }
    return ''
  }

  if (!createdRepo.value) {
    const repoName = sanitizeRepoName(notebookName.value)
    stageText.value = t('settings.import.stageCreateRepo', { name: repoName })
    const created = await webnoteApi.createWorkspaceRepo({
      name: repoName,
      description: format.value === 'nsx' ? 'Imported from Synology Note Station' : 'Imported from Evernote'
    })
    createdRepo.value = created.fullName
  }
  if (session.workspace?.repoFullName !== createdRepo.value) {
    stageText.value = t('settings.import.stageSwitch', { name: createdRepo.value })
    const sel = await webnoteApi.selectWorkspaceRepo(createdRepo.value)
    if (sel.mode === 'accepted') await waitForCloneJob(sel.jobId)
    await session.initSession()
  }
  return ''
}

/** 以固定大小分段上傳：瀏覽器一次只讀一段，伺服器每段也只收這麼多。
 *  已完整上傳的檔案會保留 uploadId：改名重試時直接沿用，不重傳也不佔用新的上傳槽位。 */
async function ensureUpload(source: File): Promise<string> {
  if (pendingUpload.value && pendingUpload.value.file === source) {
    return pendingUpload.value.id
  }
  discardPendingUpload()
  const upload = await webnoteApi.createImportUpload(source.name, source.size)
  pendingUpload.value = { id: upload.uploadId, file: source }
  const chunkSize = upload.chunkSize > 0 ? upload.chunkSize : DEFAULT_CHUNK_SIZE
  const total = formatBytes(source.size)
  let offset = 0
  try {
    while (offset < source.size) {
      const end = Math.min(offset + chunkSize, source.size)
      let attempt = 0
      for (;;) {
        try {
          const res = await webnoteApi.uploadImportChunk(upload.uploadId, offset, source.slice(offset, end))
          offset = res.received
          break
        } catch (err) {
          // 伺服器以實際收到量為準：位置不一致時從它回報的位置續傳。
          if (err instanceof ApiError && err.code === 'IMPORT_OFFSET_MISMATCH') {
            const received = Number(err.data?.received)
            if (Number.isFinite(received)) {
              offset = received
              break
            }
          }
          attempt += 1
          // 4xx 是請求本身有問題，重送也不會好；網路中斷與 5xx 才值得重試。
          if (attempt >= CHUNK_RETRIES || (err instanceof ApiError && err.status < 500)) throw err
          await sleep(500 * attempt)
        }
      }
      stageText.value = t('settings.import.stageUpload', {
        percent: Math.floor((offset / source.size) * 100),
        done: formatBytes(offset),
        total
      })
    }
  } catch (err) {
    discardPendingUpload()
    throw err
  }
  return upload.uploadId
}

async function startImport() {
  if (!canSubmit.value || !file.value) return
  errorText.value = ''
  step.value = 'importing'
  const source = file.value
  let phase: 'prepare' | 'convert' = 'prepare'
  try {
    // 先上傳再切換筆記庫：上傳失敗時使用者不會被留在剛建立好的空倉庫裡。
    stageText.value = t('settings.import.stageUpload', {
      percent: 0,
      done: formatBytes(0),
      total: formatBytes(source.size)
    })
    const uploadId = await ensureUpload(source)
    const targetFolder = await prepareTarget()
    phase = 'convert'
    stageText.value = t('settings.import.stageConvert')
    report.value = await webnoteApi.importNotes({
      uploadId,
      targetFolder: targetFolder || undefined,
      skipTrash: format.value === 'nsx' ? skipTrash.value : undefined
    })
    // 後端已取走暫存上傳，不需要再取消。
    pendingUpload.value = null
    step.value = 'done'
  } catch (err) {
    const apiErr = err instanceof ApiError ? err : null
    const code = apiErr?.code
    // 目標名稱衝突／不合法時後端尚未取走暫存上傳，保留給改名後重試；
    // 其餘轉換階段錯誤代表上傳已被消耗或不可再用，清掉避免佔住上傳槽位。
    if (phase === 'convert' && code !== 'IMPORT_TARGET_EXISTS' && code !== 'IMPORT_BAD_TARGET') {
      discardPendingUpload()
    }
    if (storageMode.value === 'local') await cleanupEmptyLocalCopy()
    if (code === 'IMPORT_TARGET_EXISTS' || code === 'LOCAL_COPY_EXISTS') {
      errorText.value = t('settings.import.targetExists')
    } else if (code === 'IMPORT_TOO_LARGE') {
      const limit = Number(apiErr?.data?.maxBytes)
      if (Number.isFinite(limit) && limit > 0) maxBytes.value = limit
      errorText.value = t('settings.import.fileTooLarge', { limit: formatBytes(maxBytes.value ?? 0) })
    } else {
      errorText.value = err instanceof Error && err.message ? err.message : t('settings.import.failed')
    }
    step.value = 'form'
  }
}

/** 匯入失敗且本次建立的本機副本仍是空的 → 收掉空殼副本，避免關掉視窗後留下多餘副本。 */
async function cleanupEmptyLocalCopy() {
  if (!localReady.value || !localCopyName.value) return
  const name = localCopyName.value
  try {
    const res = await webnoteApi.listNotebooks()
    if (res.totalNotes !== 0) return
    await webnoteApi.workspaceRemoveLocal(name, true)
    await session.initSession().catch(() => undefined)
    localReady.value = false
    localCopyName.value = ''
  } catch {
    // 清理是盡力而為；失敗時保留現有狀態，使用者仍可手動刪除。
  }
}

function goSetupGit() {
  emit('close')
  void router.push('/setup')
}

function goToNewNotebook() {
  emit('close')
  void router.replace('/')
}

function handleClose() {
  if (step.value === 'importing') return
  discardPendingUpload()
  emit('close')
}

function choiceClass(active: boolean): string {
  return active
    ? 'border-emerald-500 bg-emerald-50/70 dark:bg-emerald-950/30 text-emerald-900 dark:text-emerald-100'
    : 'border-slate-200 dark:border-zinc-800 hover:bg-slate-50 dark:hover:bg-zinc-800/50'
}
</script>

<template>
  <Teleport to="body">
    <div
      v-if="show"
      class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4"
    >
      <div
        class="w-full max-w-lg rounded-2xl border border-slate-200 dark:border-zinc-800 bg-white dark:bg-zinc-900 shadow-2xl overflow-hidden"
        data-testid="import-notes-modal"
      >
        <div class="flex items-center justify-between px-5 py-4 border-b border-slate-200 dark:border-zinc-800">
          <div class="flex items-center gap-2 min-w-0">
            <FileUp class="w-4 h-4 shrink-0 text-emerald-600" />
            <h2 class="text-sm font-semibold truncate">{{ t('settings.import.title') }}</h2>
          </div>
          <button
            v-if="step !== 'importing'"
            type="button"
            class="btn btn-ghost btn-icon"
            :aria-label="t('common.close')"
            @click="handleClose"
          >
            <X class="w-4 h-4" />
          </button>
        </div>

        <!-- 步驟 1：選檔與新筆記庫設定 -->
        <div v-if="step === 'form'" class="p-5 space-y-4 max-h-[78vh] overflow-y-auto">
          <p class="text-xs text-slate-500 dark:text-zinc-400 leading-relaxed">{{ t('settings.import.intro') }}</p>

          <div class="space-y-1.5">
            <label class="block text-xs font-medium text-slate-700 dark:text-zinc-200">
              {{ t('settings.import.formatLabel') }}
            </label>
            <div class="grid grid-cols-2 gap-2">
              <button
                type="button"
                class="px-3 py-2.5 rounded-xl border text-start transition-colors"
                :class="choiceClass(format === 'nsx')"
                @click="format = 'nsx'"
              >
                <div class="text-xs font-semibold">Synology Note</div>
                <div class="text-[11px] opacity-70">{{ t('settings.import.formatNsx') }}</div>
              </button>
              <button
                type="button"
                class="px-3 py-2.5 rounded-xl border text-start transition-colors"
                :class="choiceClass(format === 'enex')"
                @click="format = 'enex'"
              >
                <div class="text-xs font-semibold">Evernote</div>
                <div class="text-[11px] opacity-70">{{ t('settings.import.formatEnex') }}</div>
              </button>
            </div>
          </div>

          <div class="space-y-1.5">
            <div class="flex items-center justify-between gap-2">
              <label class="block text-xs font-medium text-slate-700 dark:text-zinc-200">
                {{ t('settings.import.fileLabel', { ext: acceptExt }) }}
              </label>
              <span
                v-if="limitLabel"
                class="inline-flex items-center rounded-full px-2 py-0.5 text-[11px] font-medium"
                :class="
                  tooLarge
                    ? 'bg-rose-100 text-rose-700 dark:bg-rose-950/60 dark:text-rose-300'
                    : 'bg-slate-100 text-slate-600 dark:bg-zinc-800 dark:text-zinc-300'
                "
                data-testid="import-limit-badge"
              >
                {{ limitLabel }}
              </span>
            </div>
            <div
              class="rounded-xl border-2 border-dashed px-4 py-5 text-center cursor-pointer transition-colors"
              :class="
                tooLarge
                  ? 'border-rose-400 bg-rose-50/60 dark:bg-rose-950/20'
                  : dragOver
                    ? 'border-emerald-500 bg-emerald-50/60 dark:bg-emerald-950/20'
                    : 'border-slate-200 dark:border-zinc-700 hover:border-emerald-400'
              "
              @click="fileInputRef?.click()"
              @dragover.prevent="dragOver = true"
              @dragleave.prevent="dragOver = false"
              @drop.prevent="onDrop"
            >
              <input ref="fileInputRef" type="file" :accept="acceptExt" class="hidden" @change="onFileChange" />
              <template v-if="file">
                <div class="text-xs font-medium text-slate-800 dark:text-zinc-100 truncate">{{ file.name }}</div>
                <div class="text-[11px] text-slate-400 dark:text-zinc-500 mt-1">
                  {{ t('settings.import.fileChange', { size: formatBytes(file.size) }) }}
                </div>
              </template>
              <template v-else>
                <FileUp class="w-5 h-5 mx-auto text-slate-400 dark:text-zinc-500 mb-1.5" />
                <div class="text-xs text-slate-600 dark:text-zinc-300">
                  {{ t('settings.import.fileDrop', { ext: acceptExt }) }}
                </div>
                <div v-if="limitLabel" class="text-[11px] text-slate-400 dark:text-zinc-500 mt-1">
                  {{ limitLabel }}
                </div>
              </template>
            </div>
            <p v-if="tooLarge" class="text-[11px] text-rose-600 dark:text-rose-400">
              {{ t('settings.import.fileTooLarge', { limit: formatBytes(maxBytes ?? 0) }) }}
            </p>
          </div>

          <div class="space-y-2">
            <label class="block text-xs font-medium text-slate-700 dark:text-zinc-200">
              {{ t('settings.import.storageLabel') }}
            </label>
            <div class="grid gap-2" :class="canUseLocalOnly ? 'grid-cols-2' : 'grid-cols-1'">
              <button
                type="button"
                class="px-3 py-2.5 rounded-xl border text-start transition-colors flex items-start gap-2"
                :class="choiceClass(storageMode === 'remote')"
                :disabled="Boolean(createdRepo)"
                @click="storageMode = 'remote'"
              >
                <Cloud class="w-4 h-4 shrink-0 mt-0.5 text-emerald-600" />
                <div class="min-w-0">
                  <div class="text-xs font-semibold">{{ t('settings.import.storageRemote') }}</div>
                  <div class="text-[11px] opacity-70 mt-0.5">{{ t('settings.import.storageRemoteDesc') }}</div>
                </div>
              </button>
              <button
                v-if="canUseLocalOnly"
                type="button"
                class="px-3 py-2.5 rounded-xl border text-start transition-colors flex items-start gap-2"
                :class="choiceClass(storageMode === 'local')"
                :disabled="Boolean(createdRepo)"
                @click="storageMode = 'local'"
              >
                <HardDrive class="w-4 h-4 shrink-0 mt-0.5 text-emerald-600" />
                <div class="min-w-0">
                  <div class="text-xs font-semibold">{{ t('settings.import.storageLocal') }}</div>
                  <div class="text-[11px] opacity-70 mt-0.5">{{ t('settings.import.storageLocalDesc') }}</div>
                </div>
              </button>
            </div>

            <div
              v-if="storageMode === 'remote' && !createdRepo && !canCreateRemote"
              class="rounded-xl border border-amber-300/70 dark:border-amber-700/60 bg-amber-50/70 dark:bg-amber-950/30 px-3 py-2.5 text-xs text-amber-800 dark:text-amber-200 flex items-center justify-between gap-2"
            >
              <span>{{ t('settings.import.needGit') }}</span>
              <button v-if="isNative()" type="button" class="btn btn-secondary btn-sm shrink-0" @click="goSetupGit">
                {{ t('settings.import.goAuth') }}
              </button>
            </div>
          </div>

          <div class="space-y-1.5">
            <template v-if="createdRepo">
              <p class="text-[11px] text-emerald-700 dark:text-emerald-300">
                {{ t('settings.import.reuseRepo', { name: createdRepo }) }}
              </p>
            </template>
            <template v-else>
              <label class="block text-xs font-medium text-slate-700 dark:text-zinc-200">
                {{ storageMode === 'remote' ? t('settings.import.repoName') : t('settings.import.folderName') }}
              </label>
              <input
                v-model="notebookName"
                type="text"
                maxlength="100"
                class="w-full px-3 py-2 rounded-xl border border-slate-200 dark:border-zinc-700 bg-white dark:bg-zinc-950 text-xs focus:outline-none focus:border-emerald-500"
                :placeholder="storageMode === 'remote' ? 'synology-notes' : t('settings.import.defaultFolder')"
              />
              <p v-if="storageMode === 'local'" class="text-[11px] text-slate-400 dark:text-zinc-500">
                {{ t('settings.import.localNote') }}
              </p>
            </template>
          </div>

          <label
            v-if="format === 'nsx'"
            class="flex items-center gap-2 text-xs text-slate-600 dark:text-zinc-300 cursor-pointer"
          >
            <input v-model="skipTrash" type="checkbox" />
            <span>{{ t('settings.import.skipTrash') }}</span>
          </label>

          <div
            v-if="errorText"
            class="rounded-xl border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/30 px-3 py-2 text-xs text-rose-700 dark:text-rose-300"
          >
            {{ errorText }}
          </div>

          <div class="flex items-center justify-end gap-2 pt-2">
            <button type="button" class="btn btn-ghost btn-sm" @click="handleClose">{{ t('common.cancel') }}</button>
            <button type="button" class="btn btn-primary btn-sm" :disabled="!canSubmit" @click="startImport">
              {{ t('settings.import.start') }}
            </button>
          </div>
        </div>

        <!-- 步驟 2：匯入中 -->
        <div v-else-if="step === 'importing'" class="p-8 text-center space-y-3">
          <Loader2 class="w-8 h-8 mx-auto animate-spin text-emerald-600" />
          <div class="text-sm font-medium text-slate-800 dark:text-zinc-100">{{ stageText }}</div>
          <p class="text-xs text-slate-400 dark:text-zinc-500">{{ t('settings.import.busyHint') }}</p>
        </div>

        <!-- 步驟 3：結果報告 -->
        <div v-else-if="step === 'done' && report" class="p-5 space-y-4 max-h-[78vh] overflow-y-auto">
          <div class="flex items-center gap-2 text-emerald-700 dark:text-emerald-300">
            <CheckCircle2 class="w-5 h-5 shrink-0" />
            <span class="text-sm font-semibold">{{ t('settings.import.done') }}</span>
          </div>

          <div class="grid grid-cols-3 gap-2">
            <div class="rounded-xl border border-slate-200 dark:border-zinc-800 p-3 text-center">
              <div class="text-lg font-semibold">{{ report.notesConverted }}</div>
              <div class="text-[11px] text-slate-500 dark:text-zinc-400">{{ t('settings.import.statNotes') }}</div>
            </div>
            <div class="rounded-xl border border-slate-200 dark:border-zinc-800 p-3 text-center">
              <div class="text-lg font-semibold">{{ report.attachmentsCopied }}</div>
              <div class="text-[11px] text-slate-500 dark:text-zinc-400">{{ t('settings.import.statAttachments') }}</div>
            </div>
            <div class="rounded-xl border border-slate-200 dark:border-zinc-800 p-3 text-center">
              <div class="text-lg font-semibold">{{ formatBytes(report.attachmentBytes) }}</div>
              <div class="text-[11px] text-slate-500 dark:text-zinc-400">{{ t('settings.import.statBytes') }}</div>
            </div>
          </div>

          <div
            v-if="report.attachmentsMissing > 0 || report.notesEncrypted > 0 || (report.warnings?.length ?? 0) > 0"
            class="rounded-xl border border-amber-300/70 dark:border-amber-800 bg-amber-50/70 dark:bg-amber-950/30 p-3 space-y-2"
          >
            <div class="flex items-center justify-between gap-2 text-xs text-amber-800 dark:text-amber-200">
              <span class="inline-flex items-center gap-1.5 font-medium">
                <AlertTriangle class="w-4 h-4 shrink-0" />
                {{ t('settings.import.attention') }}
              </span>
              <button
                v-if="report.warnings?.length"
                type="button"
                class="text-[11px] underline"
                @click="showWarnings = !showWarnings"
              >
                {{
                  showWarnings
                    ? t('settings.import.hideDetails')
                    : t('settings.import.showDetails', { count: report.warnings.length })
                }}
              </button>
            </div>
            <ul class="text-[11px] text-amber-800/90 dark:text-amber-200/90 space-y-0.5 list-disc ps-4">
              <li v-if="report.attachmentsMissing > 0">
                {{ t('settings.import.missing', { count: report.attachmentsMissing }) }}
              </li>
              <li v-if="report.notesEncrypted > 0">
                {{ t('settings.import.encrypted', { count: report.notesEncrypted }) }}
              </li>
              <li v-if="report.unresolvedInternalLinks > 0">
                {{ t('settings.import.unresolved', { count: report.unresolvedInternalLinks }) }}
              </li>
            </ul>
            <div
              v-if="showWarnings && report.warnings?.length"
              class="max-h-36 overflow-y-auto rounded-lg bg-white/80 dark:bg-zinc-900/80 p-2 text-[11px] space-y-1 text-slate-600 dark:text-zinc-300"
            >
              <div v-for="(w, idx) in report.warnings" :key="idx">
                <span v-if="w.note" class="font-medium">[{{ w.note }}] </span>{{ w.message }}
              </div>
            </div>
          </div>

          <div class="flex items-center justify-end gap-2 pt-2">
            <button type="button" class="btn btn-primary btn-sm" @click="goToNewNotebook">
              {{ t('settings.import.goNotebook') }}
            </button>
          </div>
        </div>
      </div>
    </div>
  </Teleport>
</template>
