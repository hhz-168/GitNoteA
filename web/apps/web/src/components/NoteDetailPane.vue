<script setup lang="ts">
import { ref, watch, computed } from 'vue'
import { useDebounceFn, useEventListener } from '@vueuse/core'
import { useDialog, useMessage, NPopover, NSelect, NSpin, NTooltip } from 'naive-ui'
import { WebNoteEditor } from '@webnote/editor'
import {
  classifyAttachmentKind,
  type AttachmentInfo,
  type NotebookNode,
  type NoteDetail
} from '@webnote/shared-types'
import { webnoteApi } from '@/api/client'
import { isMobileApp, isNative, nativeInvoke } from '@/platform'
import {
  canSharePdfOnDevice,
  printNoteHtml,
  shareNotePdf,
  waitForPdfShareDone
} from '@/native-actions'
import { t } from '@/i18n'
import {
  ArrowLeft,
  CheckCircle2,
  Clock,
  Download,
  FileDiff,
  FolderInput,
  Loader2,
  Paperclip,
  Plus,
  RotateCcw,
  Save,
  Share2,
  Star,
  Trash2,
  X,
  BookOpen
} from 'lucide-vue-next'

const props = withDefaults(
  defineProps<{
    note: NoteDetail | null
    loading?: boolean
    notebooks: NotebookNode[]
    /** 全文搜尋帶入的關鍵字，編輯器內會標黃並定位 */
    searchTerms?: string[]
    /** 唯讀（分享閱讀）：不可編輯、移動、刪除、上傳、分享 */
    readonly?: boolean
    /** 自訂附件 URL（分享通道）；未提供則走擁有者 /assets */
    assetUrlBuilder?: (notePath: string, relPath: string) => string
    /** 閱讀位置記憶的作用域（工作區／分享識別），避免不同來源同路徑筆記互相覆蓋 */
    scrollScope?: string
    /** 分享入口停用（例如直連模式未啟用 git-note service）：按鈕仍顯示但不可點 */
    shareDisabled?: boolean
    /** 停用時滑鼠移入顯示的提示文字 */
    shareDisabledReason?: string
    /** 此筆記在 Git 工作區有未提交變更（可 Diff／還原） */
    gitUnsynced?: boolean
  }>(),
  {
    loading: false,
    searchTerms: () => [],
    readonly: false,
    assetUrlBuilder: undefined,
    scrollScope: '',
    shareDisabled: false,
    shareDisabledReason: '',
    gitUnsynced: false
  }
)

const emit = defineEmits<{
  (e: 'saved', updated: NoteDetail): void
  (e: 'deleted', path: string): void
  (e: 'moved', updated: NoteDetail): void
  (e: 'restore', trashId: string): void
  (e: 'open-attachment', att: AttachmentInfo): void
  (e: 'back-to-list'): void
  (e: 'share', path: string): void
  (e: 'diff', path: string): void
  (e: 'discard', path: string): void
}>()

const message = useMessage()
const dialog = useDialog()

/** 桌面版：分享改為匯出 PDF（列印另存），不與 web service 通訊。 */
const desktop = isNative()
/** 行動端（Android／iOS）：分享改為「產生 PDF 再分享」，不走桌面的「瀏覽器列印頁」。 */
const mobileApp = isMobileApp()
/** 行動端是否真的有原生 PDF 橋接（iOS 尚未實作 → 先不顯示按鈕，避免死鍵）。 */
const canPdfShare = canSharePdfOnDevice()
const editorRef = ref<InstanceType<typeof WebNoteEditor> | null>(null)

const draftTitle = ref('')
const draftTags = ref<string[]>([])
const draftStarred = ref(false)
const draftContent = ref('')
const currentEtag = ref('')
const newTagInput = ref('')
const showTagInput = ref(false)
const dirty = ref(false)
const saving = ref(false)
// 還原（discard）進行中：暫停自動存檔，避免把剛還原／刪除的內容又被寫回磁碟。
// 以 path 綁定目標筆記，避免期間 props.note 更新或切換筆記時誤解除／誤清 dirty。
const discarding = ref(false)
const discardTargetPath = ref<string | null>(null)

function isDiscardingCurrent() {
  return discarding.value && !!props.note && props.note.path === discardTargetPath.value
}

