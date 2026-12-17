package imaging

import (
	"image"
	"math"
)

// Fast derivative scaling (189·P5-artwork).
//
// artwork._write_derivative runs Pillow's Image.thumbnail, which decodes JPEG
// at DCT scale, box-reduces by an integer factor (reducing_gap=2.0) and only
// then resamples. The generic x/image/draw CatmullRom path evaluates float64
// kernel weights through color.Color interfaces for every tap, which measured
// 3-5x slower than Pillow on the detail-page tiers (360x540 / 480 / 1280).
//
// thumbnailScale keeps the same Catmull-Rom kernel (B=0, C=0.5, support 2,
// broadened support when shrinking, edge renormalization) but precomputes
// fixed-point weights and accumulates over plain byte slices. It is used only
// by Thumbnail (the derivative path); Resize keeps the generic kernel so
// feature hashes and collage geometry stay on their pinned semantics.

// catmullRomAt is the x/image/draw CatmullRom kernel on [0, 2).
func catmullRomAt(t float64) float64 {
	if t < 1 {
		return (1.5*t-2.5)*t*t + 1
	}
	return ((-0.5*t+2.5)*t-4)*t + 2
}

// scaleWeights is one destination row/column's source window and its
// fixed-point weights (sum exactly 1<<16).
type scaleWeights struct {
	start   int
	weights []int32
}

// makeScaleWeights mirrors x/image/draw newDistrib for the CatmullRom kernel:
// center=(d+0.5)*scale-0.5, support broadened by the shrink ratio, weights
// renormalized over the clamped window.
func makeScaleWeights(dst, src int) []scaleWeights {
	out := make([]scaleWeights, dst)
	if dst <= 0 || src <= 0 {
		return out
	}
	scale := float64(src) / float64(dst)
	halfWidth, argScale := 2.0, 1.0
	if scale > 1 {
		halfWidth *= scale
		argScale = 1 / scale
	}
	for x := 0; x < dst; x++ {
		center := (float64(x)+0.5)*scale - 0.5
		i := int(math.Floor(center - halfWidth))
		if i < 0 {
			i = 0
		}
		j := int(math.Ceil(center + halfWidth))
		if j > src {
			j = src
		}
		if j < i {
			j = i
		}
		weights := make([]float64, 0, j-i)
		total := 0.0
		for coord := i; coord < j; coord++ {
			t := math.Abs((center - float64(coord)) * argScale)
			if t >= 2 {
				weights = append(weights, 0)
				continue
			}
			w := catmullRomAt(t)
			weights = append(weights, w)
			total += w
		}
		fixed := make([]int32, len(weights))
		if total <= 0 {
			// Degenerate window: fall back to the nearest source pixel.
			nearest := int(math.Round(center))
			if nearest < 0 {
				nearest = 0
			}
			if nearest >= src {
				nearest = src - 1
			}
			out[x] = scaleWeights{start: nearest, weights: []int32{1 << 16}}
			continue
		}
		sum := int32(0)
		best := 0
		for k, w := range weights {
			fixed[k] = int32(w/total*65536 + 0.5)
			sum += fixed[k]
			if fixed[k] > fixed[best] {
				best = k
			}
		}
		fixed[best] += 65536 - sum
		// Trim zero-weight edges so the inner loops stay tight.
		lo, hi := 0, len(fixed)
		for lo < hi && fixed[lo] == 0 {
			lo++
		}
		for hi > lo && fixed[hi-1] == 0 {
			hi--
		}
		out[x] = scaleWeights{start: i + lo, weights: fixed[lo:hi]}
	}
	return out
}

