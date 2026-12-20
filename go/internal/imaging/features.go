package imaging

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
)

// Image-search feature model.
//
// MODEL is bumped from pixel-hash-v1 (Pillow LANCZOS) to pixel-hash-v2
// (Go CatmullRom + explicit BT.601 YCbCr). Existing image-search.sqlite3
// feature BLOBs must be rebuilt when switching to v2; v1 rows are not
// comparable with v2 distances because the resampling differs.
const (
	ModelPixelsV2ID = "pixel-hash-v2"
	MaxUploadBytes  = 8 * 1024 * 1024
	MaxPixels       = 16_000_000
	FeatureSide     = 640
)

// ModelInfo mirrors image_search_features.MODEL.
type ModelInfo struct {
	ID              string
	WeightsRequired bool
	Semantic        bool
}

// ModelV2 is the v2 model descriptor written into the index.
var ModelV2 = ModelInfo{ID: ModelPixelsV2ID, WeightsRequired: false, Semantic: false}

// FeatureError kinds mirror InvalidImage / UnsupportedImage.
var (
	ErrInvalidImage     = errors.New("invalid image")
	ErrUnsupportedImage = errors.New("unsupported image")
)

// FeatureMIME lists accepted declared MIME types and the format name we expect.
var FeatureMIME = map[string]string{
	"image/jpeg": "JPEG",
	"image/png":  "PNG",
	"image/webp": "WEBP",
}

// Features mirrors the dataclass in image_search_features.py.
type Features struct {
	Digest   [32]byte
	Ratio    float64
	Gradient []byte // 16 bytes: horizontal dhash (8) + vertical dhash (8)
	Colors   []byte // 6x6 YCbCr triples = 108 bytes
}

// openFeatureRaw performs the validation + full decode shared by
// OpenFeatureImage and ExtractFeaturesWithRaw. The returned image is the raw
// decoded frame (before EXIF orientation), which is what the artwork
// placeholder verdict expects.
func openFeatureRaw(content []byte, mime string) (image.Image, string, error) {
	if len(content) > MaxUploadBytes {
		return nil, "", fmt.Errorf("%w: upload exceeds 8MB", ErrInvalidImage)
	}
	cfg, format, err := DecodeConfigBytes(content)
	if err != nil {
		return nil, "", fmt.Errorf("%w: 图片无法解码，请使用有效的 JPEG、PNG 或 WebP 图片", ErrInvalidImage)
	}
	if mime != "" {
		expected, ok := FeatureMIME[mime]
		if !ok || !strings.EqualFold(expected, format) {
			return nil, "", fmt.Errorf("%w: 图片内容与声明的格式不一致", ErrUnsupportedImage)
		}
	}
	if format != "jpeg" && format != "png" && format != "webp" {
		return nil, "", fmt.Errorf("%w: 图片内容与声明的格式不一致", ErrUnsupportedImage)
	}
	if cfg.Width < 8 || cfg.Height < 8 || cfg.Width*cfg.Height > MaxPixels {
		return nil, "", fmt.Errorf("%w: 请使用单帧图片，边长至少 8 像素且总像素不超过 1600 万", ErrInvalidImage)
	}
	img, err := DecodeBytes(content)
	if err != nil {
		return nil, "", fmt.Errorf("%w: 图片无法解码，请使用有效的 JPEG、PNG 或 WebP 图片", ErrInvalidImage)
	}
	if b := img.Bounds(); b.Dx()*b.Dy() > MaxPixels || b.Dx() < 8 || b.Dy() < 8 {
		return nil, "", fmt.Errorf("%w: 请使用单帧图片，边长至少 8 像素且总像素不超过 1600 万", ErrInvalidImage)
	}
	return img, format, nil
}

// featureImageFromRaw applies the orientation/single-frame/thumbnail/alpha
// steps of open_image to a raw decoded frame.
func featureImageFromRaw(img image.Image, content []byte, format string) (image.Image, error) {
	img = AutoOrient(img, content)
	// The single-frame check: GIF/WebP animations are rejected by Pillow's
	// n_frames check. Go's decoders give only the first frame; reject formats
	// whose container advertises multiple frames.
	if isAnimated(content, format) {
		return nil, fmt.Errorf("%w: 请使用单帧图片，边长至少 8 像素且总像素不超过 1600 万", ErrInvalidImage)
	}
	img = Thumbnail(img, FeatureSide, FeatureSide)
	return FlattenAlpha(img), nil
}

// OpenFeatureImage decodes and normalises content the way open_image does:
// single frame, min side >= 8, <= 16MP, thumbnail 640, alpha flattened on
// white, RGB output.
func OpenFeatureImage(content []byte, mime string) (image.Image, error) {
	raw, format, err := openFeatureRaw(content, mime)
	if err != nil {
		return nil, err
	}
	return featureImageFromRaw(raw, content, format)
}

