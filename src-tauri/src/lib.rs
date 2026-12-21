//! GitNoteA 殼層入口：依平台分派到桌面版（sidecar 子行程）或行動端（gomobile 內嵌）。
//!
//! - `desktop.rs`：Tauri v2 桌面殼層，以子行程啟動 Go sidecar 並以 `127.0.0.1:<port>` 連線。
//! - `mobile.rs`：Android／iOS 殼層。後端由 `cmd/mobile` 編成 `.aar`／`.xcframework`，
//!   在 App 內 in-process 啟動（APK 沙箱內無法 spawn 獨立執行檔），因此 Rust 端
//!   不解析 sidecar、也不自建視窗。
//!
//! 前端兩者共用同一份 `web/`，只靠 `window.__WEBNOTE_API_BASE__` 決定 API 位址。

pub mod boot;
// 行動端殼層只在 Android／iOS 編譯。桌面版若也編進 `mobile::run()`，`generate_context!`
// 會被展開兩次，macOS 上兩個 `_EMBED_INFO_PLIST` 符號相撞（`symbol already defined`），
// macOS 桌面版因此無法建置。
#[cfg(mobile)]
pub mod mobile;
pub mod native;

#[cfg(desktop)]
pub mod desktop;
#[cfg(desktop)]
pub mod sidecar;

/// 依目前平台啟動殼層。
#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    #[cfg(desktop)]
    {
        desktop::run();
    }
    #[cfg(mobile)]
    {
        mobile::run();
    }
}