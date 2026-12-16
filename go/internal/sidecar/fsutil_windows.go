//go:build windows

package sidecar

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var (
	fileLocksMu sync.Mutex
	fileLocks   = map[string]*sync.Mutex{}
)

// LockFile provides mutual exclusion inside the Go process on Windows. The
// production target is Linux/Docker where fsutil_unix.go uses flock(2).
func LockFile(path string) (func(), error) {
	clean := filepath.Clean(path)
	fileLocksMu.Lock()
	mu, ok := fileLocks[clean]
	if !ok {
		mu = &sync.Mutex{}
		fileLocks[clean] = mu
	}
	fileLocksMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return nil, fmt.Errorf("create lock dir: %w", err)
	}
	mu.Lock()
	return mu.Unlock, nil
}