// fastScaleNRGBA scales an opaque NRGBA image with precomputed Catmull-Rom
// weights. The horizontal pass keeps 16 extra fractional bits so only the
// final vertical pass rounds, matching the generic kernel's float64 pipeline
// within one LSB. Alpha is constant 255 (asOpaqueNRGBA guarantees it), so only
// three channels are accumulated.
func fastScaleNRGBA(src *image.NRGBA, dw, dh int) *image.NRGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	if sw <= 0 || sh <= 0 || dw <= 0 || dh <= 0 {
		return dst
	}
	if sw == dw && sh == dh {
		copy(dst.Pix, src.Pix)
		return dst
	}
	hor := makeScaleWeights(dw, sw)
	ver := makeScaleWeights(dh, sh)
	// Horizontal pass: dw x sh intermediate, 16 fractional bits per channel.
	tmp := make([]int32, dw*sh*3)
	for y := 0; y < sh; y++ {
		row := src.Pix[y*src.Stride : y*src.Stride+sw*4]
		trow := tmp[y*dw*3 : (y+1)*dw*3]
		for x, h := range hor {
			var r, g, bl int32
			base := h.start * 4
			for k, w := range h.weights {
				p := row[base+k*4:]
				r += w * int32(p[0])
				g += w * int32(p[1])
				bl += w * int32(p[2])
			}
			q := trow[x*3:]
			q[0], q[1], q[2] = r, g, bl
		}
	}
	// Vertical pass: round once, at the end. The k-loop is outermost so the
	// intermediate is streamed row-by-row (cache-friendly) into one accumulator
	// row instead of striding through the whole buffer per destination pixel.
	acc := make([]int64, dw*3)
	for y, v := range ver {
		for i := range acc {
			acc[i] = 0
		}
		for k, w := range v.weights {
			qrow := tmp[(v.start+k)*dw*3 : (v.start+k+1)*dw*3]
			w64 := int64(w)
			for i := 0; i < dw*3; i++ {
				acc[i] += w64 * int64(qrow[i])
			}
		}
		drow := dst.Pix[y*dst.Stride : y*dst.Stride+dw*4]
		for x := 0; x < dw; x++ {
			p := drow[x*4:]
			q := acc[x*3:]
			p[0] = clampByte((q[0] + (1 << 31)) >> 32)
			p[1] = clampByte((q[1] + (1 << 31)) >> 32)
			p[2] = clampByte((q[2] + (1 << 31)) >> 32)
			p[3] = 255
		}
	}
	return dst
}

func clampByte(v int64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// TryScaleExact resizes to exactly w x h on the fast fixed-point path
// (integer box pre-reduction + Catmull-Rom, the thumbnailScale machinery).
// It returns nil when the source needs the generic alpha-compositing kernel;
// callers that must drop alpha first (Pillow convert('RGB') semantics) fall
// back to Resize(ToRGB(src), w, h). Decision helpers (placeholder detection,
// still dedup) use this; feature hashes and collage geometry keep Resize's
// pinned generic semantics.
func TryScaleExact(src image.Image, w, h int) *image.NRGBA {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return thumbnailScale(src, w, h)
}

// ycbcrToNRGBA converts a JPEG-decoded image without per-pixel color.Color
// interface conversions (the BT.601 full-range formula of color.YCbCrToRGB).
// The subsample ratio is branched outside the pixel loops.
func ycbcrToNRGBA(src *image.YCbCr) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	chromaDiv := 2
	if src.SubsampleRatio == image.YCbCrSubsampleRatio444 || src.SubsampleRatio == image.YCbCrSubsampleRatio440 {
		chromaDiv = 1
	}
	for y := 0; y < h; y++ {
		yy := src.Y[y*src.YStride : y*src.YStride+w]
		cy := y / 2
		if chromaDiv == 1 {
			cy = y
		}
		cbRow := src.Cb[cy*src.CStride:]
		crRow := src.Cr[cy*src.CStride:]
		drow := dst.Pix[y*dst.Stride : y*dst.Stride+w*4]
		if chromaDiv == 2 {
			for x := 0; x < w; x++ {
				cb, cr := cbRow[x/2], crRow[x/2]
				yy1 := int32(yy[x]) * 0x10101
				cb1 := int32(cb) - 128
				cr1 := int32(cr) - 128
				p := drow[x*4:]
				p[0] = clampByte(int64((yy1 + 91881*cr1) >> 16))
				p[1] = clampByte(int64((yy1 - 22554*cb1 - 46802*cr1) >> 16))
				p[2] = clampByte(int64((yy1 + 116130*cb1) >> 16))
				p[3] = 255
			}
		} else {
			for x := 0; x < w; x++ {
				cb, cr := cbRow[x], crRow[x]
				yy1 := int32(yy[x]) * 0x10101
				cb1 := int32(cb) - 128
				cr1 := int32(cr) - 128
				p := drow[x*4:]
				p[0] = clampByte(int64((yy1 + 91881*cr1) >> 16))
				p[1] = clampByte(int64((yy1 - 22554*cb1 - 46802*cr1) >> 16))
				p[2] = clampByte(int64((yy1 + 116130*cb1) >> 16))
				p[3] = 255
			}
		}
	}
	return dst
}

