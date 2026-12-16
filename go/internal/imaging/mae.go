package imaging

import (
	"image"
	"math"
)

// Audit comparison thresholds (fnos_bridge/audit.py).
const (
	FreshMAE    = 8.0
	StaleMAE    = 22.0
	CompareSide = 96
)

// SmallSize mirrors audit._small_size: fit the reference size inside a
// CompareSide square while preserving the aspect ratio (Python round()).
func SmallSize(w, h int) (int, int) {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	scale := math.Min(1.0, float64(CompareSide)/float64(maxInt(w, h)))
	return maxInt(1, PyIntRound(float64(w)*scale)), maxInt(1, PyIntRound(float64(h)*scale))
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// CropBox is one named crop rectangle in source pixel coordinates.
type CropBox struct {
	Name   string
	X0, Y0 int
	X1, Y1 int
}

// CropBoxes mirrors audit._crop_boxes: "fit" first, then the three aligned
// crops (center/left/right or center/top/bottom) when the aspect ratios differ.
// Duplicate rectangles are dropped, keeping the first name seen.
func CropBoxes(sourceW, sourceH int, targetRatio float64) []CropBox {
	if sourceW <= 0 || sourceH <= 0 || targetRatio <= 0 {
		return nil
	}
	boxes := []CropBox{{Name: "fit", X0: 0, Y0: 0, X1: sourceW, Y1: sourceH}}
	ratio := float64(sourceW) / float64(sourceH)
	if ratio > targetRatio {
		newWidth := maxInt(1, minInt(sourceW, PyIntRound(float64(sourceH)*targetRatio)))
		offsets := []struct {
			name string
			left int
		}{{"center", (sourceW - newWidth) / 2}, {"left", 0}, {"right", sourceW - newWidth}}
		for _, o := range offsets {
			boxes = append(boxes, CropBox{Name: o.name, X0: o.left, Y0: 0, X1: o.left + newWidth, Y1: sourceH})
		}
	} else if ratio < targetRatio {
		newHeight := maxInt(1, minInt(sourceH, PyIntRound(float64(sourceW)/targetRatio)))
		offsets := []struct {
			name string
			top  int
		}{{"center", (sourceH - newHeight) / 2}, {"top", 0}, {"bottom", sourceH - newHeight}}
		for _, o := range offsets {
			boxes = append(boxes, CropBox{Name: o.name, X0: 0, Y0: o.top, X1: sourceW, Y1: o.top + newHeight})
		}
	}
	seen := make(map[[4]int]bool, len(boxes))
	unique := make([]CropBox, 0, len(boxes))
	for _, box := range boxes {
		key := [4]int{box.X0, box.Y0, box.X1, box.Y1}
		if seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, box)
	}
	return unique
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// MAE mirrors audit._mae: ImageChops.difference + ImageStat mean, averaged over
// the three RGB channels over the full overlapping area of two even-sized
// NRGBA images.
func MAE(left, right image.Image) float64 {
	lb, rb := left.Bounds(), right.Bounds()
	w := minInt(lb.Dx(), rb.Dx())
	h := minInt(lb.Dy(), rb.Dy())
	if w <= 0 || h <= 0 {
		return 0
	}
	var sum float64
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := colorToNRGBA(left.At(lb.Min.X+x, lb.Min.Y+y))
			b := colorToNRGBA(right.At(rb.Min.X+x, rb.Min.Y+y))
			sum += math.Abs(float64(int(a.R) - int(b.R)))
			sum += math.Abs(float64(int(a.G) - int(b.G)))
			sum += math.Abs(float64(int(a.B) - int(b.B)))
		}
	}
	return sum / (float64(w) * float64(h) * 3.0)
}

// BestMAE mirrors audit._best_mae: resize the reference into the CompareSide
// box, then compare every source crop (same shared resampling on both sides)
// and return the lowest MAE and the winning crop name.
func BestMAE(source, reference image.Image) (float64, string) {
	sw, sh := source.Bounds().Dx(), source.Bounds().Dy()
	rw, rh := reference.Bounds().Dx(), reference.Bounds().Dy()
	sizeW, sizeH := SmallSize(rw, rh)
	target := Resize(reference, sizeW, sizeH)
	ratio := float64(rw) / math.Max(1, float64(rh))
	best := math.Inf(1)
	bestName := ""
	for _, box := range CropBoxes(sw, sh, ratio) {
		crop := CropImage(source, box)
		candidate := Resize(crop, sizeW, sizeH)
		score := MAE(target, candidate)
		if score < best {
			best = score
			bestName = box.Name
		}
	}
	return best, bestName
}

// CropImage extracts box from src (clamped to bounds) as NRGBA.
func CropImage(src image.Image, box CropBox) *image.NRGBA {
	b := src.Bounds()
	x0 := clamp(box.X0, 0, b.Dx())
	y0 := clamp(box.Y0, 0, b.Dy())
	x1 := clamp(box.X1, x0, b.Dx())
	y1 := clamp(box.Y1, y0, b.Dy())
	w, h := x1-x0, y1-y0
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			out.SetNRGBA(x, y, colorToNRGBA(src.At(b.Min.X+x0+x, b.Min.Y+y0+y)))
		}
	}
	return out
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
