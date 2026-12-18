package artwork

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"javsp-go/internal/imaging"
)

// writeImageFile encodes an arbitrary image as JPEG (test helper).
func writeImageFile(t *testing.T, path string, img image.Image, quality int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// dmmPlaceholderImage reconstructs the 90x122 NOW PRINTING artwork from the
// 16x16 luminance reference (nearest-cell upscale), the shape
// artwork_validation._known_placeholder matches.
func dmmPlaceholderImage() *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, 90, 122))
	for y := 0; y < 122; y++ {
		for x := 0; x < 90; x++ {
			g := dmmReference[(y*16/122)*16+(x*16/90)]
			img.SetNRGBA(x, y, color.NRGBA{R: g, G: g, B: g, A: 255})
		}
	}
	return img
}

func TestPlaceholderDetectsDMMReference(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "now-printing.jpg")
	writeImageFile(t, path, dmmPlaceholderImage(), 95)
	if !isPlaceholder(path) {
		t.Fatalf("the DMM reference artwork must be detected as a placeholder")
	}
}

// TestPlaceholderDetectsRealDMMArtwork is the 189·P13 regression: the real
// 90x122 DMM NOW PRINTING JPEG a media library stores in extrafanart must be a
// placeholder. Go's earlier transcriptions (a one-byte shift in dmmReference,
// and a CatmullRom/TryScaleExact 16x16 sample in 189·P12) pushed the sample
// MAE to ~4.9, above the 2.5 gate, so the placeholder stayed in the fanart
// list and shifted every index against Python.
func TestPlaceholderDetectsRealDMMArtwork(t *testing.T) {
	content, err := os.ReadFile("testdata/dmm_placeholder.jpg")
	if err != nil {
		t.Fatal(err)
	}
	img, err := imaging.DecodeBytes(content)
	if err != nil {
		t.Fatal(err)
	}
	sample := imaging.PillowLanczosGray16(img)
	if len(sample) != len(dmmReference) {
		t.Fatalf("sample length %d", len(sample))
	}
	total := 0
	for i := range sample {
		diff := int(sample[i]) - int(dmmReference[i])
		if diff < 0 {
			diff = -diff
		}
		total += diff
	}
	mae := float64(total) / float64(len(sample))
	if mae > 1.0 {
		t.Fatalf("real DMM artwork sample MAE %.3f exceeds 1.0 (Pillow yields 0.0)", mae)
	}
	if !placeholderFromImage(img) {
		t.Fatal("the real DMM NOW PRINTING artwork must be a placeholder")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "now-printing.jpg")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if !isPlaceholder(path) {
		t.Fatal("isPlaceholder must reject the real DMM artwork")
	}
}

func TestPlaceholderCacheStatInvalidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "art.jpg")
	writeJPEGFile(t, path, 640, 360, color.NRGBA{R: 120, G: 80, B: 40, A: 255})
	if isPlaceholder(path) {
		t.Fatalf("normal artwork is not a placeholder")
	}
	// Replace the file in place: size/mtime move, the cached verdict must not
	// survive (Python's lru_cache key carries size/mtime_ns/ctime_ns).
	writeImageFile(t, path, dmmPlaceholderImage(), 95)
	if !isPlaceholder(path) {
		t.Errorf("replaced placeholder artwork must be re-detected (stale cache)")
	}
	writeJPEGFile(t, path, 640, 360, color.NRGBA{R: 10, G: 200, B: 90, A: 255})
	if isPlaceholder(path) {
		t.Errorf("replaced normal artwork must clear the placeholder verdict")
	}
}

func TestSignatureCacheStatInvalidation(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.jpg")
	b := filepath.Join(dir, "b.jpg")
	writeJPEGFile(t, a, 640, 360, color.NRGBA{R: 100, G: 100, B: 100, A: 255})
	writeJPEGFile(t, b, 640, 360, color.NRGBA{R: 100, G: 100, B: 100, A: 255})
	if got := uniqueStills([]string{a, b}); len(got) != 1 {
		t.Fatalf("identical stills must dedup, got %v", got)
	}
	// Rewrite b with different content: the cached signature must invalidate.
	writeJPEGFile(t, b, 640, 360, color.NRGBA{R: 240, G: 10, B: 10, A: 255})
	if got := uniqueStills([]string{a, b}); len(got) != 2 {
		t.Errorf("rewritten still must be distinct again (stale signature cache), got %v", got)
	}
}

