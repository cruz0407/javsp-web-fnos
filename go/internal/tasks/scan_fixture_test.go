package tasks

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// 198 · scan speed fixture + filesystem latency seam (tests/benchmarks only)
// ---------------------------------------------------------------------------

// fsOpCounters counts the filesystem primitives the scan path issues.
type fsOpCounters struct {
	Stat      int64
	ReadDir   int64
	EntryInfo int64
	ReadFile  int64
	Open      int64
	Access    int64
}

// Total is the sum of every counted media-filesystem operation.
func (c fsOpCounters) Total() int64 {
	return c.Stat + c.ReadDir + c.EntryInfo + c.ReadFile + c.Open + c.Access
}

var fsOpState fsOpCounters

func resetFSOpCounters() {
	atomic.StoreInt64(&fsOpState.Stat, 0)
	atomic.StoreInt64(&fsOpState.ReadDir, 0)
	atomic.StoreInt64(&fsOpState.EntryInfo, 0)
	atomic.StoreInt64(&fsOpState.ReadFile, 0)
	atomic.StoreInt64(&fsOpState.Open, 0)
	atomic.StoreInt64(&fsOpState.Access, 0)
}

func readFSOpCounters() fsOpCounters {
	return fsOpCounters{
		Stat:      atomic.LoadInt64(&fsOpState.Stat),
		ReadDir:   atomic.LoadInt64(&fsOpState.ReadDir),
		EntryInfo: atomic.LoadInt64(&fsOpState.EntryInfo),
		ReadFile:  atomic.LoadInt64(&fsOpState.ReadFile),
		Open:      atomic.LoadInt64(&fsOpState.Open),
		Access:    atomic.LoadInt64(&fsOpState.Access),
	}
}

// delayedDirEntry mirrors the os.ReadDir contract but sleeps (and counts) on
// Info(), which is the lstat a NAS/FUSE mount pays per directory entry.
type delayedDirEntry struct {
	os.DirEntry
	delay time.Duration
}

func (d delayedDirEntry) Info() (os.FileInfo, error) {
	if d.delay > 0 {
		time.Sleep(d.delay)
	}
	atomic.AddInt64(&fsOpState.EntryInfo, 1)
	return d.DirEntry.Info()
}

// installFSDelay swaps the package filesystem seams for wrappers that count
// every operation and sleep delay per call (simulating FUSE/NAS metadata
// latency). It returns a restore func; production code never installs it.
func installFSDelay(delay time.Duration) (restore func()) {
	stat, readDir, readFile, open, access := fsStat, fsReadDir, fsReadFile, fsOpen, fsAccess
	sleep := func() {
		if delay > 0 {
			time.Sleep(delay)
		}
	}
	fsStat = func(p string) (os.FileInfo, error) {
		atomic.AddInt64(&fsOpState.Stat, 1)
		sleep()
		return stat(p)
	}
	fsReadDir = func(dir string) ([]os.DirEntry, error) {
		atomic.AddInt64(&fsOpState.ReadDir, 1)
		sleep()
		entries, err := readDir(dir)
		if err != nil {
			return entries, err
		}
		out := make([]os.DirEntry, len(entries))
		for i, entry := range entries {
			out[i] = delayedDirEntry{DirEntry: entry, delay: delay}
		}
		return out, nil
	}
	fsReadFile = func(p string) ([]byte, error) {
		atomic.AddInt64(&fsOpState.ReadFile, 1)
		sleep()
		return readFile(p)
	}
	fsOpen = func(p string) (*os.File, error) {
		atomic.AddInt64(&fsOpState.Open, 1)
		sleep()
		return open(p)
	}
	fsAccess = func(p string) error {
		atomic.AddInt64(&fsOpState.Access, 1)
		sleep()
		return access(p)
	}
	return func() {
		fsStat, fsReadDir, fsReadFile, fsOpen, fsAccess = stat, readDir, readFile, open, access
	}
}

// testStatDelay reads JAVSP_TEST_STAT_DELAY_MS (milliseconds) — the diagnostic
// knob used to give the local fixture NAS-like metadata latency.
func testStatDelay() time.Duration {
	raw := strings.TrimSpace(os.Getenv("JAVSP_TEST_STAT_DELAY_MS"))
	if raw == "" {
		return 0
	}
	ms, err := strconv.ParseFloat(raw, 64)
	if err != nil || ms <= 0 {
		return 0
	}
	return time.Duration(ms * float64(time.Millisecond))
}

