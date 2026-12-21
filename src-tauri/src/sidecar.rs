//! Go sidecar 的啟動、握手與關閉。
//!
//! 這裡刻意不使用 `tauri-plugin-shell`：
//! - 我們需要在關閉時「只關閉子行程的 stdin」來觸發優雅關閉（Windows 無法對無 console 的
//!   子行程送 CTRL_BREAK），而 plugin 的 `CommandChild` 沒有公開關閉 stdin 的方法；
//! - 直接持有 `std::process::Child` 才能精準控制 stdout 握手、stderr 導向與 kill 時機。
//!
//! 握手協定：sidecar 以 `--headless --port=0` 啟動，在開始監聽後往 stdout 印出 `PORT=<n>`。

use std::fs::{File, OpenOptions};
use std::io::{BufRead, BufReader, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, Command, Stdio};
use std::sync::mpsc::{self, RecvTimeoutError};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};

/// 等待 sidecar 回報埠號的上限。
pub const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);
/// 關閉時等待 sidecar 自行結束的上限，超過即強制 kill。
pub const SHUTDOWN_GRACE: Duration = Duration::from_secs(5);
/// 關閉時輪詢 `try_wait` 的間隔。
const POLL_INTERVAL: Duration = Duration::from_millis(50);

#[cfg(windows)]
const CREATE_NO_WINDOW: u32 = 0x0800_0000;

/// sidecar 執行檔在 `binaries/` 中的檔名（Tauri externalBin 要求 target triple 後綴）。
pub fn sidecar_file_name(target_triple: &str) -> String {
    let exe = if target_triple.contains("windows") { ".exe" } else { "" };
    format!("houzin-webnote-{target_triple}{exe}")
}

/// 打包後（Tauri bundler 會移除 triple 後綴）的 sidecar 檔名。
pub fn bundled_sidecar_name() -> &'static str {
    if cfg!(windows) {
        "houzin-webnote.exe"
    } else {
        "houzin-webnote"
    }
}

/// 解析 sidecar 的握手行；只接受 `PORT=<1..=65535>`。
pub fn parse_port_line(line: &str) -> Option<u16> {
    let trimmed = line.trim();
    let rest = trimmed
        .strip_prefix("PORT=")
        .or_else(|| trimmed.strip_prefix("port="))?;
    rest.trim().parse::<u16>().ok().filter(|port| *port > 0)
}

/// 從 `--data-dir` 等參數組出 sidecar 的命令列（桌面殼層的唯一入口）。
pub fn sidecar_args(data_dir: &Path) -> Vec<String> {
    vec![
        "--headless".to_string(),
        "--port=0".to_string(),
        "--shutdown-on-stdin".to_string(),
        "--standalone".to_string(),
        "--data-dir".to_string(),
        data_dir.to_string_lossy().to_string(),
    ]
}

/// 開發模式專用的 sidecar 副本路徑：`<exe_dir>/dev-sidecar/<triple exe>`。
///
/// 刻意放在 `binaries/` 之外：`binaries/` 被 `tauri-build` 以 `rerun-if-changed` 監看，
/// 熱重載若直接覆寫會觸發 cargo 重編並撞上「檔案暫時不存在」而讓 `tauri dev` 崩潰。
/// 改由 watcher 重建到這裡，殼層從這份啟動，即可在不干擾 cargo 的情況下熱重啟。
#[cfg(debug_assertions)]
pub fn dev_sidecar_path(exe_dir: &Path, target_triple: &str) -> PathBuf {
    exe_dir
        .join("dev-sidecar")
        .join(sidecar_file_name(target_triple))
}