// 垃圾桶裡的筆記唯讀，只能還原或移到其他筆記本
const inTrash = computed(() => props.note?.path.startsWith('.trash/') ?? false)
const trashId = computed(() => props.note?.path.split('/')[1] ?? '')
const locked = computed(() => inTrash.value || props.readonly)

// 扁平化筆記本清單供「移動至筆記本」選單使用
const flatNotebookOptions = computed(() => {
  const opts: { label: string; value: string }[] = []
  const walk = (nodes: NotebookNode[]) => {
    for (const n of nodes) {
      opts.push({ label: n.path, value: n.path })
      if (n.children?.length) walk(n.children)
    }
  }
  walk(props.notebooks)
  return opts
})

watch(
  () => props.note,
  (n, prev) => {
    if (!n) {
      draftTitle.value = ''
      draftTags.value = []
      draftStarred.value = false
      draftContent.value = ''
      currentEtag.value = ''
      dirty.value = false
      return
    }
    const sameNote = !!prev && n.path === prev.path
    // 自己剛剛存檔完成回寫 query cache 的同版本更新：不覆寫草稿，
    // 否則後端正規化（如結尾換行）會讓 draftContent 變動 → 觸發編輯器 setContent，
    // 導致游標跳到文件末尾，且存檔期間繼續輸入的字會被蓋掉。
    if (sameNote && n.etag === currentEtag.value) {
      return
    }
    // 同一篇筆記在編輯中（有未儲存草稿或正在存檔）不被外部更新直接覆蓋草稿
    if (sameNote && (dirty.value || saving.value) && !isDiscardingCurrent()) {
      return
    }
    // 切換到新筆記，或同一篇筆記由外部 SSE／還原更新且目前沒有未儲存草稿，同步最新內容
    draftTitle.value = n.title
    draftTags.value = [...(n.tags ?? [])]
    draftStarred.value = !!n.starred
    draftContent.value = n.content
    currentEtag.value = n.etag
    dirty.value = false
  },
  { immediate: true }
)

const debouncedAutoSave = useDebounceFn(() => {
  if (dirty.value && props.note && !isDiscardingCurrent()) {
    void saveNow(true)
  }
}, 1500)

function markEdited() {
  if (locked.value || isDiscardingCurrent()) return
  dirty.value = true
  debouncedAutoSave()
}

function onEditorChange(md: string) {
  draftContent.value = md
  markEdited()
}

function addTag() {
  const clean = newTagInput.value.trim().replace(/^#/, '')
  if (clean && !draftTags.value.includes(clean)) {
    draftTags.value.push(clean)
    markEdited()
  }
  newTagInput.value = ''
  showTagInput.value = false
}

function removeTag(tag: string) {
  draftTags.value = draftTags.value.filter((t) => t !== tag)
  markEdited()
}

function toggleStar() {
  if (locked.value) return
  draftStarred.value = !draftStarred.value
  markEdited()
}

async function saveNow(silent = false) {
  if (!props.note || saving.value || locked.value || isDiscardingCurrent()) return
  // 先快取路徑：切換筆記後 props.note 可能已變，但 PUT 仍應寫回原本那篇
  const notePath = props.note.path
  const titleTrimmed = draftTitle.value.trim() || t('note.untitled')
  const contentSnapshot = draftContent.value
  const tagsSnapshot = [...draftTags.value]
  const starredSnapshot = draftStarred.value
  const etagSnapshot = currentEtag.value
  saving.value = true
  let retry = false
  try {
    const updated = await webnoteApi.updateNote(notePath, {
      title: titleTrimmed,
      tags: tagsSnapshot,
      starred: starredSnapshot,
      content: contentSnapshot,
      expectedEtag: etagSnapshot
    })
    // 若使用者已切到其他筆記，只更新快取、不要覆寫目前草稿狀態
    if (props.note?.path === notePath) {
      currentEtag.value = updated.etag
      if (
        draftContent.value === contentSnapshot &&
        draftTitle.value.trim() === titleTrimmed &&
        draftStarred.value === starredSnapshot
      ) {
        dirty.value = false
      } else {
        retry = true
      }
    }
    emit('saved', updated)
    if (!silent) {
      message.success(t('note.saved'))
    }
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('note.saveFailed'))
  } finally {
    saving.value = false
    if (retry && props.note?.path === notePath) void saveNow(true)
  }
}

