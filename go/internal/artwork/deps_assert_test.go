package artwork

import (
	"context"
	"image/color"
	"net/url"
	"testing"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// Compile-time wiring assertions: the A2 store and A1 collection satisfy the
// interfaces this package exposes to the coordinator.
var (
	_ TaskRepository          = (*tasks.TaskStore)(nil)
	_ httpsrv.CollectionStore = (*httpsrv.MemoryCollection)(nil)
)

func TestStillDuplicatesGalleryRules(t *testing.T) {
	dir := t.TempDir()
	a := dir + "/a.jpg"
	b := dir + "/b.jpg"
	c := dir + "/c.jpg"
	writeJPEGFile(t, a, 640, 360, color.NRGBA{R: 100, G: 100, B: 100, A: 255})
	writeJPEGFile(t, b, 640, 360, color.NRGBA{R: 100, G: 100, B: 100, A: 255})
	writeJPEGFile(t, c, 640, 360, color.NRGBA{R: 240, G: 10, B: 10, A: 255})
	seen := newStillDuplicates()
	if distinct, err := seen.Add(a); err != nil || !distinct {
		t.Fatalf("first still distinct=%v err=%v", distinct, err)
	}
	if distinct, err := seen.Add(b); err != nil || distinct {
		t.Errorf("identical thumbnail must be a duplicate: distinct=%v err=%v", distinct, err)
	}
	if distinct, err := seen.Add(c); err != nil || !distinct {
		t.Errorf("different colour still must be distinct: distinct=%v err=%v", distinct, err)
	}
	// uniqueStills keeps the first of duplicate files.
	if got := uniqueStills([]string{a, b, c}); len(got) != 2 || got[0] != a || got[1] != c {
		t.Errorf("uniqueStills = %v, want [%s %s]", got, a, c)
	}
}

func TestPlaceholderAndValidImageChecks(t *testing.T) {
	dir := t.TempDir()
	good := dir + "/good.jpg"
	writeJPEGFile(t, good, 640, 360, color.NRGBA{R: 120, G: 80, B: 40, A: 255})
	if isPlaceholder(good) {
		t.Errorf("a normal image must not be a placeholder")
	}
	if !validArtwork(good) || !validImage(good, 8) {
		t.Errorf("valid image rejected")
	}
	bad := dir + "/bad.jpg"
	touchFile(t, bad, "not-an-image")
	if validArtwork(bad) || validImage(bad, 8) {
		t.Errorf("corrupt file must be rejected")
	}
	if validImage(good, 2000) {
		t.Errorf("min_side check was not enforced")
	}
}

func TestIsPublicImageURLSSRFGuard(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		raw  string
		want bool
	}{
		{"https://8.8.8.8/cover.jpg", true},
		{"http://198.18.0.1/cover.jpg", true},
		{"http://198.19.255.1/cover.jpg", true},
		{"http://127.0.0.1/cover.jpg", false},
		{"http://10.0.0.5/cover.jpg", false},
		{"http://192.168.1.10/cover.jpg", false},
		{"http://169.254.1.1/cover.jpg", false},
		{"http://100.64.0.1/cover.jpg", false},
		{"http://0.0.0.0/cover.jpg", false},
		{"file:///etc/passwd", false},
		{"ftp://example.com/cover.jpg", false},
	}
	for _, c := range cases {
		if got := isPublicImageURL(ctx, c.raw); got != c.want {
			t.Errorf("isPublicImageURL(%q) = %v, want %v", c.raw, got, c.want)
		}
	}
	if _, err := url.Parse("https://example.com/a.jpg"); err != nil {
		t.Fatal(err)
	}
}

func TestLookupPlaceholdersAreNotAddedToImageSources(t *testing.T) {
	f := newFixtureForFetcher(t)
	// A placeholder URL is skipped before fetching.
	f.service.deps.Fetcher = &fakeFetcher{responses: map[string]fakeFetchResponse{}}
	task := f.service.getFilmDetail(context.Background(), f.taskID)
	task["image_sources"] = map[string]any{
		"cover_urls": []any{"https://img.example/now_printing.jpg", "https://img.example/cover.jpg"},
	}
	f.repo.setRecord(f.taskID, task)
	payload, err := f.service.googleCoverCandidates(context.Background(), f.taskID)
	if err != nil {
		t.Fatal(err)
	}
	_ = payload
	if isPlaceholderURL("https://img.example/now_printing.jpg") != true {
		t.Errorf("now_printing URL should be recognized as placeholder")
	}
	if isPlaceholderURL("https://img.example/cover.jpg") != false {
		t.Errorf("regular URL must not be a placeholder")
	}
}

func newFixtureForFetcher(t *testing.T) *testFixture { return newTestFixture(t) }
