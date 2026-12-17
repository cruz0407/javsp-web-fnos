//go:build windows

package txn

import (
	"os"
	"syscall"
)

// statIdentity returns (volume serial, file index) for the signature tuple.
// CPython on Windows uses drive number + file index; the pair is only compared
// against journals produced by the same process family, preserving uniqueness.
func statIdentity(path string, _ os.FileInfo) (int64, int64) {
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
