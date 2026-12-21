<script setup lang="ts">
import { computed } from 'vue'
import {
  NConfigProvider,
  NMessageProvider,
  NDialogProvider,
  darkTheme,
  zhTW,
  dateZhTW,
  arDZ,
  dateArDZ,
  enUS,
  dateEnUS,
  unstableSelectRtl,
  unstableInputRtl,
  unstableButtonRtl,
  unstableDialogRtl,
  unstableDrawerRtl,
  unstableMessageRtl,
  unstableScrollbarRtl,
  unstableSpaceRtl,
  unstableTagRtl,
  unstablePopoverRtl
} from 'naive-ui'
import { isRtl, locale } from '@/i18n'
import { useSessionStore } from '@/stores/session'
import { isMobileApp } from '@/platform'
import { useKeyboardInset } from '@/composables/useKeyboardInset'
import { useForegroundResume } from '@/composables/useForegroundResume'
import AndroidBackHost from '@/components/AndroidBackHost.vue'

const session = useSessionStore()
const naiveTheme = computed(() => (session.isDark ? darkTheme : null))

/** Naive 內建文案／日期：ar 走 arDZ；其餘非 zh 先用 en（與先前行為一致，避免全站硬編 zhTW）。 */
const naiveLocale = computed(() => {
  if (locale.value === 'ar') return arDZ
  if (locale.value === 'zh-TW' || locale.value === 'zh-CN') return zhTW
  return enUS
})
const naiveDateLocale = computed(() => {
  if (locale.value === 'ar') return dateArDZ
  if (locale.value === 'zh-TW' || locale.value === 'zh-CN') return dateZhTW
  return dateEnUS
})

const naiveRtl = computed(() =>
  isRtl.value
    ? [
        unstableSelectRtl,
        unstableInputRtl,
        unstableButtonRtl,
        unstableDialogRtl,
        unstableDrawerRtl,
        unstableMessageRtl,
        unstableScrollbarRtl,
        unstableSpaceRtl,
        unstableTagRtl,
        unstablePopoverRtl
      ]
    : undefined
)

// 行動端鍵盤「讓位」（adjustNothing 下 WebView 不會自己縮）；桌面上不啟用。
// 前景恢復：背景過久後本機 API 可能已死，需清快取並重抓。
if (isMobileApp()) {
  useKeyboardInset()
  useForegroundResume()
}
</script>

<template>
  <NConfigProvider
    :theme="naiveTheme"
    :locale="naiveLocale"
    :date-locale="naiveDateLocale"
    :rtl="naiveRtl"
  >
    <NDialogProvider>
      <NMessageProvider>
        <AndroidBackHost />
        <RouterView />
      </NMessageProvider>
    </NDialogProvider>
  </NConfigProvider>
</template>
