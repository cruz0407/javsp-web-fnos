//go:build !windows

package txn

import "os"

// syncDirectory mirrors organization.py::sync_directory on POSIX.
func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	if err := dir.Sync(); err != nil {
		_ = dir.Close()
		return err
	}
	return dir.Close()
}
