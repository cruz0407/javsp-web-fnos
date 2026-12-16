//go:build !cgo || (!linux && !darwin && !freebsd)

package imaging

import "image"

// WebPAvailable reports whether this build can encode WebP via libwebp.
func WebPAvailable() bool { return false }

func encodeWebPImpl(_ image.Image, _ EncodeWebPOptions) ([]byte, error) {
	return nil, ErrWebPUnavailable
}
