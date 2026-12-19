//go:build windows

package tasks

import (
	"os"
	"syscall"
)

func isWritableDir(path string) bool { return dirWritable(path, false) }

// dirWritable checks the write permission bit; knownDir is accepted for the
// shared signature (Windows still needs the FileInfo for the mode bits).
func dirWritable(path string, knownDir bool) bool {
	info, err := statPath(path)
	if err != nil || !info.IsDir() {
		return false
	}
	return info.Mode().Perm()&0o200 != 0
}

// fsAccess mirrors the unix seam; Windows checks the permission bits above.
var fsAccess = func(path string) error { return nil }

func fileCtimeNs(info os.FileInfo) int64 {
	if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		return data.CreationTime.Nanoseconds()
	}
	return info.ModTime().UnixNano()
}