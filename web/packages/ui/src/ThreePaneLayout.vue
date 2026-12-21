<script setup lang="ts">
import { computed } from 'vue'
import { useBreakpoints, breakpointsTailwind } from '@vueuse/core'
import { Splitpanes, Pane } from 'splitpanes'
import 'splitpanes/dist/splitpanes.css'
import { NDrawer, NDrawerContent } from 'naive-ui'
import { isRtl } from '@webnote/i18n'

const props = withDefaults(
  defineProps<{
    sidebarCollapsed?: boolean
    mobileDrawerOpen?: boolean
    mobileShowDetail?: boolean
    leftSize?: number
    middleSize?: number
  }>(),
  {
    sidebarCollapsed: false,
    mobileDrawerOpen: false,
    mobileShowDetail: false,
    leftSize: 20,
    middleSize: 27
  }
)

const emit = defineEmits<{
  (e: 'update:mobileDrawerOpen', val: boolean): void
}>()

const breakpoints = useBreakpoints(breakpointsTailwind)
const isWide = breakpoints.greaterOrEqual('md')
/**
 * md（768px）：小平板橫向起用三欄；直向手機／窄窗仍走抽屜＋單欄。
 * 行動殼層（Android／iOS）一律單欄：手機橫向寬度常 ≥768，三欄會把詳情擠成
 * 空白右欄，看起來像「點了筆記卻只要我從左側選」。
 */
const isMobileShell =
  typeof window !== 'undefined' &&
  ((window as Window & { __WEBNOTE_MOBILE__?: boolean }).__WEBNOTE_MOBILE__ === true ||
    /Android|iPhone|iPad|iPod/i.test(window.navigator?.userAgent ?? ''))
const isDesktop = computed(() => !isMobileShell && isWide.value)

const rightSize = computed(() => {
  const left = props.sidebarCollapsed ? 0 : props.leftSize
  return Math.max(30, 100 - left - props.middleSize)
})

/** 側欄抽屜貼在 inline-start（LTR 左／RTL 右） */
const drawerPlacement = computed(() => (isRtl.value ? 'right' : 'left'))
</script>

<template>
  <div class="app-shell bg-slate-50 dark:bg-zinc-950">
    <slot name="topbar" />

    <!-- Desktop: 可自由拖拉寬度的三欄式佈局 (Evernote / Synology Note 風格) -->
    <div v-if="isDesktop" class="app-body">
      <Splitpanes class="webnote-splitpanes">
        <Pane
          v-if="!sidebarCollapsed"
          :size="leftSize"
          :min-size="15"
          :max-size="32"
          class="border-e border-stone-200/80 dark:border-zinc-800 ws-sidebar"
        >
          <div class="pane-scroll">
            <slot name="sidebar" />
          </div>
        </Pane>

        <Pane
          :size="middleSize"
          :min-size="18"
          :max-size="45"
          class="border-e border-stone-200/80 dark:border-zinc-800 ws-list"
        >
          <div class="pane-scroll">
            <slot name="list" />
          </div>
        </Pane>

        <Pane
          :size="rightSize"
          :min-size="35"
          class="bg-white dark:bg-zinc-950"
        >
          <div class="pane-scroll">
            <slot name="detail" />
          </div>
        </Pane>
      </Splitpanes>
    </div>

    <!-- Mobile / Tablet RWD: 抽屜式導覽 + 列表/內容單欄切換 -->
    <div v-else class="app-body relative">
      <NDrawer
        :show="mobileDrawerOpen"
        :width="280"
        :placement="drawerPlacement"
        @update:show="emit('update:mobileDrawerOpen', $event)"
      >
        <NDrawerContent :native-scrollbar="false" body-content-style="padding: 0;">
          <slot name="sidebar" />
        </NDrawerContent>
      </NDrawer>

      <div v-show="!mobileShowDetail" class="pane-scroll pane-fill bg-white dark:bg-zinc-900">
        <slot name="list" />
      </div>

      <div v-show="mobileShowDetail" class="pane-scroll pane-fill bg-white dark:bg-zinc-950">
        <slot name="detail" />
      </div>
    </div>
  </div>
</template>

<style>
.app-shell {
  /* 用 100% 而非 100dvh／100vw：#app 已經扣掉安全區域 padding，
     再用視窗單位會多出「狀態列＋導覽列」的高度，被 overflow:hidden 裁掉，
     造成畫面底部約 24–48px 的內容永遠看不到。 */
  height: 100%;
  width: 100%;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
.app-body {
  flex: 1 1 auto;
  min-height: 0;
  min-width: 0;
  display: flex;
  overflow: hidden;
}
.webnote-splitpanes {
  flex: 1 1 auto;
  width: 100%;
  height: 100%;
  min-height: 0;
}
.webnote-splitpanes .splitpanes__pane {
  overflow: hidden !important;
  min-width: 0;
  min-height: 0;
}
.pane-scroll {
  height: 100%;
  min-height: 0;
  min-width: 0;
  overflow: hidden;
  display: flex;
  flex-direction: column;
}
.pane-scroll > * {
  flex: 1 1 auto;
  min-height: 0;
  min-width: 0;
}
/*
 * 行動端單欄：抽屜關著時畫面上只有一個 .pane-scroll，它必須吃滿寬度。
 * 它只是 .app-body（flex）的 flex item，沒有寫 flex／width，預設等於
 * `flex: 0 1 auto`，也就是「寬度由內容的 max-content 決定、不夠才收縮」。
 * 實測就會出現同一支 App 兩種寬度：剛建立、只有一則短筆記的筆記庫清單
 * 只佔 243px（視窗 281px），右邊留一條 shell 底色；筆記標題長的庫被內容撐滿，
 * 看起來卻是正常的。
 * 這裡把 basis 設 0 並補上 width，讓單欄寬度與內容無關。
 */
.app-body > .pane-fill {
  flex: 1 1 0%;
  width: 100%;
}
.webnote-splitpanes.splitpanes--vertical > .splitpanes__splitter {
  width: 4px;
  background-color: transparent;
  transition: background-color 0.15s ease;
  position: relative;
}
.webnote-splitpanes.splitpanes--vertical > .splitpanes__splitter:hover,
.webnote-splitpanes.splitpanes--vertical > .splitpanes__splitter:active {
  background-color: rgba(16, 185, 129, 0.45);
}
</style>
