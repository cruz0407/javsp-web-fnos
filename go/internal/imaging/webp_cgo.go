//go:build cgo && (linux || darwin || freebsd)

package imaging

/*
#cgo pkg-config: libwebp
#include <stdlib.h>
#include <string.h>
#include <webp/encode.h>

// go_encode_webp imports an RGB buffer as a WebPPicture and encodes it with
// the same WebPConfig settings Pillow uses in _webp.c: lossless=0,
// quality=<q>, method=<m>, default alpha/preset settings. The output buffer is
// allocated by libwebp and must be released with WebPFree.
static int go_encode_webp(const unsigned char *rgb, int width, int height, int stride,
                          float quality, int method,
                          unsigned char **out, size_t *out_size) {
    WebPConfig config;
    WebPPicture picture;
    WebPMemoryWriter writer;
    if (!WebPConfigInit(&config)) {
        return 900;
    }
    config.lossless = 0;
    config.quality = quality;
    config.method = method;
    // Mirror Pillow's encoder: it does not touch preset, exact, use_sharp_yuv
    // or thread_level; libwebp's own defaults (already in Init) apply.
    if (!WebPValidateConfig(&config)) {
        return 901;
    }
    if (!WebPPictureInit(&picture)) {
        return 902;
    }
    picture.width = width;
    picture.height = height;
    picture.use_argb = 1;
    if (!WebPPictureImportRGB(&picture, rgb, stride)) {
        WebPPictureFree(&picture);
        return 903;
    }
    WebPMemoryWriterInit(&writer);
    picture.writer = WebPMemoryWrite;
    picture.custom_ptr = &writer;
    int ok = WebPEncode(&config, &picture);
    WebPPictureFree(&picture);
    if (!ok) {
        WebPMemoryWriterClear(&writer);
        return 904;
    }
    *out = writer.mem;
    *out_size = writer.size;
    return 0;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"image"
	"unsafe"
)

// WebPAvailable reports whether this build can encode WebP via libwebp.
func WebPAvailable() bool { return true }

func encodeWebPImpl(img image.Image, opts EncodeWebPOptions) ([]byte, error) {
	b := img.Bounds()
	width, height := b.Dx(), b.Dy()
	if width <= 0 || height <= 0 {
		return nil, errors.New("webp: empty image")
	}
	// Pillow converts to RGB before saving; strip alpha the same way.
	rgb := RGBPixels(img)
	if len(rgb) != width*height*3 {
		return nil, errors.New("webp: unexpected pixel buffer size")
	}
	quality := opts.Quality
	if quality < 0 {
		quality = 0
	}
	if quality > 100 {
		quality = 100
	}
	method := opts.Method
	if method < 0 {
		method = 0
	}
	if method > 6 {
		method = 6
	}
	var out *C.uchar
	var outSize C.size_t
	code := C.go_encode_webp(
		(*C.uchar)(unsafe.Pointer(&rgb[0])),
		C.int(width), C.int(height), C.int(width*3),
		C.float(quality), C.int(method),
		&out, &outSize,
	)
	if code != 0 {
		return nil, fmt.Errorf("webp: libwebp encode failed (code %d)", int(code))
	}
	defer C.WebPFree(unsafe.Pointer(out))
	data := C.GoBytes(unsafe.Pointer(out), C.int(outSize))
	return data, nil
}
