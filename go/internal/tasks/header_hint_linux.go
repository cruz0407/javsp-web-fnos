package tasks

import (
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

func platformHeaderHint(f *os.File) error { return randomHeaderRead(f, unix.Fadvise) }

// RANDOM changes readahead on this open file description, not the cache
// residency of any byte range. It is not DONTNEED, even with length zero.
func randomHeaderRead(f *os.File, advise func(int, int64, int64, int) error) error {
	err := advise(int(f.Fd()), 0, 0, unix.FADV_RANDOM)
	runtime.KeepAlive(f)
	return err
}
