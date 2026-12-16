package imaging

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// TestCacheKeyGolden pins artwork._cache_key against values produced by the
// Python implementation for the same inputs.
func TestCacheKeyGolden(t *testing.T) {
	cases := []struct {
		path     string
		width    int
		resolved string
		version  string
		want     string
	}{
		{"/tmp/poster.jpg", 0, "/tmp/poster.jpg", "",
			"ff9dc38dec389f8975934d675a86afdc7f4acfb9922e6cf446c99e0cd8406d80"},
		{"/tmp/poster.jpg", 768, "/tmp/poster.jpg", "",
			"ff9dc38dec389f8975934d675a86afdc7f4acfb9922e6cf446c99e0cd8406d80-768"},
		{"/tmp/poster.jpg", 0, "/resolved/poster.jpg", "v42",
			"27d4e0e6a4cf7d41090912fc84c1c5e98d72ef7d050704dc68b61451eca3acc7-aafa8c00753f1a92"},
		{"/tmp/poster.jpg", 480, "/resolved/poster.jpg", "v42",
			"27d4e0e6a4cf7d41090912fc84c1c5e98d72ef7d050704dc68b61451eca3acc7-aafa8c00753f1a92-480"},
	}
	for _, c := range cases {
		if got := CacheKey(c.path, c.width, c.resolved, c.version); got != c.want {
			t.Errorf("CacheKey(%q,%d,%q,%q) = %s, want %s", c.path, c.width, c.resolved, c.version, got, c.want)
		}
	}
}

// TestRevisionGolden pins the ETag revision hash shape:
// sha256("{resolved}:{mtime_ns}:{size}:{spec}:{version}").
func TestRevisionGolden(t *testing.T) {
	revision, etag := Revision("/resolved/poster.jpg", 1735000000123456789, 12345, "w480", "v42")
	const want = "1138425d2f9ce672accbf11e379fe812c8c2e217c9aba7757856f96a4f19297b"
	if revision != want {
		t.Fatalf("revision = %s, want %s", revision, want)
	}
	if etag != `"`+want+`"` {
		t.Errorf("etag = %s, want quoted revision", etag)
	}
	sum := sha256.Sum256([]byte("/resolved/poster.jpg:1735000000123456789:12345:w480:v42"))
	if hex.EncodeToString(sum[:]) != want {
		t.Fatal("golden fixture broken")
	}
}

func TestDerivativeBox(t *testing.T) {
	w, h, err := DerivativeBox(true, 0)
	if err != nil || w != 360 || h != 540 {
		t.Errorf("cover box = (%d,%d,%v), want (360,540,nil)", w, h, err)
	}
	w, h, err = DerivativeBox(false, 768)
	if err != nil || w != 768 || h != 768 {
		t.Errorf("width box = (%d,%d,%v), want (768,768,nil)", w, h, err)
	}
	if _, _, err := DerivativeBox(false, 0); err != nil {
		t.Errorf("raw passthrough returned error: %v", err)
	}
	if _, _, err := DerivativeBox(false, 333); err == nil {
		t.Error("unsupported width must be rejected")
	}
}

func TestDerivativeSpec(t *testing.T) {
	if got := DerivativeSpec(false, 480); got != "w480" {
		t.Errorf("spec = %q, want w480", got)
	}
	if got := DerivativeSpec(true, 0); got != "True" {
		t.Errorf("spec = %q, want True", got)
	}
	if got := DerivativeSpec(false, 0); got != "False" {
		t.Errorf("spec = %q, want False", got)
	}
}
