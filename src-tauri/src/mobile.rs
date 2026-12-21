//! 行動端殼層（Android／iOS）。
//!
//! 與桌面版最大的差異：**不能 spawn sidecar 子行程**。iOS 禁止 `fork`／`exec`，Android 沙箱
//! 也不允許把另一個執行檔當服務跑，因此後端改由 `cmd/mobile` 經 `gomobile bind` 編成
//! `.aar`（Android）／`.xcframework`（iOS），在 App 進程內啟動，WebView 以
//! `http://127.0.0.1:<port>` 存取同一套 `/api/v1`。
//!
//! 埠號的流向（M2）：
//! 1. 原生層（Kotlin／Swift）呼叫 `Mobile.start()` 取得 kernel 配發的埠號；
//! 2. 頁面載入後，原生層透過 IPC 呼叫 [`set_api_port`] 把埠號交給 Rust；
//! 3. Rust 於 [`tauri::Builder::on_page_load`] 注入與桌面版同一份 `boot::ready_script`；
//! 4. 前端 `waitForApiBase()` 重試期間會重新讀取注入值，因此「晚到」不影響結果。
//!
//! 行動端拿不到 `WebviewWindowBuilder`，沒有桌面那種 document-start 注入時機，
//! 這也是為什麼第 3 步落在 `PageLoadEvent::Finished` 而不是建窗當下。

use std::sync::atomic::{AtomicU16, Ordering};
use std::sync::Mutex;

use tauri::{Manager, RunEvent};

/// 原生後端目前監聽的埠號；0 表示尚未就緒。
static API_PORT: AtomicU16 = AtomicU16::new(0);

/// Tauri AppHandle（setup 後填入）。iOS 的 ObjC／Swift 原生層透過 C ABI 呼叫
/// [`gitnotea_set_api_port`] 時，需要用它把 `ready_script` 注入目前的 WebView。
static APP_HANDLE: Mutex<Option<tauri::AppHandle>> = Mutex::new(None);

/// 行動端的後端位址（給前端 `platform.ts` 的 `api_base` 用）。
pub fn api_base_url() -> Option<String> {
    let port = API_PORT.load(Ordering::SeqCst);
    (port != 0).then(|| format!("http://127.0.0.1:{port}"))
}

/// 系統列／瀏海佔用的安全區域（單位：CSS px，已由原生層換算）。
///
/// 為什麼要自己算：Android WebView 的 `env(safe-area-inset-*)` **只包含螢幕瀏海**，
/// 不含狀態列與導覽列。App 用了 `enableEdgeToEdge()`（`targetSdk` 37 之後也是強制），
/// WebView 因此鋪滿整個螢幕，頂部工具列會整排落在狀態列底下——看得見卻點不到。
/// 這裡把實際 inset 交給頁面的 CSS 變數，由前端把內容讓開。
#[derive(Clone, Copy, Default)]
struct Insets {
    top: u32,
    bottom: u32,
    left: u32,
    right: u32,
}

static INSETS: Mutex<Insets> = Mutex::new(Insets {
    top: 0,
    bottom: 0,
    left: 0,
    right: 0,
});

fn current_insets() -> Insets {
    // 鎖中毒時仍取回內容：inset 只是數字，沒有需要保護的不變量。
    *INSETS.lock().unwrap_or_else(|err| err.into_inner())
}

/// 產生「把安全區域寫進 CSS 變數」的腳本。
fn insets_script(insets: Insets) -> String {
    format!(
        "(function () {{\n\
           var root = document.documentElement;\n\
           if (!root) return;\n\
           root.style.setProperty('--app-inset-top', '{top}px');\n\
           root.style.setProperty('--app-inset-bottom', '{bottom}px');\n\
           root.style.setProperty('--app-inset-left', '{left}px');\n\
           root.style.setProperty('--app-inset-right', '{right}px');\n\
           window.__WEBNOTE_INSETS__ = {{ top: {top}, bottom: {bottom}, left: {left}, right: {right} }};\n\
         }})();\n",
        top = insets.top,
        bottom = insets.bottom,
        left = insets.left,
        right = insets.right,
    )
}

