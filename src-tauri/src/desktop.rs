//! 桌面版殼層（Tauri v2 + Go sidecar 子行程）。
//!
//! 啟動順序：
//! 1. 解析 AppData／日誌目錄，以 `--headless --port=0 --shutdown-on-stdin` 啟動 Go sidecar；
//! 2. 等待 sidecar 在 stdout 印出 `PORT=<n>`（逾時 10 秒）；
//! 3. 以 `initialization_script` 在建窗前注入 `window.__WEBNOTE_API_BASE__`，因此前端
//!    `ensureApiReady()` 第一次就能拿到正確位址（不依賴重試）；
//! 4. 背景監控 sidecar：意外結束時在頁面上覆蓋「本機服務已停止」與日誌路徑、重新啟動按鈕；
//! 5. 關閉 App 時先關閉 sidecar 的 stdin（觸發 Go 端優雅關閉、SQLite 正常收尾），
//!    超過 5 秒才強制 kill。
//!
//! 行動端不走這條路（APK 內不能 spawn 子行程），見 `mobile.rs` 與 `cmd/mobile`。

use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant, SystemTime};

use tauri::{AppHandle, Manager, RunEvent, State, WebviewUrl, WebviewWindowBuilder};

use crate::sidecar::{
    bundled_sidecar_name, resolve_sidecar_path, sidecar_file_name, Sidecar, HANDSHAKE_TIMEOUT,
};

/// 監控 sidecar 是否仍存活的輪詢間隔。
const MONITOR_INTERVAL: Duration = Duration::from_millis(500);

const WINDOW_LABEL: &str = "main";

fn target_triple() -> &'static str {
    env!("GITNOTEA_TARGET_TRIPLE")
}

/// 桌面版固定使用的目錄（首次啟動會建立）。
#[derive(Clone)]
struct DesktopPaths {
    data_dir: PathBuf,
    log_path: PathBuf,
}

impl DesktopPaths {
    fn resolve(app: &AppHandle) -> Result<Self, String> {
        let data_dir = desktop_data_dir(app)?;
        let log_dir = app
            .path()
            .app_log_dir()
            .map_err(|err| format!("無法取得日誌目錄：{err}"))?;
        std::fs::create_dir_all(&data_dir)
            .map_err(|err| format!("無法建立資料目錄 {}：{err}", data_dir.display()))?;
        std::fs::create_dir_all(&log_dir)
            .map_err(|err| format!("無法建立日誌目錄 {}：{err}", log_dir.display()))?;
        Ok(Self {
            data_dir,
            log_path: log_dir.join("sidecar.log"),
        })
    }
}

/// 依平台慣例決定資料目錄（與 Tauri 的 `app_data_dir()` 不同：Windows／Linux 不帶 identifier）。
/// 可用 `GITNOTEA_DATA_DIR` 覆寫（開發／測試用）。
fn desktop_data_dir(app: &AppHandle) -> Result<PathBuf, String> {
    if let Ok(override_dir) = std::env::var("GITNOTEA_DATA_DIR") {
        if !override_dir.trim().is_empty() {
            return Ok(PathBuf::from(override_dir));
        }
    }

    let preferred = platform_data_dir();
    if let Some(dir) = preferred.as_ref() {
        migrate_legacy_data_dir(app, dir);
        return Ok(dir.clone());
    }
    app.path()
        .app_data_dir()
        .map_err(|err| format!("無法取得 AppData 目錄：{err}"))
}

#[cfg(windows)]
fn platform_data_dir() -> Option<PathBuf> {
    std::env::var_os("APPDATA")
        .filter(|v| !v.is_empty())
        .map(|v| PathBuf::from(v).join("houzin-webnote"))
}

#[cfg(target_os = "macos")]
fn platform_data_dir() -> Option<PathBuf> {
    std::env::var_os("HOME")
        .filter(|v| !v.is_empty())
        .map(|v| PathBuf::from(v).join("Library/Application Support/com.houzin.webnote"))
}

#[cfg(all(unix, not(target_os = "macos")))]
fn platform_data_dir() -> Option<PathBuf> {
    if let Some(xdg) = std::env::var_os("XDG_DATA_HOME").filter(|v| !v.is_empty()) {
        return Some(PathBuf::from(xdg).join("houzin-webnote"));
    }
    std::env::var_os("HOME")
        .filter(|v| !v.is_empty())
        .map(|v| PathBuf::from(v).join(".local/share/houzin-webnote"))
}

