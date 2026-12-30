<script setup lang="ts">
/**
 * GitNoteA 品牌圖示：綠底豬＋筆記紙（十二生肖家族）。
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
 */
</script>

<template>
  <span class="brand-mark block shrink-0 overflow-hidden">
    <svg viewBox="0 0 512 512" class="h-full w-full" aria-hidden="true" focusable="false">
      <polygon points="113,174 133,61 225,123" fill="#fffdf8" />
      <polygon points="399,174 379,61 287,123" fill="#fffdf8" />
      <polygon points="141,148 154,92 205,128" fill="#ffb7c5" />
      <polygon points="371,148 358,92 307,128" fill="#ffb7c5" />
      <ellipse cx="256" cy="287" rx="184" ry="174" fill="#fffdf8" />
      <ellipse cx="179" cy="225" rx="19" ry="24" fill="#232028" />
      <ellipse cx="333" cy="225" rx="19" ry="24" fill="#232028" />
      <ellipse cx="256" cy="348" rx="82" ry="61" fill="#ffcedc" />
      <ellipse cx="230" cy="349" rx="13" ry="19" fill="#dc5a82" />
      <ellipse cx="282" cy="349" rx="13" ry="19" fill="#dc5a82" />
      <rect x="174" y="399" width="164" height="108" rx="15" fill="#ffffff" stroke="#b4c8be" stroke-width="6" />
      <line x1="205" y1="433" x2="307" y2="433" stroke="#10966e" stroke-width="10" />
      <line x1="205" y1="453" x2="307" y2="453" stroke="#10966e" stroke-width="10" />
      <line x1="205" y1="474" x2="271" y2="474" stroke="#10966e" stroke-width="10" />
    </svg>
  </span>
</template>

<style scoped>
/* 23% 圓角＝App 圖示的 squircle，換尺寸時比例不變 */
.brand-mark {
  background-image: linear-gradient(135deg, #48cfa0 0%, #10966e 100%);
  border-radius: 23%;
}
</style>
