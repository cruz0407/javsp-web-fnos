package imaging

import (
	"errors"
	"image"
)

// ErrWebPUnavailable is returned by the non-cgo build, or when libwebp is not
// linked. WebP bytes are a production-digest contract (fnOS artwork versions
// and the shared source digests), so no other encoder is ever substituted.
var ErrWebPUnavailable = errors.New("WebP encoding requires cgo + libwebp (build with CGO_ENABLED=1 and libwebp-dev)")

// EncodeWebPOptions carries libwebp encoder settings.
//
// Production artwork uses quality=90, method=4 (same libwebp library and same
// parameters as Pillow's save(..., "WEBP", quality=90, method=4)).
type EncodeWebPOptions struct {
	Quality int // 0..100 (lossy)
	Method  int // 0..6
}

// ArtworkWebPOptions is the single encoder configuration for fnOS artwork.
var ArtworkWebPOptions = EncodeWebPOptions{Quality: 90, Method: 4}

// FanartWebPOptions is used by the sync writer for the backdrop (quality 88,
// method 4) - see runner._sync_artwork.
var FanartWebPOptions = EncodeWebPOptions{Quality: 88, Method: 4}

// EncodeWebP encodes img as lossy WebP with the configured libwebp settings.
// Implemented in webp_cgo.go (cgo + libwebp) and webp_stub.go (everything
// else). The package-level function variable lets callers override the encoder
// in tests only if they explicitly opt in; production keeps libwebp.
var EncodeWebP = encodeWebP

func encodeWebP(img image.Image, opts EncodeWebPOptions) ([]byte, error) {
	return encodeWebPImpl(img, opts)
}
