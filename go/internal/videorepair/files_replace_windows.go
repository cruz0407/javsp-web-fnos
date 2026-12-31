//go:build windows

package videorepair

import (
	"os"

	"golang.org/x/sys/windows"
)

// platformAtomicReplace uses MoveFileEx with REPLACE_EXISTING so the test
// sandbox exercises an atomic same-volume replacement on NTFS. Production
// replacement remains Linux-only (files_linux.go).
func platformAtomicReplace(from, to string) error {
	fromPtr, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	toPtr, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(fromPtr, toPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

// platformLockFile is intentionally a no-op in the test sandbox: Windows
// exclusive byte-range locks would also block the sandbox's own ffprobe child
// from reading the source. Production locking is the Linux flock path; the
// sandbox is restricted to isolated temporary roots and never ships enabled.
func platformLockFile(f *os.File) error {
	_ = f
	return nil
}
