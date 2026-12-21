<script setup lang="ts">
import { computed, ref } from 'vue'
import type { ShareInfo } from '@webnote/shared-types'
import { Check, FileText, FolderTree, Search } from 'lucide-vue-next'
import { t } from '@/i18n'

const props = withDefaults(
  defineProps<{
    items: ShareInfo[]
    loading?: boolean
    /** 目前所在的分享 id，會打勾 */
    activeId?: string
    /** 空清單時的提示文字；未提供則空清單不顯示任何內容 */
    emptyHint?: string
  }>(),
  { loading: false, activeId: '', emptyHint: '' }
)

const emit = defineEmits<{
  (e: 'select', id: string): void
}>()

/** 清單很長才顯示搜尋框，短清單不佔空間 */
const SEARCH_THRESHOLD = 6

const keyword = ref('')

const showSearch = computed(() => props.items.length > SEARCH_THRESHOLD)

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  if (!kw) return props.items
  return props.items.filter(
    (s) => s.targetPath.toLowerCase().includes(kw) || s.targetPath.split('/').pop()?.toLowerCase().includes(kw)
  )
})

/** 分組：目錄分享（可遞迴閱讀整本）與單篇筆記分享，語意差很多，混在一起很難掃。 */
const groups = computed(() => {
  const notebooks = filtered.value.filter((s) => s.targetType === 'notebook')
  const notes = filtered.value.filter((s) => s.targetType === 'note')
  return [
    { key: 'notebook', label: t('share.space.groupNotebook'), icon: FolderTree, items: notebooks },
    { key: 'note', label: t('share.space.groupNote'), icon: FileText, items: notes }
  ].filter((g) => g.items.length > 0)
})
</script>

<template>
  <div>
    <div v-if="showSearch" class="px-2.5 pb-2">
      <div
        class="flex items-center gap-1.5 px-2 py-1 rounded-lg bg-slate-100 dark:bg-zinc-800/80 border border-slate-200/70 dark:border-zinc-700"
      >
        <Search class="w-3 h-3 text-slate-400 shrink-0" />
        <input
          v-model="keyword"
          type="text"
          :placeholder="t('share.space.filterPlaceholder')"
          class="flex-1 min-w-0 bg-transparent outline-none text-[11px] text-slate-700 dark:text-zinc-200 placeholder:text-slate-400"
        />
      </div>
    </div>

    <div class="max-h-[min(58vh,24rem)] overflow-y-auto">
      <div
        v-if="loading && items.length === 0"
        class="px-3 py-3 text-center text-[11px] text-slate-400"
      >
        {{ t('share.space.loading') }}
      </div>
      <div
        v-else-if="items.length === 0 && emptyHint"
        class="px-3 py-4 text-center text-xs text-slate-400"
      >
        {{ emptyHint }}
      </div>
      <div v-else-if="filtered.length === 0" class="px-3 py-4 text-center text-xs text-slate-400">
        {{ t('share.space.noMatch', { keyword }) }}
      </div>

      <template v-for="g in groups" :key="g.key">
        <div
          class="sticky top-0 z-[1] px-3 py-1 text-[10px] font-semibold tracking-wide text-slate-400 bg-white/95 dark:bg-zinc-900/95 backdrop-blur"
        >
          {{ g.label }} ({{ g.items.length }})
        </div>
        <button
          v-for="s in g.items"
          :key="s.id"
          type="button"
          class="w-full px-3 py-2 flex items-start gap-2 text-start text-xs hover:bg-slate-50 dark:hover:bg-zinc-800/80 cursor-pointer transition-colors"
          :class="{ 'bg-emerald-500/[0.08]': s.id === activeId }"
          :title="s.targetPath"
          @click="emit('select', s.id)"
        >
          <Check
            class="w-3.5 h-3.5 mt-0.5 shrink-0"
            :class="s.id === activeId ? 'text-emerald-600' : 'text-transparent'"
          />
          <div class="min-w-0 flex-1">
            <div class="truncate font-medium text-slate-800 dark:text-zinc-100">
              {{ s.targetPath.split('/').filter(Boolean).pop() || s.targetPath }}
            </div>
            <div class="text-[10px] text-slate-400 mt-0.5 truncate">
              {{ s.targetPath.split('/').slice(0, -1).join(' / ') || t('note.rootNotebook') }} ·
              {{ t('note.readOnly') }}
            </div>
          </div>
        </button>
      </template>
    </div>
  </div>
</template>
