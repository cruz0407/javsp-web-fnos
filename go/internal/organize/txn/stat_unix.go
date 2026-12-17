//go:build !windows

package txn

import (
	"os"
	"syscall"
)

// statIdentity returns (st_dev, st_ino) matching CPython os.stat() on POSIX.
func statIdentity(_ string, info os.FileInfo) (int64, int64) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat != nil {
		return int64(stat.Dev), int64(stat.Ino)
	}
	return 0, 0
}
