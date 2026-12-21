package com.houzin.webnote

import android.content.ClipData
import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.content.pm.ResolveInfo
import android.content.res.Configuration
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.Handler
import android.os.Looper
import android.print.PrintAttributes
import android.print.PrintManager
import android.provider.MediaStore
import android.util.Log
import android.view.KeyEvent
import android.webkit.JavascriptInterface
import android.webkit.WebView
import android.widget.Toast
import android.window.OnBackInvokedCallback
import android.window.OnBackInvokedDispatcher
import androidx.activity.OnBackPressedCallback
import androidx.activity.enableEdgeToEdge
import androidx.annotation.StringRes
import androidx.core.content.FileProvider
import androidx.core.view.ViewCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import mobile.Mobile
import java.util.Locale
import kotlin.math.roundToInt

/**
 * Android 進入點。
 *
 * 桌面版由 Rust 以子行程啟動 Go sidecar；Android 沙箱不允許這種做法，因此後端改由
 * `cmd/mobile` 的 gomobile binding 在**本進程內**啟動：
 *
 * 1. [startBackend] 在背景執行緒呼叫 `Mobile.start()`，取得 kernel 配發的埠號；
 * 2. [deliverPort] 等 WebView 的 Tauri IPC（`__TAURI_INTERNALS__`）可用後，呼叫 Rust 的
 *    `set_api_port` 交付埠號——Rust 收到後立刻注入 `window.__WEBNOTE_API_BASE__`
 *    （詳見 `src-tauri/src/mobile.rs`）；
 * 3. 頁面的 `waitForApiBase()` 會重試，因此埠號晚到不會白屏。
 */
class MainActivity : TauriActivity() {
  private val handler = Handler(Looper.getMainLooper())
  private var webView: WebView? = null

  /** 前端 `locale` 同步過來的 UI 語系（chooser／Toast）；預設跟系統。 */
  @Volatile private var uiLocaleTag: String = Locale.getDefault().toLanguageTag()

  @Volatile private var port: Int = 0

  // 系統列佔用的空間（CSS px），由 applyWindowInsets 量測後交付給 Rust。
  @Volatile private var insetTop: Int = 0
  @Volatile private var insetBottom: Int = 0
  @Volatile private var insetLeft: Int = 0
  @Volatile private var insetRight: Int = 0

  // 目前系統列圖示是否該用深色（由頁面主題決定，見 SystemBarsBridge）。
  @Volatile private var systemBarsDark: Boolean = false

  /** 預測返回的平台層 callback；留著參考避免被 GC，也方便日後取消註冊。 */
  private var predictiveBackCallback: OnBackInvokedCallback? = null

  /**
   * 匯出 PDF 用的離屏 WebView。
   *
   * 系統列印是**非同步**的：`PrintManager.print()` 之後 Spooler 還會回來跟
   * `PrintDocumentAdapter` 要頁面，WebView 必須活著。用欄位保留參考，避免被 GC
   * 回收（實測：只放在區域變數時，列印面板開得起來但存出來的 PDF 是空白）。
   */
  private var printWebView: WebView? = null

  /** 分享 PDF 用的離屏 WebView（同樣必須保留參考：寫檔是背景執行緒在跑）。 */
  private var shareWebView: WebView? = null

  override fun onCreate(savedInstanceState: Bundle?) {
    enableEdgeToEdge()
    startBackend()
    super.onCreate(savedInstanceState)
    installAndroidBackHandler()
    installPredictiveBackHandler()
  }

  /**
   * 攔截系統返回鍵／手勢，交給前端的語意堆疊處理。
   *
   * 為什麼不沿用 Tauri 預設：預設是 `webview.canGoBack() → goBack()`，但行動端的
   * 筆記詳情、側欄抽屜、對話框都不在 URL 歷史裡；硬體返回會沿著瀏覽歷史退到上一個
   * 路由（例如從工作台退到 /workspace/select）。前端以
   * `window.__WEBNOTE_ANDROID_BACK__` 回報是否已消化；未消化才 `finish()` 離開 App。
   *
   * 為什麼只把 `OnBackPressedCallback` 當備援：[dispatchKeyEvent] 那一層看不到
   * 外掛註冊的先後順序，一定贏；這個 callback 只在「有東西直接呼叫
   * `onBackPressed()`」時才輪到。
   */
  private fun installAndroidBackHandler() {
    onBackPressedDispatcher.addCallback(
      this,
      object : OnBackPressedCallback(true) {
        override fun handleOnBackPressed() = handleBackKey()
      }
    )
  }

  /**
   * KEYCODE_BACK 一律在這裡吃掉，不讓任何人插手。
   *
   * 為什麼要這麼早攔：Tauri 的 `AppPlugin` 也在 `onBackPressedDispatcher` 掛了
   * callback（`webView.canGoBack() → goBack()`），而且它是在 Rust 端註冊外掛時才掛上，
   * 比 `onCreate` 晚——`OnBackPressedDispatcher` 是 LIFO，於是**永遠先問它**，
   * 我們的 callback 一次都跑不到。症狀：開著側欄抽屜按返回，抽屜不關，頁面卻沿瀏覽
   * 歷史退到上一個路由。事件層攔截與註冊順序無關，才是可靠的位置。
   *
   * Android 16 起預測返回手勢不送 key event，另一條路見 [installPredictiveBackHandler]。
   */
  override fun dispatchKeyEvent(event: KeyEvent): Boolean {
    if (event.keyCode == KeyEvent.KEYCODE_BACK) {
      if (event.action == KeyEvent.ACTION_UP) handleBackKey()
      return true
    }
    return super.dispatchKeyEvent(event)
  }

  /**
   * 預測返回（Android 13+ 手勢、targetSdk 36 起預設啟用）。
   *
   * `OnBackPressedDispatcher` 的 callback 都掛在 `PRIORITY_DEFAULT`；這裡用
   * `PRIORITY_OVERLAY` 直接註冊在平台層，保證比 Tauri 外掛那條先被問到。
   */
  private fun installPredictiveBackHandler() {
    if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return
    val callback = OnBackInvokedCallback { handleBackKey() }
    predictiveBackCallback = callback
    onBackInvokedDispatcher.registerOnBackInvokedCallback(
      OnBackInvokedDispatcher.PRIORITY_OVERLAY,
      callback,
    )
  }

