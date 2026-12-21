<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { NModal, NSpin } from 'naive-ui'
import { Columns2, SquareSplitVertical } from 'lucide-vue-next'
import type { editor as MonacoEditor } from 'monaco-editor'
import type { GitFileDiffResponse } from '@webnote/shared-types'
import { webnoteApi } from '@/api/client'
import { t } from '@/i18n'
import { useMediaQuery } from '@vueuse/core'
import { ensureMonacoEnvironment, monacoThemeFromDom } from '@/utils/monaco-env'

type Monaco = typeof import('monaco-editor')

const props = defineProps<{
  show: boolean
  path: string
}>()

const emit = defineEmits<{
  (e: 'update:show', val: boolean): void
}>()

const loading = ref(false)
const error = ref('')
const diff = ref<GitFileDiffResponse | null>(null)
const isNarrow = useMediaQuery('(max-width: 640px)')
/** 左右對照；窄螢幕預設 inline，使用者可手動切換 */
const sideBySide = ref(false)
const hostEl = ref<HTMLElement | null>(null)
const diffEditor = shallowRef<MonacoEditor.IStandaloneDiffEditor | null>(null)
let monacoMod: Monaco | null = null
let layoutTimer: ReturnType<typeof setTimeout> | null = null
let openedOnce = false

const open = computed({
  get: () => props.show,
  set: (v: boolean) => emit('update:show', v)
})

const showViewer = computed(
  () =>
    !!diff.value &&
    !diff.value.binary &&
    diff.value.oldText !== diff.value.newText
)

function fontOpts() {
  const fontSize = isNarrow.value ? 15 : 14
  return {
    fontSize,
    lineHeight: Math.round(fontSize * 1.55),
    fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace',
    fontLigatures: false,
    lineNumbers: (isNarrow.value ? 'off' : 'on') as 'on' | 'off',
    lineNumbersMinChars: 3,
    glyphMargin: false,
    folding: !isNarrow.value,
    wordWrap: 'on' as const,
    wrappingIndent: 'none' as const,
    // 唯讀檢視：避免點選時跳出 IME
    readOnly: true,
    domReadOnly: true,
    cursorStyle: 'line-thin' as const,
    renderLineHighlight: 'none' as const,
    contextmenu: false
  }
}

function diffLayoutOpts() {
  const side = sideBySide.value
  return {
    renderSideBySide: side,
    renderOverviewRuler: side,
    // 預設寬度 < 900 會強制改成 inline，手機上「左右」看起來沒用
    useInlineViewWhenSpaceIsLimited: false,
    renderSideBySideInlineBreakpoint: 0
  }
}

async function loadMonaco(): Promise<Monaco> {
  if (monacoMod) return monacoMod
  ensureMonacoEnvironment()
  monacoMod = await import('monaco-editor')
  return monacoMod
}

async function load() {
  if (!props.path) return
  loading.value = true
  error.value = ''
  diff.value = null
  disposeEditor()
  try {
    diff.value = await webnoteApi.getWorkspaceDiff(props.path)
  } catch (err) {
    error.value = err instanceof Error ? err.message : t('note.diffLoadFailed')
  } finally {
    loading.value = false
  }
}

watch(
  () => [props.show, props.path] as const,
  ([show]) => {
    if (show) {
      // 每次打開：窄螢幕預設合併，寬螢幕預設左右
      if (!openedOnce || !diffEditor.value) {
        sideBySide.value = !isNarrow.value
      }
      openedOnce = true
      void load()
    } else {
      disposeEditor()
    }
  }
)

const statusLabel = computed(() => {
  const s = diff.value?.status
  if (!s || s === 'clean') return t('note.diffStatusClean')
  if (s === 'modified') return t('note.diffStatusModified')
  if (s === 'added' || s === 'untracked') return t('note.diffStatusAdded')
  if (s === 'deleted') return t('note.diffStatusDeleted')
  return s
})

function languageFromPath(path: string): string {
  const lower = path.toLowerCase()
  if (lower.endsWith('.md') || lower.endsWith('.markdown')) return 'markdown'
  if (lower.endsWith('.json')) return 'json'
  if (lower.endsWith('.ts') || lower.endsWith('.tsx')) return 'typescript'
  if (lower.endsWith('.js') || lower.endsWith('.jsx') || lower.endsWith('.mjs')) return 'javascript'
  if (lower.endsWith('.css')) return 'css'
  if (lower.endsWith('.html') || lower.endsWith('.htm')) return 'html'
  if (lower.endsWith('.yaml') || lower.endsWith('.yml')) return 'yaml'
  return 'plaintext'
}

