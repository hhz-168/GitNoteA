<script setup lang="ts">
import type { Editor } from '@tiptap/vue-3'
import {
  Bold,
  Italic,
  Strikethrough,
  Code,
  Heading1,
  Heading2,
  Heading3,
  List,
  ListOrdered,
  ListTodo,
  Quote,
  FileCode2,
  Table as TableIcon,
  Minus,
  ImagePlus,
  Undo2,
  Redo2,
  CodeXml,
  Eye,
  Ellipsis,
  X,
  Camera,
  Images,
  Paperclip
} from 'lucide-vue-next'
import { computed, ref, watch } from 'vue'
import { t } from '@webnote/i18n'

const props = defineProps<{
  editor: Editor | undefined
  mode: 'wysiwyg' | 'source'
  uploading?: boolean
  readonly?: boolean
  /**
   * 行動殼層：點「插入圖片」先跳出「拍照／相簿／檔案」選單。
   * 桌面維持直接開檔案選擇器。
   */
  mobileUploadChooser?: boolean
}>()

const emit = defineEmits<{
  (e: 'update:mode', mode: 'wysiwyg' | 'source'): void
  (e: 'select-files', files: FileList): void
}>()

const fileInputRef = ref<HTMLInputElement | null>(null)
const galleryInputRef = ref<HTMLInputElement | null>(null)
const cameraInputRef = ref<HTMLInputElement | null>(null)

/** 手機（<sm）的「更多」收納面板：把低頻格式指令收進底部彈層，工具列才能維持單列。 */
const moreOpen = ref(false)
/** 行動端插入來源：拍照／相簿／任意檔案 */
const uploadSourceOpen = ref(false)

/**
 * ProseMirror 的 isActive 不是 Vue 的響應式資料，選取範圍一變就要手動推一次版本號，
 * 否則「更多」面板裡的 is-active 高亮會停在第一次開啟時的狀態。
 */
const activeTick = ref(0)
watch(
  () => props.editor,
  (ed, _old, onCleanup) => {
    if (!ed) return
    const bump = () => {
      activeTick.value++
    }
    ed.on('transaction', bump)
    onCleanup(() => ed.off('transaction', bump))
  },
  { immediate: true }
)

function bindEscapeClose(isOpen: () => boolean, close: () => void) {
  if (!isOpen()) return
  const onKey = (ev: KeyboardEvent) => {
    if (ev.key !== 'Escape') return
    close()
    window.removeEventListener('keydown', onKey)
  }
  window.addEventListener('keydown', onKey)
}

watch(moreOpen, (open) => {
  if (!open) return
  activeTick.value++
  bindEscapeClose(() => moreOpen.value, () => {
    moreOpen.value = false
  })
})

watch(uploadSourceOpen, (open) => {
  if (!open) return
  bindEscapeClose(() => uploadSourceOpen.value, () => {
    uploadSourceOpen.value = false
  })
})

/** 「更多」面板裡的指令（僅手機顯示；桌面版這些直接排在工具列上） */
const moreActions = computed(() => {
  // 建立對版本號的依賴，選取變更時重算
  void activeTick.value
  const ed = props.editor
  if (!ed) return []
  /** 選單觸發後直接關閉，避免指令執行後彈層還擋著畫面 */
  const pick = (fn: () => void) => () => {
    fn()
    moreOpen.value = false
  }
  return [
    { label: t('editor.heading1'), icon: Heading1, active: ed.isActive('heading', { level: 1 }), run: pick(() => ed.chain().focus().toggleHeading({ level: 1 }).run()) },
    { label: t('editor.heading2'), icon: Heading2, active: ed.isActive('heading', { level: 2 }), run: pick(() => ed.chain().focus().toggleHeading({ level: 2 }).run()) },
    { label: t('editor.heading3'), icon: Heading3, active: ed.isActive('heading', { level: 3 }), run: pick(() => ed.chain().focus().toggleHeading({ level: 3 }).run()) },
    { label: t('editor.strike'), icon: Strikethrough, active: ed.isActive('strike'), run: pick(() => ed.chain().focus().toggleStrike().run()) },
    { label: t('editor.inlineCode'), icon: Code, active: ed.isActive('code'), run: pick(() => ed.chain().focus().toggleCode().run()) },
    { label: t('editor.orderedList'), icon: ListOrdered, active: ed.isActive('orderedList'), run: pick(() => ed.chain().focus().toggleOrderedList().run()) },
    { label: t('editor.blockquote'), icon: Quote, active: ed.isActive('blockquote'), run: pick(() => ed.chain().focus().toggleBlockquote().run()) },
    { label: t('editor.codeBlock'), icon: FileCode2, active: ed.isActive('codeBlock'), run: pick(() => ed.chain().focus().toggleCodeBlock().run()) },
    { label: t('editor.table'), icon: TableIcon, active: false, run: pick(() => ed.chain().focus().insertTable({ rows: 3, cols: 3, withHeaderRow: true }).run()) },
    { label: t('editor.divider'), icon: Minus, active: false, run: pick(() => ed.chain().focus().setHorizontalRule().run()) }
  ]
})

