package artwork

import (
	"bytes"
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"javsp-go/internal/imaging"
)

// TestBackdropDerivativeCacheHitAndInvalidation locks the detail-page read
// contract: the w1280 tier is a bounded square-box derivative, a warm cache
// serves the stored bytes without regenerating, and a source mtime change
// invalidates the revision (artwork.image_response / _write_derivative).
func TestBackdropDerivativeCacheHitAndInvalidation(t *testing.T) {
	f := newTestFixture(t)
	rec := f.request(t, "GET", "/api/tasks/task-1/backdrop?width=1280&v=rev1", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("backdrop w1280 = %d body=%s", rec.Code, rec.Body.String())
	}
	cfg, _, err := imaging.DecodeConfigBytes(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("backdrop derivative not JPEG: %v", err)
	}
	// 1280x720 source inside the 1280x1280 box keeps its aspect.
	if cfg.Width != 1280 || cfg.Height != 720 {
		t.Errorf("backdrop dims = %dx%d, want 1280x720", cfg.Width, cfg.Height)
	}
	info, _ := os.Stat(f.backdrop)
	resolved := imaging.AbsolutePath(f.backdrop)
	revision, etag := imaging.Revision(resolved, info.ModTime().UnixNano(), info.Size(), "w1280", "rev1")
	if rec.Header().Get("ETag") != etag {
		t.Errorf("ETag = %q, want %q", rec.Header().Get("ETag"), etag)
	}
	key := imaging.CacheKey(f.backdrop, 1280, resolved, "rev1")
	target := filepath.Join(f.dataDir, "thumbnails", key+".jpg")
	marker := filepath.Join(f.dataDir, "thumbnails", key+".revision")
	if !fileExists(target) || !fileExists(marker) {
		t.Fatalf("derivative/marker missing for key %s", key)
	}
	if got := string(mustRead(t, marker)); got != revision {
		t.Fatalf("marker = %q, want %q", got, revision)
	}

	// Warm cache: replace the derivative with sentinel bytes but keep the
	// revision marker. The next request must serve the sentinel (cache hit),
	// not regenerate from the source.
	sentinel := jpegBytes(t, 64, 36, color.NRGBA{R: 250, G: 10, B: 10, A: 255})
	if err := os.WriteFile(target, sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	recHit := f.request(t, "GET", "/api/tasks/task-1/backdrop?width=1280&v=rev1", nil, "")
	if recHit.Code != http.StatusOK || !bytes.Equal(recHit.Body.Bytes(), sentinel) {
		t.Fatalf("warm cache must serve stored derivative bytes (code=%d, %d bytes)", recHit.Code, recHit.Body.Len())
	}

	// Conditional request still answers 304 from the source revision.
	req, _ := http.NewRequest("GET", "/api/tasks/task-1/backdrop?width=1280&v=rev1", nil)
	req.Header.Set("If-None-Match", etag)
	if rec304 := f.requestRequest(t, req); rec304.Code != http.StatusNotModified {
		t.Errorf("If-None-Match = %d, want 304", rec304.Code)
	}

	// A source mtime change invalidates the revision: the derivative is
	// regenerated and the sentinel is gone.
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(f.backdrop, future, future); err != nil {
		t.Fatal(err)
	}
	recCold := f.request(t, "GET", "/api/tasks/task-1/backdrop?width=1280&v=rev1", nil, "")
	if recCold.Code != http.StatusOK {
		t.Fatalf("post-touch backdrop = %d", recCold.Code)
	}
	if bytes.Equal(recCold.Body.Bytes(), sentinel) {
		t.Errorf("mtime change must invalidate the cached derivative")
	}
	newInfo, _ := os.Stat(f.backdrop)
	newRevision, _ := imaging.Revision(resolved, newInfo.ModTime().UnixNano(), newInfo.Size(), "w1280", "rev1")
	if got := string(mustRead(t, marker)); got != newRevision {
		t.Errorf("marker after regeneration = %q, want %q", got, newRevision)
	}
	if newRevision == revision {
		t.Errorf("mtime_ns must participate in the revision")
	}
}

// TestCoverFanartEditByteRoundTrip asserts the on-disk bytes return to the
// original after save -> restore for both the poster and the wide fanart
// (cover_edit.restore / fanart_edit.restore put the backup back in place).
func TestCoverFanartEditByteRoundTrip(t *testing.T) {
	f := newTestFixture(t)
	posterOriginal := mustRead(t, f.poster)
	fanartOriginal := mustRead(t, f.backdrop)

	recSave := f.request(t, "POST", "/api/tasks/task-1/cover/edit/save",
		[]byte(`{"rotation":90,"crop":{"x":0.1,"y":0.1,"width":0.8,"height":0.8},"source":"poster"}`), "application/json")
	if recSave.Code != http.StatusOK {
		t.Fatalf("cover save = %d body=%s", recSave.Code, recSave.Body.String())
	}
	if bytes.Equal(mustRead(t, f.poster), posterOriginal) {
		t.Fatalf("cover save must rewrite the poster")
	}
	recRestore := f.request(t, "POST", "/api/tasks/task-1/cover/edit/restore", nil, "")
	if recRestore.Code != http.StatusOK {
		t.Fatalf("cover restore = %d body=%s", recRestore.Code, recRestore.Body.String())
	}
	if !bytes.Equal(mustRead(t, f.poster), posterOriginal) {
		t.Errorf("cover restore must return the exact original bytes")
	}

	recFanSave := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/save",
		[]byte(`{"rotation":0,"ratio":1.5}`), "application/json")
	if recFanSave.Code != http.StatusOK {
		t.Fatalf("fanart save = %d body=%s", recFanSave.Code, recFanSave.Body.String())
	}
	if bytes.Equal(mustRead(t, f.backdrop), fanartOriginal) {
		t.Fatalf("fanart save must rewrite the fanart")
	}
	recFanRestore := f.request(t, "POST", "/api/tasks/task-1/cover/edit/fanart/restore", nil, "")
	if recFanRestore.Code != http.StatusOK {
		t.Fatalf("fanart restore = %d body=%s", recFanRestore.Code, recFanRestore.Body.String())
	}
	if !bytes.Equal(mustRead(t, f.backdrop), fanartOriginal) {
		t.Errorf("fanart restore must return the exact original bytes")
	}
}
