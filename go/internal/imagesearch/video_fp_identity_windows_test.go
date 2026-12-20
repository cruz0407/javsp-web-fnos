//go:build windows

package imagesearch

import (
	"bytes"
	"os"
	"testing"
	"time"
)

// TestVideoFingerprintRealIdentityWindows checks the handle-based Windows
// identity (volume serial + file index + change time) on the local filesystem.
// Filesystems that do not expose these values skip: the production path then
// conservatively falls back to re-reading the video blocks.
func TestVideoFingerprintRealIdentityWindows(t *testing.T) {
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
	idBefore, ok := videoFileIdentityForTest(f.video)
	if !ok || idBefore.ino == 0 || idBefore.dev == 0 || idBefore.ctimeNs == 0 {
		t.Skipf("filesystem does not expose a Windows file identity/change time: ok=%v id=%+v", ok, idBefore)
	}

	if err := f.index.ScanNow(false); err != nil {
		t.Fatalf("first scan: %v", err)
	}
	restarted := NewIndex(IndexDeps{DataDir: f.dataDir, Tasks: f.catalog, ScanDelay: 1e-9, Interval: time.Hour})
	if err := restarted.ScanNow(false); err != nil {
		t.Fatalf("restart scan: %v", err)
	}
	if calls.count() != 1 {
		t.Fatalf("real-identity restart scan calls = %d, want 1 (cache hit)", calls.count())
	}

	// In-place rewrite with restored mtime: Windows change time must change.
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(f.video, bytes.Repeat([]byte{'C'}, len(origBytes)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f.video, origMtime, origMtime); err != nil {
		t.Fatal(err)
	}
	idAfter, ok := videoFileIdentityForTest(f.video)
	if !ok {
		t.Skipf("identity disappeared after rewrite: %+v", idAfter)
	}
	if idAfter.ctimeNs == idBefore.ctimeNs {
		t.Skipf("filesystem did not update change time after rewrite: before=%+v after=%+v", idBefore, idAfter)
	}
	if err := restarted.ScanNow(false); err != nil {
		t.Fatalf("scan after in-place rewrite: %v", err)
	}
	if calls.count() != 2 {
		t.Fatalf("in-place rewrite with restored mtime was not re-verified: calls=%d want 2", calls.count())
	}
}