func TestStillLRUEvictionOrder(t *testing.T) {
	c := newStillLRU(2)
	k1 := stillStatKey{path: "1"}
	k2 := stillStatKey{path: "2"}
	k3 := stillStatKey{path: "3"}
	c.put(k1, true)
	c.put(k2, false)
	if _, ok := c.get(k1); !ok {
		t.Fatal("k1 missing")
	}
	c.put(k3, true) // k1 was refreshed; k2 is the LRU victim
	if !c.has(k1) || c.has(k2) || !c.has(k3) {
		t.Errorf("eviction order wrong: k1=%v k2=%v k3=%v", c.has(k1), c.has(k2), c.has(k3))
	}
	c.put(k1, false) // update in place, no growth
	if v, _ := c.get(k1); v != false {
		t.Errorf("put must update an existing key")
	}
	if c.order.Len() != 2 {
		t.Errorf("capacity exceeded: %d", c.order.Len())
	}
}

func TestStillKeyMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone.jpg")
	if _, ok := stillKey(missing); ok {
		t.Errorf("missing file must not produce a cache key")
	}
	if isPlaceholder(missing) {
		t.Errorf("missing file answers not-a-placeholder (Python OSError boundary)")
	}
	seen := newStillDuplicates()
	if _, err := seen.Add(missing); err == nil {
		t.Errorf("Add on a missing file must surface the error so callers skip it")
	}
}

func TestWarmStillsPopulatesBothCaches(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for i, c := range []color.NRGBA{
		{R: 10, G: 20, B: 30, A: 255},
		{R: 200, G: 40, B: 90, A: 255},
		{R: 10, G: 20, B: 30, A: 255}, // byte-identical duplicate of the first
	} {
		p := filepath.Join(dir, string(rune('a'+i))+".jpg")
		writeJPEGFile(t, p, 320, 180, c)
		paths = append(paths, p)
	}
	WarmStills(paths)
	for _, p := range paths {
		key, ok := stillKey(p)
		if !ok {
			t.Fatalf("key for %s", p)
		}
		if !placeholderCache.has(key) || !signatureCache.has(key) {
			t.Errorf("warm must populate both caches for %s", p)
		}
	}
	// Classification after warm equals the serial cold classification.
	if got := uniqueStills(paths); len(got) != 2 {
		t.Errorf("warm dedup = %v, want 2 distinct", got)
	}
	for _, p := range paths {
		if isPlaceholder(p) {
			t.Errorf("normal still flagged as placeholder after warm")
		}
	}
}

func TestWarmStillsConcurrent(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for i := 0; i < 6; i++ {
		p := filepath.Join(dir, string(rune('a'+i))+".jpg")
		writeJPEGFile(t, p, 160, 90, color.NRGBA{R: uint8(i * 40), G: 90, B: 120, A: 255})
		paths = append(paths, p)
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			WarmStills(paths)
			if got := uniqueStills(paths); len(got) != 6 {
				t.Errorf("concurrent warm changed dedup: %v", got)
			}
		}()
	}
	wg.Wait()
}

// TestFastScaleDecisionParity guards the resampler switch: placeholder and
// dedup decisions must not flip between the fast fixed-point path and the
// pinned generic kernel on representative content.
func TestPlaceholderDecisionMatchesPillowLanczos(t *testing.T) {
	dir := t.TempDir()
	solid := solidNRGBA(240, 135, color.NRGBA{R: 90, G: 140, B: 200, A: 255})
	gradient := image.NewNRGBA(image.Rect(0, 0, 240, 135))
	for y := 0; y < 135; y++ {
		for x := 0; x < 240; x++ {
			gradient.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: uint8((x + y) / 2), A: 255})
		}
	}
	placeholder := dmmPlaceholderImage()
	cases := []struct {
		name string
		img  image.Image
		want bool
	}{
		{"solid", solid, false},
		{"gradient", gradient, false},
		{"dmm", placeholder, true},
	}
	for _, tc := range cases {
		path := filepath.Join(dir, tc.name+".jpg")
		writeImageFile(t, path, tc.img, 92)
		img, err := imaging.DecodeFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := placeholderFromImage(img); got != tc.want {
			t.Errorf("%s: placeholder=%v want=%v", tc.name, got, tc.want)
		}
		if got := isPlaceholder(path); got != tc.want {
			t.Errorf("%s: isPlaceholder=%v want=%v", tc.name, got, tc.want)
		}
	}
	// Dedup: a re-encode of the same content stays a duplicate under the
	// Pillow LANCZOS thumbnail signature.
	a := filepath.Join(dir, "q92.jpg")
	b := filepath.Join(dir, "q80.jpg")
	writeImageFile(t, a, gradient, 92)
	writeImageFile(t, b, gradient, 80)
	seen := newStillDuplicates()
	if distinct, err := seen.Add(a); err != nil || !distinct {
		t.Fatalf("first add: %v %v", distinct, err)
	}
	if distinct, err := seen.Add(b); err != nil || distinct {
		t.Errorf("re-encode must dedup on the thumbnail signature: %v %v", distinct, err)
	}
}

