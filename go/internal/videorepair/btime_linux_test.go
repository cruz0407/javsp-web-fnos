//go:build linux

package videorepair

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSourceBTimeNSOnTempFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "film.mp4")
	if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	ns, ok := statxBtimePath(path)
	fromSource := sourceBTimeNS(&LockedSource{Path: path})
	if ok {
		if ns <= 0 || fromSource != ns {
			t.Fatalf("statx btime=%d source=%d", ns, fromSource)
		}
	} else if fromSource != 0 {
		t.Fatalf("filesystem without btime returned %d", fromSource)
	}
	if missing, ok := statxBtimePath(filepath.Join(root, "missing.mp4")); ok || missing != 0 {
		t.Fatalf("missing path btime=%d ok=%v", missing, ok)
	}
	if sourceBTimeNS(nil) != 0 || sourceBTimeNS(&LockedSource{}) != 0 {
		t.Fatal("nil/empty source must report 0")
	}
}