/** 供工作台切換筆記時呼叫：有未存草稿則非阻塞送出，不 await */
function flushSaveIfDirty() {
  if (dirty.value && props.note && !saving.value && !locked.value) {
    void saveNow(true)
  }
}

/**
 * 等待進行中的儲存結束，若仍有未存草稿則立即保存並等待完成。
 * 用於需要先落盤再變動筆記路徑／強制重抓詳情的操作（例如重新命名筆記本資料夾）。
 */
async function flushSaveAndWait() {
  if (!props.note || locked.value) return
  let waited = 0
  while (saving.value && waited < 5000) {
    await new Promise((resolve) => window.setTimeout(resolve, 50))
    waited += 50
  }
  if (dirty.value) {
    await saveNow(true)
  }
}

/**
 * 還原前呼叫：先停止自動存檔並等進行中的儲存結束，避免還原後又被自動存檔寫回去。
 * 若還原失敗要呼叫 cancelDiscard() 恢復正常編輯與存檔。
 */
async function prepareForDiscard() {
  discardTargetPath.value = props.note?.path ?? null
  discarding.value = true
  let waited = 0
  while (saving.value && waited < 5000) {
    await new Promise((resolve) => window.setTimeout(resolve, 50))
    waited += 50
  }
}

function finishDiscard() {
  // 僅清除「還原目標筆記」的 dirty；若期間已切到其他筆記，不可誤清那篇的草稿狀態
  if (props.note?.path === discardTargetPath.value) {
    dirty.value = false
  }
  discarding.value = false
  discardTargetPath.value = null
}

function cancelDiscard() {
  const wasTarget = props.note?.path === discardTargetPath.value
  discarding.value = false
  discardTargetPath.value = null
  // discarding 期間曾被跳過的自動存檔要重新排程，免得未存草稿要等下次編輯才寫回
  if (wasTarget && dirty.value) {
    debouncedAutoSave()
  }
}

defineExpose({ flushSaveIfDirty, flushSaveAndWait, prepareForDiscard, finishDiscard, cancelDiscard })

async function handleMoveNotebook(targetNb: string) {
  if (!props.note || targetNb === props.note.notebook) return
  try {
    if (dirty.value) {
      await saveNow(true)
    }
    const moved = await webnoteApi.moveNote(props.note.path, {
      targetNotebook: targetNb
    })
    message.success(t('note.moved', { notebook: targetNb }))
    emit('moved', moved)
  } catch (err) {
    message.error(err instanceof Error ? err.message : t('note.moveFailed'))
  }
}

function confirmDelete() {
  if (!props.note) return
  const targetPath = props.note.path
  const targetTitle = props.note.title
  dialog.warning({
    title: t('note.trashTitle'),
    content: t('note.trashBody', { title: targetTitle }),
    positiveText: t('note.trashOk'),
    negativeText: t('common.cancel'),
    onPositiveClick: async () => {
      try {
        await webnoteApi.deleteNote(targetPath)
        message.success(t('note.trashed'))
        emit('deleted', targetPath)
      } catch (err) {
        message.error(err instanceof Error ? err.message : t('note.deleteFailed'))
      }
    }
  })
}

function resolveAssetUrl(relPath: string): string {
  if (!props.note) return relPath
  if (props.assetUrlBuilder) return props.assetUrlBuilder(props.note.path, relPath)
  return webnoteApi.buildAssetUrl(props.note.path, relPath)
}

async function handleImportRemoteImage(url: string) {
  if (!props.note) throw new Error(t('note.noneSelected'))
  const uploaded = await webnoteApi.importRemoteImage(props.note.path, url)
  return {
    name: uploaded.name,
    relPath: uploaded.relPath,
    kind: uploaded.kind
  }
}

async function handleUploadAsset(file: File) {
  if (!props.note) throw new Error(t('note.noneSelected'))
  const uploaded = await webnoteApi.uploadAsset(props.note.path, file)
  message.success(t('note.assetStored', { name: uploaded.name }))
  return {
    name: uploaded.name,
    relPath: uploaded.relPath,
    kind: uploaded.kind
  }
}

function handleOpenAttachmentRel(relPath: string) {
  if (!props.note) return
  const found = props.note.attachments?.find((a) => a.relPath === relPath)
  if (found) {
    emit('open-attachment', found)
    return
  }
  const name = relPath.split('/').pop() ?? relPath
  emit('open-attachment', {
    name,
    relPath,
    size: 0,
    kind: classifyAttachmentKind(name),
    modifiedAt: ''
  })
}

