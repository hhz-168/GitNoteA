/**
 * 行動端「分享 PDF」的分頁驅動腳本。
 *
 * 送給 Android 原生（`MainActivity.PdfDriverBridge`）在離屏 WebView 裡執行。原生只提供
 * 三個原始操作 `begin` / `capture` / `finish`，分頁判斷（內容多高、一頁多高、`body`
 * 往上推多少）全在這支腳本裡——這樣調整分頁不必重編 APK：把整段字串透過 CDP 丟給
 * `GitNoteAFiles.sharePdfWithDriver(html, name, driver)` 就能立刻重跑。
 *
 * 幾個數字必須與原生一致（原生那份在 `MainActivity` 的 `PAGE_WIDTH_CSS` 等常數）：
 * - `PAGE_H = 1123`：A4 在 96dpi 下的 CSS 高度，也是原生 `view.layout()` 的高度；
 * - `PDF.begin(595, 845…)`：PDF 頁面點數（A4 = 595×842 pt）。
 *
 * 為什麼用 `body.scrollHeight` 而不是 `documentElement.scrollHeight`：後者會被夾在
 * 視窗高度（短筆記永遠回報 1123），拿去算頁數會在短筆記上多出一頁空白。扣 8px 是
 * 容差，避免「內容剛好等於一個視窗」時多切一頁。
 *
 * 換頁只能改版面：`View.scrollTo()`／`window.scrollTo()` 對從未上屏的 WebView 不會
 * 反映在 `draw()` 的輸出（實測 10 頁全是同一張圖），所以用負的 `marginTop` 推內容。
 */
export const PDF_SHARE_DRIVER = String.raw`(async () => {
  const PAGE_H = 1123;
  const body = document.body;
  const height = Math.max(body.scrollHeight || 0, body.offsetHeight || 0, 1);
  const pages = Math.max(1, Math.ceil((height - 8) / PAGE_H));
  PDF.log('content=' + height + ' pages=' + pages + ' bodyWidth=' + body.clientWidth);
  PDF.begin(595, 842);
  for (let i = 0; i < pages; i++) {
    body.style.marginTop = (-i * PAGE_H) + 'px';
    await PDF.capture();
  }
  PDF.finish();
})().catch((e) => PDF.fail(e && e.message ? e.message : String(e)));`
