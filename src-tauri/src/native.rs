//! 原生能力：資料夾選擇、另存新檔、外部連結。
//!
//! 前端一律透過 `window.__WEBNOTE_INVOKE__(command, args)` 呼叫，因此不需要在
//! `capabilities/` 開放 dialog／fs／opener 的 JS 權限；權限邊界留在 Rust 端：
//! - `open_external` 只接受 `http(s)://`；
//! - `save_file` 只寫入使用者在原生「另存新檔」對話框選定的路徑。
//!
//! 對話框使用 callback 形式搭配 channel，讓 command 執行緒等待結果而不佔用主執行緒
//!（dialog 的 blocking API 不能從主執行緒呼叫）。

use std::sync::mpsc;
use std::time::Duration;

use tauri::AppHandle;
#[cfg(windows)]
use tauri::Manager;
use tauri_plugin_dialog::DialogExt;
use tauri_plugin_opener::OpenerExt;

/// 使用者放著對話框不動作的上限（避免 command 永遠卡住）。
const DIALOG_TIMEOUT: Duration = Duration::from_secs(600);

/// 挑選本機 Vault 目錄；使用者取消時回傳 `None`。
///
/// 行動端沒有資料夾選擇器（Android 的 vault 固定落在 App 私有目錄，見 plan-03 M2），
/// 因此只在桌面版註冊真正的實作，行動端回傳錯誤讓前端改用預設目錄。
#[cfg(desktop)]
#[tauri::command]
pub async fn pick_vault_directory(app: AppHandle) -> Result<Option<String>, String> {
    let (tx, rx) = mpsc::channel();
    app.dialog().file().pick_folder(move |picked| {
        let _ = tx.send(picked);
    });
    match rx.recv_timeout(DIALOG_TIMEOUT) {
        Ok(Some(path)) => path
            .into_path()
            .map(|p| Some(p.display().to_string()))
            .map_err(|err| format!("無法解析選擇的資料夾：{err}")),
        Ok(None) => Ok(None),
        Err(_) => Err("資料夾選擇逾時".to_string()),
    }
}

/// 行動端不使用資料夾選擇器（沒有對應的原生 API，且 vault 固定在 App 私有目錄）。
#[cfg(mobile)]
#[tauri::command]
pub async fn pick_vault_directory(_app: AppHandle) -> Result<Option<String>, String> {
    Err("行動端使用 App 私有目錄，不需選擇資料夾".to_string())
}

/// 另存新檔：`data` 為前端已下載好的位元組（避免 Rust 端重做一次認證）。
/// 回傳實際寫入的路徑；使用者取消時回傳 `None`。
#[tauri::command]
pub async fn save_file(
    app: AppHandle,
    suggested_name: String,
    data: Vec<u8>,
) -> Result<Option<String>, String> {
    let name = sanitize_file_name(&suggested_name);
    let (tx, rx) = mpsc::channel();
    app.dialog()
        .file()
        .set_file_name(&name)
        .save_file(move |picked| {
            let _ = tx.send(picked);
        });

    let target = match rx.recv_timeout(DIALOG_TIMEOUT) {
        Ok(Some(path)) => path.into_path().map_err(|err| format!("無法解析儲存路徑：{err}"))?,
        Ok(None) => return Ok(None),
        Err(_) => return Err("另存新檔逾時".to_string()),
    };
    std::fs::write(&target, &data).map_err(|err| format!("寫入 {} 失敗：{err}", target.display()))?;
    Ok(Some(target.display().to_string()))
}

/// 只選存檔路徑（不寫檔），供匯出 PDF 先取目標路徑再交給 `print_to_pdf`。
/// 使用者取消時回傳 `None`。
#[tauri::command]
pub async fn pick_save_path(
    app: AppHandle,
    suggested_name: String,
) -> Result<Option<String>, String> {
    let name = sanitize_file_name(&suggested_name);
    let (tx, rx) = mpsc::channel();
    app.dialog()
        .file()
        .set_file_name(&name)
        .save_file(move |picked| {
            let _ = tx.send(picked);
        });
    match rx.recv_timeout(DIALOG_TIMEOUT) {
        Ok(Some(path)) => path
            .into_path()
            .map(|p| Some(p.display().to_string()))
            .map_err(|err| format!("無法解析儲存路徑：{err}")),
        Ok(None) => Ok(None),
        Err(_) => Err("另存新檔逾時".to_string()),
    }
}

