<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  canDropNotebookInto,
  endNotebookDrag,
  isNoteDragEvent,
  isNotebookDragEvent,
  resolveNoteDragPaths,
  resolveNotebookDragPath,
  type NotebookNode,
  type TagStat
} from '@webnote/shared-types'
import FolderTreeNode from './FolderTreeNode.vue'
import { BookOpen, CloudOff, FolderPlus, Hash, Layers, Star, Trash2 } from 'lucide-vue-next'
import { t } from '@webnote/i18n'

const props = withDefaults(
  defineProps<{
    notebooks: NotebookNode[]
    tags: TagStat[]
    totalNotes: number
    starredCount: number
    /** 未提交筆記數；不傳或負數＝不顯示「未同步」捷徑（非 Git 工作區） */
    unsyncedCount?: number
    selectedNotebook: string
    selectedTag: string
    selectedStarred: boolean
    selectedUnsynced?: boolean
    allSelected: boolean
    trashSelected: boolean
    trashCount: number
    privateUnlocked: boolean
    /** 唯讀（分享閱讀）：隱藏新增／刪除／拖曳移動與垃圾桶 */
    readonly?: boolean
    /** 「所有筆記」捷徑的顯示文字（不給就依語系） */
    allLabel?: string
    /** 允許拖曳資料夾搬到別的資料夾／根目錄（只給桌面版） */
    notebookDraggable?: boolean
  }>(),
  {
    readonly: false,
    notebookDraggable: false,
    selectedStarred: false,
    selectedUnsynced: false,
    starredCount: 0,
    unsyncedCount: -1
  }
)

const emit = defineEmits<{
  (e: 'select-all'): void
  (e: 'select-starred'): void
  (e: 'select-unsynced'): void
  (e: 'select-trash'): void
  (e: 'select-notebook', path: string): void
  (e: 'select-tag', tag: string): void
  (e: 'request-unlock', node: NotebookNode): void
  (e: 'create-notebook'): void
  (e: 'create-child-notebook', node: NotebookNode): void
  (e: 'rename-notebook', node: NotebookNode): void
  (e: 'delete-notebook', node: NotebookNode): void
  (e: 'move-note', payload: { notePaths: string[]; targetNotebook: string }): void
  (e: 'move-notebook', payload: { path: string; targetParent: string }): void
}>()

function acceptsRootNotebookDrop(e: DragEvent): boolean {
  if (!props.notebookDraggable || !isNotebookDragEvent(e)) return false
  return canDropNotebookInto(resolveNotebookDragPath(e), '')
}

const showUnsynced = computed(() => props.unsyncedCount >= 0)

const rootDropActive = ref(false)

/** 分享模式由父層指定名稱；一般情況依語系 */
const allLabelText = computed(() => props.allLabel ?? t('folder.allNotes'))

function onRootDragOver(e: DragEvent) {
  if (props.readonly || (!isNoteDragEvent(e) && !acceptsRootNotebookDrop(e))) return
  e.preventDefault()
  if (e.dataTransfer) e.dataTransfer.dropEffect = 'move'
  rootDropActive.value = true
}

function onRootDrop(e: DragEvent) {
  rootDropActive.value = false
  if (props.readonly) return
  if (acceptsRootNotebookDrop(e)) {
    e.preventDefault()
    const path = resolveNotebookDragPath(e)
    endNotebookDrag()
    emit('move-notebook', { path, targetParent: '' })
    return
  }
  if (!isNoteDragEvent(e)) return
  e.preventDefault()
  const notePaths = resolveNoteDragPaths(e)
  if (notePaths.length) emit('move-note', { notePaths, targetNotebook: '' })
}
</script>