#[cfg(not(any(windows, unix)))]
fn platform_data_dir() -> Option<PathBuf> {
    None
}

/// D3 起資料目錄是 `app_data_dir()`（Windows 為 `%APPDATA%\com.houzin.webnote`）；
/// D4 改成不帶 identifier 的 `%APPDATA%\houzin-webnote`。若新目錄還沒有資料庫、
/// 舊目錄有，就整份搬過來，讓既有連線與筆記不用重設。
fn migrate_legacy_data_dir(app: &AppHandle, target: &Path) {
    if target.join("app.db").is_file() {
        return;
    }
    let Ok(legacy) = app.path().app_data_dir() else {
        return;
    };
    if legacy == target || !legacy.join("app.db").is_file() {
        return;
    }
    match copy_dir_all(&legacy, target) {
        Ok(()) => eprintln!(
            "[gitnotea] 已將資料目錄從 {} 遷移到 {}",
            legacy.display(),
            target.display()
        ),
        Err(err) => eprintln!(
            "[gitnotea] 資料目錄遷移失敗（{} → {}）：{err}",
            legacy.display(),
            target.display()
        ),
    }
}

fn copy_dir_all(from: &Path, to: &Path) -> std::io::Result<()> {
    std::fs::create_dir_all(to)?;
    for entry in std::fs::read_dir(from)? {
        let entry = entry?;
        let src = entry.path();
        let dst = to.join(entry.file_name());
        // 舊 DB 的 -shm／-wal 不搬：讓 SQLite 用主檔重建，避免帶入不一致的狀態。
        let name = entry.file_name().to_string_lossy().to_string();
        if name.ends_with("-wal") || name.ends_with("-shm") {
            continue;
        }
        if entry.file_type()?.is_dir() {
            copy_dir_all(&src, &dst)?;
        } else {
            std::fs::copy(&src, &dst)?;
        }
    }
    Ok(())
}

/// 一次 sidecar 生命週期。每次 restart 都換一個新的 `generation`，
/// 舊的監控執行緒看到 generation 不符就安靜退出，不會誤報崩潰。
struct RunningSidecar {
    generation: u64,
    handle: Arc<Mutex<Sidecar>>,
}

pub struct AppState {
    paths: DesktopPaths,
    program: Option<PathBuf>,
    running: Mutex<Option<RunningSidecar>>,
    generation: AtomicU64,
}

impl AppState {
    fn new(paths: DesktopPaths, program: Option<PathBuf>) -> Self {
        Self {
            paths,
            program,
            running: Mutex::new(None),
            generation: AtomicU64::new(0),
        }
    }

    /// 接管一個剛完成握手的 sidecar，並啟動存活監控。
    fn attach(&self, app: AppHandle, sidecar: Sidecar) {
        let generation = self.generation.fetch_add(1, Ordering::SeqCst) + 1;
        let handle = Arc::new(Mutex::new(sidecar));
        if let Ok(mut slot) = self.running.lock() {
            *slot = Some(RunningSidecar {
                generation,
                handle: Arc::clone(&handle),
            });
        }
        self.spawn_monitor(app, handle, generation);
    }

    fn spawn_monitor(&self, app: AppHandle, handle: Arc<Mutex<Sidecar>>, generation: u64) {
        let log_path = self.paths.log_path.clone();
        thread::spawn(move || loop {
            thread::sleep(MONITOR_INTERVAL);
            let exited = match handle.lock() {
                Ok(mut guard) => guard.try_wait(),
                Err(_) => return,
            };
            match exited {
                // 已由 shutdown／restart 接管：不是崩潰，安靜退出。
                None => continue,
                Some(code) => {
                    if let Some(state) = app.try_state::<AppState>() {
                        if state.generation.load(Ordering::SeqCst) != generation {
                            return;
                        }
                        state.forget(generation);
                    }
                    show_crash_overlay(&app, &log_path, code);
                    return;
                }
            }
        });
    }

    /// 清掉指定 generation 的執行中紀錄（不關閉行程；行程已自行結束）。
    fn forget(&self, generation: u64) {
        if let Ok(mut slot) = self.running.lock() {
            if slot.as_ref().map(|r| r.generation) == Some(generation) {
                *slot = None;
            }
        }
    }