// TestPlaceholderFromContentMatchesIsPlaceholder pins the header-aspect fast
// path used by the 189·P15 cold fanart/0 resolution against the full verdict.
func TestPlaceholderFromContentMatchesIsPlaceholder(t *testing.T) {
	dir := t.TempDir()
	normal := filepath.Join(dir, "normal.jpg")
	writeJPEGFile(t, normal, 800, 450, color.NRGBA{R: 30, G: 120, B: 220, A: 255})
	synthetic := filepath.Join(dir, "synthetic.jpg")
	writeImageFile(t, synthetic, dmmPlaceholderImage(), 95)
	realContent, err := os.ReadFile("testdata/dmm_placeholder.jpg")
	if err != nil {
		t.Fatal(err)
	}
	realPath := filepath.Join(dir, "real-dmm.jpg")
	if err := os.WriteFile(realPath, realContent, 0o644); err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(dir, "corrupt.jpg")
	if err := os.WriteFile(corrupt, []byte("not-an-image"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Right aspect (90x122) but not the DMM artwork -> decoded, not placeholder.
	unrelated := filepath.Join(dir, "unrelated.jpg")
	img := image.NewNRGBA(image.Rect(0, 0, 90, 122))
	for y := 0; y < 122; y++ {
		for x := 0; x < 90; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 2), G: uint8(y * 2), B: 200, A: 255})
		}
	}
	writeImageFile(t, unrelated, img, 95)
	for _, path := range []string{normal, synthetic, realPath, corrupt, unrelated} {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got := placeholderFromContent(content)
		key, ok := stillKey(path)
		want := placeholderForKey(key, ok)
		if got != want {
			t.Errorf("%s: placeholderFromContent=%v, full=%v", filepath.Base(path), got, want)
		}
	}
}

// TestFanartPathZeroMatchesGalleryFirstStill covers the P15 fast path:
// a DMM placeholder sorted before the stills is skipped, the first real still
// is returned, and the result matches the full ordered gallery.
func TestFanartPathZeroMatchesGalleryFirstStill(t *testing.T) {
	f := newTestFixture(t)
	placeholder := filepath.Join(f.saveDir, "extrafanart", "0.jpg")
	content, err := os.ReadFile("testdata/dmm_placeholder.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(placeholder, content, 0o644); err != nil {
		t.Fatal(err)
	}
	// Add a later still too; index 0 must not depend on it (nor decode it).
	writeJPEGFile(t, filepath.Join(f.saveDir, "extrafanart", "2.jpg"), 640, 360,
		color.NRGBA{R: 10, G: 200, B: 30, A: 255})
	output := map[string]any{"save_dir": f.saveDir}
	paths := f.service.fanartPaths(f.video, output, false)
	if len(paths) != 2 {
		t.Fatalf("gallery = %v, want 2 stills", paths)
	}
	if filepath.Base(paths[0]) != "1.jpg" {
		t.Fatalf("full gallery first still = %s, want 1.jpg", paths[0])
	}
	got := f.service.fanartPathZero(f.video, output)
	if got != paths[0] {
		t.Fatalf("fanartPathZero = %q, want %q", got, paths[0])
	}
	// Route parity: fanart/0 serves 1.jpg, not the placeholder 0.jpg.
	rec := f.request(t, "GET", "/api/tasks/task-1/fanart/0", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("fanart/0 status = %d body=%s", rec.Code, rec.Body.String())
	}
	wantBytes := mustRead(t, filepath.Join(f.saveDir, "extrafanart", "1.jpg"))
	if !bytes.Equal(rec.Body.Bytes(), wantBytes) {
		t.Errorf("fanart/0 did not serve the first real still")
	}
}
