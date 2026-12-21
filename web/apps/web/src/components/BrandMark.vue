<script setup lang="ts">
/**
 * GitNoteA 品牌圖示：綠色小豬。
 *
 * 與 App 圖示／Play 商店圖示是同一份設計（來源 `store/icon-pig.svg`），
 * 所以登入頁、選庫頁、工作台標題列看到的就是手機桌面那顆圖示。
 *
 * 為什麼內嵌 SVG 而不是 import 檔案：
 * - `store/` 在 Vite root（`web/apps/web`）之外，直接 import 得放寬 `server.fs.allow`。
 * - 內嵌才能跟著 Tailwind 的 `w-*`／`h-*` 縮放，也不必多發一個請求。
 * 底色用 CSS 漸層而不是 SVG 的 `<linearGradient>`：同一頁可能同時有多個實例
 * （工作台標題列＋分享錯誤卡），寫死 id 會撞在一起互相覆蓋。
 *
 * 改圖時三處要一起改：設計來源 SVG
 * （產生 PNG／ICO／ICNS／Android mipmap），以及這支元件。
 * 豬臉佔約 63% 寬度是刻意的：28px 這種小尺寸還看得出來是豬。
 */
</script>

<template>
  <span class="brand-mark block shrink-0 overflow-hidden">
    <svg viewBox="0 0 512 512" class="h-full w-full" aria-hidden="true" focusable="false">
      <!-- 耳朵（畫在頭後面；底部收在頭形內側，才像長在頭上） -->
      <path d="M168 214 C146 160 154 112 180 98 C214 114 232 152 240 190 Z" fill="#ecfdf5" />
      <path d="M344 214 C366 160 358 112 332 98 C298 114 280 152 272 190 Z" fill="#ecfdf5" />
      <path d="M180 204 C164 164 170 128 188 118 C212 132 224 162 230 190 Z" fill="#6ee7b7" />
      <path d="M332 204 C348 164 342 128 324 118 C300 132 288 162 282 190 Z" fill="#6ee7b7" />

      <!-- 頭 -->
      <ellipse cx="256" cy="296" rx="160" ry="134" fill="#ecfdf5" />

      <!-- 腮紅 -->
      <ellipse cx="160" cy="344" rx="28" ry="18" fill="#6ee7b7" opacity="0.45" />
      <ellipse cx="352" cy="344" rx="28" ry="18" fill="#6ee7b7" opacity="0.45" />

      <!-- 眼睛 -->
      <circle cx="196" cy="250" r="19" fill="#064e3b" />
      <circle cx="316" cy="250" r="19" fill="#064e3b" />
      <circle cx="190" cy="243" r="6" fill="#ffffff" opacity="0.92" />
      <circle cx="310" cy="243" r="6" fill="#ffffff" opacity="0.92" />

      <!-- 鼻子 -->
      <ellipse cx="256" cy="330" rx="70" ry="50" fill="#34d399" />
      <ellipse cx="232" cy="332" rx="10" ry="15" fill="#065f46" />
      <ellipse cx="280" cy="332" rx="10" ry="15" fill="#065f46" />
    </svg>
  </span>
</template>

<style scoped>
/* 22.5% 圓角＝App 圖示的 squircle（512 裡面 rx=115），換尺寸時比例不變 */
.brand-mark {
  background-image: linear-gradient(135deg, #34d399 0%, #10b981 55%, #047857 100%);
  border-radius: 22.5%;
}
</style>
