package organize

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// DirLock is the exclusive .javsp-organize.lock acquired with O_CREAT|O_EXCL.
type DirLock struct {
	Output string
	path   string

	mu       sync.Mutex
	released bool
}

// AcquireLock mirrors OrganizationTransaction.__enter__ lock creation:
// create the output directory, resolve it, then O_CREAT|O_EXCL the lock with
// mode 0600 and write {"pid": ..., "id": <32 hex>} + fsync.
func AcquireLock(output string) (*DirLock, error) {
	resolved, err := ResolveOutput(output)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(resolved, OrganizeLockName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, &LockedError{Path: path}
		}
		return nil, err
	}
	id, err := lockID()
	if err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, err
	}
	payload := fmt.Sprintf(`{"pid": %d, "id": "%s"}`, os.Getpid(), id)
	writeErr := func() error {
		if _, err := file.WriteString(payload); err != nil {
			return err
		}
		return file.Sync()
	}()
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(path)
		if writeErr != nil {
			return nil, writeErr
		}
		return nil, closeErr
	}
	return &DirLock{Output: resolved, path: path}, nil
}

func lockID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// Path returns the lock file path.
func (l *DirLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Release unlinks the lock file. It is safe to call more than once.
func (l *DirLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return nil
	}
	l.released = true
	err := os.Remove(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