<template>
  <div class="folder-tree select-none">
    <div class="column-scroll flex-1 min-h-0 overflow-y-scroll px-2.5 py-3 space-y-5">
      <!-- 所有筆記捷徑 -->
      <div class="space-y-1">
        <div
          class="flex items-center gap-2 px-3 py-2 rounded-lg cursor-pointer text-sm transition-colors"
          :class="
            allSelected
              ? 'bg-emerald-600 text-white font-medium shadow-xs'
              : 'text-slate-700 dark:text-zinc-200 hover:bg-slate-200/70 dark:hover:bg-zinc-800'
          "
          @click="emit('select-all')"
        >
          <Layers class="w-4 h-4 shrink-0" />
          <span class="flex-1 truncate" :title="allLabelText">{{ allLabelText }}</span>
          <span
            class="text-xs px-1.5 py-0.5 rounded-full"
            :class="
              allSelected
                ? 'bg-white/20 text-white'
                : 'bg-slate-200 dark:bg-zinc-800 text-slate-600 dark:text-zinc-400'
            "
          >
            {{ totalNotes }}
          </span>
        </div>
        <div
          class="flex items-center gap-2 px-3 py-2 rounded-lg cursor-pointer text-sm transition-colors"
          :class="
            selectedStarred
              ? 'bg-emerald-600 text-white font-medium shadow-xs'
              : 'text-slate-700 dark:text-zinc-200 hover:bg-slate-200/70 dark:hover:bg-zinc-800'
          "
          @click="emit('select-starred')"
        >
          <Star
            class="w-4 h-4 shrink-0"
            :class="selectedStarred ? 'fill-current' : ''"
          />
          <span class="flex-1 truncate">{{ t('folder.starred') }}</span>
          <span
            class="text-xs px-1.5 py-0.5 rounded-full"
            :class="
              selectedStarred
                ? 'bg-white/20 text-white'
                : 'bg-slate-200 dark:bg-zinc-800 text-slate-600 dark:text-zinc-400'
            "
          >
            {{ starredCount }}
          </span>
        </div>
        <div
          v-if="showUnsynced"
          class="flex items-center gap-2 px-3 py-2 rounded-lg cursor-pointer text-sm transition-colors"
          :class="
            selectedUnsynced
              ? 'bg-emerald-600 text-white font-medium shadow-xs'
              : 'text-slate-700 dark:text-zinc-200 hover:bg-slate-200/70 dark:hover:bg-zinc-800'
          "
          @click="emit('select-unsynced')"
        >
          <CloudOff class="w-4 h-4 shrink-0" />
          <span class="flex-1 truncate">{{ t('folder.unsynced') }}</span>
          <span
            class="text-xs px-1.5 py-0.5 rounded-full"
            :class="
              selectedUnsynced
                ? 'bg-white/20 text-white'
                : 'bg-slate-200 dark:bg-zinc-800 text-slate-600 dark:text-zinc-400'
            "
          >
            {{ unsyncedCount }}
          </span>
        </div>
      </div>

      <!-- 筆記本樹狀目錄 -->
      <div v-if="!readonly || notebooks.length > 0">
        <div
          class="root-drop flex items-center justify-between px-2.5 mb-1.5 rounded-md"
          :class="{ 'drop-active': rootDropActive }"
          :title="readonly ? undefined : t('folder.dropToRoot')"
          @dragover="onRootDragOver"
          @dragleave="rootDropActive = false"
          @drop="onRootDrop"
        >
          <div class="flex items-center gap-1.5 text-xs font-semibold uppercase tracking-wider text-slate-500 dark:text-zinc-400">
            <BookOpen class="w-3.5 h-3.5" />
            <span>{{ t('folder.notebooks') }}</span>
          </div>
          <button
            v-if="!readonly"
            type="button"
            :title="t('wb.newNotebookFolder')"
            class="p-1 rounded hover:bg-slate-200 dark:hover:bg-zinc-800 text-slate-600 dark:text-zinc-300 transition-colors"
            @click="emit('create-notebook')"
          >
            <FolderPlus class="w-3.5 h-3.5" />
          </button>
        </div>

        <div class="space-y-0.5">
          <FolderTreeNode
            v-for="nb in notebooks"
            :key="nb.path"
            :node="nb"
            :selected-path="selectedNotebook"
            :private-unlocked="privateUnlocked"
            :readonly="readonly"
            :notebook-draggable="notebookDraggable"
            @select="emit('select-notebook', $event.path)"
            @request-unlock="emit('request-unlock', $event)"
            @delete="emit('delete-notebook', $event)"
            @rename="emit('rename-notebook', $event)"
            @create-child="emit('create-child-notebook', $event)"
            @move-note="emit('move-note', $event)"
            @move-notebook="emit('move-notebook', $event)"
          />
        </div>
      </div>

      <button v-if="!readonly" type="button" class="trash-entry" :class="{ selected: trashSelected }" @click="emit('select-trash')">
        <Trash2 class="w-4 h-4 shrink-0" />
        <span class="flex-1 text-start">{{ t('ws.title.trash') }}</span>
        <span class="trash-count">{{ trashCount }}</span>
      </button>

      <!-- 標籤統計雲 -->
      <div v-if="tags.length > 0">
        <div class="flex items-center gap-1.5 px-2.5 mb-2 text-xs font-semibold uppercase tracking-wider text-slate-500 dark:text-zinc-400">
          <Hash class="w-3.5 h-3.5" />
          <span>{{ t('folder.tags', { count: tags.length }) }}</span>
        </div>
        <div class="flex flex-wrap gap-1.5 px-2">
          <button
            v-for="tag in tags"
            :key="tag.name"
            type="button"
            class="inline-flex items-center gap-1 px-2 py-0.5 rounded-md text-xs transition-colors"
            :class="
              selectedTag === tag.name
                ? 'bg-emerald-600 text-white font-medium'
                : 'bg-slate-200/75 dark:bg-zinc-800 text-slate-600 dark:text-zinc-300 hover:bg-slate-300/70 dark:hover:bg-zinc-700'
            "
            @click="emit('select-tag', tag.name)"
          >
            <span>#{{ tag.name }}</span>
            <span class="opacity-70">{{ tag.count }}</span>
          </button>
        </div>
      </div>
    </div>

    <slot name="footer" />
  </div>
</template>

<style scoped>
.folder-tree {
  height: 100%;
  min-height: 0;
  display: flex;
  flex-direction: column;
}
.column-scroll {
  overflow-y: scroll;
}
.root-drop.drop-active {
  background: rgba(5, 150, 105, 0.14);
  outline: 2px dashed #059669;
  outline-offset: 2px;
}
.trash-entry {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--ws-text, #57534e);
  font-size: 14px;
  cursor: pointer;
}
.trash-entry:hover {
  background: rgba(120, 113, 108, 0.12);
}
:global(.dark .trash-entry:hover) {
  background: rgba(255, 255, 255, 0.06);
}
.trash-entry.selected {
  background: rgba(5, 150, 105, 0.14);
  color: #047857;
  font-weight: 600;
}
:global(.dark .trash-entry.selected) {
  background: rgba(16, 185, 129, 0.2);
  color: #a7f3d0;
}
.trash-count {
  font-size: 12px;
  padding: 1px 6px;
  border-radius: 999px;
  background: rgba(120, 113, 108, 0.15);
  color: var(--ws-muted, #78716c);
}
:global(.dark .trash-count) {
  background: rgba(255, 255, 255, 0.08);
}
</style>