// scanFixtureImageBytes is a tiny valid PNG reused for every fixture image.
func scanFixtureImageBytes(tb testing.TB) []byte {
	tb.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		for y := 0; y < 8; y++ {
			img.Set(x, y, color.RGBA{R: 20, G: 40, B: 60, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

// scanFixtureConfig is the preset config used by every fixture run.
func scanFixtureConfig() map[string]any {
	return map[string]any{
		"scanner": map[string]any{"minimum_size": "10B"},
		"copywriting": map[string]any{
			"fetch": true, "translate": false, "copy_crawlers": []any{"dmm", "jav321"},
		},
		"summarizer": map[string]any{"extra_fanarts": map[string]any{"enabled": true}},
	}
}

// scanFixture is a generated media tree shaped like the NAS /video mount plus
// the media-index/task-store databases the gap plan uses.
type scanFixture struct {
	Root      string
	DataDir   string
	Media     *MediaIndex
	Store     *TaskStore
	AllVideos []string
}

func (f *scanFixture) Close() {
	if f.Media != nil {
		_ = f.Media.Close()
	}
	if f.Store != nil {
		_ = f.Store.Close()
	}
}

func scanWriteFile(tb testing.TB, path string, data []byte) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		tb.Fatal(err)
	}
}

// scanFixtureOptions controls the generated library shape.
type scanFixtureOptions struct {
	Films int
	// Ambiguous adds a same-identity folder without usable part numbers, which
	// forces SkipScraped (smart plan) and vetoes forced scans.
	Ambiguous bool
}

// buildScanFixture generates films independent directories under root. The
// category mix mirrors a real library: complete / preview-missing / new /
// review / copy / deferred / repair (trusted media index artwork) / multipart /
// ambiguous group. Names and contents are deterministic for a given count.
func buildScanFixture(tb testing.TB, root, dataDir string, films int) *scanFixture {
	tb.Helper()
	return buildScanFixtureOpts(tb, root, dataDir, scanFixtureOptions{Films: films, Ambiguous: true})
}

// buildScanFixtureOpts is buildScanFixture with an explicit option set.
func buildScanFixtureOpts(tb testing.TB, root, dataDir string, options scanFixtureOptions) *scanFixture {
	tb.Helper()
	films := options.Films
	if films <= 0 {
		films = 110
	}
	if err := os.RemoveAll(root); err != nil {
		tb.Fatal(err)
	}
	if err := os.RemoveAll(dataDir); err != nil {
		tb.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		tb.Fatal(err)
	}
	imageBytes := scanFixtureImageBytes(tb)
	videoBytes := bytes.Repeat([]byte("v"), 2048)
	// Fixed timestamps: exactly representable as float64 nanoseconds so seeded
	// media-index rows round-trip through JSON (mtime_ns) without precision
	// loss, and stable across parity runs.
	future := time.Unix(2_000_000_000, 0)
	old := time.Unix(1_600_000_000, 0)

	writeImages := func(folder string, names ...string) {
		for _, name := range names {
			scanWriteFile(tb, filepath.Join(folder, name), imageBytes)
		}
	}
	var ageFolder func(folder string, stamp time.Time)
	ageFolder = func(folder string, stamp time.Time) {
		entries, err := os.ReadDir(folder)
		if err != nil {
			tb.Fatal(err)
		}
		for _, entry := range entries {
			p := filepath.Join(folder, entry.Name())
			if entry.IsDir() {
				ageFolder(p, stamp)
				continue
			}
			if err := os.Chtimes(p, stamp, stamp); err != nil {
				tb.Fatal(err)
			}
		}
		if err := os.Chtimes(folder, stamp, stamp); err != nil {
			tb.Fatal(err)
		}
	}
	nfo := func(title, number, plot string) string {
		body := "<movie><title>" + title + "</title><num>" + number + "</num>"
		if plot != "" {
			body += "<plot>" + plot + "</plot>"
		}
		return body + "</movie>"
	}

	fx := &scanFixture{Root: root, DataDir: dataDir}
	for i := 0; i < films; i++ {
		code := fmt.Sprintf("MVA-%03d", i)
		folder := filepath.Join(root, code)
		video := filepath.Join(folder, code+".mp4")
		scanWriteFile(tb, video, videoBytes)
		stamp := old
		switch i % 20 {
		case 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11:
			// complete: valid NFO with plot + poster/fanart/preview + a still.
			scanWriteFile(tb, filepath.Join(folder, "movie.nfo"), []byte(nfo(code+" Title", code, "plot body")))
			writeImages(folder, "poster.jpg", "fanart.jpg", "preview.jpg")
			writeImages(filepath.Join(folder, "extrafanart"), "1.jpg")
		case 12, 13, 14:
			// preview missing: NFO + poster/fanart, no preview.jpg.
			scanWriteFile(tb, filepath.Join(folder, "movie.nfo"), []byte(nfo(code+" Title", code, "plot body")))
			writeImages(folder, "poster.jpg", "fanart.jpg")
		case 15, 16:
			// new: bare video, no NFO and no images.
		case 17:
			// review: malformed NFO.
			scanWriteFile(tb, filepath.Join(folder, "movie.nfo"), []byte("<movie/>"))
		case 18:
			// copy: valid images, NFO without plot (copywriting enabled).
			scanWriteFile(tb, filepath.Join(folder, "movie.nfo"), []byte(nfo(code+" Title", code, "")))
			writeImages(folder, "poster.jpg", "fanart.jpg", "preview.jpg")
		case 19:
			// deferred: complete but the video was written moments ago.
			scanWriteFile(tb, filepath.Join(folder, "movie.nfo"), []byte(nfo(code+" Title", code, "plot body")))
			writeImages(folder, "poster.jpg", "fanart.jpg", "preview.jpg")
			stamp = future
		}
		ageFolder(folder, stamp)
	}
	// repair: trusted media-index artwork pointing at poster/fanart that are
	// missing on disk (repairable because cover_urls is present).
	var repairCount int
	for i := films; i < films+6; i++ {
		code := fmt.Sprintf("MVA-R%02d", i-films)
		folder := filepath.Join(root, code)
		video := filepath.Join(folder, code+".mp4")
		scanWriteFile(tb, video, videoBytes)
		scanWriteFile(tb, filepath.Join(folder, "movie.nfo"), []byte(nfo(code+" Title", code, "plot body")))
		writeImages(folder, "preview.jpg")
		ageFolder(folder, old)
		repairCount++
	}
	// multipart: two parts in one folder sharing one identity and one NFO.
	var multipartGroups [][]string
	for i := 0; i < 2; i++ {
		code := fmt.Sprintf("MVA-%03d", 300+i*10)
		folder := filepath.Join(root, code)
		part1 := filepath.Join(folder, code+"-CD1.mp4")
		part2 := filepath.Join(folder, code+"-CD2.mp4")
		scanWriteFile(tb, part1, videoBytes)
		scanWriteFile(tb, part2, videoBytes)
		scanWriteFile(tb, filepath.Join(folder, "movie.nfo"), []byte(nfo(code+" Title", code, "plot body")))
		writeImages(folder, "poster.jpg", "fanart.jpg", "preview.jpg")
		ageFolder(folder, old)
		multipartGroups = append(multipartGroups, []string{part1, part2})
	}
	// ambiguous: same identity twice, no usable part numbers.
	if options.Ambiguous {
		ambFolder := filepath.Join(root, "MVA-400")
		amb1 := filepath.Join(ambFolder, "MVA-400.mp4")
		amb2 := filepath.Join(ambFolder, "MVA-400 (1).mp4")
		scanWriteFile(tb, amb1, videoBytes)
		scanWriteFile(tb, amb2, videoBytes)
		ageFolder(ambFolder, old)
	}

	media, err := OpenMediaIndex(dataDir)
	if err != nil {
		tb.Fatal(err)
	}
	store, err := OpenTaskStore(dataDir)
	if err != nil {
		_ = media.Close()
		tb.Fatal(err)
	}
	media.Tasks = store
	fx.Media = media
	fx.Store = store
	ctx := context.Background()
	for i := films; i < films+repairCount; i++ {
		code := fmt.Sprintf("MVA-R%02d", i-films)
		folder := filepath.Join(root, code)
		video := filepath.Join(folder, code+".mp4")
		info, statErr := os.Stat(video)
		if statErr != nil {
			tb.Fatal(statErr)
		}
		row := map[string]any{
			"path": PathKey(video), "size": info.Size(), "mtime_ns": info.ModTime().UnixNano(),
			"identity": Identity(code), "fingerprint": "", "nfo": filepath.Join(folder, "movie.nfo"),
			"artwork": map[string]any{
				"cover_urls":   []any{"https://example.test/cover"},
				"preview_pics": []any{},
				"fanart_file":  filepath.Join(folder, "fanart.jpg"),
				"poster_file":  filepath.Join(folder, "poster.jpg"),
				"save_dir":     folder,
			},
		}
		if err := media.Save(ctx, row); err != nil {
			tb.Fatal(err)
		}
	}
	videos, err := DiscoverVideos(root, nil, 0)
	if err != nil {
		tb.Fatal(err)
	}
	fx.AllVideos = videos
	return fx
}

// scanPlanOptions builds the POST /api/tasks/plan PrepareOptions equivalent.
func scanPlanOptions(fx *scanFixture) PrepareOptions {
	return PrepareOptions{
		InputDirectory: fx.Root,
		PresetID:       "default",
		Config:         scanFixtureConfig(),
		SkipScraped:    true,
		ReviewGuard:    false,
		PlanOnly:       true,
		DataDir:        fx.DataDir,
		Media:          fx.Media,
		Tasks:          fx.Store,
	}
}
