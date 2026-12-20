package artwork

import (
	"context"
	"math"
	"os"

	"javsp-go/internal/imaging"
)

// dmmReference is vendor/JavSP/javsp/artwork_validation._DMM_REFERENCE: a
// 16x16 luminance reference of DMM's generic NOW PRINTING image. The hex in
// artwork_validation.py decodes to 17 leading 0xff bytes; the earlier Go
// transcription dropped one (189·P13), which shifted rows 1..15 by a byte and
// made the <=2.5 MAE gate reject every real NOW PRINTING artwork.
var dmmReference = []byte{
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
	0xff, 0xf1, 0xe4, 0xe6, 0xe5, 0xe4, 0xe4, 0xe4, 0xe5, 0xe6, 0xe5, 0xe5, 0xe5, 0xe5, 0xf8, 0xff,
	0xff, 0xe8, 0xda, 0xdc, 0xdc, 0xdf, 0xdf, 0xdf, 0xde, 0xdb, 0xdc, 0xdc, 0xdc, 0xda, 0xf2, 0xff,
	0xff, 0xe9, 0xdc, 0xdc, 0xe4, 0xf5, 0xf2, 0xf3, 0xf3, 0xe3, 0xdc, 0xdd, 0xdf, 0xdc, 0xf3, 0xff,
	0xff, 0xe9, 0xdd, 0xdd, 0xe6, 0xf4, 0xf2, 0xf2, 0xf3, 0xee, 0xea, 0xe0, 0xdf, 0xdd, 0xf3, 0xff,
	0xff, 0xeb, 0xdf, 0xe0, 0xe8, 0xf5, 0xf3, 0xf3, 0xf3, 0xf3, 0xf6, 0xe9, 0xdf, 0xdf, 0xf4, 0xff,
	0xff, 0xec, 0xe1, 0xe2, 0xea, 0xf5, 0xf4, 0xf4, 0xf4, 0xf4, 0xf4, 0xeb, 0xe1, 0xe1, 0xf5, 0xff,
	0xff, 0xee, 0xe5, 0xe5, 0xed, 0xf5, 0xf4, 0xf4, 0xf4, 0xf3, 0xf4, 0xee, 0xe5, 0xe4, 0xf6, 0xff,
	0xff, 0xef, 0xe7, 0xe8, 0xed, 0xf0, 0xf0, 0xef, 0xef, 0xef, 0xf0, 0xed, 0xe8, 0xe7, 0xf6, 0xff,
	0xff, 0xf2, 0xea, 0xeb, 0xec, 0xef, 0xef, 0xef, 0xef, 0xef, 0xef, 0xed, 0xeb, 0xea, 0xf8, 0xff,
	0xff, 0xf4, 0xed, 0xee, 0xee, 0xe6, 0xe6, 0xe4, 0xe5, 0xe5, 0xe5, 0xed, 0xee, 0xed, 0xf9, 0xff,
	0xff, 0xf5, 0xf3, 0xf4, 0xf7, 0xd8, 0xcb, 0xd1, 0xd8, 0xc7, 0xd3, 0xf7, 0xf4, 0xf2, 0xfa, 0xff,
	0xff, 0xf8, 0xe2, 0xe2, 0xe2, 0xe8, 0xe4, 0xe5, 0xe3, 0xe8, 0xe4, 0xe8, 0xe2, 0xec, 0xfc, 0xff,
	0xff, 0xfa, 0xd8, 0xdb, 0xd0, 0xdd, 0xd3, 0xda, 0xdf, 0xdd, 0xd5, 0xd6, 0xd2, 0xe3, 0xfe, 0xfe,
	0xff, 0xfd, 0xfe, 0xfe, 0xfd, 0xfc, 0xfe, 0xfd, 0xfd, 0xfc, 0xfe, 0xfe, 0xfd, 0xfc, 0xfe, 0xff,
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
}

// isPlaceholder mirrors artwork_validation.is_placeholder: the stat-keyed
// 2048-entry LRU over validate_image's placeholder verdict. A missing or
// unreadable file answers false (Python's OSError boundary).
func isPlaceholder(path string) bool {
	key, ok := stillKey(path)
	return placeholderForKey(key, ok)
}

