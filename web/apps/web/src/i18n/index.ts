/**
 * App 端的 i18n 入口：實作已抽到 `@webnote/i18n`。
 *
 * 為什麼要抽出去：`@webnote/ui`（筆記卡片清單、資料夾樹、命令面板…）與
 * `@webnote/editor`（編輯器工具列）也在 `web/packages/` 底下，它們不能 import
 * app 的 `@/` 別名，但又必須共用**同一個** `locale` ref——否則切換語系時
 * 只有 app 自己的元件會重繪，套件裡的按鈕仍是舊語言。
 *
 * 這裡保留一層 re-export，呼叫端（`@/i18n`）完全不用改。
 */
export * from '@webnote/i18n'
