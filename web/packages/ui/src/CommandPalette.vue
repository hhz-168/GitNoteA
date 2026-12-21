<script setup lang="ts">
import { ref, computed, watch, nextTick, onBeforeUnmount } from 'vue'
import type { SearchHit } from '@webnote/shared-types'
import { NSpin } from 'naive-ui'
import { FileText, Lock, CornerDownLeft } from 'lucide-vue-next'
import { t } from '@webnote/i18n'

// 搜尋輸入框由外部（標頭）提供；這個元件只負責結果面板與鍵盤選取
const props = defineProps<{
  show: boolean
  query: string
  results: SearchHit[]
  loading?: boolean
  hiddenPrivateCount?: number
  /** 面板會貼在這個元素（搜尋框）的正下方；搜尋框內的點擊不會關閉面板 */
  anchor?: HTMLElement | null
  /** 面板的左緣與寬度對齊這個元素（例如左側筆記本欄），只蓋住目錄不擋清單與編輯器 */
  alignTo?: HTMLElement | null
  /** 有值時表示搜尋被限制在某個範圍內（例如分享閱讀），會在面板顯示範圍提示 */
  scopeLabel?: string
}>()

const emit = defineEmits<{
  (e: 'update:show', val: boolean): void
  (e: 'select', hit: SearchHit): void
  (e: 'request-unlock'): void
}>()

const panelRef = ref<HTMLElement | null>(null)
const activeIndex = ref(0)
const pickedPath = ref('')
const panelPos = ref({ top: 64, left: 8, width: 640 })

const statusText = computed(() => {
  const scope = props.scopeLabel
  if (!props.query.trim()) {
    return scope ? t('palette.scopeHint', { scope }) : t('palette.start')
  }
  if (props.loading && props.results.length === 0) return t('palette.searching')
  return scope
    ? t('palette.foundIn', { scope, count: props.results.length })
    : t('palette.found', { count: props.results.length })
})

function updatePosition() {
  const vw = window.innerWidth
  const rect = props.anchor?.getBoundingClientRect()
  // alignTo 不可見時（例如側欄收合或手機抽屜）改用搜尋框的範圍
  const alignRect = props.alignTo?.getBoundingClientRect()
  const base = alignRect && alignRect.width > 0 ? alignRect : rect
  const width = Math.min(Math.max(base?.width ?? 0, 240), 720, vw - 16)
  let left = base ? base.left : (vw - width) / 2
  left = Math.max(8, Math.min(left, vw - width - 8))
  panelPos.value = { top: rect ? rect.bottom + 6 : 64, left, width }
}

const panelStyle = computed(() => ({
  top: `${panelPos.value.top}px`,
  left: `${panelPos.value.left}px`,
  width: `${panelPos.value.width}px`
}))

function close() {
  emit('update:show', false)
  // 關閉時一併移開搜尋框焦點，避免使用者以為還在搜尋
  const input = props.anchor?.querySelector('input')
  input?.blur()
}

// 點面板與搜尋框以外的地方才關閉；點搜尋結果不會關閉
function onOutsidePointerDown(e: PointerEvent) {
  const target = e.target as Node | null
  if (!target) return
  if (panelRef.value?.contains(target)) return
  if (props.anchor?.contains(target)) return
  close()
}

function onWindowKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    close()
  }
}

function attach() {
  window.addEventListener('pointerdown', onOutsidePointerDown, true)
  window.addEventListener('keydown', onWindowKeydown)
  window.addEventListener('resize', updatePosition)
}

function detach() {
  window.removeEventListener('pointerdown', onOutsidePointerDown, true)
  window.removeEventListener('keydown', onWindowKeydown)
  window.removeEventListener('resize', updatePosition)
}

watch(
  () => props.show,
  (val) => {
    if (val) {
      activeIndex.value = 0
      pickedPath.value = ''
      updatePosition()
      attach()
    } else {
      detach()
    }
  },
  { immediate: true }
)

watch(
  () => [props.anchor, props.alignTo],
  () => {
    if (props.show) updatePosition()
  }
)

onBeforeUnmount(detach)

watch(
  () => props.results,
  () => {
    activeIndex.value = 0
  }
)

// 鍵盤移動時讓高亮的列保持在可視範圍內
watch(activeIndex, async (idx) => {
  await nextTick()
  panelRef.value?.querySelector<HTMLElement>(`[data-idx="${idx}"]`)?.scrollIntoView({ block: 'nearest' })
})

function pick(hit: SearchHit) {
  pickedPath.value = hit.path
  emit('select', hit)
}

/**
 * 由標頭搜尋框轉交的鍵盤事件：↑↓ 切換結果、Enter 定位。
 * 回傳 true 表示已處理。
 */
function handleKey(e: KeyboardEvent): boolean {
  if (!props.show) return false
  if (e.key === 'ArrowDown') {
    e.preventDefault()
    if (props.results.length > 0) {
      activeIndex.value = (activeIndex.value + 1) % props.results.length
    }
    return true
  }
  if (e.key === 'ArrowUp') {
    e.preventDefault()
    if (props.results.length > 0) {
      activeIndex.value = (activeIndex.value - 1 + props.results.length) % props.results.length
    }
    return true
  }
  if (e.key === 'Enter') {
    const picked = props.results[activeIndex.value]
    if (picked) {
      e.preventDefault()
      pick(picked)
      return true
    }
  }
  return false
}