    /// 優雅停止目前執行中的 sidecar（若無則什麼都不做）。
    fn stop_sidecar(&self) {
        let running = match self.running.lock() {
            Ok(mut slot) => slot.take(),
            Err(_) => None,
        };
        if let Some(running) = running {
            // 先讓 generation 失效，避免監控執行緒把「我們自己關掉的」誤判為崩潰。
            self.generation.fetch_add(1, Ordering::SeqCst);
            if let Ok(mut sidecar) = running.handle.lock() {
                let graceful = sidecar.shutdown();
                if !graceful {
                    eprintln!("[gitnotea] sidecar 未在時限內結束，已強制終止");
                }
            }
        }
    }
}

fn sidecar_candidates(app: &AppHandle) -> (PathBuf, PathBuf) {
    let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
    let resource_dir = app
        .path()
        .resource_dir()
        .unwrap_or_else(|_| manifest_dir.clone());
    let exe_dir = std::env::current_exe()
        .ok()
        .and_then(|path| path.parent().map(Path::to_path_buf))
        .unwrap_or_else(|| manifest_dir.clone());
    (resource_dir, exe_dir)
}

fn locate_sidecar(app: &AppHandle) -> Option<PathBuf> {
    let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
    let (resource_dir, exe_dir) = sidecar_candidates(app);
    #[cfg(debug_assertions)]
    seed_dev_sidecar(&exe_dir, &manifest_dir);
    resolve_sidecar_path(
        &resource_dir,
        &exe_dir,
        &manifest_dir,
        target_triple(),
    )
}

/// 開發模式首次啟動：把 `binaries/<triple>` 複製成 `dev-sidecar/<triple>`，
/// 後續 Go 熱重載只更新這份副本（不觸碰被 cargo 監看的 `binaries/`）。
#[cfg(debug_assertions)]
fn seed_dev_sidecar(exe_dir: &Path, manifest_dir: &Path) {
    let dev = crate::sidecar::dev_sidecar_path(exe_dir, target_triple());
    if dev.is_file() {
        return;
    }
    let source = manifest_dir
        .join("binaries")
        .join(sidecar_file_name(target_triple()));
    if !source.is_file() {
        return;
    }
    if let Some(parent) = dev.parent() {
        let _ = std::fs::create_dir_all(parent);
    }
    let _ = std::fs::copy(&source, &dev);
}

fn missing_sidecar_message() -> String {
    format!(
        "找不到 sidecar 執行檔（{}）。\n請先執行 scripts/build-sidecar.ps1 產生 src-tauri/binaries/{}，再重新啟動。",
        bundled_sidecar_name(),
        sidecar_file_name(target_triple())
    )
}

/// 建構主視窗；`script` 會在頁面載入前執行（注入 API base 或啟動錯誤）。
///
/// `on_navigation` 擋掉「主頁面被導航到外部網站」：筆記內的連結由前端攔截後交給
/// 系統瀏覽器（`open_external`），App 本身永遠不會被外部頁面覆蓋。
fn create_main_window(app: &tauri::App, script: &str) -> Result<(), String> {
    // dev 時前端可能是別台機器的 Vite（WSL 的 Linux 桌面經 gateway IP 連 Windows 的 hub），
    // 那個 origin 不在 `is_internal_navigation` 的白名單裡，不補上會被擋成空白視窗。
    let dev_origin = app
        .config()
        .build
        .dev_url
        .as_ref()
        .map(|url| url.origin().ascii_serialization());
    WebviewWindowBuilder::new(app, WINDOW_LABEL, WebviewUrl::App("index.html".into()))
        .title("GitNoteA")
        .inner_size(1280.0, 860.0)
        .min_inner_size(960.0, 640.0)
        // Windows：Tauri 預設會取代 WebView2 的拖放 handler 以產生原生 DragDropEvent，
        // 頁內 HTML5 筆記拖到筆記本會完全失效（Linux／macOS 不受影響）。本專案不用系統
        // 檔案拖入，關掉後還給前端 DnD。
        .disable_drag_drop_handler()
        .initialization_script(script)
        .on_navigation(move |url| allowed_navigation(url.as_str(), dev_origin.as_deref()))
        .build()
        .map(|_| ())
        .map_err(|err| format!("無法建立視窗：{err}"))
}

/// 主視窗只允許留在自家頁面：dev 的 Vite server 與打包後的 `tauri://localhost`。
pub fn is_internal_navigation(url: &str) -> bool {
    let lower = url.trim().to_ascii_lowercase();
    lower.starts_with("tauri://")
        || lower.starts_with("http://tauri.localhost")
        || lower.starts_with("https://tauri.localhost")
        || lower.starts_with("http://localhost")
        || lower.starts_with("http://127.0.0.1")
        || lower.starts_with("https://localhost")
        || lower.starts_with("https://127.0.0.1")
        || lower.starts_with("about:blank")
}

