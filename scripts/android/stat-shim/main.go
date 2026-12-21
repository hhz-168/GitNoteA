// Command stat-shim 在 Android AAR 建置期間，把 modernc.org/libc（ccgo 版的 musl）
// 在 amd64 上的 `fstatat` 從 legacy syscall 改走 `newfstatat`。
//
// 為什麼需要：
//   - musl 的 `_fstatat_kstat` 在 amd64 對 `flag == 0` 呼叫 `stat(2)`、對
//     `AT_SYMLINK_NOFOLLOW` 呼叫 `lstat(2)`，只有其他旗標才用 `newfstatat(2)`。
//   - Android 的 app seccomp 政策（untrusted_app）擋掉 legacy `stat`／`lstat`，
//     呼叫會直接 SIGSYS 砍掉整個進程（`Fatal signal 31, SYS_SECCOMP, syscall 6`）。
//   - arm64 沒有 `lstat` syscall，本來就走 `newfstatat`，因此只需修 x86_64 這條路徑。
//
// 為什麼是就地修補：`go build -overlay` 禁止替換 GOMODCACHE 內的檔案；`go.work`
// 的 replace 又會干擾 gomobile 的暫存模組。因此在 module cache 上「備份 → 修補 →
// 建置 → 還原」，repo 的 go.mod／go.sum 完全不動。
//
// 用法（見 scripts/build-mobile-aar.sh）：
//
//	go run ./scripts/android/stat-shim apply
//	trap 'go run ./scripts/android/stat-shim revert' EXIT
//	gomobile bind ...
//
// 即使流程被中斷而沒還原，留在快取裡的修補也只是「改用等價的 newfstatat」，
// 對桌面版（linux/amd64）語意相同。
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	modulePath = "modernc.org/libc"
	targetFile = "ccgo_linux_amd64.go"
)

// 取代 `_fstatat_kstat` 內的 syscall 選擇邏輯：一律走 newfstatat。
const replacement = "\tret = int32(X__syscall4(tls, int64(SYS_newfstatat), int64(fd), int64(path), int64(bp), int64(flag)))\n"

func main() {
	action := "apply"
	if len(os.Args) > 1 {
		action = os.Args[1]
	}
	var err error
	switch action {
	case "apply":
		err = apply()
	case "revert":
		err = revert()
	case "status":
		err = status()
	default:
		err = fmt.Errorf("未知動作 %q（可用：apply / revert / status）", action)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "stat-shim: %v\n", err)
		os.Exit(1)
	}
}

// resolvedPath 回傳 module cache 內要被修補的檔案路徑。
func resolvedPath() (string, error) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", modulePath).Output()
	if err != nil {
		return "", fmt.Errorf("go list -m %s: %w", modulePath, err)
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		return "", fmt.Errorf("找不到 %s 的目錄（是否已 go get？）", modulePath)
	}
	target := filepath.Join(dir, targetFile)
	if _, err := os.Stat(target); err != nil {
		return "", fmt.Errorf("找不到 %s: %w", target, err)
	}
	return target, nil
}

// backupPath 放在暫存目錄：GOMODCACHE 的目錄是唯讀的，寫不進備份檔。
func backupPath(target string) (string, error) {
	version := filepath.Base(filepath.Dir(target)) // 例如 libc@v1.61.13
	dir := filepath.Join(os.TempDir(), "gitnotea-stat-shim-backup")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return filepath.Join(dir, version+"-"+targetFile), nil
}

func apply() error {
	target, err := resolvedPath()
	if err != nil {
		return err
	}
	backup, err := backupPath(target)
	if err != nil {
		return err
	}
	if _, err := os.Stat(backup); err == nil {
		return fmt.Errorf("已修補過（存在 %s）；請先 revert", backup)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return err
	}
	patched, err := patch(string(raw))
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	mode := info.Mode().Perm()
	if err := os.WriteFile(backup, raw, 0o644); err != nil {
		return fmt.Errorf("備份失敗: %w", err)
	}
	// module cache 是唯讀的：先放寬權限再寫入。
	if err := os.Chmod(target, mode|0o200); err != nil {
		return fmt.Errorf("解除唯讀失敗: %w", err)
	}
	if err := os.WriteFile(target, []byte(patched), mode|0o200); err != nil {
		return fmt.Errorf("寫入修補失敗: %w", err)
	}
	fmt.Fprintln(os.Stderr, "stat-shim: 已修補", target)
	return nil
}

func revert() error {
	target, err := resolvedPath()
	if err != nil {
		return err
	}
	backup, err := backupPath(target)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(backup)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // 沒修補過，視為成功（trap 會重複呼叫）。
		}
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	if err := os.Chmod(target, info.Mode().Perm()|0o200); err != nil {
		return fmt.Errorf("解除唯讀失敗: %w", err)
	}
	if err := os.WriteFile(target, raw, info.Mode().Perm()); err != nil {
		return fmt.Errorf("還原失敗: %w", err)
	}
	// 還原後恢復原本的唯讀權限（Go 對 module cache 的預期）。
	_ = os.Chmod(target, info.Mode().Perm()&^0o222)
	if err := os.Remove(backup); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "stat-shim: 已還原", target)
	return nil
}

func status() error {
	target, err := resolvedPath()
	if err != nil {
		return err
	}
	backup, err := backupPath(target)
	if err != nil {
		return err
	}
	_, err = os.Stat(backup)
	if err == nil {
		fmt.Println("patched")
		return nil
	}
	if os.IsNotExist(err) {
		fmt.Println("clean")
		return nil
	}
	return err
}

