//go:build windows

package imagesearch

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileBasicInfo mirrors FILE_BASIC_INFO (winbase.h) for FileBasicInfo (0).
type fileBasicInfo struct {
	CreationTime   int64
	LastAccessTime int64
	LastWriteTime  int64
	ChangeTime     int64
	FileAttributes uint32
}

// videoFileIdentity returns the Windows handle-based identity: volume serial +
// file index (changes on replace, stable across renames) and the change time
// (updated on data/metadata writes and not settable through SetFileTime). On
// filesystems that do not expose these values (or when the attribute-only
// handle cannot be opened) ok is false and callers fall back to re-reading the
// video blocks.
func videoFileIdentity(path string, info os.FileInfo) (videoFileID, bool) {
	if info == nil {
		return videoFileID{}, false
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return videoFileID{}, false
	}
	handle, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return videoFileID{}, false
	}
	defer windows.CloseHandle(handle)
	var details windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &details); err != nil {
		return videoFileID{}, false
	}
	ino := uint64(details.FileIndexHigh)<<32 | uint64(details.FileIndexLow)
	dev := uint64(details.VolumeSerialNumber)
	var basic fileBasicInfo
	if err := windows.GetFileInformationByHandleEx(handle, uint32(windows.FileBasicInfo),
		(*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))); err != nil {
		return videoFileID{}, false
	}
	if ino == 0 || dev == 0 || basic.ChangeTime == 0 {
		return videoFileID{}, false
	}
	return videoFileID{
		size:    info.Size(),
		mtimeNs: info.ModTime().UnixNano(),
		ctimeNs: basic.ChangeTime,
		dev:     dev,
		ino:     ino,
	}, true
}