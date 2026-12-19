package imaging

import (
	"image"
	"image/color"
	"math"
)

// Pillow-compatible LANCZOS resampling (189·P13).
//
// artwork_validation._known_placeholder and _still_signature call Pillow's
// `Image.resize((16|32, 16|32), Image.Resampling.LANCZOS)`. Go's pinned
// CatmullRom kernel (imaging.Resize) and the fast thumbnail kernel
// (imaging.TryScaleExact) are visually close but not numerically identical to
// Pillow's LANCZOS: on the real 90x122 DMM "NOW PRINTING" artwork the sample
// MAE against the 16x16 reference is ~4.9 with CatmullRom versus 0.0 with
// Pillow's LANCZOS, so Go failed the <=2.5 gate and kept the placeholder as a
// still (the fanart list shifted by one against Python).
//
// This file reproduces Pillow's 8-bit resampler bit for bit:
//
//   - ImagingResamplePrecomputeCoeffs (filterscale = max(scale, 1),
//     support = 3 * filterscale, center = (xx + 0.5) * scale,
//     xmin = int(center - support + 0.5) clamped to [0, in], weights
//     normalized to 1);
//   - normalize_coeffs_8bpc: int32 coefficient = round(weight * 2^22);
//   - the 8bpc horizontal pass writes an 8-bit clamped intermediate, then the
//     vertical pass reads it (identical double rounding to Pillow);
//   - Image.convert('L') uses Pillow's ITU-R 601 integer luma
//     (19595 R + 38470 G + 7471 B + 0x8000) >> 16;
//   - Image.convert('RGB') keeps the colour channels and drops alpha.

const (
	pillowLanczosSupport = 3.0
	pillowPrecBits       = 32 - 8 - 2
	pillowPrec           = int64(1) << pillowPrecBits
	pillowPrecHalf       = int64(1) << (pillowPrecBits - 1)
)

type pillowTap struct {
	start int
	coef  []int64
	// coef32 is the same coefficient vector as int32 (Pillow stores
	// normalize_coeffs_8bpc as INT32); the hot horizontal pass loads 4-byte
	// coefficients instead of 8-byte ones. Values are identical.
	coef32 []int32
}

func pillowSinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	x *= math.Pi
	return math.Sin(x) / x
}

func pillowLanczos(x float64) float64 {
	if x < -pillowLanczosSupport || x >= pillowLanczosSupport {
		return 0
	}
	return pillowSinc(x) * pillowSinc(x/pillowLanczosSupport)
}

// pillowCoeffs mirrors Pillow's precompute_coeffs + normalize_coeffs_8bpc.
func pillowCoeffs(inSize, outSize int) []pillowTap {
	taps := make([]pillowTap, outSize)
	if inSize < 1 || outSize < 1 {
		return taps
	}
	scale := float64(inSize) / float64(outSize)
	filterscale := scale
	if filterscale < 1 {
		filterscale = 1
	}
	support := pillowLanczosSupport * filterscale
	ss := 1.0 / filterscale
	for xx := 0; xx < outSize; xx++ {
		center := (float64(xx) + 0.5) * scale
		xmin := int(center - support + 0.5)
		if xmin < 0 {
			xmin = 0
		}
		xmax := int(center + support + 0.5)
		if xmax > inSize {
			xmax = inSize
		}
		count := xmax - xmin
		if count < 0 {
			count = 0
		}
		weights := make([]float64, count)
		total := 0.0
		for x := 0; x < count; x++ {
			w := pillowLanczos((float64(x+xmin) - center + 0.5) * ss)
			weights[x] = w
			total += w
		}
		coef := make([]int64, count)
		coef32 := make([]int32, count)
		for x := 0; x < count; x++ {
			v := weights[x]
			if total != 0 {
				v /= total
			}
			value := int64(math.Round(v * float64(pillowPrec)))
			coef[x] = value
			coef32[x] = int32(value)
		}
		taps[xx] = pillowTap{start: xmin, coef: coef, coef32: coef32}
	}
	return taps
}

