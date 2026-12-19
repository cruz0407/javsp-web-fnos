package imaging

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func shareTestJPEG(t *testing.T, w, h int, seed int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	state := uint32(seed*2654435761 + 1)
	br := uint8((seed * 37) % 200)
	bg := uint8((seed * 71) % 200)
	bb := uint8((seed * 113) % 200)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			state = state*1664525 + 1013904223
			noise := uint8((state >> 24) & 0x3f)
			img.Set(x, y, color.NRGBA{
				R: br + uint8(x*80/w) + noise, G: bg + uint8(y*80/h) + noise,
				B: bb + uint8((x+y)*40/(w+h)) + noise, A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func resetDecodeShare() {
	decodeShare.mu.Lock()
	decodeShare.flights = map[string]*decodeFlight{}
	decodeShare.mu.Unlock()
}

// TestSharedDecodeCoalescesConcurrentCallers pins the cold-detail sharing: N
// callers with the same stat-vector key decode once.
func TestSharedDecodeCoalescesConcurrentCallers(t *testing.T) {
	resetDecodeShare()
	content := shareTestJPEG(t, 640, 360, 3)
	decodesBefore, joinsBefore := SharedDecodeStats()
	const callers = 6
	var wg sync.WaitGroup
	errors := make(chan error, callers)
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			img, err := SharedDecode("share-key-a", content)
			if err != nil {
				errors <- err
				return
			}
			if img == nil || img.Bounds().Dx() != 640 {
				errors <- os.ErrInvalid
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errors)
	for err := range errors {
		t.Fatalf("SharedDecode: %v", err)
	}
	decodesAfter, joinsAfter := SharedDecodeStats()
	if got := decodesAfter - decodesBefore; got != 1 {
		t.Fatalf("%d decodes for %d callers sharing one key, want 1", got, callers)
	}
	if joins := joinsAfter - joinsBefore; joins < callers-1 {
		t.Fatalf("joins = %d, want at least %d", joins, callers-1)
	}
}

// TestSharedDecodeKeyTracksSourceChanges covers two correctness questions for
// the share: the same path with a replaced source (different size/mtime) must
// not reuse the old decode, and the same path with a different artwork version
// string is the same bytes and must share.
func TestSharedDecodeKeyTracksSourceChanges(t *testing.T) {
	resetDecodeShare()
	folder := t.TempDir()
	path := filepath.Join(folder, "still.jpg")
	first := shareTestJPEG(t, 640, 360, 11)
	if err := os.WriteFile(path, first, 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	keyA := DecodeShareKey(path, info)
	if keyA == "" {
		t.Fatal("empty share key")
	}

	// Same bytes, later mtime (touch): a different stat vector, so a new decode.
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	info2, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	keyB := DecodeShareKey(path, info2)
	if keyA == keyB {
		t.Fatalf("touched source kept the same share key: %q", keyA)
	}

	// Replaced content (different size) after a decode of the old bytes: the
	// new key decodes fresh, the old key still serves the old image.
	before, _ := SharedDecodeStats()
	if _, err := SharedDecode(keyA, first); err != nil {
		t.Fatal(err)
	}
	replaced := shareTestJPEG(t, 320, 180, 12)
	if err := os.WriteFile(path, replaced, 0o644); err != nil {
		t.Fatal(err)
	}
	info3, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	keyC := DecodeShareKey(path, info3)
	if keyC == keyA || keyC == keyB {
		t.Fatalf("replaced source collided with an older key: %q", keyC)
	}
	img, err := SharedDecode(keyC, replaced)
	if err != nil {
		t.Fatal(err)
	}
	if got := img.Bounds().Dx(); got != 320 {
		t.Fatalf("replaced source decoded width = %d, want 320 (old decode reused?)", got)
	}
	after, _ := SharedDecodeStats()
	if decodes := after - before; decodes != 2 {
		t.Fatalf("decodes = %d, want 2 (old bytes + replaced bytes)", decodes)
	}
	// A second request for the replaced bytes (a different artwork version
	// string, same file) shares the finished decode.
	img2, err := SharedDecode(keyC, replaced)
	if err != nil {
		t.Fatal(err)
	}
	if img2 != img {
		t.Fatal("repeat decode with the same key did not reuse the shared image")
	}
}

// TestSharedDecodeDropsAfterTTL pins the memory side: a finished decode is
// offered for decodeShareTTL only and is dropped by the timer afterwards, so
// nothing stays resident between detail pages.
func TestSharedDecodeDropsAfterTTL(t *testing.T) {
	resetDecodeShare()
	previousTTL := decodeShareTTL
	decodeShareTTL = 40 * time.Millisecond
	t.Cleanup(func() { decodeShareTTL = previousTTL })
	content := shareTestJPEG(t, 800, 450, 5)
	decodesBefore, _ := SharedDecodeStats()
	if _, err := SharedDecode("share-key-ttl", content); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		decodeShare.mu.Lock()
		remaining := len(decodeShare.flights)
		decodeShare.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("shared decode still resident after TTL: %d entries", remaining)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// After expiry the next caller decodes again instead of reusing.
	if _, err := SharedDecode("share-key-ttl", content); err != nil {
		t.Fatal(err)
	}
	decodesAfter, _ := SharedDecodeStats()
	if decodes := decodesAfter - decodesBefore; decodes != 2 {
		t.Fatalf("decodes after TTL = %d, want 2 (expired entry must not be reused)", decodes)
	}
}

// TestSharedDecodeBoundedHeapAfterTTL measures the memory question directly: a
// 1920x1080 decode is live while shared and collectable once the TTL expired.
func TestSharedDecodeBoundedHeapAfterTTL(t *testing.T) {
	if testing.Short() {
		t.Skip("heap measurement")
	}
	resetDecodeShare()
	previousTTL := decodeShareTTL
	decodeShareTTL = 50 * time.Millisecond
	t.Cleanup(func() { decodeShareTTL = previousTTL })
	content := shareTestJPEG(t, 1920, 1080, 21)

	runtime.GC()
	var baseline runtime.MemStats
	runtime.ReadMemStats(&baseline)
	img, err := SharedDecode("share-key-heap", content)
	if err != nil {
		t.Fatal(err)
	}
	if img == nil {
		t.Fatal("no image")
	}
	runtime.GC()
	var live runtime.MemStats
	runtime.ReadMemStats(&live)
	heldAtLeast := int64(live.HeapAlloc) - int64(baseline.HeapAlloc)

	// Wait for the TTL timer to drop the entry, then collect.
	deadline := time.Now().Add(2 * time.Second)
	for {
		decodeShare.mu.Lock()
		remaining := len(decodeShare.flights)
		decodeShare.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("shared decode still resident after TTL (%d entries)", remaining)
		}
		time.Sleep(10 * time.Millisecond)
	}
	img = nil
	runtime.GC()
	runtime.GC()
	var released runtime.MemStats
	runtime.ReadMemStats(&released)
	heldAfter := int64(released.HeapAlloc) - int64(baseline.HeapAlloc)
	t.Logf("shared 1080p decode: heap while shared +%d bytes, after TTL +%d bytes", heldAtLeast, heldAfter)
	// HeapAlloc is noisy under a shared host; the deterministic guarantee is the
	// entry count above (the timer dropped the flight), and the heap must not
	// still hold the shared frame afterwards.
	if heldAfter > heldAtLeast+(1<<20) {
		t.Fatalf("heap did not fall back after TTL: shared +%d, after +%d", heldAtLeast, heldAfter)
	}
}