  /** 問前端「這個返回你消化了嗎」；沒消化（或橋沒掛）才離開 App。 */
  private fun handleBackKey() {
    val view = webView
    if (view == null) {
      finish()
      return
    }
    val script =
      """
      (function () {
        try {
          if (typeof window.__WEBNOTE_ANDROID_BACK__ === 'function') {
            return window.__WEBNOTE_ANDROID_BACK__() ? '1' : '0';
          }
        } catch (e) {}
        return '0';
      })()
      """.trimIndent()
    view.evaluateJavascript(script) { result ->
      val handled = result == "\"1\"" || result == "1"
      if (!handled) {
        // 前端「再按一次離開」第二次，或完全沒掛橋：結束 Activity。
        Log.i(TAG, "返回鍵：前端未處理，結束 Activity")
        finish()
      }
    }
  }

  override fun onWebViewCreate(webView: WebView) {
    this.webView = webView
    // 頁面主題（淺色／深色／護眼／午夜藍…）只有 WebView 知道，而狀態列圖示的顏色
    // 由原生控制。不接起來的話，深色主題下狀態列會「黑底黑字」完全看不見。
    webView.addJavascriptInterface(SystemBarsBridge(), "GitNoteASystemBars")
    webView.addJavascriptInterface(FilesBridge(), "GitNoteAFiles")
    applyWindowInsets(webView)
    deliverPort()
  }

  /**
   * 讓頁面告訴原生「現在是不是深色主題」。
   *
   * 走 `addJavascriptInterface` 而不是 Tauri IPC：方向是 JS → 原生，而現有的
   * gomobile 繫結只有原生 → Rust，Tauri 的 invoke 又只到 Rust。這個介面只影響
   * 狀態列圖示顏色，暴露面很小。
   */
  private inner class SystemBarsBridge {
    @JavascriptInterface
    fun setDark(dark: Boolean) {
      handler.post { applySystemBars(dark) }
    }
  }

  /** 依主題設定狀態列／導覽列的圖示明暗（深色主題要亮圖示）。 */
  private fun applySystemBars(dark: Boolean) {
    val view = webView ?: return
    systemBarsDark = dark
    WindowInsetsControllerCompat(window, view).apply {
      isAppearanceLightStatusBars = !dark
      isAppearanceLightNavigationBars = !dark
    }
    Log.i(TAG, "系統列圖示改為${if (dark) "淺色" else "深色"}")
  }

