<script setup lang="ts">
import { ref, computed, watch } from 'vue'
import {
  beginNotebookDrag,
  canDropNotebookInto,
  endNotebookDrag,
  isNoteDragEvent,
  isNotebookDragEvent,
  NOTEBOOK_DRAG_MIME,
  resolveNoteDragPaths,
  resolveNotebookDragPath,
  type NotebookNode
} from '@webnote/shared-types'
import { t } from '@webnote/i18n'
import {
  ChevronRight,
  ChevronDown,
  Folder,
  FolderOpen,
  Lock,
  ShieldCheck,
  FolderPlus,
  Pencil,
  Trash2
} from 'lucide-vue-next'

defineOptions({
  name: 'FolderTreeNode'
})

const props = defineProps<{
  node: NotebookNode
  selectedPath: string
  privateUnlocked: boolean
  depth?: number
  readonly?: boolean
  /** 允許拖曳資料夾搬到別的資料夾底下（只給桌面版；觸控裝置容易誤拖） */
  notebookDraggable?: boolean
}>()

const emit = defineEmits<{
  (e: 'select', node: NotebookNode): void
  (e: 'request-unlock', node: NotebookNode): void
  (e: 'delete', node: NotebookNode): void
  (e: 'rename', node: NotebookNode): void
  (e: 'create-child', node: NotebookNode): void
  (e: 'move-note', payload: { notePaths: string[]; targetNotebook: string }): void
  (e: 'move-notebook', payload: { path: string; targetParent: string }): void
}>()

const dropActive = ref(false)

function acceptsNotebookDrop(e: DragEvent): boolean {
  if (!props.notebookDraggable || !isNotebookDragEvent(e)) return false
  return canDropNotebookInto(resolveNotebookDragPath(e), props.node.path)
}

function onDragOver(e: DragEvent) {
  if (props.readonly || (props.node.isPrivate && !props.privateUnlocked)) return
  if (!isNoteDragEvent(e) && !acceptsNotebookDrop(e)) return
  e.preventDefault()
  e.stopPropagation()
  if (e.dataTransfer) e.dataTransfer.dropEffect = 'move'
  dropActive.value = true
}

const rowDraggable = computed(() => !!props.notebookDraggable && canRename.value)

function onRowDragStart(e: DragEvent) {
  if (!rowDraggable.value) return
  e.stopPropagation()
  beginNotebookDrag(props.node.path)
  if (e.dataTransfer) {
    e.dataTransfer.effectAllowed = 'move'
    e.dataTransfer.setData(NOTEBOOK_DRAG_MIME, props.node.path)
    e.dataTransfer.setData('text/plain', props.node.name)
  }
}

function onRowDragEnd() {
  endNotebookDrag()
}

function onDragLeave(e: DragEvent) {
  const next = e.relatedTarget as Node | null
  if (next && (e.currentTarget as HTMLElement).contains(next)) return
  dropActive.value = false
}

function onDrop(e: DragEvent) {
  dropActive.value = false
  if (props.readonly || (props.node.isPrivate && !props.privateUnlocked)) return
  if (acceptsNotebookDrop(e)) {
    e.preventDefault()
    e.stopPropagation()
    const path = resolveNotebookDragPath(e)
    endNotebookDrag()
    emit('move-notebook', { path, targetParent: props.node.path })
    return
  }
  if (!isNoteDragEvent(e)) return
  e.preventDefault()
  e.stopPropagation()
  const notePaths = resolveNoteDragPaths(e)
  if (notePaths.length) emit('move-note', { notePaths, targetNotebook: props.node.path })
}

const currentDepth = computed(() => props.depth ?? 0)
const expanded = ref(currentDepth.value === 0)
// 選到（例如剛建立的）子資料夾時，自動展開它的上層
watch(
  () => props.selectedPath,
  (path) => {
    if (path.startsWith(props.node.path + '/')) expanded.value = true
  },
  { immediate: true }
)
const hasChildren = computed(() => (props.node.children?.length ?? 0) > 0)
const isSelected = computed(() => props.selectedPath === props.node.path)
const canCreateChild = computed(() => !props.readonly && !(props.node.isPrivate && !props.privateUnlocked))
const canDelete = computed(() => {
  if (props.readonly) return false
  if (props.node.isPrivate && !props.privateUnlocked) return false
  if (props.node.isPrivate && !props.node.path.includes('/')) return false
  return true
})
const canRename = computed(() => canDelete.value)