/// 行動端日誌位置（顯示在錯誤頁供使用者回報；實際檔案由 `cmd/mobile` 寫入）。
const LOG_HINT: &str = "App 私有目錄 logs/app.log";

/// 行動端平台專屬的 JS 墊片。
///
/// Android 的 `MainActivity` 以 `addJavascriptInterface` 掛上 `GitNoteASystemBars`／
/// `GitNoteAFiles`；iOS 沒有同步的 JS 橋，這些能力改由 Tauri command 呼叫原生層，
/// 因此這裡只補上旗標與 `GitNoteASystemBars` 的非同步轉接。
fn platform_script() -> &'static str {
    #[cfg(target_os = "ios")]
    {
        r#"(function () {
  window.__WEBNOTE_MOBILE__ = true;
  window.__WEBNOTE_IOS__ = true;
  try { document.documentElement.classList.add('platform-ios'); } catch (e) {}
  function invoke(cmd, args) {
    try {
      if (typeof window.__WEBNOTE_INVOKE__ === 'function') return window.__WEBNOTE_INVOKE__(cmd, args);
      if (window.__TAURI_INTERNALS__ && typeof window.__TAURI_INTERNALS__.invoke === 'function') {
        return window.__TAURI_INTERNALS__.invoke(cmd, args);
      }
    } catch (e) {}
    return Promise.resolve();
  }
  if (!window.GitNoteASystemBars) {
    window.GitNoteASystemBars = {
      setDark: function (dark) {
        invoke('ios_set_system_bars_dark', { dark: !!dark });
      }
    };
  }
})();
"#
    }
    #[cfg(not(target_os = "ios"))]
    {
        "(function () { window.__WEBNOTE_MOBILE__ = true; })();\n"
    }
}

/// 行動端統一注入的腳本：後端位址 + 安全區域 + 平台墊片。
fn mobile_inject_script(base: &str) -> String {
    format!(
        "{}{}{}",
        platform_script(),
        crate::boot::ready_script(base, LOG_HINT),
        insets_script(current_insets())
    )
}

fn apply_api_port(port: u16) -> Result<String, String> {
    if port == 0 {
        return Err("埠號不可為 0".to_string());
    }
    API_PORT.store(port, Ordering::SeqCst);
    eprintln!("[gitnotea] 原生層交付後端埠號：{port}");
    Ok(format!("http://127.0.0.1:{port}"))
}

/// 由原生層在 `Mobile.start()` 之後呼叫，交付埠號。
///
/// 參數刻意用 `u16`：gomobile 回傳的是 `Int`，Kotlin 端直接傳入即可。
/// 收到後立刻把 `boot::ready_script` 注入目前頁面，讓 `__WEBNOTE_NATIVE__`／
/// `__WEBNOTE_INVOKE__` 不必等到下次載入才生效。
#[tauri::command]
fn set_api_port(app: tauri::AppHandle, port: u16) -> Result<(), String> {
    let base = apply_api_port(port)?;
    let script = mobile_inject_script(&base);
    if let Some(window) = app.get_webview_window("main") {
        if let Err(err) = window.eval(&script) {
            eprintln!("[gitnotea] 立即注入後端位址失敗：{err}");
        }
    }
    Ok(())
}

