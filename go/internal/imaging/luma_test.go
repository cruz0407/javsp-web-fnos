package imaging

import (
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func makePatternImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r := (x*17 + y*5) % 256
			g := (x*7 + y*31) % 256
			b := (x*13 + y*11 + 40) % 256
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 255})
		}
	}
	return img
}

func writePNG(t *testing.T, dir, name string, img image.Image) string {
	t.Helper()
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestLumaPillowParity pins the exact Pillow convert('L') formula: ITU-R 601-2
// integer weights with the 0x8000 rounding bias. Values were produced by
// Pillow 12.3.0 (Image.convert('L')) for the same RGB triples.
func TestLumaPillowParity(t *testing.T) {
	cases := []struct {
		r, g, b uint8
		want    uint8
	}{
		{68, 32, 130, 54},
		{60, 253, 230, 193},
		{241, 194, 107, 198},
		{11, 13, 4, 11},
		{14, 113, 224, 96},
		{253, 119, 176, 166},
		{118, 112, 235, 128},
		{148, 11, 213, 75},
		{97, 155, 145, 137},
		{0, 0, 0, 0},
		{255, 255, 255, 255},
	}
	for _, c := range cases {
		if got := Luma(c.r, c.g, c.b); got != c.want {
			t.Errorf("Luma(%d,%d,%d) = %d, want %d", c.r, c.g, c.b, got, c.want)
		}
	}
}

// TestGrayPixelsAndStatsParity checks the grayscale bytes and PIL.ImageStat
// mean/stddev (population) against Pillow 12.3.0 output for the same 16x12
// deterministic pattern.
func TestGrayPixelsAndStatsParity(t *testing.T) {
	img := makePatternImage(16, 12)
	gray := GrayPixels(img)
	sum := sha256.Sum256(gray)
	const wantSHA = "021eadc01467483ae3a1046d3e42768dd478a62e63f1cf5119ca28fd47fa13d4"
	if got := hex.EncodeToString(sum[:]); got != wantSHA {
		t.Fatalf("gray sha256 = %s, want %s", got, wantSHA)
	}
	stats := StatsOf(gray)
	const wantMean = 121.33854166666667
	const wantStd = 50.27730367213351
	if math.Abs(stats.Mean-wantMean) > 1e-9 {
		t.Errorf("mean = %.14f, want %.14f", stats.Mean, wantMean)
	}
	if math.Abs(stats.StdDev-wantStd) > 1e-9 {
		t.Errorf("stddev = %.14f, want %.14f", stats.StdDev, wantStd)
	}
	if IsBlackStats(stats) {
		t.Errorf("pattern frame must not be classified as black")
	}
}

// TestBlackFrameThresholds covers the exact boundaries: mean<=12, or
// stddev<=3 with mean<=28. Unreadable frames count as black.
func TestBlackFrameThresholds(t *testing.T) {
	dir := t.TempDir()
	writeSolid := func(name string, v uint8) string {
		img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				img.SetNRGBA(x, y, color.NRGBA{R: v, G: v, B: v, A: 255})
			}
		}
		return writePNG(t, dir, name, img)
	}
	// mean=12, stddev=0 -> black (the <=12 boundary includes 12).
	if !BlackFrame(writeSolid("m12.png", 12)) {
		t.Error("mean=12 frame must be black")
	}
	// mean=28 flat -> black via the flat-dark branch.
	if !BlackFrame(writeSolid("m28.png", 28)) {
		t.Error("flat mean=28 frame must be black")
	}
	// mean=29 flat -> not black.
	if BlackFrame(writeSolid("m29.png", 29)) {
		t.Error("flat mean=29 frame must not be black")
	}
	// mean=20 with high deviation (checkerboard 0/40) -> not flat -> not black.
	checker := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			v := uint8(0)
			if (x+y)%2 == 0 {
				v = 40
			}
			checker.SetNRGBA(x, y, color.NRGBA{R: v, G: v, B: v, A: 255})
		}
	}
	checkerPath := writePNG(t, dir, "checker.png", checker)
	black, stats, err := BlackFrameStats(checkerPath)
	if err != nil {
		t.Fatal(err)
	}
	if black {
		t.Errorf("mean=%.1f stddev=%.1f must not be black", stats.Mean, stats.StdDev)
	}
	if stats.Mean != 20 || stats.StdDev != 20 {
		t.Errorf("checker stats = %+v, want mean=20 stddev=20", stats)
	}
	// unreadable / corrupt / missing frames count as black.
	corrupt := filepath.Join(dir, "corrupt.png")
	if err := os.WriteFile(corrupt, []byte("not an image"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !BlackFrame(corrupt) {
		t.Error("corrupt frame must count as black")
	}
	if !BlackFrame(filepath.Join(dir, "missing.png")) {
		t.Error("missing frame must count as black")
	}
}

func TestBlackFrameReadsPNGAndJPEG(t *testing.T) {
	dir := t.TempDir()
	img := makePatternImage(32, 24)
	pngPath := writePNG(t, dir, "frame.png", img)
	if BlackFrame(pngPath) {
		t.Error("bright pattern PNG must not be black")
	}
	// Pillow's JPEG decode feeds the same RGB->L path; a JPEG round-trip of a
	// bright frame stays non-black.
	jpegPath := filepath.Join(dir, "frame.jpg")
	f, err := os.Create(jpegPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if BlackFrame(jpegPath) {
		t.Error("bright pattern JPEG must not be black")
	}
}

// TestToRGBMatchesPillowConvertRGB pins alpha handling: Pillow's convert('RGB')
// keeps raw colour channels and drops alpha (verified against Pillow 12.3.0:
// RGBA(255,0,0,128).convert('RGB') -> (255,0,0), L -> 76).
func TestToRGBMatchesPillowConvertRGB(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 128})
	img.SetNRGBA(1, 0, color.NRGBA{G: 255, A: 0})
	rgb := ToRGB(img)
	if c := rgb.NRGBAAt(0, 0); c.R != 255 || c.G != 0 || c.B != 0 || c.A != 255 {
		t.Errorf("semi-transparent red -> %+v, want raw RGB (255,0,0)", c)
	}
	if c := rgb.NRGBAAt(1, 0); c.G != 255 || c.A != 255 {
		t.Errorf("transparent green -> %+v, want raw RGB (0,255,0)", c)
	}
	gray := GrayPixels(img)
	if gray[0] != 76 || gray[1] != 150 {
		t.Errorf("Pillow RGBA->L parity = %v, want [76 150]", gray)
	}
	// FlattenAlpha (feature extraction path) composites onto white instead.
	flat := FlattenAlpha(img)
	if c := flat.NRGBAAt(0, 0); c.R != 255 || c.G != 127 {
		t.Errorf("flattened semi-transparent red = %+v, want ~(255,127,127)", c)
	}
	if c := flat.NRGBAAt(1, 0); c.R != 255 || c.G != 255 || c.B != 255 {
		t.Errorf("transparent pixel must composite onto white, got %+v", c)
	}
}
