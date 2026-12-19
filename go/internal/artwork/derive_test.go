package artwork

import (
	"image/color"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/imaging"
)

func TestCoverThumbnailDerivativeCacheKeyETagAnd304(t *testing.T) {
	f := newTestFixture(t)
	rec := f.request(t, "GET", "/api/tasks/task-1/cover/0?thumbnail=true&v=rev1", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("Content-Type = %q, want image/jpeg", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-cache" {
		t.Errorf("Cache-Control = %q", got)
	}
	info, err := os.Stat(f.poster)
	if err != nil {
		t.Fatal(err)
	}
	resolved := imaging.AbsolutePath(f.poster)
	revision, etag := imaging.Revision(resolved, info.ModTime().UnixNano(), info.Size(), "True", "rev1")
	if got := rec.Header().Get("ETag"); got != etag {
		t.Errorf("ETag = %q, want %q", got, etag)
	}
	key := imaging.CacheKey(f.poster, 0, resolved, "rev1")
	target := filepath.Join(f.dataDir, "thumbnails", key+".jpg")
	if !fileExists(target) {
		t.Fatalf("derivative %s not written", target)
	}
	marker, err := os.ReadFile(filepath.Join(f.dataDir, "thumbnails", key+".revision"))
	if err != nil || string(marker) != revision {
		t.Fatalf("revision marker = %q err=%v, want %q", marker, err, revision)
	}
	cfg, _, err := imaging.DecodeConfigBytes(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("derivative is not a valid JPEG: %v", err)
	}
	if cfg.Width != 360 || cfg.Height > 540 {
		t.Errorf("derivative dimensions = %dx%d, want width 360 within 360x540", cfg.Width, cfg.Height)
	}

	// If-None-Match returns 304 with the same headers and no body.
	req, _ := http.NewRequest("GET", "/api/tasks/task-1/cover/0?thumbnail=true&v=rev1", nil)
	req.Header.Set("If-None-Match", etag)
	rec304 := f.requestRequest(t, req)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("304 status = %d body=%s", rec304.Code, rec304.Body.String())
	}
	if rec304.Body.Len() != 0 {
		t.Errorf("304 body should be empty, got %d bytes", rec304.Body.Len())
	}
	if rec304.Header().Get("ETag") != etag {
		t.Errorf("304 ETag = %q", rec304.Header().Get("ETag"))
	}

	// A different version token keys a new derivative and ETag.
	recV2 := f.request(t, "GET", "/api/tasks/task-1/cover/0?thumbnail=true&v=rev2", nil, "")
	if recV2.Code != http.StatusOK {
		t.Fatalf("v2 status = %d", recV2.Code)
	}
	if recV2.Header().Get("ETag") == etag {
		t.Errorf("different ?v= must change the ETag")
	}
	keyV2 := imaging.CacheKey(f.poster, 0, resolved, "rev2")
	if !fileExists(filepath.Join(f.dataDir, "thumbnails", keyV2+".jpg")) {
		t.Errorf("v2 derivative uses key %s", keyV2)
	}
}

func TestFanartBackdropDerivativesAndErrors(t *testing.T) {
	f := newTestFixture(t)

	// Fanart with explicit width gets a square bound box and w<width> spec.
	rec := f.request(t, "GET", "/api/tasks/task-1/fanart/0?width=480", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("fanart status = %d body=%s", rec.Code, rec.Body.String())
	}
	info, _ := os.Stat(f.fanart)
	_, etag := imaging.Revision(imaging.AbsolutePath(f.fanart), info.ModTime().UnixNano(), info.Size(), "w480", "")
	if rec.Header().Get("ETag") != etag {
		t.Errorf("fanart ETag = %q, want %q", rec.Header().Get("ETag"), etag)
	}
	key := imaging.CacheKey(f.fanart, 480, imaging.AbsolutePath(f.fanart), "")
	if !fileExists(filepath.Join(f.dataDir, "thumbnails", key+".jpg")) {
		t.Errorf("fanart derivative missing for key %s", key)
	}

	// Unsupported derivative width: route range passes but the box rejects it.
	recBad := f.request(t, "GET", "/api/tasks/task-1/fanart/0?width=999", nil, "")
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid width status = %d body=%s", recBad.Code, recBad.Body.String())
	}
	if got := decodeJSONBody(t, recBad)["detail"]; got != "图片尺寸无效" {
		t.Errorf("invalid width detail = %v", got)
	}
	// Width below the query range is a 422 validation error.
	recRange := f.request(t, "GET", "/api/tasks/task-1/fanart/0?width=10", nil, "")
	if recRange.Code != http.StatusUnprocessableEntity {
		t.Errorf("width=10 status = %d", recRange.Code)
	}

	// Backdrop without width serves the original bytes with the False spec ETag.
	original, _ := os.ReadFile(f.backdrop)
	recB := f.request(t, "GET", "/api/tasks/task-1/backdrop", nil, "")
	if recB.Code != http.StatusOK {
		t.Fatalf("backdrop status = %d", recB.Code)
	}
	if string(recB.Body.Bytes()) != string(original) {
		t.Errorf("backdrop without width must stream the source bytes")
	}
	binfo, _ := os.Stat(f.backdrop)
	_, backdropEtag := imaging.Revision(imaging.AbsolutePath(f.backdrop), binfo.ModTime().UnixNano(), binfo.Size(), "False", "")
	if recB.Header().Get("ETag") != backdropEtag {
		t.Errorf("backdrop ETag = %q want %q", recB.Header().Get("ETag"), backdropEtag)
	}

	// Missing artwork keeps the Python Chinese details.
	if rec := f.request(t, "GET", "/api/tasks/task-1/cover/9", nil, ""); rec.Code != 404 || decodeJSONBody(t, rec)["detail"] != "封面不存在" {
		t.Errorf("missing cover = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.request(t, "GET", "/api/tasks/task-1/fanart/9", nil, ""); rec.Code != 404 || decodeJSONBody(t, rec)["detail"] != "剧照不存在" {
		t.Errorf("missing fanart = %d %s", rec.Code, rec.Body.String())
	}
	f.repo.setRecord(f.taskID, map[string]any{
		"id": f.taskID, "status": "succeeded", "input_directory": f.video,
		"image_output": map[string]any{"save_dir": f.saveDir},
	})
	_ = os.Remove(f.backdrop)
	if rec := f.request(t, "GET", "/api/tasks/task-1/backdrop", nil, ""); rec.Code != 404 || decodeJSONBody(t, rec)["detail"] != "背景图不存在" {
		t.Errorf("missing backdrop = %d %s", rec.Code, rec.Body.String())
	}
}