  /**
   * 把筆記內的附件交給系統上已安裝的 App 開啟（WPS、Office、PDF 閱讀器…）。
   *
   * 為什麼需要：行動端沒有「用本機程式開啟」這種能力，站台也沒有 ONLYOFFICE，
   * 而 Excel／Word 又不可能在 WebView 裡看得好。唯一合理的做法是把檔案以
   * `content://` 交給系統的 Intent chooser。
   *
   * 為什麼由頁面傳 base64 而不是檔案路徑：筆記庫是 `filesDir/vault` 底下的 Git 副本
   * （`vault/repos/<連線>/<owner>__<repo>--<hash>/…`），Rust／Kotlin 都不該去猜哪一個
   * 才是目前的工作區；頁面本來就已經抓好位元組（下載流程也是這樣傳）。這裡只寫進
   * cache 再分享，不動筆記庫。
   *
   * 走 `addJavascriptInterface` 而不走 Tauri IPC：Tauri 的 invoke 只到 Rust，
   * 而這裡需要 `startActivity`。檔案一律經 FileProvider 授權，
   * 絕不能給 `file://`（Android 7 起會丟 FileUriExposedException）。
   *
   * 回傳空字串代表已交給 Android App；`"windows"` 代表只有 WSA 的 Windows 轉交可用；
   * 錯誤一律回穩定碼（`error:no_app`／`error:open_failed`），由前端 `t()` 翻譯。
   */
  private inner class FilesBridge {
    /** 前端把 App 語系（`zh-TW`／`en`）同步過來，原生 Toast／chooser 跟頁面一致。 */
    @JavascriptInterface
    fun setUiLocale(tag: String) {
      uiLocaleTag = tag.ifBlank { Locale.getDefault().toLanguageTag() }
      Log.i(TAG, "UI locale → $uiLocaleTag")
    }

    @JavascriptInterface
    fun open(fileName: String, mimeType: String, dataBase64: String): String {
      return try {
        val safeName = fileName.substringAfterLast('/').substringAfterLast('\\')
          .ifBlank { "attachment" }
        val dir = java.io.File(cacheDir, "shared").apply { mkdirs() }
        val file = java.io.File(dir, safeName)
        file.writeBytes(android.util.Base64.decode(dataBase64, android.util.Base64.DEFAULT))
        val uri = FileProvider.getUriForFile(this@MainActivity, "$packageName.fileprovider", file)
        val intent = Intent(Intent.ACTION_VIEW).apply {
          setDataAndType(uri, mimeType.ifBlank { "application/octet-stream" })
          addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        // WSA（Windows Subsystem for Android）把 `com.microsoft.windows.userapp` 註冊成
        // 所有檔案的預設處理器，但它只是「把檔案複製到 Windows 的下載資料夾再交給
        // ShellExecute」——所以它不是 Android App，跟真正的 chooser 要分開處理。
        // 優先序：Android App（實機／WSA 裝了 WPS、Office 等）> Windows 轉交。
        //
        // 這裡用「套件名＋元件名」精確比對，而不是 `com.microsoft.windows` 前綴：
        // 實機上不可能存在 `com.microsoft.windows.userapp`，所以「轉交 Windows」這條路
        // 在手機／平板上是**結構上走不到**的，不會冒出「Windows 預覽」。
        val candidates = packageManager.queryIntentActivities(intent, 0)
        val bridge = candidates.firstOrNull { isWsaWindowsBridge(it) }
        val handlers = candidates.filterNot { isWsaWindowsBridge(it) }
        if (handlers.isNotEmpty()) {
          // Android 11+ 的 chooser 不會自動把 URI 權限轉給被選中的 App，先逐一授權。
          handlers.forEach {
            grantUriPermission(
              it.activityInfo.packageName,
              uri,
              Intent.FLAG_GRANT_READ_URI_PERMISSION
            )
          }
          val chooser = Intent.createChooser(intent, str(R.string.open_with_other_app))
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
          // chooser 是照「原始 intent」列出候選，剛好會把 WSA 的 Windows 轉交也列進來。
          // 既然已經有真正的 Android App，就把它排除——否則使用者還是有機會選到
          // 「Windows 預設應用程式」，檔案就被複製到 Windows 的下載資料夾，白費一場。
          if (bridge != null && Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
            chooser.putExtra(
              Intent.EXTRA_EXCLUDE_COMPONENTS,
              arrayOf(
                android.content.ComponentName(
                  bridge.activityInfo.packageName,
                  bridge.activityInfo.name
                )
              )
            )
          }
          startActivity(chooser)
          Log.i(
            TAG,
            "已把 $safeName（$mimeType）交給系統 App（${handlers.size} 個候選" +
              if (bridge != null) "，已排除 Windows 轉交）" else "）"
          )
          return OPENED_IN_APP
        }
        // 這裡只剩 WSA 的 Windows 轉交：檔案會落在 C:\Users\<使用者>\Downloads，再由
        // Windows 的檔案關聯開啟。若 Windows 沒有對應程式，使用者至少能在下載資料夾
        // 拿到檔案，勝過毫無反應。實機不會進到這個分支（candidates 必為空）。
        if (bridge != null) {
          grantUriPermission(
            bridge.activityInfo.packageName,
            uri,
            Intent.FLAG_GRANT_READ_URI_PERMISSION
          )
          startActivity(
            Intent.createChooser(intent, str(R.string.open_with_other_app))
              .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
          )
          Log.i(TAG, "此裝置只有 Windows 轉交處理器，已把 $safeName（$mimeType）交給 Windows")
          return OPENED_IN_WINDOWS
        }
        return ERR_NO_APP
      } catch (err: Throwable) {
        Log.e(TAG, "用其他 App 開啟附件失敗：$fileName", err)
        ERR_OPEN_FAILED
      }
    }

    /**
     * 下載檔案到系統的「下載」資料夾。
     *
     * 為什麼不沿用桌面的 `save_file`：那條路徑會把 SAF 回傳的 `content://` 當成檔案
     * 路徑寫入（`path.into_path()`），Android 一定失敗（實測留下 0 位元組的空檔並回
     * 「URL is not a valid path」）。Android 上寫「下載」的正規做法是 MediaStore。
     *
   * 回傳 `ok:Downloads/name` 或 `ok:/絕對路徑`（給提示用）；失敗回 `error:…` 穩定碼。
   */
    @JavascriptInterface
    fun save(fileName: String, mimeType: String, dataBase64: String): String {
      return try {
        val safeName = fileName.substringAfterLast('/').substringAfterLast('\\')
          .ifBlank { "download" }
        val bytes = android.util.Base64.decode(dataBase64, android.util.Base64.DEFAULT)
        val mime = mimeType.ifBlank { "application/octet-stream" }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
          val resolver = contentResolver
          val collection = MediaStore.Downloads.EXTERNAL_CONTENT_URI
          val relative = Environment.DIRECTORY_DOWNLOADS

          fun insertAs(displayName: String): android.net.Uri? {
            val values = ContentValues().apply {
              put(MediaStore.Downloads.DISPLAY_NAME, displayName)
              put(MediaStore.Downloads.MIME_TYPE, mime)
              put(MediaStore.Downloads.RELATIVE_PATH, relative)
            }
            // 不使用 IS_PENDING：WSA 的 MediaProvider 在「清除 pending」的 update 會撞
            // `files._data` 唯一鍵（SQLITE_CONSTRAINT_UNIQUE）。直接寫入即可。
            return try {
              resolver.insert(collection, values)
            } catch (err: android.database.sqlite.SQLiteConstraintException) {
              null
            }
          }

          // 先刪掉「我們自己」同名的舊下載（別人的列看不到，也刪不掉）。
          // 連 `名稱 (2).xls` 這種 MediaProvider 自動改名的也要清掉，否則每按一次下載
          // 就多一個 `名稱 (2) (1).xls`。
          val stem = safeName.substringBeforeLast('.', safeName)
          resolver.query(
            collection,
            arrayOf(MediaStore.Downloads._ID),
            "${MediaStore.Downloads.DISPLAY_NAME}=? OR ${MediaStore.Downloads.DISPLAY_NAME} LIKE ?",
            arrayOf(safeName, "$stem (%"),
            null
          )?.use { c ->
            while (c.moveToNext()) {
              resolver.delete(
                android.content.ContentUris.withAppendedId(collection, c.getLong(0)),
                null,
                null
              )
            }
          }

          // 同名檔案在 `_data` 唯一鍵上撞到（例如其他 App／先前失敗的下載留下的殘列，
          // 那些列我們看不到也刪不掉）就換個名字再試——總比整筆下載失敗好。
          val ext = if (safeName.contains('.')) "." + safeName.substringAfterLast('.') else ""
          var displayName = safeName
          var uri = insertAs(displayName)
          var attempt = 2
          while (uri == null && attempt <= 9) {
            displayName = "$stem ($attempt)$ext"
            uri = insertAs(displayName)
            attempt++
          }
          if (uri == null) return ERR_CREATE_FAILED
          try {
            resolver.openOutputStream(uri)?.use { it.write(bytes) } ?: return ERR_WRITE_FAILED
          } catch (err: Throwable) {
            resolver.delete(uri, null, null)
            throw err
          }
          Log.i(TAG, "已下載 $displayName（${bytes.size} 位元組）到 Downloads")
          "$OK_PREFIX$DOWNLOADS_PREFIX$displayName"
        } else {
          // Android 10 以前寫公共「下載」需要儲存權限；改存 App 專屬目錄，免權限。
          val dir = getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS) ?: cacheDir
          val file = java.io.File(dir, safeName)
          file.writeBytes(bytes)
          Log.i(TAG, "已下載 $safeName（${bytes.size} 位元組）到 ${file.absolutePath}")
          "$OK_PREFIX${file.absolutePath}"
        }
      } catch (err: Throwable) {
        Log.e(TAG, "下載失敗：$fileName", err)
        ERR_DOWNLOAD_FAILED
      }
    }

