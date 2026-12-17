package imaging

import (
	"image"
	"image/color"
)

// Lossy WebP decode parity.
//
// golang.org/x/image/webp returns the raw VP8 sample planes as an
// image.YCbCr (or image.NYCbCrA with alpha). VP8 stores BT.601 studio-range
// samples: Y in [16, 235] and Cb/Cr in [16, 240]. Go's image.YCbCr and
// color.YCbCrToRGB treat Y as full range (0..255), so every decoded module
// comes out darker and shifted: pure white 240 is stored as Y=222 and decodes
// back as RGB (222, 222, 222), and (200, 40, 40) becomes (190, 50, 51). Pillow
// decodes the same bytes through libwebp's inverse matrix (src/dsp/yuv.h
// VP8YUVToR/G/B) and returns the original colours.
//
// The audit compares a decoded target WebP against the source poster with
// FRESH_MAE=8 (fnos_bridge/audit.py), so the full-range misread pushed every
// recompressed poster into "unverified" (see
// TestAuditFreshCompressionAndCropZeroWrites on the Linux/cgo build), and image
// search features extracted from uploaded WebP files used shifted colours.
//
// The integer constants below are libwebp's own fixed-point pipeline so the
// RGB bytes match libwebp/Pillow exactly (YUV_FIX2 = 6, coefficients in 14-bit
// fixed point with the studio-range offsets folded into the biases).
const (
	webpYUVFix  = 6
	webpYUVMask = (256 << webpYUVFix) - 1
)

func webpMultHi(v, coeff int) int { return (v * coeff) >> 8 }

func webpClip8(v int) uint8 {
	if v&^webpYUVMask != 0 {
		if v < 0 {
			return 0
		}
		return 255
	}
	return uint8(v >> webpYUVFix)
}

// WebPYUVToRGB mirrors libwebp's VP8YuvToRgb for one studio-range sample.
func WebPYUVToRGB(y, cb, cr uint8) (uint8, uint8, uint8) {
	yi, u, v := int(y), int(cb), int(cr)
	luma := webpMultHi(yi, 19077)
	r := webpClip8(luma + webpMultHi(v, 26149) - 14234)
	g := webpClip8(luma - webpMultHi(u, 6419) - webpMultHi(v, 13320) + 8708)
	b := webpClip8(luma + webpMultHi(u, 33050) - 17685)
	return r, g, b
}

// NormalizeWebPDecode converts x/image/webp's studio-range YCbCr planes into
// the RGB Pillow/libwebp returns for the same file. Lossless WebP (VP8L)
// already decodes to NRGBA and is returned unchanged.
func NormalizeWebPDecode(img image.Image) image.Image {
	switch src := img.(type) {
	case *image.YCbCr:
		return webpYCbCrToNRGBA(src, nil)
	case *image.NYCbCrA:
		return webpYCbCrToNRGBA(&src.YCbCr, src)
	}
	return img
}

func webpYCbCrToNRGBA(src *image.YCbCr, alpha *image.NYCbCrA) *image.NRGBA {
	b := src.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl := WebPYUVToRGB(src.Y[src.YOffset(x, y)], src.Cb[src.COffset(x, y)], src.Cr[src.COffset(x, y)])
			a := uint8(255)
			if alpha != nil {
				if offset := alpha.AOffset(x, y); offset >= 0 && offset < len(alpha.A) {
					a = alpha.A[offset]
				}
			}
			out.SetNRGBA(x-b.Min.X, y-b.Min.Y, color.NRGBA{R: r, G: g, B: bl, A: a})
		}
	}
	return out
}