func TestImageResponseIfNoneMatchSplitAndWildcard(t *testing.T) {
	f := newTestFixture(t)
	rec := f.request(t, "GET", "/api/tasks/task-1/backdrop", nil, "")
	etag := rec.Header().Get("ETag")

	req, _ := http.NewRequest("GET", "/api/tasks/task-1/backdrop", nil)
	req.Header.Set("If-None-Match", `"other", `+etag)
	if got := f.requestRequest(t, req); got.Code != http.StatusNotModified {
		t.Errorf("comma-separated If-None-Match status = %d", got.Code)
	}
	reqStar, _ := http.NewRequest("GET", "/api/tasks/task-1/backdrop", nil)
	reqStar.Header.Set("If-None-Match", "*")
	if got := f.requestRequest(t, reqStar); got.Code != http.StatusNotModified {
		t.Errorf("If-None-Match * status = %d", got.Code)
	}
}

// TestDerivativeCacheVersionKeepsWhitespaceMatchesPython: artwork.image_response
// uses str(params.get('v') or ”) without trimming, so GO must key both the
// derivative and revision on the raw value or a PY-written cache with a
// padded token would miss and be regenerated.
func TestDerivativeCacheVersionKeepsWhitespaceMatchesPython(t *testing.T) {
	f := newTestFixture(t)
	rec := f.request(t, "GET", "/api/tasks/task-1/cover/0?thumbnail=true&v=%20rev1%20", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	info, _ := os.Stat(f.poster)
	version := " rev1 "
	resolved := imaging.AbsolutePath(f.poster)
	_, etag := imaging.Revision(resolved, info.ModTime().UnixNano(), info.Size(), "True", version)
	if got := rec.Header().Get("ETag"); got != etag {
		t.Errorf("ETag = %q, want %q (version must not be trimmed)", got, etag)
	}
	key := imaging.CacheKey(f.poster, 0, resolved, version)
	if !fileExists(filepath.Join(f.dataDir, "thumbnails", key+".revision")) {
		t.Errorf("derivative marker missing for raw padded version key %s", key)
	}
}

// TestCoverWidthDerivativeKeepsRequestedWidth: an explicit width on /cover
// derives a portrait JPEG whose output width equals the request (height capped
// at 1.5x), mirroring artwork._derivative_box(portrait=True). A square box
// would shrink a 7:10 poster to 0.7x the requested width.
func TestCoverWidthDerivativeKeepsRequestedWidth(t *testing.T) {
	f := newTestFixture(t)
	writeJPEGFile(t, f.poster, 800, 1200, color.NRGBA{R: 120, G: 60, B: 180, A: 255})
	rec := f.request(t, "GET", "/api/tasks/task-1/cover/0?width=480", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	cfg, _, err := imaging.DecodeConfigBytes(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("derivative is not a valid JPEG: %v", err)
	}
	if cfg.Width != 480 || cfg.Height != 720 {
		t.Errorf("derivative dimensions = %dx%d, want 480x720", cfg.Width, cfg.Height)
	}
	info, err := os.Stat(f.poster)
	if err != nil {
		t.Fatal(err)
	}
	resolved := imaging.AbsolutePath(f.poster)
	_, etag := imaging.Revision(resolved, info.ModTime().UnixNano(), info.Size(), "w480", "")
	if got := rec.Header().Get("ETag"); got != etag {
		t.Errorf("ETag = %q, want %q", got, etag)
	}
	key := imaging.CacheKey(f.poster, 480, resolved, "")
	if !fileExists(filepath.Join(f.dataDir, "thumbnails", key+".jpg")) {
		t.Errorf("cover width derivative missing for key %s", key)
	}
	bad := f.request(t, "GET", "/api/tasks/task-1/cover/0?width=333", nil, "")
	if bad.Code != http.StatusBadRequest || decodeJSONBody(t, bad)["detail"] != "图片尺寸无效" {
		t.Errorf("unsupported width = %d %s", bad.Code, bad.Body.String())
	}
}
