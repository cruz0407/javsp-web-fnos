package imaging

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type webpGoldenEntry struct {
	Source  string `json:"source"`
	Quality int    `json:"quality"`
	Method  int    `json:"method"`
	Bytes   int    `json:"bytes"`
	SHA256  string `json:"sha256"`
}

// TestWebPGoldenDigest is the byte-level parity gate for fnOS artwork: the
// cgo libwebp encoder must reproduce Pillow's
// save(..., "WEBP", quality=Q, method=4) bytes exactly (same library, same
// parameters). When this environment has no cgo/libwebp the test skips and the
// stub contract is asserted instead.
func TestWebPGoldenDigest(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "webp_golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	golden := map[string]webpGoldenEntry{}
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}
	if !WebPAvailable() {
		img, err := DecodeFile(filepath.Join("testdata", "poster.png"))
		if err != nil {
			t.Fatal(err)
		}
		_, encErr := EncodeWebP(ToRGB(img), ArtworkWebPOptions)
		if !errors.Is(encErr, ErrWebPUnavailable) {
			t.Fatalf("non-cgo build must return ErrWebPUnavailable, got %v", encErr)
		}
		t.Skip("cgo libwebp unavailable in this environment; WebP digest parity runs on the Linux/cgo build")
	}
	for name, entry := range golden {
		src, err := DecodeFile(filepath.Join("testdata", entry.Source))
		if err != nil {
			t.Fatalf("%s: decode source: %v", name, err)
		}
		encoded, err := EncodeWebP(ToRGB(src), EncodeWebPOptions{Quality: entry.Quality, Method: entry.Method})
		if err != nil {
			t.Fatalf("%s: encode: %v", name, err)
		}
		sum := sha256.Sum256(encoded)
		digest := hex.EncodeToString(sum[:])
		if digest != entry.SHA256 {
			t.Errorf("%s: WebP digest = %s (bytes %d), want Pillow digest %s (bytes %d)",
				name, digest, len(encoded), entry.SHA256, entry.Bytes)
		}
		if len(encoded) != entry.Bytes {
			t.Errorf("%s: WebP bytes = %d, want %d", name, len(encoded), entry.Bytes)
		}
	}
}

func TestArtworkWebPOptions(t *testing.T) {
	if ArtworkWebPOptions.Quality != 90 || ArtworkWebPOptions.Method != 4 {
		t.Errorf("artwork webp options = %+v, want quality=90 method=4", ArtworkWebPOptions)
	}
	if FanartWebPOptions.Quality != 88 || FanartWebPOptions.Method != 4 {
		t.Errorf("fanart webp options = %+v, want quality=88 method=4", FanartWebPOptions)
	}
}