/// 給 iOS 原生層（Objective-C++）直接呼叫的 C ABI。
///
/// Swift／ObjC 端在背景執行緒呼叫 `MobileStart(...)` 拿到埠號後呼叫此函式；
/// 這裡只更新 atomic 並排到主執行緒注入 WebView。即使注入當下 WebView 尚未建立，
/// 頁面載入完成時 `on_page_load` 與前端 `api_base` 輪詢仍會拿到同一個埠號。
#[no_mangle]
pub extern "C" fn gitnotea_set_api_port(port: u16) {
    let base = match apply_api_port(port) {
        Ok(base) => base,
        Err(err) => {
            eprintln!("[gitnotea] 拒絕無效埠號：{err}");
            return;
        }
    };
    let script = mobile_inject_script(&base);
    let handle = APP_HANDLE
        .lock()
        .unwrap_or_else(|err| err.into_inner())
        .clone();
    let Some(app) = handle else {
        eprintln!("[gitnotea] AppHandle 尚未就緒，交由頁面載入／前端重試注入");
        return;
    };
    let app_on_main = app.clone();
    if let Err(err) = app.run_on_main_thread(move || {
        if let Some(window) = app_on_main.get_webview_window("main") {
            if let Err(err) = window.eval(&script) {
                eprintln!("[gitnotea] 主執行緒注入後端位址失敗：{err}");
            }
        } else {
            eprintln!("[gitnotea] 找不到 main WebView，交由前端重試");
        }
    }) {
        eprintln!("[gitnotea] 排入主執行緒失敗：{err}");
    }
}

fn apply_insets(top: u32, bottom: u32, left: u32, right: u32) -> String {
    {
        let mut guard = INSETS.lock().unwrap_or_else(|err| err.into_inner());
        guard.top = top;
        guard.bottom = bottom;
        guard.left = left;
        guard.right = right;
    }
    insets_script(current_insets())
}

/// 由原生層在視窗 inset 變更時呼叫（狀態列／導覽列／旋轉／瀏海）。
///
/// 參數是 **CSS px**（Android 的 dp），Kotlin 端已除以 `displayMetrics.density`。
#[tauri::command]
fn set_insets(app: tauri::AppHandle, top: u32, bottom: u32, left: u32, right: u32) -> Result<(), String> {
    let script = apply_insets(top, bottom, left, right);
    if let Some(window) = app.get_webview_window("main") {
        if let Err(err) = window.eval(&script) {
            eprintln!("[gitnotea] 注入安全區域失敗：{err}");
        }
    }
    Ok(())
}

/// 給 iOS 原生層呼叫的 C ABI：交安全區域（CSS px／UIKit pt）。
///
/// 與 [`gitnotea_set_api_port`] 相同，透過 AppHandle 排到主執行緒注入頁面 CSS 變數。
#[no_mangle]
pub extern "C" fn gitnotea_set_insets(top: u32, bottom: u32, left: u32, right: u32) {
    let script = apply_insets(top, bottom, left, right);
    let handle = APP_HANDLE
        .lock()
        .unwrap_or_else(|err| err.into_inner())
        .clone();
    let Some(app) = handle else {
        return;
    };
    let app_on_main = app.clone();
    if let Err(err) = app.run_on_main_thread(move || {
        if let Some(window) = app_on_main.get_webview_window("main") {
            if let Err(err) = window.eval(&script) {
                eprintln!("[gitnotea] 主執行緒注入安全區域失敗：{err}");
            }
        }
    }) {
        eprintln!("[gitnotea] 排入主執行緒失敗：{err}");
    }
}


/// 目前生效的後端位址（尚未交付時回傳錯誤，讓前端繼續重試）。
#[tauri::command]
fn api_base() -> Result<String, String> {
    api_base_url().ok_or_else(|| "本機服務尚未就緒".to_string())
}

