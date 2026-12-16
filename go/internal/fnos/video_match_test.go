package fnos

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func candidates(names ...string) []VideoCandidate {
	out := make([]VideoCandidate, 0, len(names))
	for _, name := range names {
		out = append(out, VideoCandidate{Name: name, IsFile: true})
	}
	return out
}

func TestMovieFileKey(t *testing.T) {
	cases := map[string]string{
		"ABC-123.mp4":        "abc-123",
		"ABC-123-CD1.mp4":    "abc-123",
		"ABC-123-CD2.mkv":    "abc-123",
		"ABC-123 part 2.mp4": "abc-123",
		"ABC-123.PT03.mp4":   "abc-123",
		"ABC-123_p1.mp4":     "abc-123",
		"ABC_123.mp4":        "abc_123", // underscore is not a recognised separator+suffix
		"ABC-123.1080p.mp4":  "abc-123.1080p",
		"ABC-123C.mp4":       "abc-123c",
		"XYZ-999.mp4":        "xyz-999",
	}
	for input, want := range cases {
		if got := MovieFileKey(input); got != want {
			t.Errorf("MovieFileKey(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestMatchVideoExactCaseInsensitive(t *testing.T) {
	match := MatchVideo("abc-123", candidates("ABC-123.mp4", "other.mp4"))
	if match.Kind != MatchExact || !reflect.DeepEqual(match.Videos, []string{"ABC-123.mp4"}) {
		t.Errorf("exact match = %+v", match)
	}
	if match.Representative() != "ABC-123.mp4" {
		t.Errorf("representative = %q", match.Representative())
	}
}

func TestMatchVideoMultiDotStemIsNotStrippedAgain(t *testing.T) {
	match := MatchVideo("ABC-123.1080p", candidates("ABC-123.mp4", "ABC-123.1080p.mp4"))
	if match.Kind != MatchExact || !reflect.DeepEqual(match.Videos, []string{"ABC-123.1080p.mp4"}) {
		t.Errorf("multi-dot match = %+v", match)
	}
}

func TestMatchVideoSingleGroupMultiPart(t *testing.T) {
	match := MatchVideo("movie", candidates("ABC-123-CD1.mp4", "ABC-123-CD2.mp4"))
	if match.Kind != MatchSingle || len(match.Videos) != 2 {
		t.Errorf("multipart match = %+v", match)
	}
	if match.Videos[0] != "ABC-123-CD1.mp4" {
		t.Errorf("videos must be sorted: %v", match.Videos)
	}
}

func TestMatchVideoAmbiguousAndMissing(t *testing.T) {
	ambiguous := MatchVideo("movie", candidates("ABC-123.mp4", "XYZ-789.mp4"))
	if ambiguous.Kind != MatchAmbiguous || ambiguous.Reason != AmbiguousReason {
		t.Errorf("ambiguous match = %+v", ambiguous)
	}
	missing := MatchVideo("movie", []VideoCandidate{})
	if missing.Kind != MatchMissing || missing.Reason != "目录内没有真实视频文件" {
		t.Errorf("missing match = %+v", missing)
	}
	// Directories that merely look like videos are not candidates.
	withDir := []VideoCandidate{{Name: "ABC-123", IsFile: false}, {Name: "ABC-123.mp4", IsFile: true}}
	match := MatchVideo("ABC-123", withDir)
	if match.Kind != MatchExact || len(match.Videos) != 1 {
		t.Errorf("directory-as-video must be ignored: %+v", match)
	}
}

func TestFolderMixed(t *testing.T) {
	if FolderMixed(candidates("ABC-123.mp4", "ABC-123-CD2.mp4")) {
		t.Error("same movie parts must not be mixed")
	}
	if !FolderMixed(candidates("ABC-123.mp4", "XYZ-789.mp4")) {
		t.Error("two movies in one folder must be mixed")
	}
	withDir := append(candidates("ABC-123.mp4"), VideoCandidate{Name: "ABC-123", IsFile: false})
	if FolderMixed(withDir) {
		t.Error("directory named like the video must not count as a second movie")
	}
}

func TestNFOForVideo(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("ABC-123.mp4")
	write("ABC-123.nfo")
	if got := NFOForVideo(filepath.Join(dir, "ABC-123.mp4"), nil); got != filepath.Join(dir, "ABC-123.nfo") {
		t.Errorf("exact nfo = %q", got)
	}
	// movie.nfo fallback only when all videos share one movie key.
	dir2 := t.TempDir()
	for _, name := range []string{"ABC-123-CD1.mp4", "ABC-123-CD2.mp4", "movie.nfo"} {
		if err := os.WriteFile(filepath.Join(dir2, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := NFOForVideo(filepath.Join(dir2, "ABC-123-CD1.mp4"), nil); got != filepath.Join(dir2, "movie.nfo") {
		t.Errorf("movie.nfo fallback = %q", got)
	}
	// Mixed folder: no matching nfo -> nil.
	dir3 := t.TempDir()
	for _, name := range []string{"ABC-123.mp4", "XYZ-789.mp4", "movie.nfo"} {
		if err := os.WriteFile(filepath.Join(dir3, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := NFOForVideo(filepath.Join(dir3, "ABC-123.mp4"), nil); got != "" {
		t.Errorf("mixed folder fallback must not apply, got %q", got)
	}
}

func TestInternalMediaPath(t *testing.T) {
	for _, path := range []string{
		"/media/.javsp-txn-abc/film/a.nfo",
		"/media/film/.javsp-backup-x/a.mkv",
		`C:\media\.javsp-txn-1\a.mp4`,
	} {
		if !InternalMediaPath(path) {
			t.Errorf("InternalMediaPath(%q) = false, want true", path)
		}
	}
	for _, path := range []string{"/media/ABC-123/movie.nfo", "/media/.javsp-txnish/a.nfo", "/media/film.mp4"} {
		if InternalMediaPath(path) {
			t.Errorf("InternalMediaPath(%q) = true, want false", path)
		}
	}
}