// AT_FDCWD：musl 內部固定用 -100 表示「目前目錄」。
const atFDCWD = "-int32(100)"

// legacySyscallFixes 把 musl 用「已淘汰 syscall」實作的 wrapper 改寫成 `*at` 版本。
//
// Android 的 app seccomp 政策擋掉 x86_64 的 legacy `stat`/`lstat`/`fstat`/`unlink`/
// `mkdir`/`rmdir`/`rename`/`access`/`chmod`/`chown`/`link`/`symlink`/`mknod`，
// 一律要求改用 `*at` 變體（bionic 自己也是這樣實作）。
// 每個 old 都必須在原始碼中出現**恰好一次**，否則回報錯誤（避免樣式漂移時默默失效）。
var legacySyscallFixes = []struct {
	name string
	old  string
	new  string
}{
	{
		name: "unlink",
		old:  "\treturn int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall1(tls, int64(SYS_unlink), int64(path)))))\n",
		new:  "\treturn Xunlinkat(tls, " + atFDCWD + ", path, 0)\n",
	},
	{
		name: "rmdir",
		old:  "\treturn int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall1(tls, int64(SYS_rmdir), int64(path)))))\n",
		new:  "\treturn Xunlinkat(tls, " + atFDCWD + ", path, int32(AT_REMOVEDIR))\n",
	},
	{
		name: "mkdir",
		old:  "\treturn int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_mkdir), int64(path), Int64FromUint32(mode)))))\n",
		new:  "\treturn Xmkdirat(tls, " + atFDCWD + ", path, mode)\n",
	},
	{
		name: "rename",
		old:  "\treturn int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_rename), int64(old), int64(new1)))))\n",
		new:  "\treturn Xrenameat(tls, " + atFDCWD + ", old, " + atFDCWD + ", new1)\n",
	},
	{
		name: "access",
		old:  "\treturn int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_access), int64(filename), int64(amode)))))\n",
		new:  "\treturn Xfaccessat(tls, " + atFDCWD + ", filename, amode, 0)\n",
	},
	{
		name: "chmod",
		old:  "\treturn int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_chmod), int64(path), Int64FromUint32(mode)))))\n",
		new:  "\treturn Xfchmodat(tls, " + atFDCWD + ", path, mode, 0)\n",
	},
	{
		name: "symlink",
		old:  "\treturn int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_symlink), int64(existing), int64(new1)))))\n",
		new:  "\treturn Xsymlinkat(tls, existing, " + atFDCWD + ", new1)\n",
	},
	{
		name: "link",
		old:  "\treturn int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_link), int64(existing), int64(new1)))))\n",
		new:  "\treturn Xlinkat(tls, " + atFDCWD + ", existing, " + atFDCWD + ", new1, 0)\n",
	},
	{
		name: "chown",
		old:  "\treturn int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall3(tls, int64(SYS_chown), int64(path), Int64FromUint32(uid), Int64FromUint32(gid)))))\n",
		new:  "\treturn Xfchownat(tls, " + atFDCWD + ", path, uid, gid, 0)\n",
	},
	{
		name: "mknod",
		old:  "\treturn int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall3(tls, int64(SYS_mknod), int64(path), Int64FromUint32(mode), Int64FromUint64(dev)))))\n",
		new:  "\treturn Xmknodat(tls, " + atFDCWD + ", path, mode, dev)\n",
	},
}

// patch 只動 `_fstatat_kstat` 的 syscall 選擇與上述 wrapper，其餘原封不動。
func patch(src string) (string, error) {
	out, err := patchFstatat(src)
	if err != nil {
		return "", err
	}
	for _, fix := range legacySyscallFixes {
		if n := strings.Count(out, fix.old); n != 1 {
			return "", fmt.Errorf("%s：預期出現 1 次，實際 %d 次（modernc.org/libc 版本可能已變動）", fix.name, n)
		}
		out = strings.Replace(out, fix.old, fix.new, 1)
	}
	return out, nil
}

// patchFstatat 讓 `_fstatat_kstat` 一律走 newfstatat（musl 對 flag==0 會用 stat(2)、
// 對 AT_SYMLINK_NOFOLLOW 會用 lstat(2)，兩者在 Android app 沙箱都被擋）。
func patchFstatat(src string) (string, error) {
	funcStart := strings.Index(src, "func _fstatat_kstat(")
	if funcStart < 0 {
		return "", errors.New("找不到 func _fstatat_kstat（modernc.org/libc 版本可能已變動）")
	}
	// 進入點：函式內 `_ = ret` 之後才是 syscall 選擇；結束在 `if ret != 0 {` 之前。
	bodyStart := strings.Index(src[funcStart:], "\t_ = ret\n")
	if bodyStart < 0 {
		return "", errors.New("_fstatat_kstat 內找不到 `_ = ret` 標記")
	}
	bodyStart += funcStart + len("\t_ = ret\n")
	bodyEnd := strings.Index(src[bodyStart:], "\tif ret != 0 {\n")
	if bodyEnd < 0 {
		return "", errors.New("_fstatat_kstat 內找不到 `if ret != 0` 標記")
	}
	bodyEnd += bodyStart

	out := src[:bodyStart] + replacement + src[bodyEnd:]
	if strings.Contains(out, "SYS_lstat(") {
		return "", errors.New("修補後仍殘留 legacy SYS_lstat 呼叫")
	}
	if strings.Count(out, "SYS_newfstatat") == 0 {
		return "", errors.New("修補後沒有 newfstatat 呼叫")
	}
	return out, nil
}
