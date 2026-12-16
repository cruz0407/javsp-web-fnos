//go:build !linux && !darwin && !freebsd

package fnos

import "os"

// platformDevIno has no portable device/inode equivalent on Windows; the
// directory identity falls back to (mtime_ns, size), which still invalidates
// the per-run snapshot when entries are added or removed.
func platformDevIno(_ os.FileInfo) (int64, int64, bool) {
	return 0, 0, false
}