// rgbaToNRGBA converts a premultiplied RGBA image to straight-alpha NRGBA.
func rgbaToNRGBA(src *image.RGBA) *image.NRGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		srow := src.Pix[y*src.Stride : y*src.Stride+w*4]
		drow := dst.Pix[y*dst.Stride : y*dst.Stride+w*4]
		for x := 0; x < w; x++ {
			p := srow[x*4:]
			q := drow[x*4:]
			a := p[3]
			if a == 0 {
				q[0], q[1], q[2], q[3] = 0, 0, 0, 0
				continue
			}
			if a == 255 {
				q[0], q[1], q[2], q[3] = p[0], p[1], p[2], 255
				continue
			}
			// Un-premultiply (round to nearest, like color.NRGBAModel).
			q[0] = uint8((uint32(p[0])*255 + uint32(a)/2) / uint32(a))
			q[1] = uint8((uint32(p[1])*255 + uint32(a)/2) / uint32(a))
			q[2] = uint8((uint32(p[2])*255 + uint32(a)/2) / uint32(a))
			q[3] = a
		}
	}
	return dst
}

// asOpaqueNRGBA returns src as an opaque NRGBA image when a cheap direct
// conversion exists and every pixel is opaque; otherwise nil (the caller
// falls back to the generic kernel, which composites alpha).
func asOpaqueNRGBA(src image.Image) *image.NRGBA {
	switch t := src.(type) {
	case *image.NRGBA:
		if nrgbaOpaque(t) {
			return t
		}
	case *image.YCbCr:
		return ycbcrToNRGBA(t)
	case *image.RGBA:
		if rgbaOpaque(t) {
			return rgbaToNRGBA(t)
		}
	}
	return nil
}

func nrgbaOpaque(src *image.NRGBA) bool {
	b := src.Bounds()
	for y := 0; y < b.Dy(); y++ {
		row := src.Pix[y*src.Stride : y*src.Stride+b.Dx()*4]
		for x := 3; x < len(row); x += 4 {
			if row[x] != 255 {
				return false
			}
		}
	}
	return true
}

func rgbaOpaque(src *image.RGBA) bool {
	b := src.Bounds()
	for y := 0; y < b.Dy(); y++ {
		row := src.Pix[y*src.Stride : y*src.Stride+b.Dx()*4]
		for x := 3; x < len(row); x += 4 {
			if row[x] != 255 {
				return false
			}
		}
	}
	return true
}