/// 解析 sidecar 執行檔位置。依序嘗試：
/// 1. （僅開發模式）`<exe_dir>/dev-sidecar/<triple>`：Go 熱重載的重建目標
/// 2. Tauri 資源目錄（打包後，bundler 已去掉 triple 後綴）
/// 3. 主程式同目錄（部分平台的資源佈局）
/// 4. `src-tauri/binaries/<triple>`（`cargo tauri dev` 直接跑 target 目錄時、或未啟用熱重載）
pub fn resolve_sidecar_path(
    resource_dir: &Path,
    exe_dir: &Path,
    manifest_dir: &Path,
    target_triple: &str,
) -> Option<PathBuf> {
    let bundled = bundled_sidecar_name();
    let binaries = manifest_dir
        .join("binaries")
        .join(sidecar_file_name(target_triple));
    #[cfg(debug_assertions)]
    let dev = dev_sidecar_path(exe_dir, target_triple);
    #[cfg(debug_assertions)]
    let candidates = [dev, resource_dir.join(bundled), exe_dir.join(&bundled), binaries];
    #[cfg(not(debug_assertions))]
    let candidates = [resource_dir.join(bundled), exe_dir.join(&bundled), binaries];
    candidates.into_iter().find(|path| path.is_file())
}

/// 一個已啟動並完成握手的 sidecar。
pub struct Sidecar {
    pub port: u16,
    pub base_url: String,
    pub log_path: PathBuf,
    child: Child,
    stdin: Option<ChildStdin>,
}

impl Sidecar {
    /// 啟動 sidecar 並等待 `PORT=` 握手；逾時或提前結束都會清掉子行程。
    pub fn spawn(
        program: &Path,
        data_dir: &Path,
        log_path: &Path,
        handshake_timeout: Duration,
    ) -> Result<Sidecar, String> {
        if let Some(parent) = log_path.parent() {
            let _ = std::fs::create_dir_all(parent);
        }
        let log = Arc::new(Mutex::new(open_log(log_path)?));

        let mut command = Command::new(program);
        command
            .args(sidecar_args(data_dir))
            // cwd 設在資料目錄：避免 sidecar 意外讀到「App 目前目錄」裡的 config.yaml／.env
            // （桌面版只吃 --data-dir 與內建預設值）。
            .current_dir(data_dir)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped());
        // 桌面模式下不要跳出 console 視窗（Windows）。
        #[cfg(windows)]
        {
            use std::os::windows::process::CommandExt;
            command.creation_flags(CREATE_NO_WINDOW);
        }

        let mut child = command
            .spawn()
            .map_err(|err| format!("無法啟動 sidecar（{}）：{err}", program.display()))?;

        let stdout = child.stdout.take().ok_or("sidecar stdout 不可用")?;
        let stderr = child.stderr.take().ok_or("sidecar stderr 不可用")?;
        let stdin = child.stdin.take();

        // stderr 全部進日誌（sidecar 的 slog 走 stderr 的情況）。
        pipe_to_log(stderr, Arc::clone(&log));

        let log_for_stdout = Arc::clone(&log);
        let handshake = spawn_handshake(BufReader::new(stdout), handshake_timeout, move |line| {
            append_log(&log_for_stdout, line);
        });

        match handshake {
            Ok(port) => {
                append_log(
                    &log,
                    &format!("--- sidecar listening on 127.0.0.1:{port} ---"),
                );
                Ok(Sidecar {
                    port,
                    base_url: format!("http://127.0.0.1:{port}"),
                    log_path: log_path.to_path_buf(),
                    child,
                    stdin,
                })
            }
            Err(err) => {
                // 握手失敗就不要留下孤兒行程。
                let _ = child.kill();
                let _ = child.wait();
                append_log(&log, &format!("--- handshake failed: {err} ---"));
                Err(err)
            }
        }
    }

    /// 子行程是否還在執行（`None` 代表已結束，附帶結束碼）。
    pub fn try_wait(&mut self) -> Option<Option<i32>> {
        match self.child.try_wait() {
            Ok(None) => None,
            Ok(Some(status)) => Some(status.code()),
            Err(_) => Some(None),
        }
    }

    /// 優雅關閉：先關閉 stdin（sidecar 以 EOF 觸發 shutdown），逾時才強制 kill。
    /// 回傳是否為優雅結束（false 代表被強制終止）。
    pub fn shutdown(&mut self) -> bool {
        // 先關 stdin，讓 Go 端走 signal.NotifyContext → instance.Close()（SQLite 正常關閉）。
        self.stdin.take();
        let deadline = Instant::now() + SHUTDOWN_GRACE;
        while Instant::now() < deadline {
            match self.child.try_wait() {
                Ok(Some(_)) => return true,
                Ok(None) => thread::sleep(POLL_INTERVAL),
                Err(_) => break,
            }
        }
        let _ = self.child.kill();
        let _ = self.child.wait();
        false
    }
}