/// 導航白名單＝自家頁面 ＋ dev server 的 origin。
///
/// Linux 桌面在 WSL2 是經 gateway IP（例如 `http://192.168.208.1:5173`）連 Windows 那台
/// Vite，不是 localhost。若只認 localhost，`on_navigation` 會把首次載入也擋掉：視窗空白、
/// 一個請求都不會發出去，看起來就像「HMR 壞了 / 那一格不更新」。
fn allowed_navigation(url: &str, dev_origin: Option<&str>) -> bool {
    if is_internal_navigation(url) {
        return true;
    }
    let (Some(dev_origin), Ok(parsed)) = (dev_origin, tauri::Url::parse(url.trim())) else {
        return false;
    };
    parsed.origin().ascii_serialization() == dev_origin
}

fn js_string(value: &str) -> String {
    crate::boot::js_string(value)
}

/// 正常啟動時注入的初始化腳本（實作在 `boot.rs`，與行動端共用）。
fn ready_script(base_url: &str, log_path: &Path) -> String {
    crate::boot::ready_script(base_url, &log_path.to_string_lossy())
}

/// 啟動失敗時注入的初始化腳本：前端 main.ts 會直接顯示錯誤頁（不進入白屏）。
fn boot_error_script(message: &str, log_path: &Path) -> String {
    crate::boot::boot_error_script(message, &log_path.to_string_lossy())
}

/// sidecar 意外結束時的覆蓋層（直接注入 DOM，前端 bundle 壞掉也能顯示）。
const CRASH_OVERLAY: &str = r#"
(function () {
  if (document.getElementById('__wn_crash_overlay')) return;
  var box = document.createElement('div');
  box.id = '__wn_crash_overlay';
  box.style.cssText = 'position:fixed;inset:0;z-index:2147483647;display:flex;flex-direction:column;' +
    'align-items:center;justify-content:center;gap:14px;padding:32px;text-align:center;' +
    'background:#f8fafc;color:#0f172a;font-family:system-ui,-apple-system,"Segoe UI",sans-serif';
  var title = document.createElement('p');
  title.textContent = __MSG__;
  title.style.cssText = 'margin:0;font-size:16px;font-weight:600';
  var hint = document.createElement('p');
  hint.textContent = '請按下方按鈕重新啟動；若持續失敗，請查看日誌：' + __LOG__;
  hint.style.cssText = 'margin:0;font-size:12px;color:#64748b;max-width:60em;line-height:1.7;word-break:break-all';
  var button = document.createElement('button');
  button.type = 'button';
  button.textContent = '重新啟動本機服務';
  button.style.cssText = 'padding:8px 20px;border-radius:8px;border:1px solid #cbd5e1;' +
    'background:#fff;cursor:pointer;font-size:14px';
  button.addEventListener('click', function () {
    button.disabled = true;
    button.textContent = '正在重新啟動…';
    var restart = window.__WEBNOTE_RESTART_SIDECAR__;
    if (!restart) { window.location.reload(); return; }
    restart().then(function () {
      window.location.reload();
    }).catch(function (err) {
      button.disabled = false;
      button.textContent = '重新啟動失敗，請查看日誌';
      if (window.console) console.error(err);
    });
  });
  box.appendChild(title);
  box.appendChild(hint);
  box.appendChild(button);
  document.body.appendChild(box);
})();
"#;

fn show_crash_overlay(app: &AppHandle, log_path: &Path, code: Option<i32>) {
    let Some(window) = app.get_webview_window(WINDOW_LABEL) else {
        return;
    };
    let code_text = code
        .map(|c| c.to_string())
        .unwrap_or_else(|| "未知".to_string());
    let message = format!("本機服務已意外停止（結束碼 {code_text}）");
    let script = CRASH_OVERLAY
        .replace("__MSG__", &js_string(&message))
        .replace("__LOG__", &js_string(&log_path.to_string_lossy()));
    let _ = window.eval(&script);
}

/// 讓前端在每次頁面載入時取得「目前」sidecar 位址（restart 後 reload 也拿得到新埠號）。
#[tauri::command]
fn api_base(state: State<'_, AppState>) -> Result<String, String> {
    let running = state
        .running
        .lock()
        .map_err(|_| "sidecar 狀態不可用".to_string())?;
    match running.as_ref() {
        Some(entry) => entry
            .handle
            .lock()
            .map(|sidecar| sidecar.base_url.clone())
            .map_err(|_| "sidecar 狀態不可用".to_string()),
        None => Err("sidecar 未執行".to_string()),
    }
}

