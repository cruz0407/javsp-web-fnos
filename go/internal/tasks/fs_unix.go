//go:build !windows

package tasks

import (
	"os"
	"syscall"
)

func isWritableDir(path string) bool { return dirWritable(path, false) }

// dirWritable checks write permission (W_OK). knownDir skips the stat probe
// when a successful ReadDir of the same path already proved it is a directory.
func dirWritable(path string, knownDir bool) bool {
	if !knownDir {
		info, err := statPath(path)
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return fsAccess(path) == nil
}

// fsAccess is a seam for tests/benchmarks simulating slow FUSE metadata calls.
var fsAccess = func(path string) error { return syscall.Access(path, 0x2) } // W_OK

func fileCtimeNs(info os.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Ctim.Sec*1_000_000_000 + st.Ctim.Nsec
	}
	return info.ModTime().UnixNano()
}