impl Drop for Sidecar {
    fn drop(&mut self) {
        // 任何提早離開的路徑（panic、restart）都不留下孤兒行程。
        if self.try_wait().is_none() {
            let _ = self.child.kill();
            let _ = self.child.wait();
        }
    }
}

/// 讀 stdout 直到出現 `PORT=<n>`；之後的每一行都交給 `on_line` 進日誌。
/// 用獨立執行緒 + channel 實作逾時（`read_line` 本身無法設定逾時）。
pub fn spawn_handshake<R, F>(
    reader: R,
    timeout: Duration,
    mut on_line: F,
) -> Result<u16, String>
where
    R: BufRead + Send + 'static,
    F: FnMut(&str) + Send + 'static,
{
    let (tx, rx) = mpsc::channel::<Result<u16, String>>();
    thread::spawn(move || {
        let mut reader = reader;
        let mut line = String::new();
        let mut reported = false;
        loop {
            line.clear();
            match reader.read_line(&mut line) {
                Ok(0) => {
                    if !reported {
                        let _ = tx.send(Err("sidecar 在回報埠號前就結束了".to_string()));
                    }
                    return;
                }
                Ok(_) => {
                    let text = line.trim_end_matches(['\r', '\n']);
                    if !reported {
                        if let Some(port) = parse_port_line(text) {
                            reported = true;
                            let _ = tx.send(Ok(port));
                            continue;
                        }
                    }
                    if !text.is_empty() {
                        on_line(text);
                    }
                }
                Err(err) => {
                    if !reported {
                        let _ = tx.send(Err(format!("讀取 sidecar 輸出失敗：{err}")));
                    }
                    return;
                }
            }
        }
    });

    match rx.recv_timeout(timeout) {
        Ok(Ok(port)) => Ok(port),
        Ok(Err(err)) => Err(err),
        Err(RecvTimeoutError::Timeout) => Err(format!(
            "等待 sidecar 回報埠號逾時（{} 秒）",
            timeout.as_secs()
        )),
        Err(RecvTimeoutError::Disconnected) => {
            Err("sidecar 輸出通道中斷（行程可能已結束）".to_string())
        }
    }
}

fn pipe_to_log<R: std::io::Read + Send + 'static>(reader: R, log: Arc<Mutex<File>>) {
    thread::spawn(move || {
        let reader = BufReader::new(reader);
        for line in reader.lines().map_while(Result::ok) {
            if !line.trim().is_empty() {
                append_log(&log, &line);
            }
        }
    });
}

fn append_log(log: &Arc<Mutex<File>>, line: &str) {
    if let Ok(mut file) = log.lock() {
        let _ = writeln!(file, "{line}");
        let _ = file.flush();
    }
}

