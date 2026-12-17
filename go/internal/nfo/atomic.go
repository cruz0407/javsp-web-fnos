package nfo

import (
	"os"
	"path/filepath"
)

// syncDir is a package variable so atomic tests can observe the fsync call.
var syncDir = syncDirectory

// AtomicText mirrors vendor/JavSP/javsp/organization.py::atomic_text:
// create parent directories, write UTF-8 text to a temp file in the same
// directory (prefix .javsp-write-), flush + fsync, close, os.replace/rename
// onto the target, then fsync the parent directory on non-Windows platforms.
// On any failure the previous target is untouched and the temp file is
// removed.
func AtomicText(path, text string) error {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o777); err != nil {
		return err
	}
	temp, err := os.CreateTemp(parent, ".javsp-write-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempName)
		}
	}()

	if _, err := temp.WriteString(text); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempName, path); err != nil {
		return err
	}
	cleanup = false
	if err := syncDir(parent); err != nil {
		return err
	}
	return nil
}
