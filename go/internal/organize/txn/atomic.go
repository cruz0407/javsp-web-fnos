package txn

import (
	"os"
	"path/filepath"
)

// Hooks kept as package variables so tests can inject fsync, rename and link
// failures, mirroring the patches used by the Python regressions.
var (
	atomicSyncFile = func(file *os.File) error { return file.Sync() }
	atomicRename   = os.Rename
	syncDir        = syncDirectory
	linkFile       = os.Link
	copyTwo        = copy2File
)

// AtomicText mirrors organization.py::atomic_text: create parents, write UTF-8
// text to a sibling temp file (prefix .javsp-write-), fsync it, rename onto the
// target, then fsync the parent directory on non-Windows platforms. On failure
// the previous target stays intact and the temp file is removed.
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
	if err := atomicSyncFile(temp); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := atomicRename(tempName, path); err != nil {
		return err
	}
	cleanup = false
	return syncDir(parent)
}