// isAnimated is a conservative single-frame gate (Pillow checks n_frames != 1).
func isAnimated(content []byte, format string) bool {
	switch format {
	case "gif":
		if len(content) >= 6 && string(content[:3]) == "GIF" {
			// A GIF with more than one image descriptor (0x2C) is animated.
			count := 0
			for i := 0; i+1 < len(content); i++ {
				if content[i] == 0x2C {
					count++
					if count > 1 {
						return true
					}
				}
			}
		}
	case "webp":
		// "VP8X" extended chunk may signal animation (ANIM chunk).
		for i := 0; i+4 < len(content); i++ {
			if string(content[i:i+4]) == "ANIM" {
				return true
			}
		}
	case "png":
		for i := 0; i+4 < len(content); i++ {
			if string(content[i:i+4]) == "acTL" {
				return true
			}
		}
	}
	return false
}

// DifferenceHash mirrors image_search_features.difference_hash: 64 bits built
// from the 8x8 comparisons over a 9x9 row-major value grid, big-endian.
func DifferenceHash(values []uint8, vertical bool) []byte {
	var bits uint64
	step := 1
	if vertical {
		step = 9
	}
	for row := 0; row < 8; row++ {
		for column := 0; column < 8; column++ {
			offset := row*9 + column
			bits <<= 1
			if values[offset] > values[offset+step] {
				bits |= 1
			}
		}
	}
	out := make([]byte, 8)
	binary.BigEndian.PutUint64(out, bits)
	return out
}

// YCbCrBT601 converts RGB to full-range BT.601 YCbCr (the v2 colors feature).
// Pillow's integer tables differ by at most 1 on some colours; that difference
// is why the index is rebuilt under MODEL v2 instead of mixed with v1 rows.
func YCbCrBT601(r, g, b uint8) (uint8, uint8, uint8) {
	rf, gf, bf := float64(r), float64(g), float64(b)
	y := 0.299*rf + 0.587*gf + 0.114*bf
	cb := 128.0 - 0.168736*rf - 0.331264*gf + 0.5*bf
	cr := 128.0 + 0.5*rf - 0.418688*gf - 0.081312*bf
	return clip8(y + 0.5), clip8(cb + 0.5), clip8(cr + 0.5)
}

func clip8(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// ExtractFeatures mirrors Features.extract using the v2 resampling + colour
// conversion (gradient dhash 128bit + 6x6 YCbCr colours).
func ExtractFeatures(content []byte, mime string) (*Features, error) {
	features, _, err := ExtractFeaturesWithRaw(content, mime)
	return features, err
}

// ExtractFeaturesWithRaw is ExtractFeatures plus the raw decoded image it
// already decoded, so a caller (the artwork still-decision index seed) can
// derive its placeholder/signature without reading or decoding the file a
// second time. The feature values and error boundaries are identical to
// ExtractFeatures.
func ExtractFeaturesWithRaw(content []byte, mime string) (*Features, image.Image, error) {
	raw, format, err := openFeatureRaw(content, mime)
	if err != nil {
		return nil, nil, err
	}
	img, err := featureImageFromRaw(raw, content, format)
	if err != nil {
		return nil, raw, err
	}
	b := img.Bounds()
	ratio := math.Log(float64(b.Dx()) / float64(b.Dy()))
	gray9 := Resize(img, 9, 9)
	grayValues := GrayPixels(gray9)
	colors6 := Resize(img, 6, 6)
	colorPixels := RGBPixels(colors6)
	colors := make([]byte, 0, 6*6*3)
	for i := 0; i+2 < len(colorPixels); i += 3 {
		y, cb, cr := YCbCrBT601(colorPixels[i], colorPixels[i+1], colorPixels[i+2])
		colors = append(colors, y, cb, cr)
	}
	gradient := append(DifferenceHash(grayValues, false), DifferenceHash(grayValues, true)...)
	sum := sha256.Sum256(content)
	return &Features{Digest: sum, Ratio: ratio, Gradient: gradient, Colors: colors}, raw, nil
}

// Score mirrors Features.score: exact digest wins; otherwise ratio window,
// gradient Hamming distance <= 32, colour error <= 14, non-flat luminance and
// a rounded weighted score.
func Score(self Features, digest [32]byte, ratio float64, gradient, colors []byte) float64 {
	if self.Digest == digest {
		return 1.0
	}
	if math.Abs(self.Ratio-ratio) > 0.14 {
		return 0.0
	}
	if len(self.Gradient) != len(gradient) || len(self.Colors) != len(colors) {
		return 0.0
	}
	var diff int
	for i := range self.Gradient {
		diff += popcount8(self.Gradient[i] ^ gradient[i])
	}
	if diff > 32 {
		return 0.0
	}
	var colorError float64
	for i := range self.Colors {
		d := int(self.Colors[i]) - int(colors[i])
		if d < 0 {
			d = -d
		}
		colorError += float64(d)
	}
	colorError /= float64(len(self.Colors))
	minL, maxL := uint8(255), uint8(0)
	for i := 0; i < len(self.Colors); i += 3 {
		v := self.Colors[i]
		if v < minL {
			minL = v
		}
		if v > maxL {
			maxL = v
		}
	}
	if colorError > 14 || int(maxL)-int(minL) < 24 {
		return 0.0
	}
	score := 1 - 0.40*float64(diff)/128 - 0.60*colorError/85
	if score > 0.999 {
		score = 0.999
	}
	// Python round(score, 4) uses banker's rounding.
	return math.RoundToEven(score*10000) / 10000
}

func popcount8(b byte) int {
	count := 0
	for b != 0 {
		b &= b - 1
		count++
	}
	return count
}
