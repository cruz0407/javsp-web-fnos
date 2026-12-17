//go:build windows

package fnosdb

import (
	"os"
	"syscall"
)

// statIdentity returns (volume serial, file index) for the revision
// fingerprint. CPython's Windows stat reports the drive number and the file
// index; the pair is only ever compared against revisions produced by the same
// process family, so volume serial + file index keeps the same uniqueness.
func statIdentity(path string, info os.FileInfo) (int64, int64) {
	_ = info
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0
	}
	const fileReadAttributes = 0x80
	handle, err := syscall.CreateFile(name, fileReadAttributes,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, 0
	}
	defer syscall.CloseHandle(handle)
	var details syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(handle, &details); err != nil {
		return 0, 0
	}
	index := int64(details.FileIndexHigh)<<32 | int64(details.FileIndexLow)
	return int64(details.VolumeSerialNumber), index
}
