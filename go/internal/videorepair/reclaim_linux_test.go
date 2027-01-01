//go:build linux

package videorepair

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLinuxReclaimFailureIsAdvisory(t *testing.T) {
	for _, keep := range []bool{true, false} {
		root := t.TempDir()
		rootFD, err := unix.Open(root, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer unix.Close(rootFD)
		seen := map[uint64]bool{}
		ops := linuxOpsWithAdvice(root, rootFD, func(fd int) error {
			var st unix.Stat_t
			if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
				t.Fatal("not a live regular fd")
			}
			seen[st.Ino] = true
			return unix.EIO
		})
		path := filepath.Join(root, "test.mp4")
		if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
		src, err := ops.resolve("test.mp4", nil)
		if err != nil {
			t.Fatal(err)
		}
		work, err := ops.createWorkDir(src, "j_release")
		if err != nil {
			t.Fatal(err)
		}
		expected := []uint64{src.Stat.Ino}
		for _, name := range []string{"raw.h264", "rebuilt.mkv", "candidate.part", "original.partial", "restore.part", "original.bak"} {
			if err := os.WriteFile(filepath.Join(work.Path, name), []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			meta, err := ops.statWorkFile(work, name)
			if err != nil {
				t.Fatal(err)
			}
			expected = append(expected, meta.Ino)
		}
		if !keep {
			backup, err := ops.statWorkFile(work, "original.bak")
			if err != nil {
				t.Fatal(err)
			}
			if err := ops.deleteBackup(work, backup, metaFromSourceStat(src.Stat, "")); err != nil {
				t.Fatal(err)
			}
		}
		fs := &FileSystem{available: true, ops: ops}
		(&Manager{fs: fs}).releaseWork(work, keep)
		fs.Release(src)
		for _, ino := range expected {
			if !seen[ino] {
				t.Fatal("missing fd advice")
			}
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != "original" {
			t.Fatal("source changed")
		}
		b, err := os.ReadFile(filepath.Join(work.Path, "original.bak"))
		if keep && (err != nil || string(b) != "original") || !keep && !os.IsNotExist(err) {
			t.Fatal("backup gate changed")
		}
	}
}
