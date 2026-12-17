//go:build !windows

package fnosdb

import (
	"os"
	"syscall"
)

// statIdentity returns (st_dev, st_ino) for the revision fingerprint, matching
// database.revision_for's use of os.stat().
func statIdentity(path string, info os.FileInfo) (int64, int64) {
	_ = path
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat != nil {
		return int64(stat.Dev), int64(stat.Ino)
	}
	return 0, 0
}
