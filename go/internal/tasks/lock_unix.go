//go:build !windows

package tasks

import (
	"os"
	"syscall"
)

// lockFile takes an exclusive advisory flock (blocking).
func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
}

// unlockFile releases the exclusive flock.
func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// dirSync fsyncs a directory entry so the rename itself is durable.
func dirSync(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