/** 組出獨立的列印用 HTML（標題＋標籤＋筆記內文，圖片用絕對 URL）。 */
function buildPrintableHtml(autoPrint = true): { html: string; title: string } {
  const note = props.note!
  const bodyHtml = editorRef.value?.getHtml?.() ?? ''
  const title = draftTitle.value || note.title || t('note.untitled')
  const tags = draftTags.value.length ? draftTags.value.map((t) => `#${t}`).join(' ') : ''
  const esc = (s: string) =>
    s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;')
  const html = `<!doctype html><html lang="zh-Hant"><head><meta charset="utf-8"><title>${esc(title)}</title>
<!-- 行動端是用離屏 WebView 畫 PDF：WebView 沒拿到視窗寬度時會退回 320 CSS px 的
     預設版寬，內容只會佔 A4 的四成。宣告 794 CSS px（A4 @96dpi）讓版面固定，
     WebView（useWideViewPort + overview）再縮放到實際像素。桌面瀏覽器會忽略。 -->
<meta name="viewport" content="width=794, initial-scale=1">
<style>
  * { box-sizing: border-box; }
  body { margin: 0; padding: 28px 40px; color: #1f2937; font: 14px/1.75 -apple-system, "Segoe UI", "Microsoft JhengHei", system-ui, sans-serif; -webkit-print-color-adjust: exact; print-color-adjust: exact; }
  h1.doc-title { font-size: 22px; margin: 0 0 6px; }
  .doc-tags { color: #059669; font-size: 12px; margin: 0 0 18px; }
  img { max-width: 100%; height: auto; border-radius: 6px; }
  h1, h2, h3 { line-height: 1.3; }
  pre { background: #0f172a; color: #f1f5f9; padding: 12px 14px; border-radius: 8px; overflow-x: auto; white-space: pre-wrap; word-break: break-word; }
  code { font-family: ui-monospace, Consolas, monospace; }
  p > code, li > code { background: rgba(148,163,184,.2); padding: 1px 4px; border-radius: 4px; }
  blockquote { border-inline-start: 3px solid #10b981; margin: .8em 0; padding-inline-start: 1em; color: #64748b; }
  table { border-collapse: collapse; width: 100%; }
  th, td { border: 1px solid #cbd5e1; padding: 6px 10px; text-align: start; }
  th { background: rgba(148,163,184,.12); }
  ul[data-type="taskList"] { list-style: none; padding-inline-start: .25em; }
  ul[data-type="taskList"] li { display: flex; gap: .5em; align-items: flex-start; }
  a { color: #059669; text-decoration: underline; }
  img, pre, blockquote, table { page-break-inside: avoid; }
  h1, h2, h3 { page-break-after: avoid; }
  @page { margin: 14mm; }
</style></head><body>
  <h1 class="doc-title">${esc(title)}</h1>
  ${tags ? `<p class="doc-tags">${esc(tags)}</p>` : ''}
  ${bodyHtml}
${autoPrint ? `<script>
window.addEventListener('load', function () {
  // 等圖片載完（最多 3 秒）再列印，避免 PDF 缺圖。
  var imgs = Array.prototype.slice.call(document.images);
  var pending = imgs.filter(function (img) { return !img.complete; });
  var done = false;
  function go() { if (done) return; done = true; setTimeout(function () { window.focus(); window.print(); }, 200); }
  if (pending.length === 0) { go(); return; }
  var left = pending.length;
  pending.forEach(function (img) { img.addEventListener('load', onOne); img.addEventListener('error', onOne); });
  function onOne() { if (--left <= 0) go(); }
  setTimeout(go, 3000);
});
<\/script>` : ''}
</body></html>`
  return { html, title }
}

/**
 * 「分享」（桌面版：匯出 PDF 交瀏覽器列印；行動端：產生 PDF 交系統分享面板）。
 *
 * 桌面版：寫暫存 HTML 給系統預設瀏覽器，頁面自動彈列印對話框，使用者選「另存為 PDF」。
 * 為何不在 App 內列印：Tauri/WebView2 的列印對話框會拖垮整個 App（已實測）。
 *
 * 行動端：先產生 PDF 再 `ACTION_SEND` 分享（`shareNotePdf`）。沒有可接收的 App 時
 * 退回系統列印（`printNoteHtml`），至少能「另存為 PDF」。兩端都是同一支
 * `buildPrintableHtml()`，版面一致。
 */