function triggerUpload() {
  moreOpen.value = false
  if (props.mobileUploadChooser) {
    uploadSourceOpen.value = true
    return
  }
  fileInputRef.value?.click()
}

function pickUploadSource(kind: 'camera' | 'gallery' | 'file') {
  uploadSourceOpen.value = false
  // 等彈層關掉再 click input，否則部分 WebView 會吞掉檔案選擇器
  requestAnimationFrame(() => {
    if (kind === 'camera') cameraInputRef.value?.click()
    else if (kind === 'gallery') galleryInputRef.value?.click()
    else fileInputRef.value?.click()
  })
}

function onFileChosen(ev: Event) {
  const input = ev.target as HTMLInputElement
  if (input.files && input.files.length > 0) {
    emit('select-files', input.files)
    input.value = ''
  }
}
</script>

<template>
  <div
    v-if="!readonly"
    class="px-2 sm:px-3 py-1.5 border-b border-slate-200 dark:border-zinc-800 bg-slate-50/80 dark:bg-zinc-900/80 flex items-center justify-between gap-2 flex-wrap shrink-0"
  >
    <!-- WYSIWYG 工具按鈕群 -->
    <div v-if="mode === 'wysiwyg' && editor" class="flex items-center gap-0.5 flex-wrap">
      <button
        type="button"
        :title="t('editor.undoShortcut', { shortcut: 'Ctrl+Z' })"
        :aria-label="t('editor.undo')"
        :disabled="!editor.can().undo()"
        class="ed-btn"
        @click="editor.chain().focus().undo().run()"
      >
        <Undo2 class="w-4 h-4" />
      </button>
      <!-- 手機不顯示「重做」：觸控上復原的使用頻率高得多，把寬度讓給常用格式 -->
      <button
        type="button"
        :title="t('editor.redoShortcut', { shortcut: 'Ctrl+Y' })"
        :aria-label="t('editor.redo')"
        :disabled="!editor.can().redo()"
        class="ed-btn hidden sm:inline-flex"
        @click="editor.chain().focus().redo().run()"
      >
        <Redo2 class="w-4 h-4" />
      </button>

      <span class="ed-sep" />

      <button
        type="button"
        :title="t('editor.heading1')"
        :aria-label="t('editor.heading1')"
        class="ed-btn hidden sm:inline-flex"
        :class="{ 'is-active': editor.isActive('heading', { level: 1 }) }"
        @click="editor.chain().focus().toggleHeading({ level: 1 }).run()"
      >
        <Heading1 class="w-4 h-4" />
      </button>
      <button
        type="button"
        :title="t('editor.heading2')"
        :aria-label="t('editor.heading2')"
        class="ed-btn hidden sm:inline-flex"
        :class="{ 'is-active': editor.isActive('heading', { level: 2 }) }"
        @click="editor.chain().focus().toggleHeading({ level: 2 }).run()"
      >
        <Heading2 class="w-4 h-4" />
      </button>
      <button
        type="button"
        :title="t('editor.heading3')"
        :aria-label="t('editor.heading3')"
        class="ed-btn hidden sm:inline-flex"
        :class="{ 'is-active': editor.isActive('heading', { level: 3 }) }"
        @click="editor.chain().focus().toggleHeading({ level: 3 }).run()"
      >
        <Heading3 class="w-4 h-4" />
      </button>

      <span class="ed-sep" />

      <button
        type="button"
        :title="t('editor.boldShortcut', { shortcut: 'Ctrl+B' })"
        :aria-label="t('editor.bold')"
        class="ed-btn"
        :class="{ 'is-active': editor.isActive('bold') }"
        @click="editor.chain().focus().toggleBold().run()"
      >
        <Bold class="w-4 h-4" />
      </button>
      <button
        type="button"
        :title="t('editor.italicShortcut', { shortcut: 'Ctrl+I' })"
        :aria-label="t('editor.italic')"
        class="ed-btn"
        :class="{ 'is-active': editor.isActive('italic') }"
        @click="editor.chain().focus().toggleItalic().run()"
      >
        <Italic class="w-4 h-4" />
      </button>
      <button
        type="button"
        :title="t('editor.strike')"
        :aria-label="t('editor.strike')"
        class="ed-btn hidden sm:inline-flex"
        :class="{ 'is-active': editor.isActive('strike') }"
        @click="editor.chain().focus().toggleStrike().run()"
      >
        <Strikethrough class="w-4 h-4" />
      </button>
      <button
        type="button"
        :title="t('editor.inlineCode')"
        :aria-label="t('editor.inlineCode')"
        class="ed-btn hidden sm:inline-flex"
        :class="{ 'is-active': editor.isActive('code') }"
        @click="editor.chain().focus().toggleCode().run()"
      >
        <Code class="w-4 h-4" />
      </button>

      <span class="ed-sep" />

      <button
        type="button"
        :title="t('editor.bulletList')"
        :aria-label="t('editor.bulletList')"
        class="ed-btn"
        :class="{ 'is-active': editor.isActive('bulletList') }"
        @click="editor.chain().focus().toggleBulletList().run()"
      >
        <List class="w-4 h-4" />
      </button>
      <button
        type="button"
        :title="t('editor.orderedList')"
        :aria-label="t('editor.orderedList')"
        class="ed-btn hidden sm:inline-flex"
        :class="{ 'is-active': editor.isActive('orderedList') }"
        @click="editor.chain().focus().toggleOrderedList().run()"
      >
        <ListOrdered class="w-4 h-4" />
      </button>
      <button
        type="button"
        :title="t('editor.taskList')"
        :aria-label="t('editor.taskList')"
        class="ed-btn"
        :class="{ 'is-active': editor.isActive('taskList') }"
        @click="editor.chain().focus().toggleTaskList().run()"
      >
        <ListTodo class="w-4 h-4" />
      </button>

      <span class="ed-sep" />

      <button
        type="button"
        :title="t('editor.blockquote')"
        :aria-label="t('editor.blockquote')"
        class="ed-btn hidden sm:inline-flex"
        :class="{ 'is-active': editor.isActive('blockquote') }"
        @click="editor.chain().focus().toggleBlockquote().run()"
      >
        <Quote class="w-4 h-4" />
      </button>
      <button
        type="button"
        :title="t('editor.codeBlock')"
        :aria-label="t('editor.codeBlock')"
        class="ed-btn hidden sm:inline-flex"
        :class="{ 'is-active': editor.isActive('codeBlock') }"
        @click="editor.chain().focus().toggleCodeBlock().run()"
      >
        <FileCode2 class="w-4 h-4" />
      </button>
      <button
        type="button"
        :title="t('editor.table')"
        :aria-label="t('editor.table')"
        class="ed-btn hidden sm:inline-flex"
        @click="editor.chain().focus().insertTable({ rows: 3, cols: 3, withHeaderRow: true }).run()"
      >
        <TableIcon class="w-4 h-4" />
      </button>
      <button
        type="button"
        :title="t('editor.divider')"
        :aria-label="t('editor.divider')"
        class="ed-btn hidden sm:inline-flex"
        @click="editor.chain().focus().setHorizontalRule().run()"
      >
        <Minus class="w-4 h-4" />
      </button>

      <span class="ed-sep" />

      <button
        type="button"
        :title="t('editor.insertAttachmentHint')"
        :aria-label="t('editor.insertAttachment')"
        :disabled="uploading"
        class="ed-btn inline-flex items-center gap-1 text-xs px-2!"
        @click="triggerUpload"
      >
        <ImagePlus class="w-4 h-4 text-emerald-600 dark:text-emerald-400" />
        <span class="hidden sm:inline">{{ uploading ? t('editor.uploading') : t('editor.insertAttachment') }}</span>
      </button>

      <!-- 手機：其餘格式指令收進底部彈層 -->
      <button
        type="button"
        :title="t('editor.moreFormats')"
        :aria-label="t('editor.moreFormats')"
        aria-haspopup="dialog"
        class="ed-btn sm:hidden inline-flex"
        @click="moreOpen = true"
      >
        <Ellipsis class="w-4 h-4" />
      </button>
    </div>

    <div v-else class="text-xs text-slate-500 dark:text-zinc-400 flex items-center gap-2">
      <span class="hidden sm:inline">{{ t('editor.markdownSource') }}</span>
      <button
        type="button"
        :title="t('editor.uploadAttachment')"
        :aria-label="t('editor.uploadAttachment')"
        :disabled="uploading"
        class="ed-btn inline-flex items-center gap-1 text-xs px-2!"
        @click="triggerUpload"
      >
        <ImagePlus class="w-3.5 h-3.5 text-emerald-500" />
        <span class="hidden sm:inline">{{ t('editor.uploadAttachment') }}</span>
      </button>
    </div>

    <!-- 右側：所見即所得 / 原始碼 一鍵切換（手機只留圖示） -->
    <div class="inline-flex rounded-lg p-0.5 bg-slate-200/80 dark:bg-zinc-800 text-xs shrink-0">
      <button
        type="button"
        :title="t('editor.wysiwyg')"
        :aria-label="t('editor.wysiwyg')"
        :aria-pressed="mode === 'wysiwyg'"
        class="inline-flex items-center gap-1 px-2.5 py-1 rounded-md transition-colors cursor-pointer"
        :class="
          mode === 'wysiwyg'
            ? 'bg-white dark:bg-zinc-900 text-emerald-600 dark:text-emerald-400 font-medium shadow-2xs'
            : 'text-slate-600 dark:text-zinc-400'
        "
        @click="emit('update:mode', 'wysiwyg')"
      >
        <Eye class="w-3.5 h-3.5" />
        <span class="hidden sm:inline">{{ t('editor.wysiwyg') }}</span>
      </button>
      <button
        type="button"
        :title="t('editor.source')"
        :aria-label="t('editor.source')"
        :aria-pressed="mode === 'source'"
        class="inline-flex items-center gap-1 px-2.5 py-1 rounded-md transition-colors cursor-pointer"
        :class="
          mode === 'source'
            ? 'bg-white dark:bg-zinc-900 text-emerald-600 dark:text-emerald-400 font-medium shadow-2xs'
            : 'text-slate-600 dark:text-zinc-400'
        "
        @click="emit('update:mode', 'source')"
      >
        <CodeXml class="w-3.5 h-3.5" />
        <span class="hidden sm:inline">{{ t('editor.source') }}</span>
      </button>
    </div>

    <!-- 任意檔案（桌面預設；行動選單第三項） -->
    <input
      ref="fileInputRef"
      type="file"
      multiple
      class="hidden"
      @change="onFileChosen"
    />
    <!-- 相簿：accept=image/* 讓系統走 Photo Picker -->
    <input
      ref="galleryInputRef"
      type="file"
      accept="image/*"
      multiple
      class="hidden"
      @change="onFileChosen"
    />
    <!-- 相機：capture 讓 WebView 走 ACTION_IMAGE_CAPTURE（需 Manifest CAMERA） -->
    <input
      ref="cameraInputRef"
      type="file"
      accept="image/*"
      capture="environment"
      class="hidden"
      @change="onFileChosen"
    />

    <!-- 行動端：拍照／相簿／檔案 -->
    <Teleport to="body">
      <div
        v-if="uploadSourceOpen"
        class="fixed inset-0 z-[1600] bg-black/35"
        @click="uploadSourceOpen = false"
      />
      <div
        v-if="uploadSourceOpen"
        data-android-back-layer="editor-upload"
        class="fixed inset-x-0 bottom-[var(--app-kb-inset,0px)] z-[1601] rounded-t-2xl bg-white dark:bg-zinc-900 shadow-2xl border-t border-slate-200 dark:border-zinc-800 pb-[calc(0.75rem+var(--app-inset-bottom,0px))]"
        role="dialog"
        :aria-label="t('editor.insertSourceTitle')"
      >
        <div class="px-4 pt-2.5 pb-1.5 flex items-center justify-between">
          <span class="text-xs font-semibold text-slate-500 dark:text-zinc-400">{{ t('editor.insertSourceTitle') }}</span>
          <button
            type="button"
            class="p-1.5 rounded-md text-slate-400 hover:bg-slate-100 dark:hover:bg-zinc-800"
            :aria-label="t('common.cancel')"
            @click="uploadSourceOpen = false"
          >
            <X class="w-4 h-4" />
          </button>
        </div>
        <div class="px-3 pb-2 flex flex-col gap-1">
          <button
            type="button"
            class="flex items-center gap-3 px-3 py-3 rounded-xl text-slate-700 dark:text-zinc-200 hover:bg-slate-100 dark:hover:bg-zinc-800 text-sm font-medium"
            @click="pickUploadSource('camera')"
          >
            <Camera class="w-5 h-5 text-emerald-600 dark:text-emerald-400 shrink-0" />
            <span>{{ t('editor.takePhoto') }}</span>
          </button>
          <button
            type="button"
            class="flex items-center gap-3 px-3 py-3 rounded-xl text-slate-700 dark:text-zinc-200 hover:bg-slate-100 dark:hover:bg-zinc-800 text-sm font-medium"
            @click="pickUploadSource('gallery')"
          >
            <Images class="w-5 h-5 text-emerald-600 dark:text-emerald-400 shrink-0" />
            <span>{{ t('editor.chooseFromGallery') }}</span>
          </button>
          <button
            type="button"
            class="flex items-center gap-3 px-3 py-3 rounded-xl text-slate-700 dark:text-zinc-200 hover:bg-slate-100 dark:hover:bg-zinc-800 text-sm font-medium"
            @click="pickUploadSource('file')"
          >
            <Paperclip class="w-5 h-5 text-emerald-600 dark:text-emerald-400 shrink-0" />
            <span>{{ t('editor.chooseFile') }}</span>
          </button>
        </div>
      </div>
    </Teleport>

    <!-- 手機「更多格式」（底部彈層，拇指可及） -->
    <Teleport to="body">
      <div
        v-if="moreOpen"
        class="sm:hidden fixed inset-0 z-[1600] bg-black/35"
        @click="moreOpen = false"
      />
      <div
        v-if="moreOpen"
        data-android-back-layer="editor-more"
        class="sm:hidden fixed inset-x-0 bottom-[var(--app-kb-inset,0px)] z-[1601] rounded-t-2xl bg-white dark:bg-zinc-900 shadow-2xl border-t border-slate-200 dark:border-zinc-800 pb-[calc(0.75rem+var(--app-inset-bottom,0px))]"
        role="dialog"
        :aria-label="t('editor.moreFormats')"
      >
        <div class="px-4 pt-2.5 pb-1.5 flex items-center justify-between">
          <span class="text-xs font-semibold text-slate-500 dark:text-zinc-400">{{ t('editor.moreFormats') }}</span>
          <button
            type="button"
            class="p-1.5 rounded-md text-slate-400 hover:bg-slate-100 dark:hover:bg-zinc-800"
            :aria-label="t('editor.closeMore')"
            @click="moreOpen = false"
          >
            <X class="w-4 h-4" />
          </button>
        </div>
        <div class="grid grid-cols-4 gap-1.5 px-3 pb-1">
          <button
            v-for="act in moreActions"
            :key="act.label"
            type="button"
            class="flex flex-col items-center justify-center gap-1 py-2.5 rounded-xl text-slate-600 dark:text-zinc-300 transition-colors"
            :class="act.active ? 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400' : 'hover:bg-slate-100 dark:hover:bg-zinc-800'"
            @click="act.run()"
          >
            <component :is="act.icon" class="w-5 h-5" />
            <span class="text-[10px] leading-none whitespace-nowrap">{{ act.label }}</span>
          </button>
        </div>
      </div>
    </Teleport>
  </div>
</template>

<style scoped>
.ed-btn {
  padding: 0.35rem;
  border-radius: 0.375rem;
  color: rgb(71 85 105);
  transition: background-color 0.12s ease, color 0.12s ease;
  cursor: pointer;
}
:global(.dark) .ed-btn {
  color: rgb(212 212 216);
}
.ed-btn:hover:not(:disabled) {
  background-color: rgba(148, 163, 184, 0.22);
}
.ed-btn:disabled {
  opacity: 0.35;
  cursor: not-allowed;
}
.ed-btn.is-active {
  background-color: rgba(16, 185, 129, 0.16);
  color: rgb(5, 150, 105);
}
:global(.dark) .ed-btn.is-active {
  background-color: rgba(16, 185, 129, 0.24);
  color: rgb(110, 231, 183);
}
.ed-sep {
  width: 1px;
  height: 1.15rem;
  background-color: rgba(148, 163, 184, 0.35);
  margin: 0 0.25rem;
}

/* 手機：把觸控目標拉到 40px（16px 圖示 + 0.75rem 內距），且**不改 display**——
   一旦在這裡寫 display，scoped 選擇器的權重會蓋掉 Tailwind 的 `hidden`，
   讓「桌面限定」的按鈕在手機全部跑出來（實測踩過）。分隔線在窄版面只會製造斷行雜訊。
   40px 的預算：7 顆 × 40 + 6 × 2(gap) = 292px，360dp 扣掉左右 8px 還有 344px。 */
@media (max-width: 639px) {
  .ed-btn {
    padding: 0.75rem;
  }
  .ed-sep {
    display: none;
  }
}

/* 320px（iPhone SE 1／小型 Android）：收到 36px，7 顆＝264px，仍能維持單列 */
@media (max-width: 359px) {
  .ed-btn {
    padding: 0.625rem;
  }
}
</style>
