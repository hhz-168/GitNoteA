package main

import (
	"strings"
	"testing"
)

const fstatatSample = `package libc

func _fstatat_kstat(tls *TLS, fd int32, path uintptr, st uintptr, flag int32) (r int32) {
	var ret int32
	var _ /* kst at bp+0 */ Tkstat
	_ = ret
	if flag == int32(AT_EMPTY_PATH) {
		ret = int32(X__syscall2(tls, int64(SYS_fstat), int64(fd), int64(bp)))
	} else {
		if (fd == -int32(100)) && flag == int32(AT_SYMLINK_NOFOLLOW) {
			ret = int32(X__syscall2(tls, int64(SYS_lstat), int64(path), int64(bp)))
		} else {
			ret = int32(X__syscall4(tls, int64(SYS_newfstatat), int64(fd), int64(path), int64(bp), int64(flag)))
		}
	}
	if ret != 0 {
		return ret
	}
	return 0
}
`

// wrappers 對應 modernc.org/libc 內 musl 的 legacy syscall wrapper。
const wrappers = `
func Xunlink(tls *TLS, path uintptr) (r int32) {
	return int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall1(tls, int64(SYS_unlink), int64(path)))))
}

func Xrmdir(tls *TLS, path uintptr) (r int32) {
	return int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall1(tls, int64(SYS_rmdir), int64(path)))))
}

func Xmkdir(tls *TLS, path uintptr, mode Tmode_t) (r int32) {
	return int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_mkdir), int64(path), Int64FromUint32(mode)))))
}

func Xrename(tls *TLS, old uintptr, new1 uintptr) (r int32) {
	return int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_rename), int64(old), int64(new1)))))
}

func Xaccess(tls *TLS, filename uintptr, amode int32) (r int32) {
	return int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_access), int64(filename), int64(amode)))))
}

func Xchmod(tls *TLS, path uintptr, mode Tmode_t) (r int32) {
	return int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_chmod), int64(path), Int64FromUint32(mode)))))
}

func Xsymlink(tls *TLS, existing uintptr, new1 uintptr) (r int32) {
	return int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_symlink), int64(existing), int64(new1)))))
}

func Xlink(tls *TLS, existing uintptr, new1 uintptr) (r int32) {
	return int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall2(tls, int64(SYS_link), int64(existing), int64(new1)))))
}

func Xchown(tls *TLS, path uintptr, uid Tuid_t, gid Tgid_t) (r int32) {
	return int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall3(tls, int64(SYS_chown), int64(path), Int64FromUint32(uid), Int64FromUint32(gid)))))
}

func Xmknod(tls *TLS, path uintptr, mode Tmode_t, dev Tdev_t) (r int32) {
	return int32(X__syscall_ret(tls, Uint64FromInt64(X__syscall3(tls, int64(SYS_mknod), int64(path), Int64FromUint32(mode), Int64FromUint64(dev)))))
}
`

func TestPatchReplacesLegacySyscalls(t *testing.T) {
	out, err := patch(fstatatSample + wrappers)
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	for _, banned := range []string{"SYS_lstat(", "SYS_unlink(", "SYS_rmdir(", "SYS_mkdir(", "SYS_rename(", "SYS_access(", "SYS_chmod(", "SYS_symlink(", "SYS_link(", "SYS_chown(", "SYS_mknod("} {
		if strings.Contains(out, banned) {
			t.Errorf("修補後仍有 %s", banned)
		}
	}
	for _, want := range []string{"SYS_newfstatat", "Xunlinkat", "Xmkdirat", "Xrenameat", "Xfaccessat", "Xfchmodat", "Xsymlinkat", "Xlinkat", "Xfchownat", "Xmknodat"} {
		if !strings.Contains(out, want) {
			t.Errorf("修補後缺少 %s", want)
		}
	}
}

func TestPatchFailsWhenLayoutUnknown(t *testing.T) {
	if _, err := patch("func somethingElse() {}\n"); err == nil {
		t.Fatal("格式不符時應回報錯誤")
	}
}

func TestPatchFailsWhenWrapperMissing(t *testing.T) {
	if _, err := patch(fstatatSample); err == nil {
		t.Fatal("缺少 wrapper 時應回報錯誤")
	}
}
