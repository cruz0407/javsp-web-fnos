package txn

import (
	"os"
)

// Signature mirrors organization.py::signature:
// [st_dev, st_ino, st_size, st_mtime_ns]. The JSON form is a four-element
// integer array and is checked by recover validation before any writes.
func Signature(path string) ([]int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	dev, ino := statIdentity(path, info)
	return []int64{dev, ino, info.Size(), info.ModTime().UnixNano()}, nil
}

func signatureEqual(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
