//go:build !windows

package tasks

import (
	"os"
	"syscall"
)

func isWritableDir(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	return syscall.Access(path, 0x2) == nil // W_OK
}

func fileCtimeNs(info os.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ctim.Sec*1_000_000_000 + st.Ctim.Nsec
	}
	return info.ModTime().UnixNano()
}
