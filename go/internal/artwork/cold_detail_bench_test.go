package artwork

import (
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"javsp-go/internal/imaging"
)

// Cold-detail still benchmarks (210). The detail request decodes every still in
// the gallery once for its placeholder verdict + dedup signature; that pass is
// the dominant CPU cost of a cold film detail page (measured 361ms of a 368ms
// detail TTFB for 17 1920x1080 stills at GOMAXPROCS=4 on the audit host).
// These benchmarks keep the per-still cost measurable without an HTTP server:
//
//	go test ./internal/artwork/ -run '^$' -bench 'BenchmarkColdDetail' \
//	    -benchtime 1x -count 5        # compare the minimum against the baseline
//
// Each iteration clears the stat-keyed LRUs and the gallery memo so every run
// pays the cold path.

func benchWriteStill(tb testing.TB, path string, width, height, seed int) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tb.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	state := uint32(seed*2654435761 + 1)
	baseR := uint8((seed * 37) % 200)
	baseG := uint8((seed * 71) % 200)
	baseB := uint8((seed * 113) % 200)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			state = state*1664525 + 1013904223
			noise := uint8((state >> 24) & 0x3f)
			img.Set(x, y, color.NRGBA{
				R: baseR + uint8(x*80/width) + noise,
				G: baseG + uint8(y*80/height) + noise,
				B: baseB + uint8((x+y)*40/(width+height)) + noise,
				A: 255,
			})
		}
	}
	file, err := os.Create(path)
	if err != nil {
		tb.Fatal(err)
	}
	if err := jpeg.Encode(file, img, &jpeg.Options{Quality: 88}); err != nil {
		_ = file.Close()
		tb.Fatal(err)
	}
	if err := file.Close(); err != nil {
		tb.Fatal(err)
	}
}

// coldDetailFixture writes a movie folder with n 1920x1080 stills.
func coldDetailFixture(tb testing.TB, stills int) (string, string, map[string]any) {
	tb.Helper()
	root := tb.TempDir()
	film := filepath.Join(root, "film")
	video := filepath.Join(film, "BENCH-001.mp4")
	if err := os.MkdirAll(film, 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		tb.Fatal(err)
	}
	for index := 0; index < stills; index++ {
		benchWriteStill(tb, filepath.Join(film, "extrafanart", fmt.Sprintf("%02d.jpg", index+1)),
			1920, 1080, index+1)
	}
	return video, film, map[string]any{"save_dir": film}
}

// resetColdDetailCaches clears the process-wide stat-keyed caches so the next
// pass is cold.
func resetColdDetailCaches() {
	placeholderCache = newStillLRU(2048)
	signatureCache = newStillLRU(512)
	galleryOrders = newDigestLRU(256)
	clearFanartScanCache()
}

// BenchmarkColdDetailSignaturePass measures the detail's gallery pass: the
// placeholder verdict plus the dedup signature (decode + 32x32 LANCZOS) of
// every still, decoded in parallel.
func BenchmarkColdDetailSignaturePass(b *testing.B) {
	const stills = 17
	video, _, output := coldDetailFixture(b, stills)
	service := &Service{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resetColdDetailCaches()
		candidates := service.fanartGalleryCandidates(video, output)
		if len(candidates) != stills {
			b.Fatalf("candidates = %d want %d", len(candidates), stills)
		}
		if got := decideGallery("fanart", candidates); len(got) != stills {
			b.Fatalf("decided gallery = %d want %d", len(got), stills)
		}
	}
}

// BenchmarkColdDetailSliceDerivative measures one width=320 still slice
// derivative (decode + thumbnail + JPEG encode), the work six fanart slice
// requests do on a cold detail paint.
func BenchmarkColdDetailSliceDerivative(b *testing.B) {
	video, _, output := coldDetailFixture(b, 6)
	service := &Service{}
	candidates := service.fanartGalleryCandidates(video, output)
	if len(candidates) != 6 {
		b.Fatalf("candidates = %d", len(candidates))
	}
	folder := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		target := filepath.Join(folder, fmt.Sprintf("bench-%d.jpg", i))
		marker := filepath.Join(folder, fmt.Sprintf("bench-%d.revision", i))
		ok, err := imaging.WriteDerivative(candidates[i%len(candidates)].path, target, marker, "rev", 320, 320)
		if err != nil || !ok {
			b.Fatalf("WriteDerivative: ok=%v err=%v", ok, err)
		}
	}
}
