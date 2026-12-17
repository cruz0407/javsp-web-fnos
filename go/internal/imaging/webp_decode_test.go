package imaging

import (
	"image/color"
	"path/filepath"
	"testing"
)

// TestWebPYUVToRGBStudioRange pins libwebp's inverse matrix: VP8 stores
// studio-range samples, so Y=222 (white 240) must come back as 240 and never
// as the raw sample value.
func TestWebPYUVToRGBStudioRange(t *testing.T) {
	cases := []struct {
		name    string
		y, u, v uint8
		want    color.NRGBA
	}{
		{"white240", 222, 128, 128, color.NRGBA{R: 240, G: 240, B: 240, A: 255}},
		{"reference-white", 235, 128, 128, color.NRGBA{R: 255, G: 255, B: 255, A: 255}},
		{"studio-black", 16, 128, 128, color.NRGBA{R: 0, G: 0, B: 0, A: 255}},
		{"studio-white-clamp", 255, 128, 128, color.NRGBA{R: 255, G: 255, B: 255, A: 255}},
	}
	for _, tc := range cases {
		r, g, b := WebPYUVToRGB(tc.y, tc.u, tc.v)
		got := color.NRGBA{R: r, G: g, B: b, A: 255}
		if got != tc.want {
			t.Errorf("%s: WebPYUVToRGB(%d,%d,%d) = %v, want %v", tc.name, tc.y, tc.u, tc.v, got, tc.want)
		}
	}
}

// TestDecodeWebPColoursMatchLibwebp is the regression gate for the audit's
// real-libwebp path: poster_q90.webp is byte-identical to Pillow's
// save(poster.png, "WEBP", quality=90, method=4) (see webp_golden.json), and
// Pillow decodes it back to (240,240,240) at (10,10) with MAE ≈ 1.9 against
// poster.png. Reading the raw VP8 planes as full-range YCbCr instead yields
// (222,222,222) and MAE ≈ 11.9, which put the fnOS audit's "normal
// recompression is fresh" check into unverified on the Linux/cgo build.
func TestDecodeWebPColoursMatchLibwebp(t *testing.T) {
	webpPath := filepath.Join("testdata", "poster_q90.webp")
	decoded, err := DecodeFile(webpPath)
	if err != nil {
		t.Fatalf("decode %s: %v", webpPath, err)
	}
	rgb := ToRGB(decoded)
	if got := rgb.NRGBAAt(10, 10); got != (color.NRGBA{R: 240, G: 240, B: 240, A: 255}) {
		t.Errorf("white pixel = %v, want {240 240 240 255} (studio-range YCbCr must be converted like libwebp)", got)
	}
	red := rgb.NRGBAAt(100, 20)
	wantRed := color.NRGBA{R: 197, G: 43, B: 40, A: 255} // Pillow decode of the same bytes
	for _, delta := range []int{int(red.R) - int(wantRed.R), int(red.G) - int(wantRed.G), int(red.B) - int(wantRed.B)} {
		if delta > 2 || delta < -2 {
			t.Errorf("red pixel = %v, want within 2 of Pillow's %v", red, wantRed)
			break
		}
	}
	source, err := DecodeFile(filepath.Join("testdata", "poster.png"))
	if err != nil {
		t.Fatalf("decode poster.png: %v", err)
	}
	mae := MAE(rgb, ToRGB(source))
	if mae > FreshMAE {
		t.Errorf("MAE(decoded webp, poster.png) = %.3f, want <= FRESH_MAE %.1f", mae, FreshMAE)
	}
}
