//go:build linux || darwin || freebsd

package fnos

import (
	"os"
	"syscall"
)

// platformDevIno exposes the POSIX device/inode pair used in the Python
// directory identity tuple (st_dev, st_ino, st_mtime_ns, st_size).
func platformDevIno(info os.FileInfo) (int64, int64, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int64(stat.Dev), int64(stat.Ino), true
}
