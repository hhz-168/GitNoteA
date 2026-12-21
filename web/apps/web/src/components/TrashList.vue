<script setup lang="ts">
import type { TrashItem } from '@webnote/shared-types'
import { FileText, Folder, Image as ImageIcon, Undo2 } from 'lucide-vue-next'
import { t } from '@/i18n'

defineProps<{
  title: string
  items: TrashItem[]
  loading: boolean
  canGoUp: boolean
  selectedPath: string
}>()

const emit = defineEmits<{
  (e: 'open', item: TrashItem): void
  (e: 'restore', item: TrashItem): void
  (e: 'up'): void
  (e: 'empty'): void
}>()

function kindLabel(kind: TrashItem['kind']) {
  if (kind === 'folder') return t('trash.kind.folder')
  if (kind === 'note') return t('trash.kind.note')
  if (kind === 'image') return t('trash.kind.image')
  if (kind === 'pdf') return t('trash.kind.pdf')
  return t('trash.kind.file')
}
</script>

<template>
  <div class="trash-list">
    <div class="trash-list__head">
      <button v-if="canGoUp" type="button" class="up" @click="emit('up')">{{ t('trash.up') }}</button>
      <h2>{{ title }}</h2>
      <span>{{ t('trash.count', { count: items.length }) }}</span>
      <button
        v-if="!canGoUp && items.length > 0"
        type="button"
        class="empty-btn"
        :title="t('trash.emptyTitle')"
        @click="emit('empty')"
      >
        {{ t('trash.emptyAction') }}
      </button>
    </div>
    <div v-if="loading" class="trash-list__empty">{{ t('trash.loading') }}</div>
    <div v-else-if="items.length === 0" class="trash-list__empty">{{ t('trash.isEmpty') }}</div>
    <div v-else class="trash-list__body">
      <div
        v-for="item in items"
        :key="item.path"
        class="trash-row"
        :class="{ selected: selectedPath === item.path }"
      >
        <button type="button" class="trash-row__main" @click="emit('open', item)">
          <Folder v-if="item.kind === 'folder'" class="icon" />
          <ImageIcon v-else-if="item.kind === 'image'" class="icon" />
          <FileText v-else class="icon" />
          <span class="text">
            <span class="name">{{ item.name }}</span>
            <span v-if="item.originalPath" class="origin" :title="item.originalPath">
              {{ t('trash.origin', { path: item.originalPath }) }}
            </span>
          </span>
          <span class="kind">{{ kindLabel(item.kind) }}</span>
        </button>
        <button
          v-if="item.restorable"
          type="button"
          class="restore-btn"
          :title="t('trash.restoreTitle')"
          @click="emit('restore', item)"
        >
          <Undo2 class="restore-icon" />
          <span>{{ t('trash.restore') }}</span>
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.trash-list {
  height: 100%;
  min-height: 0;
  display: flex;
  flex-direction: column;
}
.trash-list__head {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 12px 14px 8px;
}
.trash-list__head h2 {
  margin: 0;
  flex: 1;
  font-size: 16px;
}
.trash-list__head span,
.kind {
  color: #78716c;
  font-size: 12px;
}
.empty-btn {
  border: 1px solid rgba(225, 29, 72, 0.4);
  border-radius: 6px;
  padding: 3px 8px;
  background: transparent;
  color: #be123c;
  font-size: 12px;
  cursor: pointer;
}
.empty-btn:hover {
  background: #e11d48;
  color: #fff;
}
.up {
  border: 0;
  background: transparent;
  color: #047857;
  cursor: pointer;
  font-size: 13px;
}
.trash-list__empty {
  padding: 24px 14px;
  color: #78716c;
  font-size: 14px;
}
.trash-list__body {
  flex: 1;
  min-height: 0;
  overflow-y: scroll;
  padding: 0 8px 12px;
}
.trash-row {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 2px 6px 2px 0;
  border-radius: 8px;
}
.trash-row__main {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px;
  border: 0;
  background: transparent;
  text-align: start;
  cursor: pointer;
}
.text {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.origin {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 12px;
  color: #78716c;
}
.restore-btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
  border: 1px solid rgba(5, 150, 105, 0.4);
  border-radius: 6px;
  padding: 3px 8px;
  background: transparent;
  color: #047857;
  font-size: 12px;
  cursor: pointer;
}
.restore-btn:hover {
  background: #059669;
  color: #fff;
}
.restore-icon {
  width: 13px;
  height: 13px;
}
.trash-row:hover,
.trash-row.selected {
  background: rgba(5, 150, 105, 0.1);
}
.icon {
  width: 16px;
  height: 16px;
  flex-shrink: 0;
  color: #78716c;
}
.name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 14px;
  color: #292524;
}
</style>