/// 前端「重新啟動」按鈕的入口：關閉舊 sidecar → 重新啟動並等待握手 → 回傳新的 base URL。
#[tauri::command]
fn restart_sidecar(app: AppHandle, state: State<'_, AppState>) -> Result<String, String> {
    restart_sidecar_inner(app, &state)
}

/// `restart_sidecar` 的核心，供 command 與 dev 熱重載監看共用（不依賴 `State` 生命週期）。
fn restart_sidecar_inner(app: AppHandle, state: &AppState) -> Result<String, String> {
    state.stop_sidecar();
    let program = state
        .program
        .clone()
        .ok_or_else(|| missing_sidecar_message())?;
    let sidecar = Sidecar::spawn(
        &program,
        &state.paths.data_dir,
        &state.paths.log_path,
        HANDSHAKE_TIMEOUT,
    )?;
    let base_url = sidecar.base_url.clone();
    state.attach(app, sidecar);
    Ok(base_url)
}

/// sidecar 執行檔的 (修改時間, 大小)。只看 mtime 不夠：`build-sidecar.mjs` 寫 30+ MB
/// 要好幾秒，中途就重啟會拿到半成品 exe，spawn 直接失敗。
#[cfg(debug_assertions)]
fn sidecar_stamp(path: &Path) -> Option<(SystemTime, u64)> {
    std::fs::metadata(path)
        .ok()
        .map(|meta| (meta.modified().unwrap_or(SystemTime::UNIX_EPOCH), meta.len()))
}

/// 等重建寫完：mtime 與大小連續 500ms 不變才算完成（最多等 60 秒）。
#[cfg(debug_assertions)]
fn wait_until_sidecar_written(path: &Path) -> Option<(SystemTime, u64)> {
    let deadline = Instant::now() + Duration::from_secs(60);
    let mut last = sidecar_stamp(path)?;
    let mut stable_since = Instant::now();
    loop {
        thread::sleep(Duration::from_millis(150));
        let Some(now) = sidecar_stamp(path) else {
            return None;
        };
        if now != last {
            last = now;
            stable_since = Instant::now();
        } else if stable_since.elapsed() >= Duration::from_millis(500) {
            return Some(last);
        }
        if Instant::now() >= deadline {
            return Some(last);
        }
    }
}

/// 開發模式的 Go 熱重載：監看 sidecar 執行檔，重建後自動重啟 sidecar 並重載頁面。
///
/// `scripts/dev-sidecar-watch.mjs` 會在 Go 原始碼變動時重建 `dev-sidecar/<triple>`（不觸碰
/// 被 cargo 監看的 `binaries/`），執行檔的修改時間因此改變；這裡偵測到變化就重啟 sidecar
/// （埠號會變），再讓 WebView 重載以重新取得注入的 base URL。
#[cfg(debug_assertions)]
fn spawn_dev_sidecar_watcher(app: AppHandle) {
    let Some(program) = app
        .try_state::<AppState>()
        .and_then(|state| state.program.clone())
    else {
        return;
    };

    thread::spawn(move || {
        let mut last = sidecar_stamp(&program);
        loop {
            thread::sleep(Duration::from_millis(800));
            let Some(now) = sidecar_stamp(&program) else {
                continue;
            };
            if Some(now) <= last {
                continue;
            }
            // 等檔案真的寫完再重啟；否則 spawn 一個還沒寫完的 exe 必定失敗，
            // 而失敗後舊 sidecar 已經被關掉，App 就卡在「無法連上本機服務」。
            let Some(written) = wait_until_sidecar_written(&program) else {
                continue;
            };
            last = Some(written);
            eprintln!(
                "[gitnotea] 偵測到 sidecar 更新（{} bytes），重新啟動…",
                written.1
            );
            let Some(state) = app.try_state::<AppState>() else {
                return;
            };
            // 重啟偶發失敗（exe 仍被掃描／佔用）就再試，不要一次失敗就放棄到下次改 Go。
            let mut attempts = 0;
            let restarted = loop {
                attempts += 1;
                match restart_sidecar_inner(app.clone(), &state) {
                    Ok(base) => break Ok(base),
                    Err(err) if attempts < 3 => {
                        eprintln!(
                            "[gitnotea] sidecar 重啟失敗（第 {attempts} 次）：{err}，700ms 後重試"
                        );
                        thread::sleep(Duration::from_millis(700));
                    }
                    Err(err) => break Err(err),
                }
            };
            match restarted {
                Ok(base) => {
                    // 舊 sidecar 已結束，清掉 watcher 留下的 `*.old`（Windows 執行中無法刪）。
                    let stale = program.with_extension("exe.old");
                    let _ = std::fs::remove_file(&stale);
                    eprintln!("[gitnotea] sidecar 已重啟於 {base}，重載頁面");
                    if let Some(window) = app.get_webview_window(WINDOW_LABEL) {
                        let _ = window.eval("window.location.reload()");
                    }
                }
                Err(err) => eprintln!("[gitnotea] sidecar 熱重載失敗：{err}"),
            }
        }
    });
}

