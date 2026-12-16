package imaging

import (
	"image"
	"image/color"
	"math"
	"testing"
)

func TestSmallSizeMatchesPythonRound(t *testing.T) {
	cases := []struct {
		w, h         int
		wantW, wantH int
	}{
		{400, 600, 64, 96},  // scale 96/600 = .16
		{1000, 500, 96, 48}, // scale 96/1000
		{50, 40, 50, 40},    // already inside the box
		{96, 96, 96, 96},
		{400, 400, 96, 96},
	}
	for _, c := range cases {
		w, h := SmallSize(c.w, c.h)
		if w != c.wantW || h != c.wantH {
			t.Errorf("SmallSize(%d,%d) = (%d,%d), want (%d,%d)", c.w, c.h, w, h, c.wantW, c.wantH)
		}
	}
	// Python's round() is banker's rounding: 12.5 -> 12, 13.5 -> 14.
	if got := PyIntRound(12.5); got != 12 {
		t.Errorf("PyIntRound(12.5) = %d, want 12", got)
	}
	if got := PyIntRound(13.5); got != 14 {
		t.Errorf("PyIntRound(13.5) = %d, want 14", got)
	}
}

func TestCropBoxesMultiBox(t *testing.T) {
	// Square target ratio against a 400x600 portrait source: fit + center/top/bottom.
	boxes := CropBoxes(400, 600, 1.0)
	if len(boxes) != 4 {
		t.Fatalf("boxes = %d, want 4", len(boxes))
	}
	if boxes[0].Name != "fit" || boxes[0].Y0 != 0 || boxes[0].Y1 != 600 {
		t.Errorf("fit box = %+v", boxes[0])
	}
	if boxes[1].Name != "center" || boxes[1].Y0 != 100 || boxes[1].Y1 != 500 {
		t.Errorf("center box = %+v", boxes[1])
	}
	if boxes[2].Name != "top" || boxes[2].Y0 != 0 || boxes[2].Y1 != 400 {
		t.Errorf("top box = %+v", boxes[2])
	}
	if boxes[3].Name != "bottom" || boxes[3].Y0 != 200 || boxes[3].Y1 != 600 {
		t.Errorf("bottom box = %+v", boxes[3])
	}
	// Wide target against a portrait source: left/center/right.
	boxes = CropBoxes(400, 600, 2.0)
	// newWidth = round(600 * 2) = 1200 > 400 -> clamped to 400 -> ratio equal? no:
	// condition enters since .667 < 2.0; newHeight=round(400/2)=200.
	if len(boxes) != 4 {
		t.Fatalf("wide-target boxes = %d, want 4", len(boxes))
	}
	if boxes[1].Name != "center" || boxes[1].Y0 != 200 || boxes[1].Y1 != 400 {
		t.Errorf("wide target center box = %+v", boxes[1])
	}
	// Landscape source vs square target: left/center/right in X.
	boxes = CropBoxes(600, 400, 1.0)
	if len(boxes) != 4 {
		t.Fatalf("landscape boxes = %d, want 4", len(boxes))
	}
	if boxes[1].Name != "center" || boxes[1].X0 != 100 || boxes[1].X1 != 500 {
		t.Errorf("landscape center box = %+v", boxes[1])
	}
	if boxes[2].Name != "left" || boxes[2].X0 != 0 {
		t.Errorf("landscape left box = %+v", boxes[2])
	}
	if boxes[3].Name != "right" || boxes[3].X0 != 200 {
		t.Errorf("landscape right box = %+v", boxes[3])
	}
	// Equal ratio: only the full-frame box.
	if boxes := CropBoxes(400, 600, 400.0/600.0); len(boxes) != 1 {
		t.Errorf("equal-ratio boxes = %d, want 1", len(boxes))
	}
	// Degenerate inputs.
	if boxes := CropBoxes(0, 10, 1.0); boxes != nil {
		t.Error("zero width must yield no boxes")
	}
}

func TestMAEAndBestMAEMultiBox(t *testing.T) {
	red := Fill(4, 4, color.NRGBA{R: 255, A: 255})
	green := Fill(4, 4, color.NRGBA{G: 255, A: 255})
	if got := MAE(red, red); got != 0 {
		t.Errorf("identical MAE = %v, want 0", got)
	}
	if got := MAE(red, green); math.Abs(got-170) > 1e-9 {
		t.Errorf("red vs green MAE = %v, want 170", got)
	}

	// Source 400x600 with three solid horizontal bands (top red, center green,
	// bottom blue). Each candidate crop (top/center/bottom for a square target)
	// is replicated exactly; BestMAE must select the matching crop name.
	source := image.NewNRGBA(image.Rect(0, 0, 400, 600))
	band := func(y int) color.NRGBA {
		switch {
		case y < 200:
			return color.NRGBA{R: 255, A: 255}
		case y < 400:
			return color.NRGBA{G: 255, A: 255}
		default:
			return color.NRGBA{B: 255, A: 255}
		}
	}
	for y := 0; y < 600; y++ {
		for x := 0; x < 400; x++ {
			source.SetNRGBA(x, y, band(y))
		}
	}
	cropRef := func(top int) *image.NRGBA {
		ref := image.NewNRGBA(image.Rect(0, 0, 400, 400))
		for y := 0; y < 400; y++ {
			c := band(top + y)
			for x := 0; x < 400; x++ {
				ref.SetNRGBA(x, y, c)
			}
		}
		return ref
	}
	for _, c := range []struct {
		top  int
		name string
	}{{0, "top"}, {100, "center"}, {200, "bottom"}} {
		score, name := BestMAE(source, cropRef(c.top))
		if name != c.name {
			t.Errorf("reference at top=%d -> crop %q, want %q", c.top, name, c.name)
		}
		if score > 0.5 {
			t.Errorf("reference at top=%d MAE = %v, want ~0", c.top, score)
		}
	}
	// Same reference as source -> fit with ~0 error.
	if score, name := BestMAE(source, source); name != "fit" || score > 0.001 {
		t.Errorf("self comparison = (%v,%q), want (~0,fit)", score, name)
	}
}