function handleClick() {
  if (props.node.isPrivate && !props.privateUnlocked) {
    emit('request-unlock', props.node)
    return
  }
  emit('select', props.node)
}

function toggleExpand(ev: MouseEvent) {
  ev.stopPropagation()
  if (props.node.isPrivate && !props.privateUnlocked) {
    emit('request-unlock', props.node)
    return
  }
  expanded.value = !expanded.value
}
</script>

<template>
  <div>
    <div
      class="folder-row relative flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg cursor-pointer select-none text-sm transition-colors"
      :class="[
        isSelected ? 'is-selected font-medium' : 'is-idle',
        dropActive ? 'drop-active' : ''
      ]"
      :style="{ paddingInlineStart: `${currentDepth * 14 + 10}px` }"
      :draggable="rowDraggable ? true : undefined"
      @click="handleClick"
      @dragstart="onRowDragStart"
      @dragend="onRowDragEnd"
      @dragover="onDragOver"
      @dragleave="onDragLeave"
      @drop="onDrop"
    >
      <button
        v-if="hasChildren"
        type="button"
        class="p-0.5 rounded hover:bg-slate-300/60 dark:hover:bg-zinc-700 text-slate-500 dark:text-zinc-400"
        @click="toggleExpand"
      >
        <ChevronDown v-if="expanded" class="w-3.5 h-3.5" />
        <ChevronRight v-else class="rtl:rotate-180 w-3.5 h-3.5" />
      </button>
      <span v-else class="w-4 inline-block shrink-0" />

      <Lock
        v-if="node.isPrivate && !privateUnlocked"
        class="w-4 h-4 shrink-0 text-amber-500"
      />
      <ShieldCheck
        v-else-if="node.isPrivate && privateUnlocked"
        class="w-4 h-4 shrink-0 text-emerald-500"
      />
      <FolderOpen
        v-else-if="isSelected || (hasChildren && expanded)"
        class="w-4 h-4 shrink-0 text-emerald-600 dark:text-emerald-400"
      />
      <Folder v-else class="w-4 h-4 shrink-0 text-slate-500 dark:text-zinc-400" />

      <span class="folder-row__name truncate flex-1 min-w-0" :title="node.name">{{ node.name }}</span>

      <!--
        操作鈕 absolute 靠最右浮在筆數上：不再壓到資料夾名稱，
        避免懸停時操作鈕擋住點選資料夾；懸停／焦點才顯示。
      -->
      <div v-if="canCreateChild || canRename || canDelete" class="row-actions">
        <button
          v-if="canCreateChild"
          type="button"
          class="row-btn create-btn"
          :title="t('folder.newSubfolderTip')"
          @click.stop="emit('create-child', node)"
        >
          <FolderPlus class="w-3.5 h-3.5" />
        </button>
        <button
          v-if="canRename"
          type="button"
          class="row-btn rename-btn"
          :title="t('folder.renameTip')"
          @click.stop="emit('rename', node)"
        >
          <Pencil class="w-3.5 h-3.5" />
        </button>
        <button
          v-if="canDelete"
          type="button"
          class="row-btn delete-btn"
          :title="t('folder.deleteTip')"
          @click.stop="emit('delete', node)"
        >
          <Trash2 class="w-3.5 h-3.5" />
        </button>
      </div>

      <span
        v-if="!node.isPrivate || privateUnlocked"
        class="folder-row__count text-xs px-1.5 py-0.5 rounded-full bg-slate-200/80 dark:bg-zinc-800 text-slate-600 dark:text-zinc-300"
      >
        {{ node.totalCount }}
      </span>
      <span
        v-else
        class="folder-row__count text-[11px] px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-600 dark:text-amber-400"
      >
        {{ t('folder.locked') }}
      </span>
    </div>

    <div v-if="hasChildren && expanded && (!node.isPrivate || privateUnlocked)" class="mt-0.5 space-y-0.5">
      <FolderTreeNode
        v-for="child in node.children"
        :key="child.path"
        :node="child"
        :selected-path="selectedPath"
        :private-unlocked="privateUnlocked"
        :depth="currentDepth + 1"
        :readonly="readonly"
        :notebook-draggable="notebookDraggable"
        @select="emit('select', $event)"
        @request-unlock="emit('request-unlock', $event)"
        @delete="emit('delete', $event)"
        @rename="emit('rename', $event)"
        @create-child="emit('create-child', $event)"
        @move-note="emit('move-note', $event)"
        @move-notebook="emit('move-notebook', $event)"
      />
    </div>
  </div>
