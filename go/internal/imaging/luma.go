// Package imaging holds the Go port of javsp_web's Pillow-based image work:
// black-frame classification, WebP encoding (cgo libwebp), preview collages,
// display-thumbnail MAE comparison, derivative cache keys and image-search
// features (MODEL v2).
package imaging

import (
	"image"
	"image/color"
	"math"
	"os"
)

// Black-frame thresholds copied verbatim from javsp_web/frame_quality.py.
const (
	BlackMean     = 12.0
	BlackFlatMean = 28.0
	FlatDeviation = 3.0
)

// Luma converts one RGB triple to Pillow's "L" value.
//
// Pillow's convert('L') uses the ITU-R 601-2 fixed point weights with a
// rounding bias: (R*19595 + G*38470 + B*7471 + 0x8000) >> 16. The bias matters:
// a plain truncating formula differs by 1 on ~half of all colours and flips
// borderline frames, so the exact integer form is replicated here.
func Luma(r, g, b uint8) uint8 {
	return uint8((int(r)*19595 + int(g)*38470 + int(b)*7471 + 0x8000) >> 16)
}

// GrayPixels returns the L values of an image in row-major order.
//
// Alpha is ignored (Pillow's convert('L') reads the raw RGB of RGBA images),
// which is why each pixel is read through NRGBA (unpremultiplied).
func GrayPixels(img image.Image) []uint8 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := make([]uint8, 0, w*h)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			out = append(out, Luma(c.R, c.G, c.B))
		}
	}
	return out
}

// GrayStats is the mean and population standard deviation of L values,
// matching PIL.ImageStat.Stat(gray) (ddof = 0).
type GrayStats struct {
	Mean   float64
	StdDev float64
	Count  int
}

// StatsOf computes PIL.ImageStat-equivalent statistics for the L values.
func StatsOf(values []uint8) GrayStats {
	if len(values) == 0 {
		return GrayStats{}
	}
	var sum float64
	for _, v := range values {
		sum += float64(v)
	}
	mean := sum / float64(len(values))
	var sq float64
	for _, v := range values {
		d := float64(v) - mean
		sq += d * d
	}
	return GrayStats{Mean: mean, StdDev: math.Sqrt(sq / float64(len(values))), Count: len(values)}
}

// IsBlackStats reports the frame-quality verdict for precomputed stats:
// mean <= 12 or (stddev <= 3 and mean <= 28).
func IsBlackStats(s GrayStats) bool {
	return s.Mean <= BlackMean || (s.StdDev <= FlatDeviation && s.Mean <= BlackFlatMean)
}

// BlackFrame mirrors frame_quality.black_frame: black, near-black or flat dark
// frames count as black, and an unreadable frame also counts as black.
func BlackFrame(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return true
	}
	return IsBlackStats(StatsOf(GrayPixels(img)))
}

// BlackFrameStats is the classification plus the metrics used to classify.
func BlackFrameStats(path string) (bool, GrayStats, error) {
	f, err := os.Open(path)
	if err != nil {
		return true, GrayStats{}, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return true, GrayStats{}, err
	}
	stats := StatsOf(GrayPixels(img))
	return IsBlackStats(stats), stats, nil
}
