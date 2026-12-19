package imaging

import (
	"bytes"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestCollageSizeLayout(t *testing.T) {
	w, h, cols, rows := CollageSize(4, 40)
	if w != 1280 || h != 132+10*180 || cols != 4 || rows != 10 {
		t.Errorf("CollageSize(4,40) = (%d,%d,%d,%d), want (1280,1932,4,10)", w, h, cols, rows)
	}
	w, h, cols, rows = CollageSize(2, 5)
	if w != 640 || h != 132+3*180 || cols != 2 || rows != 3 {
		t.Errorf("CollageSize(2,5) = (%d,%d,%d,%d), want (640,672,2,3)", w, h, cols, rows)
	}
	w, _, cols, _ = CollageSize(0, 1)
	if cols != 1 || w != 320 {
		t.Errorf("columns clamp failed: (%d,%d)", w, cols)
	}
	_, _, cols, rows = CollageSize(99, 99)
	if cols != 40 || rows != 1 {
		t.Errorf("upper clamp failed: cols=%d rows=%d", cols, rows)
	}
	// Default 40-frame layout matches COLLAGE_WIDTH/COLLAGE_HEIGHT constants.
	if CollageWidth != 4*320 || CollageHeight != 132+((40+3)/4)*180 {
		t.Errorf("constants drifted: %d x %d", CollageWidth, CollageHeight)
	}
}

func TestDurationAndSizeLabels(t *testing.T) {
	if got := DurationLabel(3661.4); got != "01:01:01" {
		t.Errorf("DurationLabel(3661.4) = %q", got)
	}
	if got := DurationLabel(0); got != "00:00:00" {
		t.Errorf("DurationLabel(0) = %q", got)
	}
	if got := DurationLabel(-5); got != "00:00:00" {
		t.Errorf("DurationLabel(-5) = %q", got)
	}
	cases := []struct {
		size int64
		want string
	}{
		{512, "512 B"},
		{1536, "1.5 KB"},
		{1048576, "1.00 MB"},
		{5 * 1024 * 1024, "5.00 MB"},
		{3 * 1024 * 1024 * 1024, "3.00 GB"},
	}
	for _, c := range cases {
		if got := SizeLabel(c.size); got != c.want {
			t.Errorf("SizeLabel(%d) = %q, want %q", c.size, got, c.want)
		}
	}
}

func TestComposeStructureAndColors(t *testing.T) {
	dir := t.TempDir()
	frames := []CollageFrame{}
	colors := []color.NRGBA{
		{R: 200, A: 255}, {G: 200, A: 255}, {B: 200, A: 255},
		{R: 200, G: 200, A: 255}, {R: 120, G: 60, B: 180, A: 255},
	}
	for i, c := range colors {
		path := writePNG(t, dir, "frame-"+itoaSmall(i)+".png", Fill(FrameWidth, FrameHeight, c))
		frames = append(frames, CollageFrame{Path: path, Timestamp: float64(i * 61)})
	}
	target := filepath.Join(dir, "preview.jpg")
	meta := HeaderMeta{
		Filename: "测试影片.mp4", SizeLabel: "1.00 MB", Resolution: "1920x1080",
		FPSLabel: "29.97", VideoCodec: "H.264", AudioCodec: "AAC", DurationLabel: "00:10:05",
	}
	if err := Compose(frames, meta, target, FrameColumns); err != nil {
		t.Fatalf("Compose failed: %v", err)
	}
	f, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, err := jpeg.DecodeConfig(f)
	if err != nil {
		t.Fatalf("output is not a valid JPEG: %v", err)
	}
	// 5 frames, 4 columns -> 2 rows: 1280 x (132 + 360)
	if cfg.Width != 1280 || cfg.Height != 492 {
		t.Fatalf("collage size = %dx%d, want 1280x492", cfg.Width, cfg.Height)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	// Header band background is (14,14,14) away from the text columns.
	if got := img.At(1270, 120); !colorsClose(got, color.NRGBA{R: 14, G: 14, B: 14, A: 255}, 4) {
		t.Errorf("header background = %v, want ~(14,14,14)", got)
	}
	// Cell interiors keep each frame's colour (checked at the cell center).
	xs := []int{160, 480, 800, 1120, 160}
	ys := []int{132 + 90, 132 + 90, 132 + 90, 132 + 90, 132 + 180 + 90}
	for i, c := range colors {
		got := img.At(xs[i], ys[i])
		if !colorsClose(got, c, 6) {
			t.Errorf("frame %d centre = %v, want ~%v", i, got, c)
		}
	}
	// The timestamp text (bottom-right of each cell) must darken/lighten pixels
	// relative to the solid frame colour.
	got := img.At(1120+FrameWidth-40, 132+FrameHeight-20)
	if colorsClose(got, colors[3], 2) {
		t.Error("timestamp text was not rendered into frame 3")
	}
	// Empty frame list still produces a 1-frame canvas.
	emptyTarget := filepath.Join(dir, "empty.jpg")
	if err := Compose(nil, meta, emptyTarget, FrameColumns); err != nil {
		t.Fatalf("empty compose failed: %v", err)
	}
	emptyCfg, err := jpeg.DecodeConfig(mustOpen(t, emptyTarget))
	if err != nil || emptyCfg.Width != 1280 || emptyCfg.Height != HeaderHeight+FrameHeight {
		t.Errorf("empty collage config = %+v, err=%v", emptyCfg, err)
	}
	// Missing frame file must fail rather than silently writing a bad collage.
	if err := Compose([]CollageFrame{{Path: filepath.Join(dir, "nope.png")}}, meta, filepath.Join(dir, "x.jpg"), 4); err == nil {
		t.Error("missing frame must return an error")
	}
}

func colorsClose(got color.Color, want color.NRGBA, tolerance int) bool {
	r, g, b, _ := got.RGBA()
	diff := func(a uint32, b uint8) int {
		d := int(a>>8) - int(b)
		if d < 0 {
			d = -d
		}
		return d
	}
	return diff(r, want.R) <= tolerance && diff(g, want.G) <= tolerance && diff(b, want.B) <= tolerance
}

func mustOpen(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func itoaSmall(n int) string {
	if n == 0 {
		return "0"
	}
	out := []byte{}
	for n > 0 {
		out = append([]byte{byte('0' + n%10)}, out...)
		n /= 10
	}
	return string(out)
}

// Item 209 regression: opentype.Face owns reusable rasterizer/mask/sfnt
// buffers, so a cached Face shared by concurrent Compose goroutines (two-way
// preview generation) raced inside x/image/vector and panicked with
// "slice bounds out of range". faceForSize must hand every caller its own
// Face while sharing only the immutable parsed font.
func TestComposeConcurrentFacesAreIsolated(t *testing.T) {
	resetFontCacheForTests()
	t.Cleanup(resetFontCacheForTests)
	t.Setenv(previewFontIdleEnv, "")
	probe := acquirePreviewFont()
	hasFont := probe.parsed != nil
	probe.release()
	if !hasFont {
		t.Skip("no usable preview font")
	}
	resetFontCacheForTests()
	if a, b := faceForSize(19), faceForSize(19); a == b {
		t.Fatal("faceForSize returned the same font.Face instance to two callers; " +
			"opentype.Face is not concurrency-safe")
	}
	resetFontCacheForTests()
	dir := t.TempDir()
	frames := []CollageFrame{}
	for i := 0; i < 8; i++ {
		path := writePNG(t, dir, "cf-"+itoaSmall(i)+".png",
			Fill(FrameWidth, FrameHeight, color.NRGBA{R: uint8(40 + i*20), G: 90, B: 160, A: 255}))
		frames = append(frames, CollageFrame{Path: path, Timestamp: float64(i * 7)})
	}
	meta := HeaderMeta{
		Filename: "并发预览.mp4", SizeLabel: "1.00 MB", Resolution: "1920x1080",
		FPSLabel: "29.97", VideoCodec: "H.264", AudioCodec: "AAC", DurationLabel: "00:10:05",
	}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for pass := 0; pass < 3; pass++ {
				target := filepath.Join(dir, "concurrent-"+itoaSmall(worker)+"-"+itoaSmall(pass)+".jpg")
				if err := Compose(frames, meta, target, FrameColumns); err != nil {
					errs <- err
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Compose failed: %v", err)
	}
}

// fontStateForTests snapshots the font manager state under its mutex.
func fontStateForTests() (refs int, timerArmed, parsedNil, dataNil bool, loads, drops int) {
	fontMu.Lock()
	defer fontMu.Unlock()
	return fontRefs, fontTimer != nil, parsedFont == nil, fontData == nil, fontLoads, fontDrops
}

func waitForFontDrop(t *testing.T, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_, _, parsedNil, dataNil, _, drops := fontStateForTests()
		if parsedNil && dataNil && drops > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	refs, timerArmed, parsedNil, dataNil, loads, drops := fontStateForTests()
	t.Fatalf("preview font not released within %v: refs=%d timer=%v parsedNil=%v dataNil=%v loads=%d drops=%d",
		timeout, refs, timerArmed, parsedNil, dataNil, loads, drops)
}

// Item 209 follow-up: the preview font is leased, shared by concurrent
// collages, and released only after a short idle period from the LAST
// collage. A stale idle timer must never drop a newer lease.
func TestPreviewFontLeaseSharedReuseAndIdleRelease(t *testing.T) {
	resetFontCacheForTests()
	t.Cleanup(resetFontCacheForTests)
	t.Setenv(previewFontIdleEnv, "")
	previousTTL := previewFontIdleTTL
	previewFontIdleTTL = 40 * time.Millisecond
	t.Cleanup(func() { previewFontIdleTTL = previousTTL })

	first := acquirePreviewFont()
	second := acquirePreviewFont()
	if first.parsed == nil {
		first.release()
		second.release()
		t.Skip("no usable preview font")
	}
	if first.parsed != second.parsed {
		t.Fatal("concurrent leases did not share one parsed font instance")
	}
	if refs, timerArmed, _, _, loads, _ := fontStateForTests(); refs != 2 || timerArmed || loads != 1 {
		t.Fatalf("after two acquires: refs=%d timer=%v loads=%d, want 2/false/1", refs, timerArmed, loads)
	}
	// Releasing one of two leases must not arm the idle timer.
	first.release()
	if refs, timerArmed, _, _, _, _ := fontStateForTests(); refs != 1 || timerArmed {
		t.Fatalf("after one release: refs=%d timer=%v, want 1/false", refs, timerArmed)
	}
	time.Sleep(3 * previewFontIdleTTL)
	if _, _, parsedNil, _, _, _ := fontStateForTests(); parsedNil {
		t.Fatal("font released while a lease was still held")
	}
	if face := second.face(19); face == nil {
		t.Fatal("leased face is nil")
	}
	// Last release arms the idle timer and the font is dropped after the TTL.
	second.release()
	waitForFontDrop(t, 2*time.Second)

	// The released font reloads on demand.
	third := acquirePreviewFont()
	if third.parsed == nil {
		t.Fatal("released preview font did not reload")
	}
	if _, _, _, _, loads, _ := fontStateForTests(); loads != 2 {
		t.Fatalf("reload count = %d, want 2", loads)
	}
	// A pending idle timer from the previous release must not kill a newer
	// lease, and holding the lease must keep the font alive past the TTL.
	time.Sleep(3 * previewFontIdleTTL)
	if _, _, parsedNil, _, _, _ := fontStateForTests(); parsedNil {
		t.Fatal("stale idle timer dropped the font of a live lease")
	}
	third.release()
	waitForFontDrop(t, 2*time.Second)
	if _, _, _, _, loads, drops := fontStateForTests(); loads != 2 || drops != 2 {
		t.Fatalf("after reload/drop cycle: loads=%d drops=%d, want 2/2", loads, drops)
	}
}

// A new lease arriving while the idle timer is pending cancels it: the same
// parsed font is reused (no reload, no drop while the lease is held).
func TestPreviewFontIdleTimerCancelledByNewLease(t *testing.T) {
	resetFontCacheForTests()
	t.Cleanup(resetFontCacheForTests)
	t.Setenv(previewFontIdleEnv, "")
	previousTTL := previewFontIdleTTL
	previewFontIdleTTL = 60 * time.Millisecond
	t.Cleanup(func() { previewFontIdleTTL = previousTTL })

	first := acquirePreviewFont()
	if first.parsed == nil {
		first.release()
		t.Skip("no usable preview font")
	}
	first.release() // arms the idle timer (no drop yet)
	if _, timerArmed, _, _, _, _ := fontStateForTests(); !timerArmed {
		t.Fatal("idle timer was not armed after the last release")
	}
	time.Sleep(previewFontIdleTTL / 3)
	again := acquirePreviewFont()
	if again.parsed == nil || again.parsed != first.parsed {
		t.Fatal("re-acquire before the idle expiry did not reuse the parsed font")
	}
	if _, timerArmed, _, _, loads, _ := fontStateForTests(); timerArmed || loads != 1 {
		t.Fatalf("re-acquire did not cancel the timer or reloaded: timer=%v loads=%d", timerArmed, loads)
	}
	time.Sleep(3 * previewFontIdleTTL)
	if _, _, parsedNil, _, _, _ := fontStateForTests(); parsedNil {
		t.Fatal("cancelled timer still dropped the leased font")
	}
	again.release()
	waitForFontDrop(t, 2*time.Second)
}

// JAVSP_PREVIEW_FONT_IDLE_SECONDS=0 restores the keep-forever behaviour.
func TestPreviewFontReleaseDisabledByEnv(t *testing.T) {
	resetFontCacheForTests()
	t.Cleanup(resetFontCacheForTests)
	t.Setenv(previewFontIdleEnv, "0")
	previousTTL := previewFontIdleTTL
	previewFontIdleTTL = 20 * time.Millisecond
	t.Cleanup(func() { previewFontIdleTTL = previousTTL })

	lease := acquirePreviewFont()
	if lease.parsed == nil {
		lease.release()
		t.Skip("no usable preview font")
	}
	lease.release()
	time.Sleep(4 * previewFontIdleTTL)
	if _, timerArmed, parsedNil, _, _, drops := fontStateForTests(); timerArmed || parsedNil || drops != 0 {
		t.Fatalf("release happened although disabled: timer=%v parsedNil=%v drops=%d", timerArmed, parsedNil, drops)
	}
}

// Releasing and reloading the font must not change the rendered collage: the
// output JPEG bytes are identical before and after the idle release.
func TestComposeCollageBytesStableAcrossFontRelease(t *testing.T) {
	resetFontCacheForTests()
	t.Cleanup(resetFontCacheForTests)
	t.Setenv(previewFontIdleEnv, "")
	previousTTL := previewFontIdleTTL
	previewFontIdleTTL = 25 * time.Millisecond
	t.Cleanup(func() { previewFontIdleTTL = previousTTL })

	dir := t.TempDir()
	frames := []CollageFrame{}
	for i := 0; i < 6; i++ {
		path := writePNG(t, dir, "rf-"+itoaSmall(i)+".png",
			Fill(FrameWidth, FrameHeight, color.NRGBA{R: uint8(50 + i*25), G: 120, B: 200, A: 255}))
		frames = append(frames, CollageFrame{Path: path, Timestamp: float64(i * 13)})
	}
	meta := HeaderMeta{
		Filename: "字体释放回读.mp4", SizeLabel: "2.00 MB", Resolution: "1280x720",
		FPSLabel: "25", VideoCodec: "H.264", AudioCodec: "AAC", DurationLabel: "00:12:34",
	}
	first := filepath.Join(dir, "first.jpg")
	second := filepath.Join(dir, "second.jpg")
	if err := Compose(frames, meta, first, FrameColumns); err != nil {
		t.Fatalf("first Compose: %v", err)
	}
	waitForFontDrop(t, 2*time.Second)
	if err := Compose(frames, meta, second, FrameColumns); err != nil {
		t.Fatalf("second Compose after font release: %v", err)
	}
	firstBytes, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	secondBytes, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstBytes, secondBytes) {
		t.Fatalf("collage bytes changed across font release: %d vs %d bytes", len(firstBytes), len(secondBytes))
	}
	if _, _, _, _, loads, _ := fontStateForTests(); loads < 2 {
		t.Fatalf("font reload count = %d, want >= 2", loads)
	}
}
