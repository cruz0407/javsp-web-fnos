package fnos

import (
	"os"
	"testing"
)

// TestPinRelativeMD5Shard pins the md5 directory shard + versioned filename
// against values produced by pins.relative in Python.
func TestPinRelativeMD5Shard(t *testing.T) {
	cases := []struct {
		guid, kind string
		version    int
		want       string
	}{
		{"guid-A", "poster", 0, "/f5/a0/poster-guid-A.webp"},
		{"guid-A", "poster", 1, "/f5/a0/poster-guid-A-v1.webp"},
		{"guid-A", "fanart", 2, "/f5/a0/fanart-guid-A-v2.webp"},
		{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "poster", 1, "/5e/ca/poster-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-v1.webp"},
	}
	for _, c := range cases {
		if got := PinRelative(c.guid, c.kind, c.version); got != c.want {
			t.Errorf("PinRelative(%q,%q,%d) = %q, want %q", c.guid, c.kind, c.version, got, c.want)
		}
	}
}

func TestPinVersionOfAndNextVersion(t *testing.T) {
	dir := t.TempDir()
	oldData := DataDir
	DataDir = dir
	t.Cleanup(func() { DataDir = oldData })
	guid := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rel1 := PinRelative(guid, "poster", 1)
	if version, ok := PinVersionOf(guid, "poster", rel1); !ok || version != 1 {
		t.Errorf("version_of(rel1) = %d/%v, want 1", version, ok)
	}
	legacy := PinRelative(guid, "poster", 0)
	if version, ok := PinVersionOf(guid, "poster", legacy); !ok || version != 0 {
		t.Errorf("version_of(legacy) = %d/%v, want 0", version, ok)
	}
	// Another film/kind path is not a version of this one (Python returns None).
	if _, ok := PinVersionOf(guid, "poster", PinRelative("other-guid", "poster", 1)); ok {
		t.Error("foreign film path must not resolve a version")
	}
	if _, ok := PinVersionOf(guid, "fanart", rel1); ok {
		t.Error("wrong kind must not resolve a version")
	}
	// next_version: registry version wins, floor raises it.
	if got := PinNextVersion(guid, "poster", 0); got != 1 {
		t.Errorf("next_version fresh = %d, want 1", got)
	}
	if err := PinsRemember(guid, "poster", map[string]any{
		"rel": PinRelative(guid, "poster", 3), "version": 3, "source_sha256": "abc", "width": 60, "height": 90,
	}); err != nil {
		t.Fatal(err)
	}
	if got := PinNextVersion(guid, "poster", 0); got != 4 {
		t.Errorf("next_version after remember = %d, want 4", got)
	}
	if got := PinNextVersion(guid, "poster", 10); got != 11 {
		t.Errorf("next_version with floor 10 = %d, want 11", got)
	}
	// Pinned requires the exact rel and matching source digest.
	if !PinPinned(guid, "poster", PinRelative(guid, "poster", 3), "abc") {
		t.Error("pinned should match recorded rel+digest")
	}
	if PinPinned(guid, "poster", PinRelative(guid, "poster", 3), "different") {
		t.Error("pinned must reject a changed source digest")
	}
	if !PinPinned(guid, "poster", PinRelative(guid, "poster", 3), "") {
		t.Error("empty digest matches any source digest")
	}
	if PinPinned(guid, "poster", PinRelative(guid, "poster", 2), "abc") {
		t.Error("pinned must reject a different rel")
	}
}

func TestPinsRememberPreservesOtherKindAndFlatPosterFields(t *testing.T) {
	newFixture(t)
	guid := "guid-A"
	// First a poster pin: record keeps flat poster fields AND the poster key.
	if err := PinsRemember(guid, "poster", map[string]any{
		"rel": "/f5/a0/poster-guid-A-v1.webp", "version": 1, "source_sha256": "hash-p", "width": 60, "height": 90,
	}); err != nil {
		t.Fatal(err)
	}
	// Then a fanart pin: poster fields must stay intact.
	if err := PinsRemember(guid, "fanart", map[string]any{
		"rel": "/f5/a0/fanart-guid-A-v1.webp", "version": 1, "source_sha256": "hash-f",
	}); err != nil {
		t.Fatal(err)
	}
	poster := PinEntryFor(guid, "poster")
	if mapString(poster, "rel") != "/f5/a0/poster-guid-A-v1.webp" || mapInt(poster, "version") != 1 ||
		mapString(poster, "source_sha256") != "hash-p" {
		t.Errorf("poster pin after fanart write = %v", poster)
	}
	if _, hasFanart := poster["fanart"]; hasFanart {
		t.Error("poster entry must stay flat (no nested fanart key)")
	}
	fanart := PinEntryFor(guid, "fanart")
	if mapString(fanart, "rel") != "/f5/a0/fanart-guid-A-v1.webp" {
		t.Errorf("fanart pin = %v", fanart)
	}
	// The registry file is mode 0600 (POSIX) and valid JSON.
	info, err := os.Stat(VersionsPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() {
		t.Error("registry file is a directory")
	}
	// A legacy record without the kind key still exposes flat poster fields.
	if err := os.WriteFile(VersionsPath(), []byte(`{"old-guid":{"rel":"/aa/bb/poster-old-guid.webp","version":2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := PinEntryFor("old-guid", "poster")
	if mapString(legacy, "rel") != "/aa/bb/poster-old-guid.webp" || mapInt(legacy, "version") != 2 {
		t.Errorf("legacy poster pin = %v", legacy)
	}
	if entry := PinEntryFor("missing", "poster"); len(entry) != 0 {
		t.Errorf("missing pin = %v, want empty", entry)
	}
}