/// 開發期自檢：把 WebView 的載入狀態寫回 logcat。
///
/// 行動端沒有 WebView2 那種 DevTools（`setWebContentsDebuggingEnabled` 預設關閉），
/// 白屏時只能從殼層反問頁面。release 版不會執行（`cfg!` 在編譯期就會被最佳化掉）。
const DIAG_SCRIPT: &str = r#"
(function () {
  function post(msg) {
    try {
      window.__TAURI_INTERNALS__.invoke('mobile_log', { message: String(msg) });
    } catch (err) {}
  }
  try {
    post('ready=' + document.readyState + ' title=' + JSON.stringify(document.title) + ' href=' + location.href);
    post('globals=' + JSON.stringify({
      api: window.__WEBNOTE_API_BASE__ || null,
      native: window.__WEBNOTE_NATIVE__ || null,
      tauri: !!window.__TAURI_INTERNALS__,
      bootError: window.__WEBNOTE_BOOT_ERROR__ || null
    }));
    var text = document.body ? document.body.innerText.replace(/\s+/g, ' ').slice(0, 200) : '(no body)';
    post('text=' + text);
    var root = document.getElementById('app') || document.body;
    post('domNodes=' + document.getElementsByTagName('*').length + ' rootChildren=' + (root ? root.children.length : -1));
  } catch (err) {
    post('diag failed: ' + (err && err.message));
  }
})();
"#;

/// 接收 WebView 的自檢訊息（開發期診斷用）。
#[tauri::command]
fn mobile_log(message: String) {
    if cfg!(debug_assertions) {
        eprintln!("[gitnotea][web] {message}");
    }
}

/// 啟動行動端殼層。
pub fn run() {
    let app = tauri::Builder::default()
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_opener::init())
        // 頁面載入完成後注入後端位址與安全區域；埠號還沒交付就先跳過，交給前端重試。
        .on_page_load(|webview, payload| {
            if payload.event() != tauri::webview::PageLoadEvent::Finished {
                return;
            }
            let Some(base) = api_base_url() else {
                eprintln!("[gitnotea] 頁面已載入，但原生層尚未交付埠號（前端會重試）");
                let early = format!("{}{}", platform_script(), insets_script(current_insets()));
                if let Err(err) = webview.eval(&early) {
                    eprintln!("[gitnotea] 注入平台墊片／安全區域失敗：{err}");
                }
                return;
            };
            let script = mobile_inject_script(&base);
            if let Err(err) = webview.eval(&script) {
                eprintln!("[gitnotea] 注入後端位址失敗：{err}");
            }
        })
        .invoke_handler(tauri::generate_handler![
            set_api_port,
            set_insets,
            api_base,
            mobile_log,
            crate::native::pick_vault_directory,
            crate::native::save_file,
            crate::native::pick_save_path,
            crate::native::open_print_page,
            crate::native::open_external,
            crate::native::open_folder,
            crate::native::print_to_pdf,
            ios_open_attachment,
            ios_save_file,
            ios_print_pdf,
            ios_share_pdf,
            ios_set_system_bars_dark
        ])
        .setup(|app| {
            eprintln!("[gitnotea] 行動端殼層啟動（後端由 gomobile 在 App 內啟動）");
            *APP_HANDLE
                .lock()
                .unwrap_or_else(|err| err.into_inner()) = Some(app.handle().clone());
            if cfg!(debug_assertions) {
                spawn_diagnostics(app.handle().clone());
            }
            Ok(())
        })
        .build(tauri::generate_context!());

    let app = match app {
        Ok(app) => app,
        Err(err) => {
            eprintln!("[gitnotea] 無法啟動行動端殼層：{err}");
            return;
        }
    };

    app.run(|_handle, event| {
        if let RunEvent::Exit = event {
            // 後端的關閉由原生層呼叫 Mobile.stop() 負責（Rust 端碰不到 Go 的 AAR）。
            eprintln!("[gitnotea] 行動端殼層結束");
        }
    });
}

/// iOS 原生層（Objective-C++）以 C ABI 提供的能力。
///
/// 約定：原生端非同步操作完成後呼叫 callback，傳入以 `strdup` 配置的 C 字串：
/// `ok`／`ok:<path>`＝成功；`cancel`＝使用者取消；`error:<code>`＝失敗原因。
#[cfg(target_os = "ios")]
mod ios_bridge {
    use std::ffi::{c_char, c_void, CString};
    use std::sync::mpsc;
    use std::sync::Mutex;
    use std::time::Duration;

    pub type IosCallback = extern "C" fn(ctx: *mut c_void, result: *const c_char);

