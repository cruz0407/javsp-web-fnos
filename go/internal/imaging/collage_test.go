package imaging

import (
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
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
