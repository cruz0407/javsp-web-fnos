//go:build !windows

package videorepair

import "os"

func platformAtomicReplace(from, to string) error { return os.Rename(from, to) }
func platformLockFile(f *os.File) error            { return nil }