fn open_log(path: &Path) -> Result<File, String> {
    OpenOptions::new()
        .create(true)
        .append(true)
        .open(path)
        .map_err(|err| format!("無法開啟 sidecar 日誌（{}）：{err}", path.display()))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;

    #[test]
    fn parses_handshake_line() {
        assert_eq!(parse_port_line("PORT=52278"), Some(52278));
        assert_eq!(parse_port_line("  PORT=8080  "), Some(8080));
        assert_eq!(parse_port_line("PORT=0"), None);
        assert_eq!(parse_port_line("PORT=70000"), None);
        assert_eq!(parse_port_line("PORT=abc"), None);
        assert_eq!(parse_port_line("listener bound"), None);
        assert_eq!(parse_port_line(""), None);
    }

    #[test]
    fn names_sidecar_per_target_triple() {
        assert_eq!(
            sidecar_file_name("x86_64-pc-windows-msvc"),
            "houzin-webnote-x86_64-pc-windows-msvc.exe"
        );
        assert_eq!(
            sidecar_file_name("aarch64-apple-darwin"),
            "houzin-webnote-aarch64-apple-darwin"
        );
        assert_eq!(
            sidecar_file_name("x86_64-unknown-linux-gnu"),
            "houzin-webnote-x86_64-unknown-linux-gnu"
        );
    }

    #[test]
    fn handshake_reads_port_after_preamble() {
        let output = b"starting...\ninfo: indexing\nPORT=41234\nlistener bound\n".to_vec();
        let port = spawn_handshake(Cursor::new(output), Duration::from_secs(1), |_| {})
            .expect("handshake should succeed");
        assert_eq!(port, 41234);
    }

    #[test]
    fn handshake_reports_early_exit() {
        let output = b"boom: config invalid\n".to_vec();
        let err = spawn_handshake(Cursor::new(output), Duration::from_secs(1), |_| {})
            .expect_err("missing PORT must fail");
        assert!(err.contains("回報埠號前就結束"), "unexpected error: {err}");
    }

    #[test]
    fn handshake_times_out_when_sidecar_stalls() {
        struct Stalled;
        impl std::io::Read for Stalled {
            fn read(&mut self, _buf: &mut [u8]) -> std::io::Result<usize> {
                // 一直不回應（模擬卡在初始化），讓 read_line 阻塞到測試的逾時之後。
                thread::sleep(Duration::from_secs(10));
                Ok(0)
            }
        }
        let err = spawn_handshake(
            BufReader::new(Stalled),
            Duration::from_millis(80),
            |_| {},
        )
        .expect_err("stalled sidecar must time out");
        assert!(err.contains("逾時"), "unexpected error: {err}");
    }

    #[test]
    fn sidecar_args_are_headless_and_ephemeral() {
        let args = sidecar_args(Path::new("C:/data/gitnotea"));
        assert!(args.contains(&"--headless".to_string()));
        assert!(args.contains(&"--port=0".to_string()));
        assert!(args.contains(&"--shutdown-on-stdin".to_string()));
        assert!(args.contains(&"--standalone".to_string()));
        assert!(args
            .windows(2)
            .any(|pair| pair[0] == "--data-dir" && pair[1] == "C:/data/gitnotea"));
    }

    #[test]
    fn resolves_first_existing_candidate() {
        let tmp = std::env::temp_dir().join(format!("gitnotea-resolve-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&tmp);
        let resources = tmp.join("resources");
        let exe_dir = tmp.join("exe");
        let manifest = tmp.join("manifest");
        std::fs::create_dir_all(&resources).unwrap();
        std::fs::create_dir_all(&exe_dir).unwrap();
        std::fs::create_dir_all(manifest.join("binaries")).unwrap();

        // 只有 binaries/ 存在 → 應選它。
        let dev_bin = manifest
            .join("binaries")
            .join(sidecar_file_name("x86_64-pc-windows-msvc"));
        std::fs::write(&dev_bin, b"x").unwrap();
        let found = resolve_sidecar_path(
            &resources,
            &exe_dir,
            &manifest,
            "x86_64-pc-windows-msvc",
        );
        assert_eq!(found.as_deref(), Some(dev_bin.as_path()));

        // 資源目錄有打包後的檔案 → 優先採用（開發模式下若有 dev-sidecar 則仍優先 dev 副本）。
        let bundled = resources.join(bundled_sidecar_name());
        std::fs::write(&bundled, b"x").unwrap();
        let _found = resolve_sidecar_path(
            &resources,
            &exe_dir,
            &manifest,
            "x86_64-pc-windows-msvc",
        );
        #[cfg(debug_assertions)]
        {
            // 開發模式：dev-sidecar 副本存在時優先，避免熱重載動到被 cargo 監看的 binaries/。
            let dev_copy = dev_sidecar_path(&exe_dir, "x86_64-pc-windows-msvc");
            std::fs::create_dir_all(dev_copy.parent().unwrap()).unwrap();
            std::fs::write(&dev_copy, b"x").unwrap();
            let with_dev = resolve_sidecar_path(
                &resources,
                &exe_dir,
                &manifest,
                "x86_64-pc-windows-msvc",
            );
            assert_eq!(with_dev.as_deref(), Some(dev_copy.as_path()));
        }
        #[cfg(not(debug_assertions))]
        assert_eq!(_found.as_deref(), Some(bundled.as_path()));

        let _ = std::fs::remove_dir_all(&tmp);
    }
}