    pub type OpenAttachmentFn = unsafe extern "C" fn(
        file_name: *const c_char,
        mime_type: *const c_char,
        data_base64: *const c_char,
        ctx: *mut c_void,
        cb: IosCallback,
    );
    pub type SaveFileFn = OpenAttachmentFn;
    pub type DocumentFn = unsafe extern "C" fn(
        html: *const c_char,
        job_name: *const c_char,
        ctx: *mut c_void,
        cb: IosCallback,
    );
    pub type SetDarkFn = unsafe extern "C" fn(dark: bool);

    /// ObjC++ 端在 `+load` 時傳入的函式表。
    ///
    /// 不在 Rust 端直接宣告 `extern "C"`：Tauri 的 iOS build 會同時編譯 `cdylib`，
    /// 而 ObjC++ 符號只存在於 App 主程式，直接引用會讓 cdylib 連結失敗；也不靠在
    /// 執行期 dlsym（App 主程式的 C 符號不一定會進 dynamic symbol table）。
    /// 改由 ObjC++ 主動把函式指標註冊進來，Rust 端存成函式指標呼叫。
    #[repr(C)]
    pub struct IosBridgeTable {
        pub open_attachment: *const c_void,
        pub save_file: *const c_void,
        pub print_pdf: *const c_void,
        pub share_pdf: *const c_void,
        pub set_dark: *const c_void,
    }

    #[derive(Clone, Copy)]
    struct ResolvedBridge {
        open_attachment: OpenAttachmentFn,
        save_file: SaveFileFn,
        print_pdf: DocumentFn,
        share_pdf: DocumentFn,
        set_dark: Option<SetDarkFn>,
    }

    static BRIDGE: Mutex<Option<ResolvedBridge>> = Mutex::new(None);

    fn pointer_to_fn<T: Copy>(ptr: *const c_void) -> Option<T> {
        if ptr.is_null() {
            return None;
        }
        Some(unsafe { std::mem::transmute_copy(&ptr) })
    }

    #[no_mangle]
    pub extern "C" fn gitnotea_ios_install_bridge(table: *const IosBridgeTable) {
        if table.is_null() {
            return;
        }
        let table = unsafe { &*table };
        let open_attachment = pointer_to_fn(table.open_attachment);
        let save_file = pointer_to_fn(table.save_file);
        let print_pdf = pointer_to_fn(table.print_pdf);
        let share_pdf = pointer_to_fn(table.share_pdf);
        let set_dark = pointer_to_fn(table.set_dark);
        let Some((open_attachment, save_file, print_pdf, share_pdf)) =
            open_attachment.zip(save_file).zip(print_pdf).zip(share_pdf).map(
                |(((open_attachment, save_file), print_pdf), share_pdf)| {
                    (open_attachment, save_file, print_pdf, share_pdf)
                },
            )
        else {
            eprintln!("[gitnotea] iOS 原生橋接註冊不完整");
            return;
        };
        let mut guard = BRIDGE.lock().unwrap_or_else(|err| err.into_inner());
        *guard = Some(ResolvedBridge {
            open_attachment,
            save_file,
            print_pdf,
            share_pdf,
            set_dark,
        });
    }

    fn bridge() -> Option<ResolvedBridge> {
        *BRIDGE.lock().unwrap_or_else(|err| err.into_inner())
    }

    pub fn open_attachment_fn() -> Result<OpenAttachmentFn, String> {
        bridge()
            .map(|b| b.open_attachment)
            .ok_or_else(|| "iOS 原生橋接尚未註冊".to_string())
    }

    pub fn save_file_fn() -> Result<SaveFileFn, String> {
        bridge()
            .map(|b| b.save_file)
            .ok_or_else(|| "iOS 原生橋接尚未註冊".to_string())
    }

    pub fn print_pdf_fn() -> Result<DocumentFn, String> {
        bridge()
            .map(|b| b.print_pdf)
            .ok_or_else(|| "iOS 原生橋接尚未註冊".to_string())
    }