async function exportPdf() {
  if (!props.note) return
  if (mobileApp) {
    const { html, title } = buildPrintableHtml(false)
    const shared = await shareNotePdf(html, title)
    if (shared.ok) {
      // Android：原生立刻回空字串只代表「開始產生」；等分享面板真正打開再報成功。
      // iOS：Rust command 在分享面板呈現後才 resolve（pending === false）。
      if (shared.pending === false) {
        message.success(t('note.pdf.shared'), { duration: 6000 })
        return
      }
      const loading = message.loading(t('note.pdf.preparing'), { duration: 0 })
      const done = await waitForPdfShareDone()
      loading.destroy()
      if (done.ok) {
        message.success(t('note.pdf.shared'), { duration: 6000 })
      } else {
        message.error(
          t('note.pdf.shareFailed', {
            reason: done.reason || t('note.pdf.prepareFailed')
          }),
          { duration: 8000 }
        )
      }
      return
    }
    if (shared.fallbackPrint) {
      const printed = await printNoteHtml(html, title)
      if (printed.ok) {
        message.success(t('note.pdf.fallbackPrint', { reason: shared.reason }), { duration: 7000 })
      } else {
        message.error(t('note.pdf.shareFailedBoth', { share: shared.reason, print: printed.reason }), {
          duration: 8000
        })
      }
      return
    }
    message.error(t('note.pdf.shareFailed', { reason: shared.reason }), { duration: 8000 })
    return
  }
  const { html, title } = buildPrintableHtml()
  try {
    await nativeInvoke('open_print_page', { html, title })
    message.success(t('note.pdf.printed'), { duration: 6000 })
  } catch (err) {
    const detail =
      err instanceof Error
        ? err.message
        : typeof err === 'string'
          ? err
          : JSON.stringify(err)
    message.error(t('note.pdf.exportFailed', { detail }), { duration: 8000 })
  }
}

// 支援全域 Ctrl+S / Cmd+S 立即儲存
useEventListener(window, 'keydown', (e: KeyboardEvent) => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
    if (props.note && !locked.value) {
      e.preventDefault()
      void saveNow(false)
    }
  }
})
</script>