/// 以系統預設瀏覽器開啟外部連結（WebView 內不應直接導航離開 App）。
#[tauri::command]
pub async fn open_external(app: AppHandle, url: String) -> Result<(), String> {
    let trimmed = url.trim();
    if !is_external_http_url(trimmed) {
        return Err("只允許以 http(s) 開啟外部連結".to_string());
    }
    app.opener()
        .open_url(trimmed, None::<&str>)
        .map_err(|err| format!("無法開啟瀏覽器：{err}"))
}

/// 在系統檔案總管開啟資料夾（筆記副本的「打開檔位置」）。
/// 只接受實際存在的目錄，避免前端傳入任意路徑字串造成誤導性錯誤。
#[tauri::command]
pub async fn open_folder(app: AppHandle, path: String) -> Result<(), String> {
    let trimmed = path.trim();
    if trimmed.is_empty() {
        return Err("資料夾路徑不可為空".to_string());
    }
    let dir = std::path::PathBuf::from(trimmed);
    if !dir.is_dir() {
        return Err("資料夾不存在".to_string());
    }
    app.opener()
        .open_path(dir.display().to_string(), None::<&str>)
        .map_err(|err| format!("無法開啟資料夾：{err}"))
}

/// 把一段列印用 HTML 寫成暫存檔，並用系統預設瀏覽器開啟；頁面載入後自動彈出列印對話框。
///
/// 桌面版「匯出 PDF」走這條：由瀏覽器自己列印（使用者選「另存為 PDF」），
/// 避開 Tauri/WebView2 的列印對話框會拖垮 App、以及原生 PrintToPdf 的渲染問題。
/// HTML 內建議已含 `onload → window.print()`（由前端組出）。
#[tauri::command]
pub async fn open_print_page(app: AppHandle, html: String, title: String) -> Result<(), String> {
    let stem = sanitize_file_name(&title);
    let file_name = format!(
        "gitnotea-print-{}-{}.html",
        std::process::id(),
        stem.trim_end_matches(".pdf")
    );
    let dir = std::env::temp_dir();
    let path = dir.join(file_name);
    std::fs::write(&path, html.as_bytes())
        .map_err(|err| format!("寫入列印頁面失敗：{err}"))?;
    app.opener()
        .open_path(path.display().to_string(), None::<&str>)
        .map_err(|err| format!("無法以瀏覽器開啟列印頁面：{err}"))
}

