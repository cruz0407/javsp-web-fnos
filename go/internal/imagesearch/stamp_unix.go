//go:build !windows

package imagesearch

import (
	"os"
	"syscall"
)

func fileTimes(info os.FileInfo) (mtimeNs, ctimeNs int64, dev, ino uint64) {
	mtimeNs = info.ModTime().UnixNano()
	ctimeNs = mtimeNs
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		ctimeNs = st.Ctim.Sec*1e9 + st.Ctim.Nsec
		dev = uint64(st.Dev)
		ino = st.Ino
	}
	return
}