<template>
  <div class="note-detail bg-white dark:bg-zinc-950">
    <div v-if="loading" class="flex-1 flex items-center justify-center">
      <NSpin size="large" />
    </div>

    <div
      v-else-if="!note"
      class="flex-1 flex flex-col items-center justify-center text-slate-400 dark:text-zinc-500 p-8 text-center space-y-3"
    >
      <BookOpen class="w-12 h-12 opacity-30" />
      <p class="text-sm font-medium">
        {{ readonly ? t('note.emptyReadOnly') : t('note.emptyEditable') }}
      </p>
      <p v-if="!readonly" class="text-xs opacity-75">
        {{ t('note.emptySearchHint') }}
      </p>
    </div>

    <template v-else>
      <div v-if="inTrash" class="trash-banner">
        <span>{{ t('note.trashBanner') }}</span>
        <button type="button" class="trash-banner__btn" @click="emit('restore', trashId)">{{ t('note.restore') }}</button>
      </div>

      <!-- 筆記標頭資訊列（標題、所屬筆記本、標籤、附件管理、儲存狀態） -->
      <div class="px-3 sm:px-6 pt-3 sm:pt-4 pb-3 border-b border-slate-200 dark:border-zinc-800 space-y-2.5 shrink-0">
        <!-- 行動裝置返回按鈕 + 儲存狀態列 -->
        <div class="flex items-center justify-between gap-2 text-xs text-slate-400 dark:text-zinc-500">
          <div class="flex items-center gap-2 min-w-0">
            <button
              type="button"
              class="md:hidden shrink-0 inline-flex items-center gap-1 px-2 py-1 rounded-md bg-slate-100 dark:bg-zinc-800 text-slate-700 dark:text-zinc-200"
              :aria-label="t('note.backToList')"
              :title="t('note.backToList')"
              @click="emit('back-to-list')"
            >
              <ArrowLeft class="rtl:rotate-180 w-3.5 h-3.5" />
              <span class="hidden sm:inline">{{ t('note.backToList') }}</span>
            </button>

            <span
              v-if="readonly"
              class="min-w-0 inline-flex items-center gap-1 px-2 py-0.5 rounded-md bg-slate-100 dark:bg-zinc-800 text-slate-600 dark:text-zinc-300"
            >
              <FolderInput class="shrink-0 w-3.5 h-3.5 text-emerald-500" />
              <span class="min-w-0 truncate max-w-[88px] sm:max-w-[200px]">{{ note.notebook || t('note.rootNotebook') }}</span>
            </span>

            <!-- 筆記本選擇/搬移 -->
            <NPopover v-else trigger="click" placement="bottom-start">
              <template #trigger>
                <button
                  type="button"
                  :title="t('note.moveHint')"
                  class="min-w-0 inline-flex items-center gap-1 px-2 py-0.5 rounded-md bg-slate-100 dark:bg-zinc-800 hover:bg-slate-200 dark:hover:bg-zinc-700 text-slate-600 dark:text-zinc-300 transition-colors cursor-pointer"
                >
                  <FolderInput class="shrink-0 w-3.5 h-3.5 text-emerald-500" />
                  <span
                    class="min-w-0 truncate max-w-[88px] sm:max-w-[200px]"
                    :class="{ 'max-sm:hidden': !locked && gitUnsynced }"
                  >{{ note.notebook || t('note.rootNotebook') }}</span>
                </button>
              </template>
              <!--
                寬度用 min()：`w-60`（240px）在 278dp 的視窗上就比畫面寬，
                vueuc 只會把浮層往內推、不會縮，右邊內容直接被裁掉。
              -->
              <div class="w-[min(15rem,calc(100vw-2rem))] space-y-2">
                <p class="text-xs font-medium text-slate-500">{{ t('note.movePrompt') }}</p>
                <NSelect
                  size="small"
                  :value="note.notebook"
                  :options="flatNotebookOptions"
                  filterable
                  @update:value="handleMoveNotebook"
                />
              </div>
            </NPopover>

            <span class="hidden sm:inline-flex items-center gap-1">
              <Clock class="w-3 h-3" />
              <span>{{ t('note.updatedAt', { date: note.modified || note.created }) }}</span>
            </span>
          </div>

          <!-- 右上角：附件清單、自動儲存狀態、手動儲存與刪除 -->
          <div class="flex items-center gap-1 sm:gap-2 shrink-0">
            <!-- 附件迴紋針（Synology Note 經典功能） -->
            <NPopover v-if="note.attachments?.length" trigger="click" placement="bottom-end">
              <template #trigger>
                <button
                  type="button"
                  class="inline-flex items-center gap-1 px-2 py-1 rounded-md bg-slate-100 dark:bg-zinc-800 hover:bg-slate-200 dark:hover:bg-zinc-700 text-slate-700 dark:text-zinc-200 cursor-pointer"
                >
                  <Paperclip class="w-3.5 h-3.5 text-emerald-500" />
                  <span class="hidden sm:inline">{{ t('note.attachments', { count: note.attachments.length }) }}</span>
                  <span class="sm:hidden text-[10px] leading-none">{{ note.attachments.length }}</span>
                </button>
              </template>
              <!-- 同上：`w-72`（288px）在窄機上會溢出；高度改用 dvh，附件多時才不會長出畫面 -->
              <div class="w-[min(18rem,calc(100vw-2rem))] max-h-[min(18rem,50dvh)] overflow-y-auto overscroll-contain space-y-1">
                <p class="text-xs font-semibold text-slate-400 px-2 py-1">{{ t('note.attachmentsHint') }}</p>
                <button
                  v-for="att in note.attachments"
                  :key="att.relPath"
                  type="button"
                  class="w-full text-start px-2.5 py-1.5 max-sm:min-h-11 rounded-md hover:bg-slate-100 dark:hover:bg-zinc-800 flex items-center justify-between gap-2 text-xs cursor-pointer"
                  @click="emit('open-attachment', att)"
                >
                  <span class="truncate text-slate-700 dark:text-zinc-200">{{ att.name }}</span>
                  <span class="uppercase text-[10px] px-1.5 py-0.5 rounded bg-emerald-500/10 text-emerald-600 shrink-0">
                    {{ att.kind }}
                  </span>
                </button>
              </div>
            </NPopover>

            <!-- 儲存狀態指示 -->
            <span
              v-if="readonly"
              class="text-[11px] px-2 py-0.5 rounded-full bg-slate-100 dark:bg-zinc-800 text-slate-500 dark:text-zinc-400"
            >
              {{ t('note.readOnlyShare') }}
            </span>
            <span v-else-if="inTrash" class="text-slate-400">{{ t('note.readOnly') }}</span>
            <span v-else-if="saving" class="inline-flex items-center gap-1 text-emerald-600 dark:text-emerald-400">
              <Loader2 class="w-3.5 h-3.5 animate-spin" />
              <span>{{ t('note.saving') }}</span>
            </span>
            <span v-else-if="dirty" class="text-amber-500">{{ t('note.unsaved') }}</span>
            <span v-else class="hidden sm:inline-flex items-center gap-1 text-emerald-600/80 dark:text-emerald-400/80">
              <CheckCircle2 class="w-3.5 h-3.5" />
              <span>{{ t('note.syncedMd') }}</span>
            </span>

            <button
              v-if="!locked"
              type="button"
              :title="t('note.saveNow')"
              :disabled="!dirty || saving"
              class="inline-flex items-center gap-1 px-2.5 py-1 rounded-md bg-emerald-600 hover:bg-emerald-500 disabled:opacity-40 text-white font-medium transition-colors cursor-pointer"
              @click="saveNow(false)"
            >
              <Save class="w-3.5 h-3.5" />
              <span class="hidden sm:inline">{{ t('common.save') }}</span>
            </button>

            <!-- 桌面版：分享改為匯出 PDF（不與 web service 通訊）；行動端：產生 PDF 再分享 -->
            <button
              v-if="desktop && (!mobileApp || canPdfShare) && !locked && !note.isPrivate && !note.path.startsWith('_private/')"
              type="button"
              :title="mobileApp ? t('note.sharePdfTitleMobile') : t('note.sharePdfTitleDesktop')"
              class="inline-flex items-center gap-1 px-2.5 py-1 rounded-md border border-emerald-500/40 bg-emerald-500/10 hover:bg-emerald-500/20 text-emerald-700 dark:text-emerald-300 font-medium transition-colors cursor-pointer"
              @click="exportPdf"
            >
              <Share2 v-if="mobileApp" class="w-3.5 h-3.5" />
              <Download v-else class="w-3.5 h-3.5" />
              <span class="hidden sm:inline">
                {{ mobileApp ? t('note.shareActionMobile') : t('note.shareActionDesktop') }}
              </span>
            </button>

            <NTooltip
              v-else-if="!desktop && !locked && !note.isPrivate && !note.path.startsWith('_private/')"
              :disabled="!shareDisabled"
            >
              <template #trigger>
                <span class="inline-flex">
                  <button
                    type="button"
                    :disabled="shareDisabled"
                    :title="shareDisabled ? '' : t('note.shareTitle')"
                    class="inline-flex items-center gap-1 px-2.5 py-1 rounded-md border border-emerald-500/40 bg-emerald-500/10 hover:bg-emerald-500/20 text-emerald-700 dark:text-emerald-300 font-medium transition-colors"
                    :class="shareDisabled ? 'opacity-40 cursor-not-allowed' : 'cursor-pointer'"
                    :aria-disabled="shareDisabled ? 'true' : undefined"
                    @click="shareDisabled ? undefined : emit('share', note.path)"
                  >
                    <Share2 class="w-3.5 h-3.5" />
                    <span class="hidden sm:inline">{{ t('note.shareActionMobile') }}</span>
                  </button>
                </span>
              </template>
              {{ shareDisabledReason || t('note.shareDisabled') }}
            </NTooltip>

            <button
              v-if="!locked && gitUnsynced && note"
              type="button"
              :title="t('note.diff')"
              class="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-slate-200 dark:border-zinc-700 text-slate-600 dark:text-zinc-300 hover:bg-slate-100 dark:hover:bg-zinc-800 transition-colors cursor-pointer"
              @click="emit('diff', note.path)"
            >
              <FileDiff class="w-3.5 h-3.5" />
              <span class="hidden sm:inline text-xs font-medium">{{ t('note.diff') }}</span>
            </button>

            <button
              v-if="!locked && gitUnsynced && note"
              type="button"
              :title="t('note.discard')"
              class="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-200 hover:bg-amber-500/20 transition-colors cursor-pointer"
              @click="emit('discard', note.path)"
            >
              <RotateCcw class="w-3.5 h-3.5" />
              <span class="hidden sm:inline text-xs font-medium">{{ t('note.discard') }}</span>
            </button>

            <button
              v-if="!locked"
              type="button"
              :title="draftStarred ? t('list.unstar') : t('list.star')"
              class="p-1.5 rounded-md hover:bg-amber-500/10 transition-colors cursor-pointer"
              :class="draftStarred ? 'text-amber-500' : 'text-slate-400 hover:text-amber-500'"
              @click="toggleStar"
            >
              <Star class="w-4 h-4" :class="draftStarred ? 'fill-current' : ''" />
            </button>

            <button
              v-if="!locked"
              type="button"
              :title="t('note.toTrash')"
              class="p-1.5 rounded-md hover:bg-rose-500/10 text-slate-400 hover:text-rose-500 transition-colors cursor-pointer"
              @click="confirmDelete"
            >
              <Trash2 class="w-4 h-4" />
            </button>
          </div>
        </div>

        <!-- 筆記標題輸入欄 -->
        <input
          v-model="draftTitle"
          type="text"
          :readonly="locked"
          :placeholder="t('note.titlePlaceholder')"
          class="w-full text-xl font-bold bg-transparent outline-none text-slate-900 dark:text-zinc-50 placeholder:text-slate-300"
          @input="markEdited"
        />

        <!-- 標籤膠囊編輯列 -->
        <div class="flex items-center flex-wrap gap-1.5">
          <span
            v-for="tag in draftTags"
            :key="tag"
            class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-xs bg-emerald-500/12 text-emerald-700 dark:text-emerald-300"
          >
            <span>#{{ tag }}</span>
            <button
              v-if="!locked"
              type="button"
              class="hover:text-rose-500 cursor-pointer"
              @click="removeTag(tag)"
            >
              <X class="w-3 h-3" />
            </button>
          </span>

          <form v-if="showTagInput && !locked" class="inline-flex" @submit.prevent="addTag">
            <input
              v-model="newTagInput"
              type="text"
              autofocus
              :placeholder="t('note.tagPlaceholder')"
              class="px-2 py-0.5 text-xs rounded-md border border-emerald-500 bg-transparent outline-none w-32 text-slate-700 dark:text-zinc-200"
              @blur="addTag"
            />
          </form>
          <button
            v-else-if="!locked"
            type="button"
            class="inline-flex items-center gap-0.5 px-2 py-0.5 rounded-full text-xs text-slate-400 hover:text-emerald-600 hover:bg-slate-100 dark:hover:bg-zinc-800 transition-colors cursor-pointer"
            @click="showTagInput = true"
          >
            <Plus class="w-3 h-3" />
            <span>{{ t('note.addTag') }}</span>
          </button>
        </div>
      </div>

      <!-- 獨立封裝之 TipTap 所見即所得 / Markdown 雙模編輯器 -->
      <div class="flex-1 min-h-0">
        <WebNoteEditor
          ref="editorRef"
          :note-key="note.path"
          :model-value="draftContent"
          :readonly="locked"
          :search-terms="props.searchTerms"
          :scroll-scope="props.scrollScope"
          :scroll-etag="currentEtag"
          :mobile-upload-chooser="mobileApp"
          :resolve-asset-url="resolveAssetUrl"
          :on-upload-asset="readonly ? undefined : handleUploadAsset"
          :on-import-remote-image="readonly ? undefined : handleImportRemoteImage"
          @update:model-value="onEditorChange"
          @open-attachment="handleOpenAttachmentRel"
        />
      </div>
    </template>
  </div>
</template>

<style scoped>
.note-detail {
  height: 100%;
  min-height: 0;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
.trash-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 8px 24px;
  background: rgba(245, 158, 11, 0.14);
  color: #92400e;
  font-size: 13px;
  flex-shrink: 0;
}
.trash-banner__btn {
  border: 0;
  border-radius: 6px;
  padding: 4px 12px;
  background: #059669;
  color: #fff;
  font-size: 13px;
  cursor: pointer;
}
.trash-banner__btn:hover {
  background: #047857;
}
</style>
