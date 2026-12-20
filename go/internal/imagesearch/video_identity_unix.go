//go:build !windows

package imagesearch

import (
	"os"
	"syscall"
)

// videoFileIdentity returns the Unix stat-based identity used to validate the
// video fingerprint cache: dev+ino (replacement/path reuse) and ctime (in-place
// rewrite even when mtime was restored). Some network/FUSE filesystems leave
// inode or ctime at zero; those return ok=false and callers conservatively
// fall back to re-reading the video blocks.
func videoFileIdentity(path string, info os.FileInfo) (videoFileID, bool) {
	_ = path
	if info == nil {
		return videoFileID{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return videoFileID{}, false
	}
	dev := uint64(st.Dev)
	ino := uint64(st.Ino)
	ctimeNs := st.Ctim.Sec*1_000_000_000 + st.Ctim.Nsec
	if ino == 0 || ctimeNs == 0 {
		return videoFileID{}, false
	}
	return videoFileID{
		size:    info.Size(),
		mtimeNs: info.ModTime().UnixNano(),
		ctimeNs: ctimeNs,
		dev:     dev,
		ino:     ino,
	}, true
}