    /**
     * 用 Android 的列印服務把一段 HTML 存成 PDF。
     *
     * 為什麼不是自己產 PDF：行動端沒有任何「HTML→PDF」的正規管道。純 JS 的
     * html2canvas＋jsPDF 只能輸出**點陣圖**（選不到字、檔案大、長筆記容易 OOM）；
     * 純 Go 更不行（沒有可靠的 HTML 排版引擎，CJK 字型還要自己嵌）。Android 內建的
     * Print Spooler 有「另存為 PDF」，輸出是向量的、字型走系統，與桌面版交給瀏覽器
     * 列印是同一種取捨——平台列印管線負責排版與輸出，App 只提供 HTML。
     *
     * 回傳空字串＝已交給系統列印面板；其餘是錯誤訊息。
     */
    @JavascriptInterface
    fun printPdf(html: String, jobName: String): String {
      return try {
        val safe = jobName.substringAfterLast('/').substringAfterLast('\\').ifBlank { "note" }
        handler.post {
          try {
            val previous = printWebView
            val view = WebView(this@MainActivity)
            printWebView = view
            // 列印內容是已經渲染好的靜態 HTML，不需要 JS；關掉也順帶避免頁面裡的
            // window.print()（桌面版列印頁用的自動彈窗）在 WebView 裡亂觸發。
            view.settings.javaScriptEnabled = false
            view.webViewClient = object : android.webkit.WebViewClient() {
              override fun onPageFinished(v: WebView, url: String?) {
                try {
                  val manager = getSystemService(Context.PRINT_SERVICE) as PrintManager
                  val adapter = v.createPrintDocumentAdapter(safe)
                  manager.print(safe, adapter, PrintAttributes.Builder().build())
                  Log.i(TAG, "已交給系統列印：$safe")
                } catch (err: Throwable) {
                  Log.e(TAG, "啟動列印失敗：$safe", err)
                }
              }
            }
            // base URL 只影響相對路徑；筆記內文的圖片是絕對 API 網址，靠同一個 WebView
            // 的 CookieManager 帶上登入 cookie。
            view.loadDataWithBaseURL("$packageName://print/", html, "text/html", "utf-8", null)
            previous?.destroy()
          } catch (err: Throwable) {
            Log.e(TAG, "列印失敗：$safe", err)
          }
        }
        ""
      } catch (err: Throwable) {
        Log.e(TAG, "列印失敗：$jobName", err)
        ERR_PRINT_FAILED
      }
    }

    /**
     * 把筆記產成 PDF 並交給**系統分享面板**（`ACTION_SEND`）。
     *
     * 這是行動端「分享」的實作：桌面版分享＝匯出 PDF（交瀏覽器列印），行動端的對應
     * 就是「產生 PDF → 分享給任何 App（郵件、雲端硬碟、通訊軟體…）」。
     *
     * PDF 怎麼來：`PdfDocument` + 離屏 `WebView.draw()`，分頁由注入的 JS driver 決定
     * （見 `PdfDriverBridge`）。想改用列印管線靜默產檔是行不通的——
     * `PrintDocumentAdapter` 的回呼類建構子是 package-private，App 內無法建立實例。
     *
     * 回傳約定（頁面端 `shareNotePdf` 依此分流）：
     * - `""`＝已開始產生並開啟分享面板（非同步，失敗用 Toast 告知）
     * - `"no_target"`＝這台裝置沒有任何 App 能接收 PDF 分享（頁面改退回系統列印）
     * - 其餘＝錯誤訊息
     */
    @JavascriptInterface
    fun sharePdf(html: String, jobName: String): String = sharePdfWithDriver(html, jobName, "")

    /**
     * 同上，但由呼叫端指定「分頁驅動腳本」。
     *
     * 為什麼要這樣切：分頁本來是純 DOM 決策（內容多高、一頁多高、把 `body` 往上推多少），
     * 寫在原生就等於每調一次都要 gradle 重編 + 重裝 APK（實測一次 25～58 秒，見 §7.4.6）。
     * 改成原生只提供三個原始操作——`begin`／`capture`／`finish`——頁數、位移與等待全由
     * 傳進來的 JS 決定，於是：
     * - 正式路徑：前端（`web/apps/web/src/pdf-share-driver.ts`）把 driver 當參數丟進來；
     * - 除錯路徑：用 CDP 呼叫 `GitNoteAFiles.sharePdfWithDriver(html, name, driverText)`
     *   換一份 driver 立刻重跑，**不必重編 APK**。
     *
     * driver 留空時用原生內建的 [DEFAULT_PDF_DRIVER]（與前端那份等價，供舊前端呼叫）。
     *
     * 回傳約定（頁面端 `shareNotePdf` 依此分流）：
     * - `""`＝已開始產生並開啟分享面板（非同步，失敗用 Toast 告知）
     * - `"no_target"`＝這台裝置沒有任何 App 能接收 PDF 分享（頁面改退回系統列印）
     * - 其餘＝錯誤訊息
     */
    @JavascriptInterface
    fun sharePdfWithDriver(html: String, jobName: String, driver: String?): String {
      return try {
        val safe = jobName.substringAfterLast('/').substringAfterLast('\\').ifBlank { "note" }
        // 先確認真的有分享對象，否則不必白做一次渲染（頁面會改用列印）。
        val probe = Intent(Intent.ACTION_SEND).apply { type = "application/pdf" }
        val candidates = packageManager.queryIntentActivities(probe, 0)
        if (candidates.isEmpty()) return "no_target"
        Log.i(TAG, "分享 PDF：$safe（${candidates.size} 個候選）")
        val realTargets = candidates.filterNot { isWsaWindowsBridge(it) }
        val script = if (driver.isNullOrBlank()) DEFAULT_PDF_DRIVER else driver
        handler.post {
          try {
            val previous = shareWebView
            val view = WebView(this@MainActivity)
            shareWebView = view
            val bridge = PdfDriverBridge(view, safe, realTargets.isEmpty())
            view.addJavascriptInterface(bridge, "GitNoteAPdf")
            // 不設 software layer：它會把整個 WebView 先畫成 bitmap，等於多一次拷貝。
            // 有沒有設都一樣是點陣（Chromium 交給 canvas 的本來就是合成後的 bitmap），
            // 差別只在記憶體與速度。
            // 需要 JS 只為了量「內容有多高」（分頁用）與換頁位移；分享用的 HTML 不含 script。
            view.settings.javaScriptEnabled = true
            // 讓 HTML 的 `width=794` viewport 生效，並縮放到 WebView 實際寬度，
            // 否則離屏 WebView 會用 320 CSS px 的預設版寬（內容只佔頁面四成）。
            view.settings.useWideViewPort = true
            view.settings.loadWithOverviewMode = true
            view.webViewClient = object : android.webkit.WebViewClient() {
              override fun onPageFinished(v: WebView, url: String?) {
                Log.i(TAG, "分享 PDF：頁面載入完成（$url）")
                // 1 秒後才注入：內文圖片是從本機 sidecar 載入，太早量高度會少算。
                handler.postDelayed({
                  Log.i(TAG, "分享 PDF：注入驅動腳本（${script.length} 字元）")
                  v.evaluateJavascript(PDF_BOOTSTRAP + "\n" + script, null)
                }, 1000)
                // driver 若完全沒動作（JS 例外、橋接沒生效），不要讓使用者空等。
                handler.postDelayed({
                  if (!bridge.isClosed()) {
                    Log.w(TAG, "分享 PDF：驅動腳本 60 秒未完成，放棄")
                    bridge.abort("driver_timeout")
                  }
                }, 60_000)
              }

              override fun onReceivedError(
                v: WebView,
                request: android.webkit.WebResourceRequest,
                error: android.webkit.WebResourceError
              ) {
                if (request.isForMainFrame) {
                  Log.e(TAG, "分享 PDF：主頁載入失敗 ${error.errorCode} ${error.description}")
                }
              }
            }
            // 先給一個 A4 寬度的版面，量到的高度才有意義。
            val density = renderDensity()
            view.layout(
              0,
              0,
              (PAGE_WIDTH_CSS * density).roundToInt(),
              (PAGE_HEIGHT_CSS * density).roundToInt()
            )
            view.loadDataWithBaseURL("$packageName://print/", html, "text/html", "utf-8", null)
            previous?.destroy()
          } catch (err: Throwable) {
            Log.e(TAG, "準備分享 PDF 失敗：$safe", err)
          }
        }
        ""
      } catch (err: Throwable) {
        Log.e(TAG, "分享 PDF 失敗：$jobName", err)
        ERR_SHARE_FAILED
      }
    }

