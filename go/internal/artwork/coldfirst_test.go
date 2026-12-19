package artwork

import (
	"image/color"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// coldFirstGallery writes n distinct stills under <root>/film/extrafanart and
// returns a Service plus the (input_directory, image_output) pair the fanart
// routes resolve against.
func coldFirstGallery(t *testing.T, n int) (*Service, string, map[string]any, []string) {
	t.Helper()
	root := t.TempDir()
	film := filepath.Join(root, "film")
	video := filepath.Join(film, "ABC-123.mp4")
	touchFile(t, video, "video-bytes")
	paths := make([]string, 0, n)
	for i := 0; i < n; i++ {
		path := filepath.Join(film, "extrafanart", string(rune('a'+i))+".jpg")
		writeGalleryStill(t, path, color.NRGBA{
			R: uint8(17 + i*19), G: uint8(93 + i*7), B: uint8(151 - i*11), A: 255,
		})
		paths = append(paths, path)
	}
	return &Service{}, video, map[string]any{"save_dir": film}, paths
}

// TestFanartPathIndexSkipsWholeGalleryDecode is the 189·193 regression: the
// cold detail paint requests fanart/0..5 at once, and every fanart/{index>0}
// request used to decode the WHOLE gallery (placeholder verdict + 32x32
// LANCZOS dedup signature for every still) before answering. fanart/5 must
// decode only the prefix needed to reach six distinct stills.
func TestFanartPathIndexSkipsWholeGalleryDecode(t *testing.T) {
	service, video, output, paths := coldFirstGallery(t, 12)
	before := stillDecodeCount.Load()
	got := service.fanartPathAt(video, output, 5)
	decoded := stillDecodeCount.Load() - before
	if got == "" {
		t.Fatal("fanart/5 resolved to no path")
	}
	if decoded == 0 {
		t.Fatal("fanart/5 must decode the stills that decide the index")
	}
	if decoded > 6 {
		t.Fatalf("fanart/5 decoded %d stills, want the 6-still prefix only (%d in gallery)",
			decoded, len(paths))
	}
	// Same still the full gallery decision returns at index 5.
	full := service.fanartPaths(video, output, false)
	if len(full) != len(paths) {
		t.Fatalf("full gallery = %d stills, want %d", len(full), len(paths))
	}
	if got != full[5] {
		t.Fatalf("lazy fanart/5 = %s, full decision = %s", got, full[5])
	}
}

// TestFanartPathIndexExtendsPastPlaceholdersAndDuplicates: the lazy prefix
// must keep scanning when a placeholder or a duplicate consumes a candidate,
// and still land on the exact same still as the full gallery decision.
func TestFanartPathIndexExtendsPastPlaceholdersAndDuplicates(t *testing.T) {
	service, video, output, paths := coldFirstGallery(t, 8)
	// Second still becomes a DMM placeholder; fourth becomes a byte copy of
	// the first still (StillDuplicates rejects it by digest).
	writeImageFile(t, paths[1], dmmPlaceholderImage(), 95)
	duplicate, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths[3], duplicate, 0o644); err != nil {
		t.Fatal(err)
	}
	full := service.fanartPaths(video, output, false)
	if len(full) != 6 {
		t.Fatalf("full gallery = %d stills, want 6 (8 - placeholder - duplicate)", len(full))
	}
	for index := 1; index < len(full); index++ {
		if got := service.fanartPathAt(video, output, index); got != full[index] {
			t.Fatalf("lazy fanart/%d = %s, full decision = %s", index, got, full[index])
		}
	}
	if got := service.fanartPathAt(video, output, len(full)); got != "" {
		t.Fatalf("fanart/%d past the gallery = %s, want empty", len(full), got)
	}
}

// TestConcurrentDetailAndFanartShareStillDecodes: the cold detail request
// (ClassifyStills over the whole gallery) and six concurrent fanart/{index}
// requests must decode every still at most once between them. The 189·193 HAR
// showed 6 requests x 17 stills = 102 pure-Go decodes.
func TestConcurrentDetailAndFanartShareStillDecodes(t *testing.T) {
	service, video, output, paths := coldFirstGallery(t, 8)
	// Bigger stills so the concurrent goroutines really overlap.
	for i, path := range paths {
		writeJPEGFile(t, path, 1280, 720, color.NRGBA{
			R: uint8(20 + i*25), G: uint8(80 + i*9), B: uint8(160 - i*13), A: 255,
		})
	}
	before := stillDecodeCount.Load()
	type indexedPath struct {
		index int
		path  string
	}
	resolved := make(chan indexedPath, 6)
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		_, _, distinct := ClassifyStills(paths)
		if distinct != len(paths) {
			t.Errorf("ClassifyStills distinct = %d, want %d", distinct, len(paths))
		}
	}()
	for index := 0; index < 6; index++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			if index == 0 {
				resolved <- indexedPath{index: 0, path: service.fanartPathZero(video, output)}
				return
			}
			resolved <- indexedPath{index: index, path: service.fanartPathAt(video, output, index)}
		}(index)
	}
	close(start)
	wg.Wait()
	close(resolved)
	results := make([]string, 6)
	for item := range resolved {
		results[item.index] = item.path
	}
	decoded := stillDecodeCount.Load() - before
	if decoded > int64(len(paths)) {
		t.Fatalf("concurrent detail + 6 fanart decoded %d stills, want <= %d (shared per still)",
			decoded, len(paths))
	}
	for index, got := range results {
		if got == "" {
			t.Fatalf("concurrent fanart/%d resolved to no path", index)
		}
	}
}
