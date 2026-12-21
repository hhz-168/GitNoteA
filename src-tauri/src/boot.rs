//! 注入到 WebView 的啟動腳本。
//!
//! 桌面版與行動端共用同一份：殼層負責「告訴前端 API 在哪、IPC 怎麼呼叫」，
//! 前端只讀 `window.__WEBNOTE_*` 這些旗標，不關心背後是 sidecar 或 in-process 後端。
//!
//! 時機差異：
//! - 桌面：`WebviewWindowBuilder::initialization_script`，頁面載入前就注入（第一次請求即可用）。
//! - 行動：拿到 WebView 時頁面已在載入，改用 `on_page_load` 於載入完成後注入；
//!   `platform.ts` 的 `waitForApiBase()` 會重試，因此晚到不影響最終結果。

/// 把字串轉成安全的 JS 字面量。
pub fn js_string(value: &str) -> String {
    serde_json::to_string(value).unwrap_or_else(|_| "\"\"".to_string())
}

/// 共用的 IPC 包裝：行動端與桌面端都透過它呼叫 Rust command。
const INVOKE_SHIM: &str = "\
window.__WEBNOTE_INVOKE__ = function (cmd, args) {\n\
  var internal = window.__TAURI_INTERNALS__;\n\
  var invoke = internal && internal.invoke;\n\
  if (!invoke && window.__TAURI__ && window.__TAURI__.core) invoke = window.__TAURI__.core.invoke;\n\
  return invoke ? invoke(cmd, args) : Promise.reject(new Error('no tauri ipc'));\n\
};\n";

/// 正常啟動時注入的腳本：告訴前端後端位址。
pub fn ready_script(base_url: &str, log_path: &str) -> String {
    format!(
        "window.__WEBNOTE_API_BASE__ = {base};\n\
         window.__WEBNOTE_NATIVE__ = true;\n\
         window.__WEBNOTE_SIDECAR_LOG__ = {log};\n\
         {shim}\
         window.__WEBNOTE_RESTART_SIDECAR__ = function () {{\n\
           return window.__WEBNOTE_INVOKE__('restart_sidecar');\n\
         }};\n",
        base = js_string(base_url),
        log = js_string(log_path),
        shim = INVOKE_SHIM,
    )
}

/// 啟動失敗時注入的腳本：前端 `main.ts` 會直接顯示錯誤頁（不進入白屏）。
pub fn boot_error_script(message: &str, log_path: &str) -> String {
    format!(
        "window.__WEBNOTE_NATIVE__ = true;\n\
         window.__WEBNOTE_API_BASE__ = '';\n\
         window.__WEBNOTE_BOOT_ERROR__ = {msg};\n\
         window.__WEBNOTE_SIDECAR_LOG__ = {log};\n\
         {shim}\
         window.__WEBNOTE_RESTART_SIDECAR__ = function () {{\n\
           return window.__WEBNOTE_INVOKE__('restart_sidecar');\n\
         }};\n",
        msg = js_string(message),
        log = js_string(log_path),
        shim = INVOKE_SHIM,
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn embeds_base_url_and_log_path() {
        let script = ready_script("http://127.0.0.1:63540", "C:\\logs\\sidecar.log");
        assert!(script.contains(r#"window.__WEBNOTE_API_BASE__ = "http://127.0.0.1:63540";"#));
        // 反斜線必須被轉義，否則整段腳本語法錯誤。
        assert!(script.contains(r#"C:\\logs\\sidecar.log"#));
        assert!(script.contains("window.__WEBNOTE_NATIVE__ = true"));
    }

    #[test]
    fn escapes_quotes_in_error_message() {
        let script = boot_error_script("找不到 sidecar（\"x\"）", "/tmp/log");
        assert!(script.contains(r#"\"x\""#));
        assert!(script.contains("window.__WEBNOTE_BOOT_ERROR__"));
    }
}
