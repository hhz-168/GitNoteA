<script setup lang="ts">
/**
 * 掛在 NMessageProvider 內：才能用 useMessage 做「再按一次離開」提示，
 * 並註冊系統返回的底層 handler。
 */
import { onBeforeUnmount, onMounted } from 'vue'
import { useRouter } from 'vue-router'
import { useMessage } from 'naive-ui'
import { isMobileApp } from '@/platform'
import { t } from '@/i18n'
import {
  consumeDoubleBackToExit,
  installAndroidBackBridge,
  pressEscape,
  pushAndroidBackHandler,
  setAndroidExitPrompt
} from '@/composables/useAndroidBack'

const router = useRouter()
const message = useMessage()

let stopAndroidBack: (() => void) | undefined

onMounted(() => {
  if (!isMobileApp()) return
  installAndroidBackBridge()
  setAndroidExitPrompt((text) => {
    message.info(text, { duration: 2000 })
  })
  /*
   * 這一層註冊得最早（App 根節點），因此排在最後面跑：頁面自己的 handler
   * 都先有機會接。Naive 的對話框／下拉已由 `runAndroidBackHandlers` 統一先關，
   * 這裡不再重複判定。
   */
  stopAndroidBack = pushAndroidBackHandler(() => {
    if (
      document.querySelector('[data-android-back-layer="editor-upload"]') ||
      document.querySelector('[data-android-back-layer="editor-more"]')
    ) {
      pressEscape()
      return true
    }
    if (
      document.querySelector('[data-android-back-layer="image-zoom"]') ||
      document.querySelector('.preview-mask')
    ) {
      pressEscape()
      return true
    }
    const name = String(router.currentRoute.value.name ?? '')
    if (name === 'desktop-settings' || name === 'shares') {
      void router.replace('/')
      return true
    }
    // 其餘頁面若沒有更上層 handler：再按一次離開
    return consumeDoubleBackToExit(t('common.pressAgainToExit'))
  })
})

onBeforeUnmount(() => {
  stopAndroidBack?.()
  setAndroidExitPrompt(null)
})
</script>

<template>
  <!-- 無 UI，只掛生命週期 -->
</template>