func pillowClamp8(v int64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// pillowResampleH is ImagingResampleHorizontal_8bpc: bands interleaved 8-bit
// channels, 8-bit clamped intermediate (Pillow stores it in an 8bpc image).
func pillowResampleH(src []uint8, sw, sh, dw, bands int) []uint8 {
	taps := pillowCoeffs(sw, dw)
	dst := make([]uint8, dw*sh*bands)
	switch bands {
	case 3:
		for y := 0; y < sh; y++ {
			row := src[y*sw*3 : (y+1)*sw*3]
			outRow := dst[y*dw*3 : (y+1)*dw*3]
			for xx := 0; xx < dw; xx++ {
				tap := taps[xx]
				coef := tap.coef32
				// Reslice to the exact tap window: the coefficient count is
				// the length, so the inner loop's loads stay in bounds.
				window := row[tap.start*3 : tap.start*3+len(coef)*3]
				acc0, acc1, acc2 := pillowPrecHalf, pillowPrecHalf, pillowPrecHalf
				// Unrolled by two taps per channel: halves the loop
				// bookkeeping of the 60x-downscale window (~360 taps per
				// output column on a 1080p still) and keeps the three
				// channel accumulators independent.
				i := 0
				for ; i+3 < len(coef); i += 4 {
					c0, c1, c2, c3 := int64(coef[i]), int64(coef[i+1]), int64(coef[i+2]), int64(coef[i+3])
					j := i * 3
					acc0 += c0*int64(window[j]) + c1*int64(window[j+3]) + c2*int64(window[j+6]) + c3*int64(window[j+9])
					acc1 += c0*int64(window[j+1]) + c1*int64(window[j+4]) + c2*int64(window[j+7]) + c3*int64(window[j+10])
					acc2 += c0*int64(window[j+2]) + c1*int64(window[j+5]) + c2*int64(window[j+8]) + c3*int64(window[j+11])
				}
				for ; i+1 < len(coef); i += 2 {
					c0, c1 := int64(coef[i]), int64(coef[i+1])
					j := i * 3
					acc0 += c0*int64(window[j]) + c1*int64(window[j+3])
					acc1 += c0*int64(window[j+1]) + c1*int64(window[j+4])
					acc2 += c0*int64(window[j+2]) + c1*int64(window[j+5])
				}
				for ; i < len(coef); i++ {
					c := int64(coef[i])
					j := i * 3
					acc0 += c * int64(window[j])
					acc1 += c * int64(window[j+1])
					acc2 += c * int64(window[j+2])
				}
				o := xx * 3
				outRow[o] = pillowClamp8(acc0 >> pillowPrecBits)
				outRow[o+1] = pillowClamp8(acc1 >> pillowPrecBits)
				outRow[o+2] = pillowClamp8(acc2 >> pillowPrecBits)
			}
		}
	case 1:
		for y := 0; y < sh; y++ {
			row := src[y*sw : (y+1)*sw]
			outRow := dst[y*dw : (y+1)*dw]
			for xx := 0; xx < dw; xx++ {
				tap := taps[xx]
				coef := tap.coef
				window := row[tap.start : tap.start+len(coef)]
				acc := int64(pillowPrecHalf)
				for i := 0; i < len(coef); i++ {
					acc += coef[i] * int64(window[i])
				}
				outRow[xx] = pillowClamp8(acc >> pillowPrecBits)
			}
		}
	default:
		for y := 0; y < sh; y++ {
			row := src[y*sw*bands : (y+1)*sw*bands]
			outRow := dst[y*dw*bands : (y+1)*dw*bands]
			for xx := 0; xx < dw; xx++ {
				tap := taps[xx]
				for b := 0; b < bands; b++ {
					acc := int64(pillowPrecHalf)
					for i, c := range tap.coef {
						acc += c * int64(row[(tap.start+i)*bands+b])
					}
					outRow[xx*bands+b] = pillowClamp8(acc >> pillowPrecBits)
				}
			}
		}
	}
	return dst
}

// pillowResampleV is ImagingResampleVertical_8bpc.
func pillowResampleV(src []uint8, sw, sh, dh, bands int) []uint8 {
	taps := pillowCoeffs(sh, dh)
	dst := make([]uint8, sw*dh*bands)
	switch bands {
	case 3:
		for yy := 0; yy < dh; yy++ {
			tap := taps[yy]
			outRow := dst[yy*sw*3 : (yy+1)*sw*3]
			for x := 0; x < sw; x++ {
				acc0, acc1, acc2 := pillowPrecHalf, pillowPrecHalf, pillowPrecHalf
				base := tap.start*sw*3 + x*3
				for i, c := range tap.coef {
					idx := base + i*sw*3
					acc0 += c * int64(src[idx])
					acc1 += c * int64(src[idx+1])
					acc2 += c * int64(src[idx+2])
				}
				o := x * 3
				outRow[o] = pillowClamp8(acc0 >> pillowPrecBits)
				outRow[o+1] = pillowClamp8(acc1 >> pillowPrecBits)
				outRow[o+2] = pillowClamp8(acc2 >> pillowPrecBits)
			}
		}
	case 1:
		for yy := 0; yy < dh; yy++ {
			tap := taps[yy]
			outRow := dst[yy*sw : (yy+1)*sw]
			for x := 0; x < sw; x++ {
				acc := int64(pillowPrecHalf)
				base := tap.start*sw + x
				for i, c := range tap.coef {
					acc += c * int64(src[base+i*sw])
				}
				outRow[x] = pillowClamp8(acc >> pillowPrecBits)
			}
		}
	default:
		for yy := 0; yy < dh; yy++ {
			tap := taps[yy]
			outRow := dst[yy*sw*bands : (yy+1)*sw*bands]
			for x := 0; x < sw; x++ {
				for b := 0; b < bands; b++ {
					acc := int64(pillowPrecHalf)
					for i, c := range tap.coef {
						acc += c * int64(src[((tap.start+i)*sw+x)*bands+b])
					}
					outRow[x*bands+b] = pillowClamp8(acc >> pillowPrecBits)
				}
			}
		}
	}
	return dst
}

// pillowRGBBytes returns src as interleaved RGB (Pillow convert('RGB'): drop
// alpha, keep the colour channels) plus its dimensions. The buffer is sized up
// front and filled by index: an append-per-pixel loop allocated and grew the
// whole frame on every still of a gallery scan.
func pillowRGBBytes(src image.Image) ([]uint8, int, int) {
	if src == nil {
		return nil, 0, 0
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return []uint8{}, w, h
	}
	out := make([]uint8, w*h*3)
	switch img := src.(type) {
	case *image.NRGBA:
		for y := 0; y < h; y++ {
			off := img.PixOffset(b.Min.X, b.Min.Y+y)
			row := img.Pix[off : off+w*4]
			dst := out[y*w*3 : (y+1)*w*3]
			for x := 0; x < w; x++ {
				p := row[x*4 : x*4+4 : x*4+4]
				di := x * 3
				dst[di] = p[0]
				dst[di+1] = p[1]
				dst[di+2] = p[2]
			}
		}
		return out, w, h
	case *image.RGBA:
		for y := 0; y < h; y++ {
			off := img.PixOffset(b.Min.X, b.Min.Y+y)
			row := img.Pix[off : off+w*4]
			dst := out[y*w*3 : (y+1)*w*3]
			for x := 0; x < w; x++ {
				p := row[x*4 : x*4+4 : x*4+4]
				di := x * 3
				a := uint32(p[3])
				if a == 255 {
					dst[di] = p[0]
					dst[di+1] = p[1]
					dst[di+2] = p[2]
				} else if a == 0 {
					dst[di] = 0
					dst[di+1] = 0
					dst[di+2] = 0
				} else {
					dst[di] = uint8(((uint32(p[0]) * 0xffff) / a) >> 8)
					dst[di+1] = uint8(((uint32(p[1]) * 0xffff) / a) >> 8)
					dst[di+2] = uint8(((uint32(p[2]) * 0xffff) / a) >> 8)
				}
			}
		}
		return out, w, h
	case *image.YCbCr:
		for y := 0; y < h; y++ {
			sy := b.Min.Y + y
			dst := out[y*w*3 : (y+1)*w*3]
			yBase := img.YOffset(b.Min.X, sy)
			cBase := img.COffset(b.Min.X, sy)
			// Fast path when the chroma sample of x+0/x+1 stays on the
			// same offsets YCbCr.COffset yields (horizontal step of the
			// subsample ratio); verified by parity tests against the
			// per-pixel COffset form.
			hSub := img.SubsampleRatio == image.YCbCrSubsampleRatio420 ||
				img.SubsampleRatio == image.YCbCrSubsampleRatio422
			if hSub && b.Min.X%2 == 0 && w >= 2 {
				// Two pixels share one chroma sample, so the YCbCr->RGB
				// coefficients are computed once per pair and the three
				// row slices keep every load in bounds without a
				// per-pixel COffset/YOffset call (210: this conversion
				// was 39ms of an 84ms 1080p signature). The integer math
				// is color.YCbCrToRGB's, bit for bit.
				yRow := img.Y[yBase : yBase+w]
				chroma := (w + 1) / 2
				cbRow := img.Cb[cBase : cBase+chroma]
				crRow := img.Cr[cBase : cBase+chroma]
				pairs := w / 2
				for pair := 0; pair < pairs; pair++ {
					cb1 := int32(cbRow[pair]) - 128
					cr1 := int32(crRow[pair]) - 128
					rAdd := 91881 * cr1
					gAdd := -22554*cb1 - 46802*cr1
					bAdd := 116130 * cb1
					x := pair * 2
					for k := 0; k < 2; k++ {
						yy1 := int32(yRow[x+k]) * 0x10101
						r := yy1 + rAdd
						if uint32(r)&0xff000000 == 0 {
							r >>= 16
						} else {
							r = ^(r >> 31)
						}
						g := yy1 + gAdd
						if uint32(g)&0xff000000 == 0 {
							g >>= 16
						} else {
							g = ^(g >> 31)
						}
						bl := yy1 + bAdd
						if uint32(bl)&0xff000000 == 0 {
							bl >>= 16
						} else {
							bl = ^(bl >> 31)
						}
						di := (x + k) * 3
						dst[di] = uint8(r)
						dst[di+1] = uint8(g)
						dst[di+2] = uint8(bl)
					}
				}
				if w%2 == 1 {
					// Odd width: the last pixel has no partner and keeps the
					// reference conversion.
					x := w - 1
					r, g, bl := color.YCbCrToRGB(yRow[x], cbRow[x/2], crRow[x/2])
					di := x * 3
					dst[di] = r
					dst[di+1] = g
					dst[di+2] = bl
				}
				continue
			}
			for x := 0; x < w; x++ {
				sx := b.Min.X + x
				r, g, bl := color.YCbCrToRGB(img.Y[img.YOffset(sx, sy)], img.Cb[img.COffset(sx, sy)], img.Cr[img.COffset(sx, sy)])
				di := x * 3
				dst[di] = r
				dst[di+1] = g
				dst[di+2] = bl
			}
		}
		return out, w, h
	case *image.Gray:
		for y := 0; y < h; y++ {
			off := img.PixOffset(b.Min.X, b.Min.Y+y)
			row := img.Pix[off : off+w]
			dst := out[y*w*3 : (y+1)*w*3]
			for x := 0; x < w; x++ {
				v := row[x]
				di := x * 3
				dst[di] = v
				dst[di+1] = v
				dst[di+2] = v
			}
		}
		return out, w, h
	}
	rgb := ToRGB(src)
	for y := 0; y < h; y++ {
		row := rgb.Pix[y*rgb.Stride : y*rgb.Stride+w*4]
		dst := out[y*w*3 : (y+1)*w*3]
		for x := 0; x < w; x++ {
			p := row[x*4 : x*4+4 : x*4+4]
			di := x * 3
			dst[di] = p[0]
			dst[di+1] = p[1]
			dst[di+2] = p[2]
		}
	}
	return out, w, h
}

// pillowLuma matches Pillow's RGB->L conversion for 8-bit images.
func pillowLuma(r, g, b uint8) uint8 {
	return uint8((19595*int(r) + 38470*int(g) + 7471*int(b) + 0x8000) >> 16)
}

// PillowLanczosGray16 reproduces
// `image.convert('L').resize((16, 16), Image.Resampling.LANCZOS).tobytes()`,
// the 256-byte sample artwork_validation._known_placeholder compares against
// the DMM reference.
func PillowLanczosGray16(src image.Image) []uint8 {
	rgb, w, h := pillowRGBBytes(src)
	out := make([]uint8, 256)
	if w < 1 || h < 1 {
		return out
	}
	gray := make([]uint8, w*h)
	for i := 0; i < w*h; i++ {
		gray[i] = pillowLuma(rgb[i*3], rgb[i*3+1], rgb[i*3+2])
	}
	hor := pillowResampleH(gray, w, h, 16, 1)
	return pillowResampleV(hor, 16, h, 16, 1)
}

// PillowLanczosRGB32 reproduces
// `image.convert('RGB').resize((32, 32), Image.Resampling.LANCZOS).tobytes()`,
// the 3072-byte interleaved RGB thumbnail _still_signature hashes for dedup.
func PillowLanczosRGB32(src image.Image) []uint8 {
	rgb, w, h := pillowRGBBytes(src)
	if w < 1 || h < 1 {
		return make([]uint8, 32*32*3)
	}
	hor := pillowResampleH(rgb, w, h, 32, 3)
	return pillowResampleV(hor, 32, h, 32, 3)
}
