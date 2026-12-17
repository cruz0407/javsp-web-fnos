//go:build !windows

package nfo

import "os"

// syncDirectory mirrors organization.py::sync_directory: open the directory
// read-only and fsync it so the rename is durable. Errors are propagated just
// like Python.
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
