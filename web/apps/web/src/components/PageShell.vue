<script setup lang="ts">
/**
 * 二級頁面的共用骨架：**固定標題列 ＋ 可捲動內容**。
 *
 * 以前這三頁（設定／設定精靈／選筆記庫）都是「整頁一起捲」：
 * `h-full overflow-y-auto` 的容器裡放一張標題卡，往下滑就把「返回」一起捲走了。
 * 手機上尤其致命——清單一長，使用者只剩系統返回鍵能離開。
 *
 * 這裡把它改成最穩的 flex 版型：
 *   root  flex-col overflow-hidden   ← 自己永遠不捲
 *   header shrink-0                  ← 固定，不參與捲動
 *   main   flex-1 min-h-0 overflow-y-auto ← 唯一可捲動的區域
 *
 * 為什麼不用 `sticky top-0`：sticky 要靠父層的捲動容器計算位置，內容高度／
 * Transform／overflow 任一條件變化都會讓它「黏不住」或把點擊事件吃掉
 * （`AdminSettingsView` 之前就踩過：sticky 標題列滾動時按鈕點不到）。
 * 直接把標題列移出捲動流，這些問題一律不存在。
 *
 * `headerVariant`：
 * - `bar`（預設）＝ 固定 56px 細標題列，適合「返回＋頁名」這種單純標頭（設定頁、精靈）。
 * - `panel` ＝ 標頭高度由內容決定，適合要塞進卡片式標頭（選筆記庫：品牌、帳號、多顆動作鈕）。
 */
withDefaults(
  defineProps<{
    /** 內容與標頭的最大寬度：`narrow` 給單欄表單（max-w-2xl），`wide` 給清單頁（max-w-5xl）。 */
    width?: 'narrow' | 'wide'
    /** 標頭的呈現方式，見上方說明。 */
    headerVariant?: 'bar' | 'panel'
  }>(),
  { width: 'narrow', headerVariant: 'bar' }
)
</script>

<template>
  <div
    class="h-full w-full min-w-0 flex flex-col overflow-hidden bg-slate-100 dark:bg-zinc-950 text-slate-800 dark:text-zinc-100"
  >
    <header
      class="shrink-0 min-w-0 bg-white dark:bg-zinc-900 border-b border-slate-200 dark:border-zinc-800"
    >
      <!-- bar：固定 56px；panel：高度隨內容（卡片式標頭）。兩者都吃同一個寬度上限。 -->
      <div
        class="mx-auto w-full min-w-0"
        :class="[
          width === 'wide' ? 'max-w-5xl' : 'max-w-2xl',
          headerVariant === 'bar'
            ? 'h-14 px-2 sm:px-6 flex items-center gap-2'
            : 'px-3 sm:px-6 py-2.5'
        ]"
      >
        <slot name="header" />
      </div>
    </header>

    <!-- overflow-x 必須 hidden：RTL 時子層略寬會從 inline-start 裁錯邊，看起來像整頁被推歪。 -->
    <main class="flex-1 min-h-0 min-w-0 overflow-y-auto overflow-x-hidden overscroll-contain">
      <div
        class="mx-auto w-full min-w-0 px-4 sm:px-6 py-4 sm:py-6"
        :class="width === 'wide' ? 'max-w-5xl' : 'max-w-2xl'"
      >
        <slot />
      </div>
    </main>
  </div>
</template>
