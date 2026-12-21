// release 模式不要跳出額外的 console 視窗（Windows）。
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

fn main() {
    gitnotea_desktop_lib::run();
}