    /**
     * 離屏 WebView 的「PDF 分頁橋接」：原生只做三個原始操作，分頁決策交給 JS driver。
     *
     * 為什麼不把分頁留在原生：那是 DOM 層的決策（內容多高、一頁多高、`body` 往上推多少），
     * 寫死在 Kotlin 就等於每次微調都要 gradle 重編 + 重裝 APK（實測一次 25～58 秒）。
     * 拆開之後 driver 是一段可傳入的 JS 字串，改它只要用 CDP 重丟一次。
     *
     * 原生提供的三個操作（都是 `@JavascriptInterface`，由 WebView 的 JavaBridge 執行緒
     * 呼叫，所以一律 `handler.post` 回主執行緒）：
     * - `begin(w, h, settle)`：開一份 `PdfDocument`，記下頁面尺寸與每頁等待時間；
     * - `capture(token)`：等 `settle` 毫秒讓版面穩定 → 建一頁 → `view.draw(canvas)` →
     *   回呼 `window.__gitnoteaPage(token, error)`；
     * - `finish()`：寫檔（背景執行緒）→ 清掉離屏 WebView → 開系統分享面板。
     *
     * 為什麼是 `PdfDocument` 而不是 `PrintDocumentAdapter`：後者的
     * `LayoutResultCallback`／`WriteResultCallback` 建構子是 **package-private**，
     * App 內無法建立實例（Kotlin 直接編譯失敗：`Cannot access 'constructor():
     * PrintDocumentAdapter.LayoutResultCallback'`），所以「靜默走列印管線」做不到。
     * 代價是輸出為**點陣** PDF（Chromium 交給 canvas 的是合成後的 bitmap，沒有 /Font）。
     *
     * 兩個「不要」（都是實測踩出來的，別再改回去）：
     * - 不要用 `View.scrollTo()`／`window.scrollTo()` 換頁：對從未上屏的 WebView，
     *   `draw()` 完全不受影響（10 頁全是同一張圖）。
     * - 不要把 view 撐成整份高度再用 canvas 平移：每次 `draw()` 交付的是整個 view 的
     *   快照，10 頁純文字就 9.4 MB。
     */
    private inner class PdfDriverBridge(
      private val view: WebView,
      private val jobName: String,
      private val windowsOnly: Boolean
    ) {
      private var pdf: android.graphics.pdf.PdfDocument? = null
      private var pageW = PAGE_WIDTH_PT
      private var pageH = PAGE_HEIGHT_PT
      private var scale = 1f
      private var settleMs = 85L
      private var pages = 0
      private var closed = false

      fun isClosed(): Boolean = closed

      /** 逾時或外部取消：走與 `fail` 相同的收尾路徑，只是附上原因。 */
      fun abort(reason: String) = fail(reason)

      @JavascriptInterface
      fun begin(widthPt: Int, heightPt: Int, settle: Int) {
        handler.post {
          if (closed || pdf != null) return@post
          pageW = if (widthPt > 0) widthPt else PAGE_WIDTH_PT
          pageH = if (heightPt > 0) heightPt else PAGE_HEIGHT_PT
          settleMs = settle.toLong().coerceIn(0L, 2000L)
          // 版面實際寬度＝794 css × 渲染倍率；換算成 PDF pt 的縮放比。
          val widthPx = (PAGE_WIDTH_CSS * renderDensity()).roundToInt()
          scale = pageW / widthPx.toFloat()
          pdf = android.graphics.pdf.PdfDocument()
          Log.i(TAG, "PDF driver：begin ${pageW}x$pageH pt、settle=${settleMs}ms、scale=$scale")
        }
      }

      @JavascriptInterface
      fun capture(token: String) {
        handler.post {
          val doc = pdf
          if (closed || doc == null) {
            pageCallback(token, "尚未 begin")
            return@post
          }
          // 換頁靠 driver 改 DOM（`body.style.marginTop`），要給 Chromium 時間重新排版；
          // 不等待就會抓到上一頁的畫面。
          handler.postDelayed({
            if (closed) {
              pageCallback(token, "已取消")
              return@postDelayed
            }
            try {
              val info = android.graphics.pdf.PdfDocument.PageInfo
                .Builder(pageW, pageH, pages + 1)
                .create()
              val page = doc.startPage(info)
              val canvas = page.canvas
              canvas.drawColor(android.graphics.Color.WHITE)
              canvas.scale(scale, scale)
              view.draw(canvas)
              doc.finishPage(page)
              pages += 1
              pageCallback(token, "")
            } catch (err: Throwable) {
              Log.e(TAG, "PDF driver：抓頁失敗", err)
              pageCallback(token, err.message ?: "抓頁失敗")
            }
          }, settleMs)
        }
      }

      @JavascriptInterface
      fun finish() {
        handler.post {
          val doc = pdf
          if (closed || doc == null) return@post
          closed = true
          val pageCount = pages
          val out = java.io.File(java.io.File(cacheDir, "shared").apply { mkdirs() }, "$jobName.pdf")
          Thread {
            var ok = false
            try {
              java.io.FileOutputStream(out).use { doc.writeTo(it) }
              ok = out.length() > 0
            } catch (err: Throwable) {
              Log.e(TAG, "寫入分享 PDF 失敗：$jobName", err)
            }
            runCatching { doc.close() }
            handler.post {
              pdf = null
              cleanup()
              if (!ok) {
                toast(str(R.string.pdf_generate_failed))
                notifyPdfShareDone(ERR_PDF_FAILED)
                return@post
              }
              Log.i(TAG, "已產生分享 PDF：${out.absolutePath}（${out.length()} 位元組，$pageCount 頁）")
              if (windowsOnly) toast(str(R.string.pdf_windows_only))
              startShare(out, jobName)
            }
          }.start()
        }
      }

      @JavascriptInterface
      fun fail(message: String) {
        Log.e(TAG, "PDF driver：失敗 - $message")
        handler.post {
          if (closed) return@post
          closed = true
          runCatching { pdf?.close() }
          pdf = null
          cleanup()
          toast(str(R.string.pdf_generate_failed))
          val code = if (message == "driver_timeout") ERR_DRIVER_TIMEOUT else ERR_PDF_FAILED
          notifyPdfShareDone(code)
        }
      }

      @JavascriptInterface
      fun log(message: String) {
        Log.i(TAG, "PDF driver：$message")
      }

      private fun pageCallback(token: String, error: String) {
        if (closed) return
        // token 是我們自己產生的 `p1`、`p2`…；錯誤訊息可能含引號／換行，先洗掉。
        val safeToken = token.replace("'", "").replace("\\", "")
        val safeError = error
          .replace("\\", " ")
          .replace("'", " ")
          .replace("\n", " ")
          .replace("\r", " ")
        view.evaluateJavascript(
          "window.__gitnoteaPage && window.__gitnoteaPage('$safeToken','$safeError')",
          null
        )
      }

      private fun cleanup() {
        if (shareWebView === view) shareWebView = null
        runCatching { view.destroy() }
      }
    }