// placeholderForKey answers is_placeholder for a key the caller already
// resolved (the gallery scan stats each file once). ok=false is the OSError
// boundary: not a placeholder.
func placeholderForKey(key stillStatKey, ok bool) bool {
	if !ok {
		return false
	}
	return cachedPlaceholder(key)
}

// validImage mirrors artwork_validation.validate_image (without the
// placeholder error distinction; validArtwork catches both).
func validImage(path string, minSide int) bool {
	img, err := imaging.DecodeFile(path)
	if err != nil {
		return false
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w*h > 64_000_000 {
		return false
	}
	if minSide > 0 && (w < minSide || h < minSide) {
		return false
	}
	return !isPlaceholder(path)
}

func validArtwork(path string) bool { return validImage(path, 1) }

// stillDuplicates mirrors artwork_validation.StillDuplicates.
type stillDuplicates struct {
	digests map[[32]byte]bool
	samples []stillSample
}

type stillSample struct {
	ratio float64
	thumb []uint8 // 32x32 RGB
}

func newStillDuplicates() *stillDuplicates {
	return &stillDuplicates{digests: map[[32]byte]bool{}}
}

// Add returns true when the file is distinct within this gallery. The
// per-file signature (sha256 + oriented aspect + 32x32 thumbnail) comes from
// the stat-keyed 512-entry LRU (_still_signature); the gallery-local digest
// set and ordered sample comparison stay per-call, exactly like Python's
// StillDuplicates instance.
func (d *stillDuplicates) Add(path string) (bool, error) {
	key, ok := stillKey(path)
	return d.addKey(key, ok)
}

// addKey is Add for a key the caller already resolved (one stat per gallery
// file per request). ok=false mirrors the OSError path.
func (d *stillDuplicates) addKey(key stillStatKey, ok bool) (bool, error) {
	return d.addKeyContext(context.Background(), key, ok)
}

// addKeyContext is addKey with a cancellation checkpoint before the per-file
// signature lookup/decode. The gallery-local ordering state is untouched when
// the request is abandoned mid-scan (the partial result is discarded by the
// caller and never memoized).
func (d *stillDuplicates) addKeyContext(ctx context.Context, key stillStatKey, ok bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !ok {
		return false, os.ErrNotExist
	}
	sig, err := cachedSignatureContext(ctx, key)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return d.addSignature(sig), nil
}

// addSignature is StillDuplicates.add for a signature the caller already
// resolved (the lazy fanart index path decodes each candidate once and shares
// the result with the caches).
func (d *stillDuplicates) addSignature(sig stillSignature) bool {
	if d.digests[sig.digest] {
		return false
	}
	d.digests[sig.digest] = true
	if !sig.hasThumb {
		return true
	}
	for _, sample := range d.samples {
		if math.Abs(sample.ratio-sig.aspect) > 0.01*math.Max(sample.ratio, sig.aspect) {
			continue
		}
		if len(sample.thumb) != len(sig.thumb) {
			continue
		}
		var sumSq [3]float64
		maxDiff := 0
		count := len(sig.thumb) / 3
		for i := 0; i+2 < len(sig.thumb); i += 3 {
			for c := 0; c < 3; c++ {
				delta := int(sig.thumb[i+c]) - int(sample.thumb[i+c])
				if delta < 0 {
					delta = -delta
				}
				if delta > maxDiff {
					maxDiff = delta
				}
				sumSq[c] += float64(delta * delta)
			}
		}
		maxRMS := 0.0
		if count > 0 {
			for c := 0; c < 3; c++ {
				rms := math.Sqrt(sumSq[c] / float64(count))
				if rms > maxRMS {
					maxRMS = rms
				}
			}
		}
		if maxRMS <= 3 && maxDiff <= 24 {
			return false
		}
	}
	d.samples = append(d.samples, stillSample{ratio: sig.aspect, thumb: append([]uint8(nil), sig.thumb...)})
	return true
}