defineExpose({ handleKey })
</script>

<template>
  <Teleport to="body">
    <div
      v-if="show"
      ref="panelRef"
      class="cp-panel bg-white dark:bg-zinc-900 border border-slate-200 dark:border-zinc-800"
      :style="panelStyle"
    >
      <div class="flex items-center justify-between gap-3 px-4 py-2 border-b border-slate-200 dark:border-zinc-800 text-xs text-slate-400 dark:text-zinc-500">
        <span class="flex items-center gap-2 min-w-0">
          <NSpin v-if="loading" size="small" />
          <span
            v-if="scopeLabel"
            class="shrink-0 px-1.5 py-0.5 rounded bg-emerald-500/12 text-emerald-700 dark:text-emerald-300 font-medium"
            :title="t('palette.scopeOnlyTip', { scope: scopeLabel })"
          >{{ t('palette.scopeOnly') }}</span>
          <span class="truncate">{{ statusText }}</span>
        </span>
        <span class="hidden sm:inline shrink-0">{{ t('palette.keyHints') }}</span>
      </div>

      <div class="cp-results divide-y divide-slate-100 dark:divide-zinc-800/70">
        <div
          v-if="!query.trim()"
          class="py-8 text-center text-xs text-slate-400 dark:text-zinc-500"
        >
          <template v-if="scopeLabel">
            {{ t('palette.scopePlaceholder', { scope: scopeLabel ?? '' }) }}
          </template>
          <template v-else>
            {{ t('palette.placeholder') }}
          </template>
        </div>

        <button
          v-if="query.trim() && (hiddenPrivateCount ?? 0) > 0"
          type="button"
          class="w-full px-4 py-2.5 text-start text-xs bg-amber-500/10 text-amber-700 dark:text-amber-300 hover:bg-amber-500/15"
          @mousedown.prevent
          @click="emit('request-unlock')"
        >
          {{ t('palette.hiddenPrivate', { count: hiddenPrivateCount ?? 0 }) }}
        </button>

        <div
          v-else-if="query.trim() && !loading && results.length === 0"
          class="py-8 text-center text-sm text-slate-400 dark:text-zinc-500"
        >
          <template v-if="scopeLabel">
            {{ t('palette.emptyInScope', { scope: scopeLabel ?? '', query }) }}
          </template>
          <template v-else>
            {{ t('palette.empty', { query }) }}
          </template>
        </div>

        <div
          v-for="(hit, idx) in results"
          :key="hit.path"
          :data-idx="idx"
          class="px-4 py-3 cursor-pointer transition-colors"
          :class="
            hit.path === pickedPath
              ? 'bg-amber-50 dark:bg-amber-950/30'
              : idx === activeIndex
                ? 'bg-emerald-50 dark:bg-emerald-950/40'
                : 'hover:bg-slate-50 dark:hover:bg-zinc-800/50'
          "
          @mouseenter="activeIndex = idx"
          @mousedown.prevent
          @click="pick(hit)"
        >
          <div class="flex items-center justify-between gap-2">
            <div class="flex items-center gap-2 min-w-0">
              <Lock v-if="hit.isPrivate" class="w-4 h-4 text-amber-500 shrink-0" />
              <FileText v-else class="w-4 h-4 text-emerald-600 dark:text-emerald-400 shrink-0" />
              <span class="font-medium text-sm text-slate-800 dark:text-zinc-100 truncate">
                {{ hit.title }}
              </span>
            </div>

            <div class="flex items-center gap-2 shrink-0 text-xs text-slate-400">
              <!-- 內文命中次數：窄螢幕（手機）時 whitespace-nowrap 避免換行，標題優先縮短 -->
              <span
                v-if="(hit.matchCount ?? 0) > 0"
                class="whitespace-nowrap px-1.5 py-0.5 rounded bg-emerald-100 text-emerald-700 dark:bg-emerald-900/50 dark:text-emerald-300 font-medium"
                data-testid="palette-match-count"
              >{{ t('palette.matchCount', { count: hit.matchCount ?? 0 }) }}</span>
              <span class="px-1.5 py-0.5 rounded bg-slate-100 dark:bg-zinc-800 truncate max-w-[9rem]">{{ hit.notebook || t('palette.root') }}</span>
              <CornerDownLeft v-if="idx === activeIndex" class="w-3.5 h-3.5 text-emerald-500" />
            </div>
          </div>

          <!-- FTS5 安全高亮摘要片段 -->
          <p
            v-if="hit.snippet"
            class="mt-1 text-xs text-slate-500 dark:text-zinc-400 line-clamp-2 webnote-search-snippet"
            v-html="hit.snippet"
          />
        </div>
      </div>
    </div>
  </Teleport>
</template>

<style>
.cp-panel {
  position: fixed;
  z-index: 4000;
  border-radius: 12px;
  overflow: hidden;
  box-shadow: 0 18px 50px rgba(20, 16, 12, 0.28);
}
.cp-results {
  max-height: 46vh;
  overflow-y: auto;
}
.webnote-search-snippet mark {
  background-color: rgba(16, 185, 129, 0.25);
  color: inherit;
  font-weight: 600;
  padding: 0 2px;
  border-radius: 2px;
}
</style>
