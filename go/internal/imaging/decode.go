package imaging

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"io"

	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"

	"javsp-go/internal/readtrace"
)

// ErrUnsupportedFormat mirrors Pillow's "UnsupportedImage" boundary.
var ErrUnsupportedFormat = errors.New("unsupported image format")

// DecodeFile decodes one image file (any registered format).
func DecodeFile(path string) (image.Image, error) {
	data, err := readtrace.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return DecodeBytes(data)
}

// DecodeBytes decodes an image from memory. Lossy WebP is normalised to the
// RGB libwebp/Pillow return (see NormalizeWebPDecode); every other format is
// passed through untouched.
func DecodeBytes(data []byte) (image.Image, error) {
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if format == "webp" {
		return NormalizeWebPDecode(img), nil
	}
	return img, nil
}

// DecodeConfigBytes returns format and dimensions without decoding pixels.
func DecodeConfigBytes(data []byte) (image.Config, string, error) {
	return image.DecodeConfig(bytes.NewReader(data))
}

// DecodeConfigReader returns format and dimensions from a stream without
// decoding pixels: image.DecodeConfig stops at the image header (the JPEG SOF
// marker), so a gallery scan can read one file's aspect without loading the
// whole still into memory.
func DecodeConfigReader(r io.Reader) (image.Config, string, error) {
	return image.DecodeConfig(r)
}

// jpegOrientation extracts the EXIF orientation tag (1..8) from a JPEG byte
// stream. 0 means "not present" and is treated as orientation 1.
func jpegOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 0
	}
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xFF {
			break
		}
		marker := data[i+1]
		if marker == 0xD9 || marker == 0xDA { // EOI / SOS
			break
		}
		if i+4 > len(data) {
			break
		}
		size := int(binary.BigEndian.Uint16(data[i+2 : i+4]))
		if size < 2 || i+2+size > len(data) {
			break
		}
		segment := data[i+4 : i+2+size]
		if marker == 0xE1 && len(segment) > 14 && string(segment[:6]) == "Exif\x00\x00" {
			return parseExifOrientation(segment[6:])
		}
		i += 2 + size
	}
	return 0
}

func parseExifOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 0
	}
	var bo binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 0
	}
	offset := int(bo.Uint32(tiff[4:8]))
	if offset < 8 || offset+2 > len(tiff) {
		return 0
	}
	count := int(bo.Uint16(tiff[offset : offset+2]))
	pos := offset + 2
	for n := 0; n < count; n++ {
		if pos+12 > len(tiff) {
			return 0
		}
		tag := bo.Uint16(tiff[pos : pos+2])
		typ := bo.Uint16(tiff[pos+2 : pos+4])
		if tag == 0x0112 && typ == 3 {
			return int(bo.Uint16(tiff[pos+8 : pos+10]))
		}
		pos += 12
	}
	return 0
}

// AutoOrient applies ImageOps.exif_transpose semantics to a decoded image.
// Only JPEG carries EXIF here; other formats are returned unchanged.
func AutoOrient(img image.Image, raw []byte) image.Image {
	orientation := jpegOrientation(raw)
	if orientation <= 1 || orientation > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var dst *image.NRGBA
	if orientation >= 5 {
		dst = image.NewNRGBA(image.Rect(0, 0, h, w))
	} else {
		dst = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var nx, ny int
			switch orientation {
			case 2:
				nx, ny = w-1-x, y
			case 3:
				nx, ny = w-1-x, h-1-y
			case 4:
				nx, ny = x, h-1-y
			case 5:
				nx, ny = y, x
			case 6:
				nx, ny = h-1-y, x
			case 7:
				nx, ny = h-1-y, w-1-x
			case 8:
				nx, ny = y, w-1-x
			default:
				nx, ny = x, y
			}
			dst.Set(nx, ny, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}

// DecodeAutoOrient reads and decodes an image, applying EXIF orientation.
func DecodeAutoOrient(path string) (image.Image, error) {
	data, err := readtrace.ReadFile(path)
	if err != nil {
		return nil, err
	}
	img, err := DecodeBytes(data)
	if err != nil {
		return nil, err
	}
	return AutoOrient(img, data), nil
}

// FlattenAlpha composites transparent pixels onto a white background, the same
// way image_search_features.open_image does before RGB extraction.
func FlattenAlpha(img image.Image) *image.NRGBA {
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			c := colorToNRGBA(img.At(b.Min.X+x, b.Min.Y+y))
			if c.A == 255 {
				out.SetNRGBA(x, y, c)
				continue
			}
			a := float64(c.A) / 255.0
			out.SetNRGBA(x, y, color.NRGBA{
				R: uint8(float64(c.R)*a + 255*(1-a) + 0.5),
				G: uint8(float64(c.G)*a + 255*(1-a) + 0.5),
				B: uint8(float64(c.B)*a + 255*(1-a) + 0.5),
				A: 255,
			})
		}
	}
	return out
}

// ReadAllLimited reads at most limit bytes from r.
func ReadAllLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("image exceeds size limit")
	}
	return data, nil
}
