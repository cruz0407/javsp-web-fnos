//go:build !linux

package videorepair

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var (
	processLocksMu sync.Mutex
	processLocks   = map[string]bool{}
)

// acquireStoreLock on non-Linux is an in-process guard keyed by the absolute
// database path. Production replacement is Linux-only; this prevents two
// test stores from opening the same temporary data directory.
func acquireStoreLock(dataDir string) (func(), error) {
	path := filepath.Join(dataDir, "video-repair.lock")
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	processLocksMu.Lock()
	defer processLocksMu.Unlock()
	if processLocks[abs] {
		return nil, fmt.Errorf("repair store lock busy")
	}
	processLocks[abs] = true
	f, ferr := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if ferr == nil {
		_ = f.Truncate(0)
		_, _ = f.WriteString(fmt.Sprintf("%d\n", os.Getpid()))
		_ = f.Close()
	}
	release := func() {
		processLocksMu.Lock()
		delete(processLocks, abs)
		processLocksMu.Unlock()
	}
	return release, nil
}
