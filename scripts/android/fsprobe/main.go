// Command fsprobe 在 Android 裝置上實測幾個 go-git 依賴的檔案系統行為。
//
// 為什麼需要：Android 的 emulated storage 是 FUSE，App 私有目錄是 ext4，
// 兩者對某些系統呼叫的支援不同。git clone 失敗時（例如裸的 "function not
// implemented"＝ENOSYS），要先確定是哪一個 syscall 在該路徑上不支援。
//
// 建置（純 Go，不需 NDK）：
//
//	GOOS=android GOARCH=amd64 CGO_ENABLED=0 go build -o /tmp/fsprobe ./scripts/android/fsprobe
//	adb push /tmp/fsprobe /data/local/tmp/
//	adb shell run-as com.houzin.webnote cp /data/local/tmp/fsprobe files/fsprobe
//	adb shell run-as com.houzin.webnote files/fsprobe <目錄>...
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func flock(dir string) {
	path := filepath.Join(dir, "fsprobe-flock")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		fmt.Printf("  flock     : open 失敗 %v\n", err)
		return
	}
	defer f.Close()
	defer os.Remove(path)

	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		fmt.Printf("  flock     : 失敗 %v\n", err)
		return
	}
	fmt.Printf("  flock     : 成功\n")
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
}

func copyFile(dir string) {
	src := filepath.Join(dir, "fsprobe-src")
	dst := filepath.Join(dir, "fsprobe-dst")
	defer os.Remove(src)
	defer os.Remove(dst)

	if err := os.WriteFile(src, make([]byte, 4<<20), 0o644); err != nil {
		fmt.Printf("  io.Copy   : 寫入失敗 %v\n", err)
		return
	}
	in, err := os.Open(src)
	if err != nil {
		fmt.Printf("  io.Copy   : 開啟失敗 %v\n", err)
		return
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		fmt.Printf("  io.Copy   : 建立失敗 %v\n", err)
		return
	}
	defer out.Close()

	n, err := io.Copy(out, in)
	fmt.Printf("  io.Copy   : n=%d err=%v\n", n, err)
}

func fsyncRename(dir string) {
	a := filepath.Join(dir, "fsprobe-a")
	b := filepath.Join(dir, "fsprobe-b")
	defer os.Remove(a)
	defer os.Remove(b)

	if err := os.WriteFile(a, []byte("x"), 0o644); err != nil {
		fmt.Printf("  fsync     : 寫入失敗 %v\n", err)
		return
	}
	f, err := os.OpenFile(a, os.O_RDWR, 0o644)
	if err != nil {
		fmt.Printf("  fsync     : 開啟失敗 %v\n", err)
		return
	}
	err = f.Sync()
	f.Close()
	fmt.Printf("  fsync     : err=%v\n", err)

	if err := os.Rename(a, b); err != nil {
		fmt.Printf("  rename    : 失敗 %v\n", err)
		return
	}
	fmt.Printf("  rename    : 成功\n")
}

func main() {
	dirs := os.Args[1:]
	if len(dirs) == 0 {
		wd, _ := os.Getwd()
		dirs = []string{wd}
	}
	fmt.Printf("uid=%d gid=%d\n", os.Getuid(), os.Getgid())
	for _, dir := range dirs {
		fmt.Printf("=== %s ===\n", dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Printf("  mkdir     : 失敗 %v\n", err)
			continue
		}
		flock(dir)
		copyFile(dir)
		fsyncRename(dir)
	}
}
