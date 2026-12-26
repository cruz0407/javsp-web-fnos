package tasks

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWriteTaskConfigFileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are not meaningful on Windows")
	}
	dataDir := t.TempDir()
	path, err := writeTaskConfigFile(dataDir, "perm-task", "network:\n  retry: 1\n")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("task config mode = %o, want 600", mode)
	}
	if filepath.Dir(path) != filepath.Join(dataDir, DirTaskConfig) {
		t.Fatalf("task config dir = %s", filepath.Dir(path))
	}
}