function disposeEditor() {
  if (layoutTimer) {
    clearTimeout(layoutTimer)
    layoutTimer = null
  }
  const ed = diffEditor.value
  if (!ed) return
  const model = ed.getModel()
  model?.original.dispose()
  model?.modified.dispose()
  ed.dispose()
  diffEditor.value = null
}

function applyViewOptions(ed: MonacoEditor.IStandaloneDiffEditor) {
  const opts = fontOpts()
  ed.updateOptions({
    ...diffLayoutOpts(),
    ...opts,
    originalEditable: false,
    readOnly: true
  })
  ed.getOriginalEditor().updateOptions(opts)
  ed.getModifiedEditor().updateOptions(opts)
}

/** iOS：即使 readonly，textarea 取得焦點仍可能彈 IME——立刻 blur */
function wireNoIme(ed: MonacoEditor.IStandaloneDiffEditor) {
  for (const side of [ed.getOriginalEditor(), ed.getModifiedEditor()]) {
    side.onDidFocusEditorText(() => {
      // 延後一幀再 blur，否則某些 WKWebView 會立刻又搶回焦點
      requestAnimationFrame(() => {
        const ta = side.getDomNode()?.querySelector('textarea.inputarea') as HTMLTextAreaElement | null
        ta?.blur()
        ;(document.activeElement as HTMLElement | null)?.blur?.()
      })
    })
  }
}

function applyModels(monaco: Monaco, ed: MonacoEditor.IStandaloneDiffEditor, data: GitFileDiffResponse) {
  const prev = ed.getModel()
  prev?.original.dispose()
  prev?.modified.dispose()
  const lang = languageFromPath(data.path || props.path)
  ed.setModel({
    original: monaco.editor.createModel(data.oldText ?? '', lang),
    modified: monaco.editor.createModel(data.newText ?? '', lang)
  })
}

function relayout() {
  const ed = diffEditor.value
  const el = hostEl.value
  if (!ed || !el) return
  const w = el.clientWidth
  const h = el.clientHeight
  if (w > 0 && h > 0) ed.layout({ width: w, height: h })
  else ed.layout()
}

function setSideBySide(next: boolean) {
  if (sideBySide.value === next) return
  sideBySide.value = next
  const ed = diffEditor.value
  if (!ed) return
  applyViewOptions(ed)
  nextTick(() => {
    relayout()
    if (layoutTimer) clearTimeout(layoutTimer)
    layoutTimer = setTimeout(() => {
      layoutTimer = null
      relayout()
    }, 80)
  })
}

async function mountEditor() {
  if (!showViewer.value || !diff.value) return
  await nextTick()
  if (!hostEl.value) return

  const monaco = await loadMonaco()
  const theme = monacoThemeFromDom()
  monaco.editor.setTheme(theme)
  const opts = fontOpts()

  if (!diffEditor.value) {
    diffEditor.value = monaco.editor.createDiffEditor(hostEl.value, {
      automaticLayout: false,
      originalEditable: false,
      scrollBeyondLastLine: false,
      minimap: { enabled: false },
      theme,
      hideUnchangedRegions: {
        enabled: true,
        contextLineCount: 2,
        minimumLineCount: 2,
        revealLineCount: 12
      },
      scrollbar: {
        verticalScrollbarSize: 10,
        horizontalScrollbarSize: 10,
        alwaysConsumeMouseWheel: false
      },
      ...diffLayoutOpts(),
      ...opts
    })
    wireNoIme(diffEditor.value)
  }

  applyModels(monaco, diffEditor.value, diff.value)
  applyViewOptions(diffEditor.value)
  await nextTick()
  relayout()
  if (layoutTimer) clearTimeout(layoutTimer)
  layoutTimer = setTimeout(() => {
    layoutTimer = null
    relayout()
  }, 320)
}

watch([showViewer, () => diff.value], () => {
  if (showViewer.value) void mountEditor()
  else disposeEditor()
})

onBeforeUnmount(() => {
  disposeEditor()
})
</script>

