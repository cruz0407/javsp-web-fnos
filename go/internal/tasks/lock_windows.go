//go:build windows

package tasks

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

const lockFileExclusiveLock = 0x00000002

// lockFile takes an exclusive file lock via LockFileEx (blocking).
func lockFile(f *os.File) error {
	var overlapped syscall.Overlapped
	r1, _, e1 := procLockFileEx.Call(
		f.Fd(),
		uintptr(lockFileExclusiveLock),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&overlapped)),
	)
	if r1 == 0 {
		if e1 != syscall.Errno(0) {
			return e1
		}
		return syscall.EINVAL
	}
	return nil
}

// unlockFile releases the lock.
func unlockFile(f *os.File) error {
	var overlapped syscall.Overlapped
	r1, _, _ := procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	if r1 == 0 {
		return syscall.EINVAL
	}
	return nil
}

// dirSync on Windows cannot open a directory with os.Open; the file's own
// fsync plus the atomic MoveFileEx-backed replace is the best available.
func dirSync(dir string) error { return nil }