    pub fn share_pdf_fn() -> Result<DocumentFn, String> {
        bridge()
            .map(|b| b.share_pdf)
            .ok_or_else(|| "iOS 原生橋接尚未註冊".to_string())
    }

    pub fn set_system_bars_dark_fn() -> Option<SetDarkFn> {
        bridge().and_then(|b| b.set_dark)
    }

    struct CallbackCtx {
        tx: mpsc::SyncSender<String>,
    }

    extern "C" fn on_result(ctx: *mut c_void, result: *const c_char) {
        if ctx.is_null() {
            return;
        }
        let boxed = unsafe { Box::from_raw(ctx as *mut CallbackCtx) };
        let text = if result.is_null() {
            "error:failed".to_string()
        } else {
            unsafe { std::ffi::CStr::from_ptr(result) }
                .to_string_lossy()
                .to_string()
        };
        let _ = boxed.tx.send(text);
    }

    /// 呼叫原生非同步操作並等待 callback（最多 timeout）。
    ///
    /// 逾時時不釋放 ctx：若 callback 之後才到，會由 `on_result` 釋放，避免 use-after-free。
    pub fn wait_for<F: FnOnce(*mut c_void, IosCallback)>(
        timeout: Duration,
        call: F,
    ) -> Result<String, String> {
        let (tx, rx) = mpsc::sync_channel::<String>(1);
        let ctx = Box::into_raw(Box::new(CallbackCtx { tx })) as *mut c_void;
        call(ctx, on_result);
        rx.recv_timeout(timeout).map_err(|_| "timeout".to_string())
    }

    pub fn cstring(value: &str) -> Result<CString, String> {
        CString::new(value).map_err(|_| "輸入含有無效字元".to_string())
    }

    /// `ok`／`ok:<value>` 視為成功；其餘皆為錯誤碼。
    pub fn parse_ok(status: &str) -> Result<String, String> {
        if status == "ok" {
            return Ok(String::new());
        }
        if let Some(value) = status.strip_prefix("ok:") {
            return Ok(value.to_string());
        }
        let code = status.strip_prefix("error:").unwrap_or(status);
        Err(code.to_string())
    }
}

#[cfg(target_os = "ios")]
#[tauri::command]
async fn ios_open_attachment(
    file_name: String,
    mime_type: String,
    data_base64: String,
) -> Result<(), String> {
    let status = tauri::async_runtime::spawn_blocking(move || {
        use ios_bridge::*;
        let name = cstring(&file_name)?;
        let mime = cstring(&mime_type)?;
        let data = cstring(&data_base64)?;
        let func = open_attachment_fn()?;
        wait_for(std::time::Duration::from_secs(300), |ctx, cb| unsafe {
            func(name.as_ptr(), mime.as_ptr(), data.as_ptr(), ctx, cb);
        })
    })
    .await
    .map_err(|err| format!("原生開啟作業異常：{err}"))??;
    ios_bridge::parse_ok(&status).map(|_| ())
}

#[cfg(target_os = "ios")]
#[tauri::command]
async fn ios_save_file(
    file_name: String,
    mime_type: String,
    data_base64: String,
) -> Result<Option<String>, String> {
    let status = tauri::async_runtime::spawn_blocking(move || {
        use ios_bridge::*;
        let name = cstring(&file_name)?;
        let mime = cstring(&mime_type)?;
        let data = cstring(&data_base64)?;
        let func = save_file_fn()?;
        wait_for(std::time::Duration::from_secs(300), |ctx, cb| unsafe {
            func(name.as_ptr(), mime.as_ptr(), data.as_ptr(), ctx, cb);
        })
    })
    .await
    .map_err(|err| format!("原生儲存作業異常：{err}"))??;
    if status == "cancel" {
        return Ok(None);
    }
    ios_bridge::parse_ok(&status).map(|path| Some(path))
}