// boxReduceNRGBA averages factor x factor blocks (partial edge blocks average
// over fewer pixels), the integer pre-reduction of PIL.Image.reduce /
// Image.thumbnail(reducing_gap=2.0).
func boxReduceNRGBA(src *image.NRGBA, factor int) *image.NRGBA {
	if factor == 2 {
		return boxHalfNRGBA(src)
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dw := (sw + factor - 1) / factor
	dh := (sh + factor - 1) / factor
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for dy := 0; dy < dh; dy++ {
		y0 := dy * factor
		y1 := y0 + factor
		if y1 > sh {
			y1 = sh
		}
		drow := dst.Pix[dy*dst.Stride : dy*dst.Stride+dw*4]
		for dx := 0; dx < dw; dx++ {
			x0 := dx * factor
			x1 := x0 + factor
			if x1 > sw {
				x1 = sw
			}
			var r, g, bl, a int64
			for y := y0; y < y1; y++ {
				row := src.Pix[y*src.Stride : y*src.Stride+sw*4]
				for x := x0; x < x1; x++ {
					p := row[x*4:]
					r += int64(p[0])
					g += int64(p[1])
					bl += int64(p[2])
					a += int64(p[3])
				}
			}
			n := int64((x1 - x0) * (y1 - y0))
			q := drow[dx*4:]
			q[0] = uint8((r + n/2) / n)
			q[1] = uint8((g + n/2) / n)
			q[2] = uint8((bl + n/2) / n)
			q[3] = uint8((a + n/2) / n)
		}
	}
	return dst
}

// boxHalfNRGBA is the factor-2 specialization: 2x2 averages with shifts and
// no per-pixel division (edge rows/columns average the partial block).
func boxHalfNRGBA(src *image.NRGBA) *image.NRGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dw := (sw + 1) / 2
	dh := (sh + 1) / 2
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for dy := 0; dy < dh; dy++ {
		y0 := dy * 2
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		row0 := src.Pix[y0*src.Stride : y0*src.Stride+sw*4]
		row1 := src.Pix[y1*src.Stride : y1*src.Stride+sw*4]
		drow := dst.Pix[dy*dst.Stride : dy*dst.Stride+dw*4]
		full := sw - sw%2
		for dx := 0; dx*2 < full; dx++ {
			x := dx * 2
			p0 := row0[x*4:]
			p1 := row0[x*4+4:]
			p2 := row1[x*4:]
			p3 := row1[x*4+4:]
			q := drow[dx*4:]
			q[0] = uint8((int(p0[0]) + int(p1[0]) + int(p2[0]) + int(p3[0]) + 2) >> 2)
			q[1] = uint8((int(p0[1]) + int(p1[1]) + int(p2[1]) + int(p3[1]) + 2) >> 2)
			q[2] = uint8((int(p0[2]) + int(p1[2]) + int(p2[2]) + int(p3[2]) + 2) >> 2)
			q[3] = uint8((int(p0[3]) + int(p1[3]) + int(p2[3]) + int(p3[3]) + 2) >> 2)
		}
		if sw%2 == 1 {
			x := sw - 1
			p0 := row0[x*4:]
			p2 := row1[x*4:]
			q := drow[(dw-1)*4:]
			q[0] = uint8((int(p0[0]) + int(p2[0]) + 1) >> 1)
			q[1] = uint8((int(p0[1]) + int(p2[1]) + 1) >> 1)
			q[2] = uint8((int(p0[2]) + int(p2[2]) + 1) >> 1)
			q[3] = uint8((int(p0[3]) + int(p2[3]) + 1) >> 1)
		}
	}
	return dst
}

// thumbnailScale is the fast derivative resampler: optional integer box
// pre-reduction (Pillow reducing_gap=2.0 factor) then fixed-point Catmull-Rom.
// It returns nil when src needs the generic alpha-compositing kernel.
func thumbnailScale(src image.Image, w, h int) *image.NRGBA {
	nrgba := asOpaqueNRGBA(src)
	if nrgba == nil {
		return nil
	}
	b := nrgba.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw == w && sh == h {
		return nrgba
	}
	// Pillow resize(reducing_gap=2.0): factor = int(min(sw/w, sh/h) / 2).
	// JPEG sources additionally mimic Pillow's draft() half-scale decode: a
	// min ratio >= 2 always box-reduces by at least 2 before resampling.
	factor := int(math.Min(float64(sw)/float64(w), float64(sh)/float64(h)) / 2.0)
	if factor < 2 && sw >= 2*w && sh >= 2*h {
		factor = 2
	}
	if factor >= 2 {
		nrgba = boxReduceNRGBA(nrgba, factor)
		b = nrgba.Bounds()
		sw, sh = b.Dx(), b.Dy()
	}
	if sw == w && sh == h {
		return nrgba
	}
	return fastScaleNRGBA(nrgba, w, h)
}
