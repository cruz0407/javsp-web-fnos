package imaging

import (
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

// BenchmarkWriteDerivativeCover measures the poster thumbnail path
// (artwork._write_derivative box 360x540) on a 1000x1500 source.
func BenchmarkWriteDerivativeCover(b *testing.B) {
	benchmarkWriteDerivative(b, 1000, 1500, 360, 540)
}

// BenchmarkWriteDerivativeFanart480 measures the stills tier (480x480 box)
// on a 1920x1080 source.
func BenchmarkWriteDerivativeFanart480(b *testing.B) {
	benchmarkWriteDerivative(b, 1920, 1080, 480, 480)
}

// BenchmarkWriteDerivativeBackdrop1280 measures the hero tier (1280x1280 box)
// on a 1920x1080 source.
func BenchmarkWriteDerivativeBackdrop1280(b *testing.B) {
	benchmarkWriteDerivative(b, 1920, 1080, 1280, 1280)
}

func benchmarkWriteDerivative(b *testing.B, w, h, boxW, boxH int) {
	dir := b.TempDir()
	source := filepath.Join(dir, "source.jpg")
	img := Fill(w, h, color.NRGBA{R: 120, G: 80, B: 90, A: 255})
	f, err := os.Create(source)
	if err != nil {
		b.Fatal(err)
	}
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 90}); err != nil {
		b.Fatal(err)
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
	target := filepath.Join(dir, "thumb.jpg")
	marker := filepath.Join(dir, "thumb.revision")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ok, err := WriteDerivative(source, target, marker, "rev", boxW, boxH)
		if err != nil || !ok {
			b.Fatalf("WriteDerivative ok=%v err=%v", ok, err)
		}
	}
}