#[cfg(target_os = "ios")]
#[tauri::command]
async fn ios_print_pdf(html: String, job_name: String) -> Result<(), String> {
    let status = tauri::async_runtime::spawn_blocking(move || {
        use ios_bridge::*;
        let html = cstring(&html)?;
        let name = cstring(&job_name)?;
        let func = print_pdf_fn()?;
        wait_for(std::time::Duration::from_secs(300), |ctx, cb| unsafe {
            func(html.as_ptr(), name.as_ptr(), ctx, cb);
        })
    })
    .await
    .map_err(|err| format!("原生列印作業異常：{err}"))??;
    ios_bridge::parse_ok(&status).map(|_| ())
}

#[cfg(target_os = "ios")]
#[tauri::command]
async fn ios_share_pdf(html: String, job_name: String) -> Result<(), String> {
    let status = tauri::async_runtime::spawn_blocking(move || {
        use ios_bridge::*;
        let html = cstring(&html)?;
        let name = cstring(&job_name)?;
        let func = share_pdf_fn()?;
        wait_for(std::time::Duration::from_secs(300), |ctx, cb| unsafe {
            func(html.as_ptr(), name.as_ptr(), ctx, cb);
        })
    })
    .await
    .map_err(|err| format!("原生分享作業異常：{err}"))??;
    ios_bridge::parse_ok(&status).map(|_| ())
}

#[cfg(target_os = "ios")]
#[tauri::command]
fn ios_set_system_bars_dark(dark: bool) {
    if let Some(func) = ios_bridge::set_system_bars_dark_fn() {
        unsafe { func(dark) };
    }
}

#[cfg(not(target_os = "ios"))]
#[tauri::command]
async fn ios_open_attachment(
    _file_name: String,
    _mime_type: String,
    _data_base64: String,
) -> Result<(), String> {
    Err("僅 iOS 支援".to_string())
}

#[cfg(not(target_os = "ios"))]
#[tauri::command]
async fn ios_save_file(
    _file_name: String,
    _mime_type: String,
    _data_base64: String,
) -> Result<Option<String>, String> {
    Err("僅 iOS 支援".to_string())
}

#[cfg(not(target_os = "ios"))]
#[tauri::command]
async fn ios_print_pdf(_html: String, _job_name: String) -> Result<(), String> {
    Err("僅 iOS 支援".to_string())
}

#[cfg(not(target_os = "ios"))]
#[tauri::command]
async fn ios_share_pdf(_html: String, _job_name: String) -> Result<(), String> {
    Err("僅 iOS 支援".to_string())
}

#[cfg(not(target_os = "ios"))]
#[tauri::command]
fn ios_set_system_bars_dark(_dark: bool) {}

/// 等頁面載入後把 WebView 狀態印回 logcat（僅開發期）。
fn spawn_diagnostics(handle: tauri::AppHandle) {
    eprintln!("[gitnotea] 診斷：背景執行緒已啟動");
    std::thread::spawn(move || {
        // 模擬器（swiftshader）首次建立 WebView 可能要 40 秒以上，因此分階段探測。
        for round in 1..=8 {
            std::thread::sleep(std::time::Duration::from_secs(10));
            let labels: Vec<String> = handle.webview_windows().keys().cloned().collect();
            eprintln!("[gitnotea] 診斷 {round}：webview 視窗 = {labels:?}");
            if labels.is_empty() {
                continue;
            }
            let window = handle
                .get_webview_window("main")
                .or_else(|| handle.webview_windows().into_values().next());
            let Some(window) = window else { continue };
            let url = window
                .url()
                .map(|u| u.to_string())
                .unwrap_or_else(|err| format!("(讀取失敗: {err})"));
            eprintln!("[gitnotea] 診斷 {round}：url = {url}");
            if let Err(err) = window.eval(DIAG_SCRIPT) {
                eprintln!("[gitnotea] 診斷 {round}：eval 失敗 {err}");
            }
        }
    });
}