<template>
  <NModal
    v-model:show="open"
    preset="card"
    :title="t('note.diffTitle')"
    :bordered="false"
    :segmented="{ content: true }"
    class="note-diff-modal"
    :style="{
      width: isNarrow ? '100vw' : 'min(1100px, 96vw)',
      maxWidth: isNarrow ? '100vw' : undefined
    }"
    :content-style="{ padding: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }"
  >
    <div class="note-diff-shell">
      <div class="note-diff-meta">
        <span class="font-mono truncate min-w-0">{{ path }}</span>
        <span
          v-if="diff"
          class="px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-700 dark:text-amber-300 shrink-0"
        >
          {{ statusLabel }}
        </span>
        <div
          v-if="showViewer"
          class="note-diff-mode ms-auto shrink-0"
          role="group"
          :aria-label="t('note.diff')"
        >
          <button
            type="button"
            class="note-diff-mode__btn"
            :class="{ 'is-active': sideBySide }"
            :title="t('note.diffSideBySide')"
            :aria-pressed="sideBySide"
            @click="setSideBySide(true)"
          >
            <Columns2 class="w-3.5 h-3.5" />
            <span class="note-diff-mode__label">{{ t('note.diffSideBySide') }}</span>
          </button>
          <button
            type="button"
            class="note-diff-mode__btn"
            :class="{ 'is-active': !sideBySide }"
            :title="t('note.diffInline')"
            :aria-pressed="!sideBySide"
            @click="setSideBySide(false)"
          >
            <SquareSplitVertical class="w-3.5 h-3.5" />
            <span class="note-diff-mode__label">{{ t('note.diffInline') }}</span>
          </button>
        </div>
      </div>

      <div class="note-diff-body">
        <div v-if="loading" class="note-diff-placeholder">
          <NSpin size="large" />
        </div>
        <div v-else-if="error" class="note-diff-placeholder text-rose-600">
          {{ error }}
        </div>
        <div v-else-if="diff?.binary" class="note-diff-placeholder text-slate-500">
          {{ t('note.diffBinary') }}
        </div>
        <div
          v-else-if="diff && diff.oldText === diff.newText"
          class="note-diff-placeholder text-slate-500"
        >
          {{ t('note.diffEmpty') }}
        </div>
        <div
          v-else-if="showViewer"
          ref="hostEl"
          class="note-diff-monaco"
        />
      </div>
    </div>
  </NModal>
</template>

<style scoped>
.note-diff-modal :deep(.n-card) {
  display: flex;
  flex-direction: column;
  max-height: min(92dvh, 920px);
  overflow: hidden;
}
.note-diff-modal :deep(.n-card-header) {
  flex-shrink: 0;
}
.note-diff-modal :deep(.n-card__content) {
  display: flex;
  flex-direction: column;
  flex: 1 1 auto;
  min-height: 0;
  overflow: hidden;
  padding: 0 !important;
}

.note-diff-shell {
  display: flex;
  flex-direction: column;
  height: min(78dvh, 720px);
  max-height: calc(92dvh - 3.5rem);
}

.note-diff-meta {
  flex-shrink: 0;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.5rem;
  padding: 0.5rem 1rem;
  font-size: 0.75rem;
  line-height: 1.25;
  color: rgb(100 116 139);
  border-bottom: 1px solid rgb(226 232 240);
}
:global(html.dark) .note-diff-meta {
  color: rgb(161 161 170);
  border-bottom-color: rgb(39 39 42);
}

.note-diff-mode {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 2px;
  border-radius: 0.5rem;
  background: rgb(241 245 249);
  border: 1px solid rgb(226 232 240);
}
:global(html.dark) .note-diff-mode {
  background: rgb(39 39 42);
  border-color: rgb(63 63 70);
}
.note-diff-mode__btn {
  display: inline-flex;
  align-items: center;
  gap: 0.25rem;
  padding: 0.25rem 0.5rem;
  border-radius: 0.375rem;
  font-size: 0.6875rem;
  line-height: 1;
  color: rgb(100 116 139);
  cursor: pointer;
  border: none;
  background: transparent;
}
.note-diff-mode__btn.is-active {
  background: white;
  color: rgb(15 23 42);
  box-shadow: 0 1px 2px rgb(0 0 0 / 0.06);
}
:global(html.dark) .note-diff-mode__btn {
  color: rgb(161 161 170);
}
:global(html.dark) .note-diff-mode__btn.is-active {
  background: rgb(24 24 27);
  color: rgb(244 244 245);
}
@media (max-width: 640px) {
  .note-diff-mode__label {
    display: none;
  }
}

.note-diff-body {
  flex: 1 1 auto;
  min-height: 0;
  position: relative;
  overflow: hidden;
}

.note-diff-placeholder {
  position: absolute;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 2rem;
  font-size: 0.875rem;
  text-align: center;
}

.note-diff-monaco {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  overflow: hidden;
}
/* 阻擋 Monaco 隱藏 textarea 搶焦點 → 彈出 IME；捲動／點選仍走外層 */
.note-diff-monaco :deep(textarea.inputarea) {
  pointer-events: none !important;
  caret-color: transparent !important;
  opacity: 0 !important;
}
</style>