    /** 呼叫系統分享面板（`ACTION_SEND`）；PDF 以 FileProvider 授權，不給 `file://`。 */
    private fun startShare(file: java.io.File, jobName: String) {
      try {
        val uri = FileProvider.getUriForFile(this@MainActivity, "$packageName.fileprovider", file)
        val send = Intent(Intent.ACTION_SEND).apply {
          type = "application/pdf"
          putExtra(Intent.EXTRA_STREAM, uri)
          putExtra(Intent.EXTRA_SUBJECT, jobName)
          // 有些 App 只讀 clipData 才有權限（尤其是舊版或非標準實作）。
          clipData = ClipData.newRawUri(jobName, uri)
          addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        }
        // Android 11+ 的 chooser 不會自動授權，逐一 grant。
        packageManager.queryIntentActivities(send, 0).forEach {
          grantUriPermission(
            it.activityInfo.packageName,
            uri,
            Intent.FLAG_GRANT_READ_URI_PERMISSION
          )
        }
        startActivity(
          Intent.createChooser(send, str(R.string.share_pdf))
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        )
        Log.i(TAG, "已開啟分享面板：$jobName")
        notifyPdfShareDone("ok")
      } catch (err: Throwable) {
        Log.e(TAG, "開啟分享面板失敗：$jobName", err)
        toast(str(R.string.share_panel_failed))
        notifyPdfShareDone(ERR_SHARE_PANEL)
      }
    }

    /** 告訴前端「PDF 分享就緒／失敗」，好關掉「產生中…」提示。 */
    private fun notifyPdfShareDone(status: String) {
      val view = webView ?: return
      val safe = status
        .replace("\\", "\\\\")
        .replace("'", "\\'")
        .replace("\n", " ")
        .replace("\r", " ")
      view.evaluateJavascript(
        "window.__WEBNOTE_PDF_SHARE_DONE__ && window.__WEBNOTE_PDF_SHARE_DONE__('$safe')",
        null
      )
    }

