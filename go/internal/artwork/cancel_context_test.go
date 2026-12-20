package artwork

import (
	"context"
	"errors"
	"image/color"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/imaging"
)

// TestCanceledWarmStillKeysStartsNoDecode proves the cancellation checkpoint
// runs before any expensive still read/decode: an already-canceled request
// must not touch a single file.
func TestCanceledWarmStillKeysStartsNoDecode(t *testing.T) {
	service, video, output, paths := coldFirstGallery(t, 8)
	_ = service
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	keys := make([]stillStatKey, 0, len(paths))
	for _, path := range paths {
		if key, ok := stillKey(path); ok {
			keys = append(keys, key)
		}
	}
	before := stillDecodeCount.Load()
	WarmStillKeysContext(ctx, keys)
	if decoded := stillDecodeCount.Load() - before; decoded != 0 {
		t.Fatalf("canceled WarmStillKeysContext decoded %d stills, want 0", decoded)
	}
	// The same ctx is rejected before a lazy fanart index does any prefix work.
	before = stillDecodeCount.Load()
	if _, err := service.fanartPathAtContext(ctx, video, output, 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled fanartPathAtContext error = %v, want context.Canceled", err)
	}
	if decoded := stillDecodeCount.Load() - before; decoded != 0 {
		t.Fatalf("canceled fanartPathAtContext decoded %d stills, want 0", decoded)
	}
}

// TestCanceledClassifyGalleryStillsReturnsErrorAndNoPartialCount: the detail
// path must report cancellation instead of persisting a partial fanart_count.
func TestCanceledClassifyGalleryStillsReturnsErrorAndNoPartialCount(t *testing.T) {
	_, video, output, _ := coldFirstGallery(t, 8)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := stillDecodeCount.Load()
	bad, good, distinct, err := ClassifyGalleryStillsContext(ctx, video, output)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ClassifyGalleryStillsContext error = %v, want context.Canceled", err)
	}
	if len(bad) != 0 || len(good) != 0 || distinct != 0 {
		t.Fatalf("canceled classify returned partial data bad=%d good=%d distinct=%d", len(bad), len(good), distinct)
	}
	if decoded := stillDecodeCount.Load() - before; decoded != 0 {
		t.Fatalf("canceled ClassifyGalleryStillsContext decoded %d stills, want 0", decoded)
	}
}

// TestWriteDerivativeContextCanceledBeforeStartLeavesNoFiles: canceling a
// slice request before the derivative owner starts must not create a temp
// file, target, or revision marker (no half-written cache entry).
func TestWriteDerivativeContextCanceledBeforeStartLeavesNoFiles(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "still.jpg")
	writeJPEGFile(t, source, 64, 36, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	target := filepath.Join(root, "thumbnails", "key.jpg")
	marker := filepath.Join(root, "thumbnails", "key.revision")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ok, err := imaging.WriteDerivativeContext(ctx, source, target, marker, "rev", 32, 18)
	if ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("WriteDerivativeContext canceled = (%v, %v), want (false, context.Canceled)", ok, err)
	}
	for _, path := range []string{target, marker} {
		if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("canceled derivative left %s (err=%v)", path, statErr)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(root, "thumbnails"))
	if len(entries) != 0 {
		t.Fatalf("canceled derivative left %d file(s) in thumbnails dir", len(entries))
	}
	// A live context still produces the exact same derivative.
	ok, err = imaging.WriteDerivativeContext(context.Background(), source, target, marker, "rev", 32, 18)
	if !ok || err != nil {
		t.Fatalf("live WriteDerivativeContext = (%v, %v), want (true, nil)", ok, err)
	}
}
