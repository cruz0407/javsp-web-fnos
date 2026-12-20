package imaging

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func TestExtractFeaturesWithRawMatchesExtractFeatures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "still.jpg")
	img := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 2), G: uint8(y * 3), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	content := buf.Bytes()
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	plain, err := ExtractFeatures(content, "")
	if err != nil {
		t.Fatal(err)
	}
	withRaw, raw, err := ExtractFeaturesWithRaw(content, "")
	if err != nil {
		t.Fatal(err)
	}
	if raw == nil {
		t.Fatal("raw image is nil")
	}
	if b := raw.Bounds(); b.Dx() != 120 || b.Dy() != 80 {
		t.Fatalf("raw bounds = %dx%d, want raw un-oriented 120x80", b.Dx(), b.Dy())
	}
	if plain.Digest != withRaw.Digest || plain.Ratio != withRaw.Ratio ||
		!bytes.Equal(plain.Gradient, withRaw.Gradient) || !bytes.Equal(plain.Colors, withRaw.Colors) {
		t.Fatal("ExtractFeaturesWithRaw features differ from ExtractFeatures")
	}
	// invalid input keeps the same error boundary and a nil raw image
	if _, rawBad, err := ExtractFeaturesWithRaw([]byte("not an image"), ""); err == nil || rawBad != nil {
		t.Fatalf("invalid input: err=%v raw=%v", err, rawBad)
	}
}