pub fn run() {
    let app = tauri::Builder::default()
        // single-instance 必須是第一個註冊的 plugin（第二個實例要在建立視窗／sidecar 前被攔下）。
        .plugin(tauri_plugin_single_instance::init(|app, _argv, _cwd| {
            if let Some(window) = app.get_webview_window(WINDOW_LABEL) {
                let _ = window.unminimize();
                let _ = window.show();
                let _ = window.set_focus();
            }
        }))
        .plugin(tauri_plugin_window_state::Builder::default().build())
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_opener::init())
        .invoke_handler(tauri::generate_handler![
            restart_sidecar,
            api_base,
            crate::native::pick_vault_directory,
            crate::native::save_file,
            crate::native::pick_save_path,
            crate::native::open_print_page,
            crate::native::open_external,
            crate::native::open_folder,
            crate::native::print_to_pdf
        ])
        .setup(|app| {
            let handle = app.handle().clone();
            let paths = DesktopPaths::resolve(&handle)?;
            let program = locate_sidecar(&handle);
            app.manage(AppState::new(paths.clone(), program.clone()));

            let script = match program {
                None => boot_error_script(&missing_sidecar_message(), &paths.log_path),
                Some(program) => {
                    match Sidecar::spawn(
                        &program,
                        &paths.data_dir,
                        &paths.log_path,
                        HANDSHAKE_TIMEOUT,
                    ) {
                        Ok(sidecar) => {
                            let base_url = sidecar.base_url.clone();
                            let script = ready_script(&base_url, &paths.log_path);
                            handle.state::<AppState>().attach(handle.clone(), sidecar);
                            script
                        }
                        Err(err) => boot_error_script(&err, &paths.log_path),
                    }
                }
            };

            create_main_window(app, &script).map_err(|err| -> Box<dyn std::error::Error> {
                Box::new(std::io::Error::other(err))
            })?;
            #[cfg(debug_assertions)]
            spawn_dev_sidecar_watcher(app.handle().clone());
            Ok(())
        })
        .build(tauri::generate_context!());

    let app = match app {
        Ok(app) => app,
        Err(err) => {
            eprintln!("[gitnotea] 無法啟動桌面殼層：{err}");
            return;
        }
    };

    app.run(|app_handle, event| {
        if let RunEvent::Exit = event {
            if let Some(state) = app_handle.try_state::<AppState>() {
                state.stop_sidecar();
            }
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn blocks_external_navigation() {
        assert!(is_internal_navigation("tauri://localhost/index.html"));
        assert!(is_internal_navigation("http://localhost:5173/notes"));
        assert!(is_internal_navigation("http://127.0.0.1:63540/api/v1/auth/check"));
        assert!(!is_internal_navigation("https://github.com/houzin"));
        assert!(!is_internal_navigation("http://example.com/"));
    }

    /// Linux 桌面經 gateway IP 連 Windows 的 Vite：那個 origin 必須放行，否則整個頁面
    /// 在 `on_navigation` 就被擋掉，症狀是空白視窗、HMR 完全不動。
    #[test]
    fn allows_dev_server_origin() {
        let origin = "http://192.168.208.1:5173";
        assert!(allowed_navigation("http://192.168.208.1:5173/", Some(origin)));
        assert!(allowed_navigation(
            "http://192.168.208.1:5173/src/main.ts",
            Some(origin)
        ));
        // 不同 port／不同 host 仍要擋住。
        assert!(!allowed_navigation("http://192.168.208.1:9100/", Some(origin)));
        assert!(!allowed_navigation("http://evil.example/", Some(origin)));
        // 沒有 dev origin（打包版）時只剩原本的白名單。
        assert!(!allowed_navigation("http://192.168.208.1:5173/", None));
        assert!(allowed_navigation("tauri://localhost/index.html", None));
    }
}
