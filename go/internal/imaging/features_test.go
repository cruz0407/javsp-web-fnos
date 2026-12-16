package imaging

import (
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func solid(w, h int, c color.NRGBA) *image.NRGBA {
	return Fill(w, h, c)
}

// TestDifferenceHashGolden pins the 9x9 dhash bit order against the Python
// implementation (image_search_features.difference_hash).
func TestDifferenceHashGolden(t *testing.T) {
	values := make([]uint8, 81)
	for i := range values {
		values[i] = uint8((i*37 + 11) % 256)
	}
	sum := sha256.Sum256(values)
	if hex.EncodeToString(sum[:]) != "ddae3bfe09abd5afa42033db7b96cf8a28d19888c510d070135fe530b95de166" {
		t.Fatal("values fixture drifted")
	}
	if got := hex.EncodeToString(DifferenceHash(values, false)); got != "0208208104104104" {
		t.Errorf("horizontal dhash = %s, want 0208208104104104", got)
	}
	if got := hex.EncodeToString(DifferenceHash(values, true)); got != "061860830c30c30c" {
		t.Errorf("vertical dhash = %s, want 061860830c30c30c", got)
	}
	ascending := make([]uint8, 81)
	for i := range ascending {
		ascending[i] = uint8(i)
	}
	if got := hex.EncodeToString(DifferenceHash(ascending, false)); got != "0000000000000000" {
		t.Errorf("ascending dhash = %s, want all zero", got)
	}
	descending := make([]uint8, 81)
	for i := range descending {
		descending[i] = uint8(80 - i)
	}
	if got := hex.EncodeToString(DifferenceHash(descending, true)); got != "ffffffffffffffff" {
		t.Errorf("descending vertical dhash = %s, want all ones", got)
	}
}

// TestModelV2Declaration pins the version bump that forces the online index
// rebuild (v1 Pillow LANCZOS features are not comparable with v2).
func TestModelV2Declaration(t *testing.T) {
	if ModelV2.ID != "pixel-hash-v2" {
		t.Fatalf("model id = %q, want pixel-hash-v2", ModelV2.ID)
	}
	if ModelV2.WeightsRequired || ModelV2.Semantic {
		t.Error("v2 model must stay offline (weights_required=false, semantic=false)")
	}
	if ModelV2.ID == "pixel-hash-v1" {
		t.Error("model id must be bumped from v1")
	}
}

func TestExtractFeaturesShapeAndDeterminism(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "poster.png"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := ExtractFeatures(data, "image/png")
	if err != nil {
		t.Fatalf("extract failed: %v", err)
	}
	if len(first.Gradient) != 16 {
		t.Errorf("gradient bytes = %d, want 16 (two 64-bit dhash)", len(first.Gradient))
	}
	if len(first.Colors) != 6*6*3 {
		t.Errorf("colors bytes = %d, want 108 (6x6 YCbCr)", len(first.Colors))
	}
	if want := sha256.Sum256(data); first.Digest != want {
		t.Error("digest must be sha256(content)")
	}
	// poster.png is 120x180 -> log(120/180)
	if math.Abs(first.Ratio-math.Log(120.0/180.0)) > 1e-12 {
		t.Errorf("ratio = %v, want log(2/3)", first.Ratio)
	}
	second, err := ExtractFeatures(data, "image/png")
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(first.Gradient) != hex.EncodeToString(second.Gradient) ||
		hex.EncodeToString(first.Colors) != hex.EncodeToString(second.Colors) {
		t.Error("feature extraction must be deterministic")
	}
	// Explicit wrong mime is rejected like UnsupportedImage.
	if _, err := ExtractFeatures(data, "image/jpeg"); err == nil {
		t.Error("declared MIME mismatch must be rejected")
	}
}

func TestOpenFeatureImageLimits(t *testing.T) {
	small := writePNG(t, t.TempDir(), "small.png", solid(4, 4, color.NRGBA{R: 10, G: 20, B: 30, A: 255}))
	data, err := os.ReadFile(small)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFeatureImage(data, "image/png"); err == nil {
		t.Error("images with a side below 8px must be rejected")
	}
	big := append(make([]byte, MaxUploadBytes+10), data...)
	if _, err := ExtractFeatures(big, ""); err == nil {
		t.Error("uploads above 8MB must be rejected")
	}
	corrupt := []byte("not an image at all")
	if _, err := OpenFeatureImage(corrupt, ""); err == nil {
		t.Error("corrupt bytes must be rejected")
	}
}

func TestYCbCrConversion(t *testing.T) {
	// Full-range BT.601: white -> (255,128,128), black -> (0,128,128),
	// pure red -> (76,85,255) rounded.
	y, cb, cr := YCbCrBT601(255, 255, 255)
	if y != 255 || cb != 128 || cr != 128 {
		t.Errorf("white = (%d,%d,%d), want (255,128,128)", y, cb, cr)
	}
	y, cb, cr = YCbCrBT601(0, 0, 0)
	if y != 0 || cb != 128 || cr != 128 {
		t.Errorf("black = (%d,%d,%d), want (0,128,128)", y, cb, cr)
	}
	y, _, _ = YCbCrBT601(255, 0, 0)
	if y != 76 {
		t.Errorf("red luma = %d, want 76", y)
	}
}

// TestScoreSemantics pins the near-duplicate scoring rules: exact digest,
// ratio window (.14), gradient Hamming <= 32, colour error <= 14, flat
// luminance (<24 span) reject, weighted rounded score.
func TestScoreSemantics(t *testing.T) {
	base := Features{
		Digest:   [32]byte{1},
		Ratio:    math.Log(0.75),
		Gradient: []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		Colors:   make([]byte, 108),
	}
	for i := 0; i < 108; i += 3 {
		base.Colors[i] = uint8(40 + i/3) // luminance span 40..75 >= 24
		base.Colors[i+1] = 128
		base.Colors[i+2] = 128
	}
	// Exact digest always wins.
	if got := Score(base, [32]byte{1}, 99, base.Gradient, base.Colors); got != 1.0 {
		t.Errorf("exact digest score = %v, want 1.0", got)
	}
	// Ratio difference above .14 is rejected.
	if got := Score(base, [32]byte{2}, base.Ratio+0.15, base.Gradient, base.Colors); got != 0.0 {
		t.Errorf("ratio drift score = %v, want 0", got)
	}
	// Gradient Hamming distance above 32 is rejected (bytes 0..3 = 32 bits).
	closed := append([]byte(nil), base.Gradient...)
	closed[0], closed[1], closed[2], closed[3] = 0xFF, 0xFF, 0xFF, 0xFF
	// Exactly 32 bits of difference is still accepted: 1 - .40*32/128 = 0.9.
	if got := Score(base, [32]byte{2}, base.Ratio, closed, base.Colors); got != 0.9 {
		t.Errorf("dhash distance 32 score = %v, want 0.9", got)
	}
	tooFar := append([]byte(nil), closed...)
	tooFar[4] = 0x80 // 33 bits
	if got := Score(base, [32]byte{2}, base.Ratio, tooFar, base.Colors); got != 0.0 {
		t.Errorf("dhash distance 33 score = %v, want 0", got)
	}
	// Colour error above 14 is rejected.
	offColors := make([]byte, 108)
	for i := 0; i < 108; i++ {
		offColors[i] = base.Colors[i] + 15
	}
	if got := Score(base, [32]byte{2}, base.Ratio, base.Gradient, offColors); got != 0.0 {
		t.Errorf("color error 15 score = %v, want 0", got)
	}
	// Flat image (no luminance span >= 24) is rejected.
	flat := base
	flat.Colors = make([]byte, 108)
	for i := range flat.Colors {
		flat.Colors[i] = 100
	}
	if got := Score(flat, [32]byte{2}, flat.Ratio, flat.Gradient, flat.Colors); got != 0.0 {
		t.Errorf("flat feature score = %v, want 0", got)
	}
	// Zero distance and zero colour error -> capped at 0.999 -> rounded 4dp.
	if got := Score(base, [32]byte{2}, base.Ratio, base.Gradient, base.Colors); got != 0.999 {
		t.Errorf("perfect non-identical score = %v, want 0.999", got)
	}
}
