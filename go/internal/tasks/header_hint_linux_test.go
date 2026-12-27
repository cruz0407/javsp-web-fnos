package tasks

import (
	"golang.org/x/sys/unix"
	"os"
	"testing"
)

func TestGapHeaderAdviceParameters(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "header")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = randomHeaderRead(f, func(fd int, offset, length int64, advice int) error {
		if fd != int(f.Fd()) || offset != 0 || length != 0 || advice != unix.FADV_RANDOM {
			t.Fatal("unexpected advice")
		}
		return unix.EPERM
	})
	if err != unix.EPERM {
		t.Fatal("unexpected result")
	}
}
