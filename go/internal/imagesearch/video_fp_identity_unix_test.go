//go:build !windows

package imagesearch

import (
	"bytes"
	"os"
	"testing"
	"time"

	"javsp-go/internal/tasks"
)

// TestVideoFingerprintRealStatIdentityUnix exercises the real Unix stat-based
// identity (dev/ino/ctime) that the video fingerprint cache relies on. Joint
// Linux CI runs this; the Windows host uses its own handle-based identity.
func TestVideoFingerprintRealStatIdentityUnix(t *testing.T) {
	f := newIndexFixture(t)
	calls := installFingerprintCalls(t, nil)
	origInfo, err := os.Stat(f.video)
	if err != nil {
		t.Fatal(err)
	}
	origMtime := origInfo.ModTime()
	origBytes, err := os.ReadFile(f.video)
	if err != nil {
		t.Fatal(err)
	}
	// Sanity: the platform must expose a supported identity for this file.
	info, ok := videoFileIdentityForTest(f.video)
	if !ok || info.ino == 0 {
		t.Fatalf("expected a supported unix file identity, got ok=%v id=%+v", ok, info)
	}

	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	if calls.count() != 1 {
		t.Fatalf("first scan calls = %d, want 1", calls.count())
	}
	restarted := NewIndex(IndexDeps{DataDir: f.dataDir, Tasks: f.catalog, ScanDelay: 1e-9, Interval: time.Hour})
	if err := restarted.ScanNow(false); err != nil {
		t.Fatalf("restart scan: %v", err)
	}
	if calls.count() != 1 {
		t.Fatalf("real-identity restart scan calls = %d, want 1 (cache hit)", calls.count())
	}

	// Same-size same-mtime replacement via rename: new inode, must recompute.
	replacement := bytes.Repeat([]byte{'B'}, len(origBytes))
	tmp := f.video + ".replacement"
	writeFile(t, tmp, replacement)
	if err := os.Chtimes(tmp, origMtime, origMtime); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, f.video); err != nil {
		t.Fatal(err)
	}
	afterReplace, err := os.Stat(f.video)
	if err != nil {
		t.Fatal(err)
	}
	if afterReplace.Size() != origInfo.Size() || !afterReplace.ModTime().Equal(origMtime) {
		t.Fatalf("test setup failed to keep size/mtime: size=%d mtime=%v want %d/%v",
			afterReplace.Size(), afterReplace.ModTime(), origInfo.Size(), origMtime)
	}
	if err := restarted.ScanNow(false); err != nil {
		t.Fatalf("scan after replacement: %v", err)
	}
	if calls.count() != 2 {
		t.Fatalf("same-size same-mtime replacement was not re-verified: calls=%d want 2", calls.count())
	}

	// In-place rewrite with restored mtime: ctime changes, must recompute.
	time.Sleep(20 * time.Millisecond)
	inPlace := bytes.Repeat([]byte{'C'}, len(origBytes))
	if err := os.WriteFile(f.video, inPlace, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f.video, origMtime, origMtime); err != nil {
		t.Fatal(err)
	}
	if err := restarted.ScanNow(false); err != nil {
		t.Fatalf("scan after in-place rewrite: %v", err)
	}
	if calls.count() != 3 {
		t.Fatalf("in-place rewrite with restored mtime was not re-verified: calls=%d want 3", calls.count())
	}

	// Forced rebuild re-verifies even though identity and algo are current.
	if err := restarted.ScanNow(true); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if calls.count() != 4 {
		t.Fatalf("forced rebuild did not re-verify: calls=%d want 4", calls.count())
	}
	wantFP, err := tasks.Fingerprint(f.video)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := readVideoFingerprintRow(t, f.dataDir, f.video)
	if !ok || row.Fingerprint != wantFP {
		t.Fatalf("cache row after rebuild = %+v ok=%v, want fp=%s", row, ok, wantFP)
	}
}