/// 以 WebView2 原生 `PrintToPdf` 把一段 HTML 存成 PDF 檔。
///
/// 為何不用 JS `window.print()`：Tauri/WebView2 的列印對話框會拖垮整個 App（已實測），
/// 而 WebView2 原生 `ICoreWebView2_7::PrintToPdf` 可直接產生 PDF 檔，不彈列印 UI、不崩。
///
/// 在隱藏的子 WebView 中載入傳入的 HTML（與 App 畫面完全隔離，避免列印到側欄 UI），
/// 等頁面載入完成後列印到 `path`。僅 Windows 實作；其他平台回傳不支援。
#[cfg(windows)]
#[tauri::command]
pub async fn print_to_pdf(app: AppHandle, html: String, path: String) -> Result<(), String> {
    use std::sync::mpsc;
    use webview2_com::Microsoft::Web::WebView2::Win32::{
        ICoreWebView2Environment6, ICoreWebView2_7,
    };
    use webview2_com::PrintToPdfCompletedHandler;
    use windows::core::{Interface, HSTRING};

    let target = std::path::PathBuf::from(&path);
    if target.as_os_str().is_empty() {
        return Err("存檔路徑不可為空".to_string());
    }

    // 前端已組好的完整列印 HTML 以 data URL 載入隱藏子視窗。
    let data_url = format!("data:text/html;charset=utf-8,{}", percent_encode(&html));
    let label = format!("pdf-print-{}", std::process::id());
    let (tx, rx) = mpsc::channel::<Result<(), String>>();

    let window = app
        .get_webview_window("main")
        .ok_or_else(|| "找不到主視窗".to_string())?;
    tauri::WebviewWindowBuilder::new(
        &window.app_handle().clone(),
        &label,
        tauri::WebviewUrl::External(
            data_url.parse().map_err(|e| format!("列印內容網址不合法：{e}"))?,
        ),
    )
    .visible(false)
    .skip_taskbar(true)
    .build()
    .map_err(|e| format!("建立列印視窗失敗：{e}"))?;

    // data URL 載入極快；給 WebView 一點時間完成排版再列印（PrintToPdf 會捕捉當前 DOM）。
    // async command 在 Tokio worker 執行，短暫阻塞不影響主 UI 執行緒。
    std::thread::sleep(std::time::Duration::from_millis(600));

    let app_for_print = window.app_handle().clone();
    let label_for_print = label.clone();
    window
        .app_handle()
        .get_webview_window(&label)
        .ok_or_else(|| "列印視窗建立失敗".to_string())?
        .with_webview(move |webview| {
            let result = (|| -> Result<(), String> {
                let controller = webview.controller();
                let core = unsafe {
                    controller
                        .CoreWebView2()
                        .map_err(|e| format!("取得 WebView2 核心失敗：{e}"))?
                };
                let webview7: ICoreWebView2_7 = core
                    .cast()
                    .map_err(|e| format!("WebView2 版本過舊，不支援 PDF 列印：{e}"))?;
                let env6: ICoreWebView2Environment6 = webview
                    .environment()
                    .cast()
                    .map_err(|e| format!("取得列印設定失敗：{e}"))?;
                let settings = unsafe {
                    env6.CreatePrintSettings()
                        .map_err(|e| format!("建立列印設定失敗：{e}"))?
                };
                let path_wide = HSTRING::from(target.to_string_lossy().to_string());
                PrintToPdfCompletedHandler::wait_for_async_operation(
                    Box::new(move |handler| unsafe {
                        webview7
                            .PrintToPdf(&path_wide, &settings, &handler)
                            .map_err(webview2_com::Error::WindowsError)
                    }),
                    Box::new(|error_code, is_successful: bool| {
                        error_code?;
                        if !is_successful {
                            return Err(windows::core::Error::from(
                                windows::Win32::Foundation::E_FAIL,
                            ));
                        }
                        Ok(())
                    }),
                )
                .map_err(|e| format!("列印 PDF 失敗：{e}"))
            })();
            let _ = tx.send(result);
        })
        .map_err(|e| format!("無法存取列印 WebView：{e}"))?;

    let print_result = rx.recv_timeout(DIALOG_TIMEOUT);
    // 清理隱藏列印視窗。
    if let Some(w) = app_for_print.get_webview_window(&label_for_print) {
        let _ = w.close();
    }
    print_result.map_err(|_| "列印 PDF 逾時".to_string())?
}

#[cfg(not(windows))]
#[tauri::command]
pub async fn print_to_pdf(_app: AppHandle, _html: String, _path: String) -> Result<(), String> {
    Err("目前僅支援 Windows 匯出 PDF".to_string())
}

/// data URL 用的百分號編碼（UTF-8）；保留 URL 安全字元以縮短長度。
#[cfg(windows)]
fn percent_encode(input: &str) -> String {
    let mut out = String::with_capacity(input.len() * 3);
    for b in input.as_bytes() {
        match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                out.push(*b as char)
            }
            _ => out.push_str(&format!("%{:02X}", b)),
        }
    }
    out
}

/// 只放行 http(s)；`javascript:`、`file:` 等一律拒絕。
/// loopback 位址平時一律拒絕（避免把 App 自己的 API 開到瀏覽器），
/// 例外是單機 OAuth 的固定回呼服務入口，以及 service 一鍵授權配對頁（開發時 service 可能跑在 localhost）：
/// 授權必須在系統瀏覽器完成。
pub fn is_external_http_url(url: &str) -> bool {
    let lower = url.trim().to_ascii_lowercase();
    if !(lower.starts_with("http://") || lower.starts_with("https://")) {
        return false;
    }
    let loopback = lower.starts_with("http://localhost")
        || lower.starts_with("http://127.0.0.1")
        || lower.starts_with("https://localhost")
        || lower.starts_with("https://127.0.0.1");
    if !loopback {
        return true;
    }
    lower.starts_with("http://127.0.0.1:53682/api/v1/local/oauth/") || is_loopback_pair_page(url)
}