    private fun toast(text: String) {
      Toast.makeText(this@MainActivity, text, Toast.LENGTH_LONG).show()
    }
  }

  /** 在背景執行緒啟動內嵌後端（含 SQLite／索引初始化，不可佔用主執行緒）。 */
  private fun startBackend() {
    Thread {
      try {
        val dataDir = filesDir
        val vaultPath = resolveVaultDir(dataDir).absolutePath
        port = Mobile.start(dataDir.absolutePath, vaultPath).toInt()
        Log.i(TAG, "內嵌後端已啟動，埠號 $port（dataDir=${dataDir.absolutePath}, vault=$vaultPath）")
        handler.post { deliverPort() }
      } catch (err: Throwable) {
        Log.e(TAG, "內嵌後端啟動失敗", err)
      }
    }.start()
  }

  /**
   * 筆記庫必須放在** App 私有目錄（ext4）**，不能放 `/sdcard`（FUSE）。
   *
   * 為什麼：go-git 寫 ref 時會對檔案做 `flock`（`dotgit.setRefRwfs` → billy 的
   * `unix.Flock`），而 Android 的 emulated storage（FUSE）對 `flock` 一律回
   * `ENOSYS`（"function not implemented"），clone 會在下載完成、要寫 ref 時失敗。
   * 同一組探針顯示 ext4 正常（`scripts/android/fsprobe`）。
   */
  private fun resolveVaultDir(privateRoot: java.io.File): java.io.File {
    val vault = java.io.File(privateRoot, VAULT_DIR)
    if (!vault.exists()) {
      vault.mkdirs()
      migrateLegacyVault(vault)
    }
    return vault
  }

  /**
   * 舊版把筆記庫放在 `getExternalFilesDir()`（FUSE）。那裡 clone 一定失敗，
   * 但使用者可能已經寫了筆記，因此只在私有目錄還是空的時候搬一次。
   */
  private fun migrateLegacyVault(target: java.io.File) {
    val legacy = getExternalFilesDir(null) ?: return
    val entries = legacy.listFiles() ?: return
    if (entries.isEmpty()) return
    if (target.listFiles()?.isNotEmpty() == true) return

    Log.i(TAG, "搬移舊筆記庫：${legacy.absolutePath} -> ${target.absolutePath}")
    for (entry in entries) {
      // 舊位置的 `.git` 可能因 flock 失敗而殘缺，交由後端重新 clone。
      if (entry.name == ".git") continue
      try {
        entry.copyRecursively(java.io.File(target, entry.name), overwrite = false)
      } catch (err: Throwable) {
        Log.w(TAG, "搬移 ${entry.name} 失敗（略過）", err)
      }
    }
  }

  /**
   * 把埠號與安全區域交給 Rust。頁面（含 Tauri 注入的 `__TAURI_INTERNALS__`）未必已就緒，
   * 因此以 200ms 間隔重試，直到 JS 回報已送出為止。
   */
  private fun deliverPort() {
    val view = webView
    val current = port
    if (view == null || current == 0) return
    val script = """
      (function () {
        var internal = window.__TAURI_INTERNALS__;
        if (!internal || !internal.invoke) return 0;
        internal.invoke('set_api_port', { port: $current });
        internal.invoke('set_insets', {
          top: $insetTop, bottom: $insetBottom, left: $insetLeft, right: $insetRight
        });
        return 1;
      })()
    """.trimIndent()
    view.evaluateJavascript(script) { result ->
      if (result.trim('"') == "1") {
        Log.i(TAG, "已將埠號 $current 與安全區域（top=$insetTop）交付 Rust")
      } else {
        handler.postDelayed({ deliverPort() }, 200)
      }
    }
  }

  /**
   * 讀取系統列佔用的空間並寫進頁面的 CSS 變數。
   *
   * `enableEdgeToEdge()`（`targetSdk` 37 之後也是強制）會讓 WebView 鋪滿整個螢幕，
   * 頂部工具列因此落在狀態列底下——看得見卻點不到。Android WebView 的
   * `env(safe-area-inset-top)` 只包含螢幕瀏海、不含狀態列，所以必須自己量。
   * 回傳值換算成 CSS px（dp），與前端 `--app-inset-*` 的單位一致。
   */
  private fun applyWindowInsets(view: WebView) {
    ViewCompat.setOnApplyWindowInsetsListener(view) { _, windowInsets ->
      val bars = windowInsets.getInsets(
        WindowInsetsCompat.Type.systemBars() or WindowInsetsCompat.Type.displayCutout()
      )
      // 鍵盤高度不要寫進 --app-inset-bottom：前端已用 visualViewport 寫 --app-kb-inset，
      // 兩者相加會「雙重讓位」，編輯區被擠出一大塊空白。系統列／手勢列才進 inset；
      // 鍵盤讓位見 web/apps/web/src/composables/useKeyboardInset.ts。
      val density = resources.displayMetrics.density
      fun toCss(px: Int) = (px / density).roundToInt()
      val top = toCss(bars.top)
      val bottom = toCss(bars.bottom)
      val left = toCss(bars.left)
      val right = toCss(bars.right)
      if (top != insetTop || bottom != insetBottom || left != insetLeft || right != insetRight) {
        insetTop = top
        insetBottom = bottom
        insetLeft = left
        insetRight = right
        Log.i(TAG, "安全區域：top=$top bottom=$bottom left=$left right=$right（CSS px）")
        deliverPort()
      }
      windowInsets
    }
    view.requestApplyInsets()
  }

  override fun onDestroy() {
    handler.removeCallbacksAndMessages(null)
    printWebView?.destroy()
    printWebView = null
    shareWebView?.destroy()
    shareWebView = null
    try {
      Mobile.stop()
      Log.i(TAG, "內嵌後端已停止")
    } catch (err: Throwable) {
      Log.e(TAG, "停止內嵌後端失敗", err)
    }
    super.onDestroy()
  }

  /** 依前端同步的語系取字串（chooser／Toast）；不依賴系統語系。 */
  private fun str(@StringRes id: Int): String {
    val tag = uiLocaleTag.lowercase().replace('_', '-')
    val locale = when {
      tag.startsWith("zh-tw") || tag.startsWith("zh-hant") || tag == "zh-hk" || tag == "zh-mo" ->
        Locale.TRADITIONAL_CHINESE
      tag.startsWith("zh") -> Locale.SIMPLIFIED_CHINESE
      tag.startsWith("ja") -> Locale.JAPANESE
      tag.startsWith("ko") -> Locale.KOREAN
      tag.startsWith("es") -> Locale("es")
      tag.startsWith("fr") -> Locale.FRENCH
      tag.startsWith("de") -> Locale.GERMAN
      tag.startsWith("pt") -> Locale("pt", "BR")
      tag.startsWith("it") -> Locale.ITALIAN
      tag.startsWith("ru") -> Locale("ru")
      // Android 資源目錄用舊碼 `in`；BCP-47 是 `id`。
      tag.startsWith("id") || tag.startsWith("in") -> Locale("in")
      tag.startsWith("nl") -> Locale("nl")
      tag.startsWith("tr") -> Locale("tr")
      tag.startsWith("vi") -> Locale("vi")
      tag.startsWith("th") -> Locale("th")
      tag.startsWith("pl") -> Locale("pl")
      tag.startsWith("ar") -> Locale("ar")
      else -> Locale.ENGLISH
    }
    val config = Configuration(resources.configuration)
    config.setLocale(locale)
    return createConfigurationContext(config).getString(id)
  }

  private companion object {
    const val TAG = "GitNoteAMobile"

    /** 筆記庫目錄名（相對於 `filesDir`）；與 `res/xml/file_paths.xml` 的 vault 對應。 */
    const val VAULT_DIR = "vault"

    /** 只有 WSA 才有這個「把檔案轉交 Windows」的橋接器；實機（手機／平板）不會有。 */
    const val WSA_BRIDGE_PACKAGE = "com.microsoft.windows.userapp"
    const val WSA_BRIDGE_COMPONENT = "com.microsoft.windows.intents.FileSystemIntentHandler"

    /**
     * `FilesBridge.open` 的回傳約定（頁面端 `openAttachmentInSystemApp` 依此分流）：
     * 空字串＝已交給 Android 的 App／chooser；其他固定字串是成功但需提示的變體；
     * 其餘內容一律當成錯誤訊息顯示並退回下載。
     */
    const val OPENED_IN_APP = ""

    /** 只有 WSA 的 Windows 轉交處理器時：檔案已交給 Windows（會複製到其下載資料夾）。 */
    const val OPENED_IN_WINDOWS = "windows"

    /** 成功路徑前綴；後面是 `Downloads/name` 或絕對路徑。 */
    const val OK_PREFIX = "ok:"
    const val DOWNLOADS_PREFIX = "Downloads/"

    // 錯誤碼給前端 t()；Toast／chooser 標題走 strings.xml。
    const val ERR_NO_APP = "error:no_app"
    const val ERR_OPEN_FAILED = "error:open_failed"
    const val ERR_CREATE_FAILED = "error:create_failed"
    const val ERR_WRITE_FAILED = "error:write_failed"
    const val ERR_DOWNLOAD_FAILED = "error:download_failed"
    const val ERR_PRINT_FAILED = "error:print_failed"
    const val ERR_SHARE_FAILED = "error:share_failed"
    const val ERR_PDF_FAILED = "error:pdf_failed"
    const val ERR_SHARE_PANEL = "error:share_panel"
    const val ERR_DRIVER_TIMEOUT = "error:driver_timeout"

    /** A4 在 96dpi 下的 CSS px 尺寸；分享 PDF 用它當排版寬度與分頁高度。 */
    const val PAGE_WIDTH_CSS = 794
    const val PAGE_HEIGHT_CSS = 1123

    /** 對應的 PDF pt（A4＝595×842 pt，1pt＝1/72 吋）。 */
    const val PAGE_WIDTH_PT = 595
    const val PAGE_HEIGHT_PT = 842

    /**
     * 分享 PDF 的渲染倍率上限（1 CSS px → 2 裝置 px）。
     *
     * 離屏 WebView 的版面寬是 `794 × 倍率` 裝置 px，而 PDF 頁面固定 595 pt，所以點陣
     * 解析度＝`96 × 倍率` dpi。不設上限時，3x 手機每頁點陣 2084×2948（252 dpi）——
     * 同一份 15 頁純文字實測 **7.6 MB**；釘在 2x（192 dpi）後降到 **4.6 MB**，字仍然
     * 清楚。**下限不另外設**：低密度裝置（1.0x）本來就只有 96 dpi，維持原樣才不會在
     * 弱機上把記憶體撐爆。
     */
    const val MAX_RENDER_DENSITY = 2.0f

    /**
     * 內建的分頁驅動腳本（前端的 `web/apps/web/src/pdf-share-driver.ts` 是同一份邏輯）。
     *
     * 用字串範本把頁寬／頁高接進來，避免「Kotlin 一份、JS 一份」數字不同步。
     * 分頁公式：內容高度扣 8px 容差後除以一頁 CSS 高，向上取整——容差是為了避免
     * 「內容剛好等於一個視窗」時多出一頁空白。
     */
    const val DEFAULT_PDF_DRIVER = """
(async () => {
  const PAGE_H = ${PAGE_HEIGHT_CSS};
  const body = document.body;
  const height = Math.max(body.scrollHeight || 0, body.offsetHeight || 0, 1);
  const pages = Math.max(1, Math.ceil((height - 8) / PAGE_H));
  PDF.log('content=' + height + ' pages=' + pages + ' bodyWidth=' + body.clientWidth);
  PDF.begin(${PAGE_WIDTH_PT}, ${PAGE_HEIGHT_PT});
  for (let i = 0; i < pages; i++) {
    body.style.marginTop = (-i * PAGE_H) + 'px';
    await PDF.capture();
  }
  PDF.finish();
})().catch((e) => PDF.fail(e && e.message ? e.message : String(e)));
"""

    /**
     * 驅動腳本之前先注入的橋：把 `GitNoteAPdf` 的三個原始操作包成 Promise。
     *
     * - 為什麼要 Promise：`capture` 是非同步（等下一個排版 frame + `draw()`），
     *   driver 要 `await` 才不會十頁同時抓。
     * - 8 秒 timeout 是保險：原生若因故沒回呼，driver 會 reject 而不是永遠卡住
     *   （整個流程另有 60 秒的 watchdog）。
     */
    const val PDF_BOOTSTRAP = """
(function(){
  var seq = 0, pending = {};
  window.__gitnoteaPage = function(token, error){
    var item = pending[token];
    if (!item) return;
    delete pending[token];
    if (error) item.reject(new Error(error)); else item.resolve();
  };
  window.PDF = {
    begin: function(w, h, settle){
      GitNoteAPdf.begin(w || 595, h || 842, (settle === undefined || settle === null) ? 85 : settle);
    },
    capture: function(){
      return new Promise(function(resolve, reject){
        var token = 'p' + (++seq);
        pending[token] = { resolve: resolve, reject: reject };
        setTimeout(function(){
          if (pending[token]) { delete pending[token]; reject(new Error('capture timeout')); }
        }, 8000);
        GitNoteAPdf.capture(token);
      });
    },
    finish: function(){ GitNoteAPdf.finish(); },
    fail: function(m){ GitNoteAPdf.fail(String(m)); },
    log: function(m){ GitNoteAPdf.log(String(m)); }
  };
})();
"""
  }

  /** 分享 PDF 的渲染倍率（上限見 [MAX_RENDER_DENSITY]）。 */
  private fun renderDensity(): Float =
    minOf(resources.displayMetrics.density, MAX_RENDER_DENSITY)

  /** 是否為 WSA 專屬的 Windows 轉交器（以套件名＋元件名精確比對，避免誤判）。 */
  private fun isWsaWindowsBridge(info: ResolveInfo): Boolean {
    val activity = info.activityInfo ?: return false
    return activity.packageName == WSA_BRIDGE_PACKAGE && activity.name == WSA_BRIDGE_COMPONENT
  }
}
