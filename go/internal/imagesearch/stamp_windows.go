//go:build windows

package imagesearch

import (
	"os"
	"syscall"
)

func fileTimes(info os.FileInfo) (mtimeNs, ctimeNs int64, dev, ino uint64) {
	mtimeNs = info.ModTime().UnixNano()
	ctimeNs = mtimeNs
	if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		ctimeNs = data.CreationTime.Nanoseconds()
		mtimeNs = data.LastWriteTime.Nanoseconds()
	}
	return
}