/// 只接受 `http://{localhost|127.0.0.1}[:port]/desktop/pair`（可帶 fragment 配對碼）；
/// 不接受帳密、其他路徑或主機，避免被拿來開啟 App 自己的 API 或其他本機服務頁面。
fn is_loopback_pair_page(url: &str) -> bool {
    let lower = url.trim().to_ascii_lowercase();
    let Some(rest) = lower.strip_prefix("http://") else {
        return false;
    };
    if rest.contains('@') {
        return false;
    }
    let Some(slash) = rest.find('/') else {
        return false;
    };
    let (hostport, path) = rest.split_at(slash);
    let (host, port_ok) = match hostport.rsplit_once(':') {
        Some((h, p)) => (h, !p.is_empty() && p.chars().all(|c| c.is_ascii_digit())),
        None => (hostport, true),
    };
    if !(host == "127.0.0.1" || host == "localhost") || !port_ok {
        return false;
    }
    let path_only = path.split(['?', '#']).next().unwrap_or("");
    path_only == "/desktop/pair" || path_only == "/desktop/pair/"
}

/// 清掉會讓另存新檔失敗的字元（路徑分隔、Windows 保留字元）。
pub fn sanitize_file_name(raw: &str) -> String {
    let base = raw
        .rsplit(['/', '\\'])
        .next()
        .unwrap_or("download")
        .trim();
    let cleaned: String = base
        .chars()
        .map(|c| match c {
            '<' | '>' | ':' | '"' | '|' | '?' | '*' | '\0'..='\u{1f}' => '_',
            other => other,
        })
        .collect();
    let cleaned = cleaned.trim_matches(['.', ' ']).to_string();
    if cleaned.is_empty() {
        "download".to_string()
    } else {
        cleaned
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_http_external_allowed() {
        assert!(is_external_http_url("https://github.com/houzin"));
        assert!(is_external_http_url("http://example.com/a?b=1"));
        assert!(!is_external_http_url("javascript:alert(1)"));
        assert!(!is_external_http_url("file:///etc/passwd"));
        assert!(!is_external_http_url("http://127.0.0.1:8080/api/v1"));
        assert!(!is_external_http_url("http://localhost:5173/"));
        assert!(!is_external_http_url("  "));
        // 單機 OAuth：僅固定回呼服務的授權入口放行
        assert!(is_external_http_url(
            "http://127.0.0.1:53682/api/v1/local/oauth/gitea-self/login"
        ));
        assert!(!is_external_http_url("http://127.0.0.1:53682/api/v1/auth/check"));
        assert!(!is_external_http_url("http://127.0.0.1:53682@evil.com/"));
        // service 一鍵授權配對頁（開發時可跑在 localhost）
        assert!(is_external_http_url(
            "http://localhost:8080/desktop/pair#code=abc"
        ));
        assert!(is_external_http_url("http://127.0.0.1:5173/desktop/pair"));
        assert!(!is_external_http_url("http://127.0.0.1:8080/api/v1"));
        assert!(!is_external_http_url(
            "http://127.0.0.1:8080@evil.com/desktop/pair"
        ));
        // 外部網域的 service 授權頁照常放行（部署時 service 有網域）
        assert!(is_external_http_url("https://note.example.com/desktop/pair#code=abc"));
    }

    #[test]
    fn strips_paths_and_illegal_chars() {
        assert_eq!(sanitize_file_name("note.md"), "note.md");
        assert_eq!(sanitize_file_name("a/b/c.png"), "c.png");
        assert_eq!(sanitize_file_name("a\\b\\c.png"), "c.png");
        assert_eq!(sanitize_file_name("bad:name?.txt"), "bad_name_.txt");
        assert_eq!(sanitize_file_name("   "), "download");
        assert_eq!(sanitize_file_name("..."), "download");
    }
}