</template>

<style scoped>
.folder-row.is-idle {
  /* 跟主題變數走：硬編碼淺色字在 .dark 下會過淡（:global(.dark) 後代選擇器也曾踩過編譯坑） */
  color: var(--ws-text, #3f3a34);
}
.folder-row.is-idle:hover {
  background: rgba(63, 58, 52, 0.06);
}
:global(.dark .folder-row.is-idle:hover) {
  background: rgba(255, 255, 255, 0.06);
}
.folder-row.is-selected {
  background: color-mix(in srgb, var(--ws-accent, #00a82d) 12%, transparent);
  color: var(--ws-accent-hover, #008f26);
}
:global(.dark .folder-row.is-selected) {
  background: rgba(16, 185, 129, 0.2);
  color: #a7f3d0;
}
.folder-row__count {
  flex-shrink: 0;
}
.row-actions {
  position: absolute;
  inset-inline-end: 4px;
  top: 50%;
  z-index: 1;
  transform: translateY(-50%);
  display: flex;
  align-items: center;
  gap: 2px;
  padding: 2px;
  border-radius: 8px;
  /* 實底＋邊框＋陰影：浮在筆數徽章上仍清楚是一組操作列，不會像把原本內容蓋壞 */
  background: var(--ws-sidebar, #f3f1ec);
  border: 1px solid rgba(63, 58, 52, 0.12);
  box-shadow: 0 2px 6px rgba(0, 0, 0, 0.1);
  opacity: 0;
  pointer-events: none;
  transition: opacity 100ms ease;
}
:global(.dark .row-actions) {
  border-color: rgba(255, 255, 255, 0.14);
  box-shadow: 0 2px 6px rgba(0, 0, 0, 0.45);
}
.folder-row:hover .row-actions,
.folder-row:focus-within .row-actions {
  opacity: 1;
  pointer-events: auto;
}
.row-btn {
  display: grid;
  place-items: center;
  width: 22px;
  height: 22px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--ws-muted, #a8a29e);
  cursor: pointer;
  transition:
    background-color 120ms ease,
    color 120ms ease;
}
.folder-row.drop-active {
  outline: 2px dashed #059669;
  outline-offset: -2px;
  background: rgba(5, 150, 105, 0.14);
}
/* 各操作給不同語意色：新增（綠）、改名（藍）、刪除（紅），一眼分辨避免誤按 */
.create-btn {
  background: rgba(5, 150, 105, 0.1);
  color: #047857;
}
.create-btn:hover {
  background: rgba(5, 150, 105, 0.22);
  color: #065f46;
}
.rename-btn {
  background: rgba(2, 132, 199, 0.1);
  color: #0369a1;
}
.rename-btn:hover {
  background: rgba(2, 132, 199, 0.22);
  color: #075985;
}
.delete-btn {
  background: rgba(225, 29, 72, 0.1);
  color: #e11d48;
}
.delete-btn:hover {
  background: rgba(225, 29, 72, 0.22);
  color: #be123c;
}
:global(.dark .create-btn) {
  background: rgba(16, 185, 129, 0.16);
  color: #6ee7b7;
}
:global(.dark .create-btn:hover) {
  background: rgba(16, 185, 129, 0.3);
  color: #a7f3d0;
}
:global(.dark .rename-btn) {
  background: rgba(56, 189, 248, 0.16);
  color: #7dd3fc;
}
:global(.dark .rename-btn:hover) {
  background: rgba(56, 189, 248, 0.3);
  color: #bae6fd;
}
:global(.dark .delete-btn) {
  background: rgba(244, 63, 94, 0.16);
  color: #fda4af;
}
:global(.dark .delete-btn:hover) {
  background: rgba(244, 63, 94, 0.3);
  color: #fecdd3;
}
</style>
