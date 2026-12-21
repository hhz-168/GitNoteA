fn main() {
    // 讓 Rust 端能取得編譯目標的 triple（用來找 `binaries/houzin-webnote-<triple>`）。
    let triple = std::env::var("TARGET").unwrap_or_default();
    println!("cargo:rustc-env=GITNOTEA_TARGET_TRIPLE={triple}");
    println!("cargo:rerun-if-changed=tauri.conf.json");
    tauri_build::build()
}
